import { MockedProvider } from '@apollo/client/testing/react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { toast } from 'sonner';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { Flow } from '@/providers/flows-provider';

import { SidebarProvider } from '@/components/ui/sidebar';
import { TooltipProvider } from '@/components/ui/tooltip';
import { ProviderType, RenameFlowDocument, ResultType, StatusType } from '@/graphql/types';

import Flows from './flows';

const provider = vi.hoisted(() => ({
    deleteFlow: vi.fn(async () => true),
    finishFlow: vi.fn(async () => true),
    flows: [] as Flow[],
    refetch: vi.fn(),
}));
const stable = vi.hoisted(() => ({
    favorites: { canToggleFavorite: () => false, isFavoriteFlow: () => false, toggleFavoriteFlow: async () => {} },
    isOwnFlow: () => true,
    providers: { providers: [] },
}));

vi.mock('sonner', () => ({ toast: Object.assign(vi.fn(), { error: vi.fn(), success: vi.fn() }) }));
vi.mock('@/providers/flows-provider', () => ({
    useFlows: () => ({ ...provider, flowsError: undefined, isLoading: false }),
}));
vi.mock('@/providers/favorites-provider', () => ({ useFavorites: () => stable.favorites }));
vi.mock('@/providers/providers-provider', () => ({ useProviders: () => stable.providers }));
vi.mock('@/hooks/use-is-own-flow', () => ({ useIsOwnFlow: () => stable.isOwnFlow }));

const flow = (id: string, title: string): Flow => ({
    createdAt: '2026-10-01T10:00:00Z',
    id,
    provider: { name: 'anthropic', type: ProviderType.Anthropic },
    status: StatusType.Running,
    terminals: [],
    title,
    updatedAt: '2026-10-01T10:00:00Z',
    userId: '1',
});

const renamed = { result: { data: { renameFlow: ResultType.Success } } };

const UrlSearch = () => <output aria-label="URL search">{useLocation().search}</output>;

const page = (...answers: object[]) => (
    <MockedProvider
        mocks={answers.map((answer) => ({
            delay: 50,
            request: { query: RenameFlowDocument, variables: { flowId: '1', title: 'Recon plan' } },
            ...answer,
        }))}
    >
        <MemoryRouter initialEntries={['/flows']}>
            <SidebarProvider>
                <TooltipProvider>
                    <Flows />
                    <UrlSearch />
                </TooltipProvider>
            </SidebarProvider>
        </MemoryRouter>
    </MockedProvider>
);

const rowMenu = (name = /Recon/) =>
    within(screen.getByRole('row', { name })).getByRole('button', { name: 'Open menu' });

const startRename = async (user: ReturnType<typeof userEvent.setup>) => {
    await user.click(rowMenu());
    await user.click(screen.getByRole('menuitem', { name: 'Rename' }));
};

const titleField = () => screen.getByPlaceholderText('Flow title');

describe('Flows', () => {
    beforeEach(() => {
        vi.clearAllMocks();
    });

    it('keeps a title being typed in a row while the filter narrows the list', async () => {
        const user = userEvent.setup();

        provider.flows = [flow('1', 'Recon'), flow('2', 'Report')];
        render(page());

        await startRename(user);
        await user.type(titleField(), ' plan');
        await user.type(screen.getByPlaceholderText('Filter flows...'), 'Rec');

        await waitFor(() => expect(screen.getByLabelText('URL search')).toHaveTextContent('?q=Rec'), {
            timeout: 3000,
        });
        expect(screen.queryByText('Report')).not.toBeInTheDocument();
        expect(titleField()).toHaveValue('Recon plan');
        await act(async () => {
            await new Promise(requestAnimationFrame);
        });
        expect(screen.getByPlaceholderText('Filter flows...')).toHaveFocus();
    });

    it.each([
        { message: 'Failed to fetch', refusal: { error: new Error('Failed to fetch') }, source: 'the network' },
        {
            message: 'You may not edit this flow',
            refusal: { result: { errors: [{ message: 'You may not edit this flow' }] } },
            source: 'the server',
        },
    ])(
        'keeps a typed title while its rename is saved and after $source refuses it, and Enter saves it again',
        async ({ message, refusal }) => {
            const user = userEvent.setup();

            provider.flows = [flow('1', 'Recon')];
            render(page(refusal, renamed));

            await startRename(user);
            await user.type(titleField(), ' plan');
            fireEvent.keyDown(titleField(), { key: 'Enter' });

            expect(titleField()).toHaveValue('Recon plan');
            expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();

            await waitFor(() => expect(toast.error).toHaveBeenCalledWith(message), { timeout: 3000 });
            await waitFor(() => expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled(), { timeout: 3000 });
            expect(titleField()).toHaveValue('Recon plan');
            expect(titleField()).toHaveFocus();

            await user.keyboard('{Enter}');

            await waitFor(() => expect(toast.success).toHaveBeenCalledWith('Flow renamed successfully'), {
                timeout: 3000,
            });
            expect(screen.queryByPlaceholderText('Flow title')).not.toBeInTheDocument();
        },
    );

    it('keeps a title being typed in a row while another flow is deleted', async () => {
        const user = userEvent.setup();

        let finish = () => {};

        provider.deleteFlow.mockImplementationOnce(
            () =>
                new Promise((resolve) => {
                    finish = () => resolve(true);
                }),
        );
        provider.flows = [flow('1', 'Recon'), flow('2', 'Report')];
        render(page());

        await startRename(user);
        await user.type(titleField(), ' plan');
        await user.click(rowMenu(/Report/));
        await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
        await user.click(screen.getByRole('button', { name: 'Delete' }));

        expect(provider.deleteFlow).toHaveBeenCalledWith(expect.objectContaining({ id: '2' }));
        expect(titleField()).toHaveValue('Recon plan');

        await act(async () => finish());

        expect(titleField()).toHaveValue('Recon plan');
    });

    it('keeps a title being typed in a row while the favorites change', async () => {
        const user = userEvent.setup();

        provider.flows = [flow('1', 'Recon'), flow('2', 'Report')];

        const { rerender } = render(page());

        await startRename(user);
        await user.type(titleField(), ' plan');

        stable.favorites = { ...stable.favorites, isFavoriteFlow: () => false };
        rerender(page());

        expect(titleField()).toHaveValue('Recon plan');
    });
});
