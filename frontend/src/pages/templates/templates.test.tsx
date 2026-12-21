import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { Template } from '@/providers/templates-provider';

import { SidebarProvider } from '@/components/ui/sidebar';
import { TooltipProvider } from '@/components/ui/tooltip';
import { animateExits } from '@/test-utils/exit-animation';

import Templates from './templates';

const provider = vi.hoisted(() => ({
    deleteTemplate: vi.fn(async () => undefined),
    refetch: vi.fn(),
    templates: [] as Template[],
    updateTemplate: vi.fn(async () => undefined),
}));

vi.mock('@/providers/templates-provider', () => ({
    useTemplates: () => ({ ...provider, error: undefined, isLoading: false }),
}));

const template = (id: string, title: string): Template => ({
    createdAt: new Date('2026-10-01T10:00:00Z'),
    id,
    text: `Steps of ${title}`,
    title,
    updatedAt: new Date('2026-10-01T10:00:00Z'),
    userId: '1',
});

const UrlSearch = () => <output aria-label="URL search">{useLocation().search}</output>;

const page = () => (
    <MemoryRouter initialEntries={['/templates']}>
        <SidebarProvider>
            <TooltipProvider>
                <Templates />
                <UrlSearch />
            </TooltipProvider>
        </SidebarProvider>
    </MemoryRouter>
);

const rowMenu = (name = /Recon/) =>
    within(screen.getByRole('row', { name })).getByRole('button', { name: 'Open menu' });

const startRename = async (user: ReturnType<typeof userEvent.setup>) => {
    await user.click(rowMenu());
    await user.click(screen.getByRole('menuitem', { name: 'Rename' }));
};

const titleField = () => screen.getByPlaceholderText('Template title');

describe('Templates', () => {
    beforeEach(() => {
        vi.clearAllMocks();
    });

    it('keeps a title being typed in a row while the list underneath it changes', async () => {
        const user = userEvent.setup();

        provider.templates = [template('1', 'Recon')];

        const { rerender } = render(page());

        await user.click(rowMenu());
        await user.click(screen.getByRole('menuitem', { name: 'Rename' }));
        await user.type(screen.getByPlaceholderText('Template title'), ' plan');

        provider.templates = [template('2', 'Report'), template('1', 'Recon')];
        rerender(page());

        expect(screen.getByPlaceholderText('Template title')).toHaveValue('Recon plan');
        expect(screen.getByPlaceholderText('Template title')).toHaveFocus();
    });

    it('keeps a title being typed in a row while the filter narrows the list', async () => {
        const user = userEvent.setup();

        provider.templates = [template('1', 'Recon'), template('2', 'Report')];
        render(page());

        await startRename(user);
        await user.type(titleField(), ' plan');
        await user.type(screen.getByPlaceholderText('Filter templates...'), 'Rec');

        await waitFor(() => expect(screen.getByLabelText('URL search')).toHaveTextContent('?q=Rec'), {
            timeout: 3000,
        });
        expect(screen.queryByText('Report')).not.toBeInTheDocument();
        expect(titleField()).toHaveValue('Recon plan');
        await act(async () => {
            await new Promise(requestAnimationFrame);
        });
        expect(screen.getByPlaceholderText('Filter templates...')).toHaveFocus();
    });

    it('keeps a typed title while its rename is saved and after the save fails, and Enter saves it again', async () => {
        const user = userEvent.setup();

        let refuse = (_reason: Error) => {};

        provider.updateTemplate.mockImplementationOnce(
            () =>
                new Promise((_resolve, reject) => {
                    refuse = reject;
                }),
        );
        provider.templates = [template('1', 'Recon')];
        render(page());

        await startRename(user);
        await user.type(titleField(), ' plan{Enter}');

        expect(titleField()).toHaveValue('Recon plan');
        expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();

        await act(async () => refuse(new Error('refused')));

        expect(titleField()).toHaveValue('Recon plan');
        expect(titleField()).toHaveFocus();
        expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled();

        await user.keyboard('{Enter}');

        expect(provider.updateTemplate).toHaveBeenCalledTimes(2);
        expect(provider.updateTemplate).toHaveBeenLastCalledWith('1', { text: 'Steps of Recon', title: 'Recon plan' });
    });

    it('keeps a title being typed in a row while another row is deleted', async () => {
        const user = userEvent.setup();

        let finish = () => {};

        provider.deleteTemplate.mockImplementationOnce(
            () =>
                new Promise((resolve) => {
                    finish = () => resolve(undefined);
                }),
        );
        provider.templates = [template('1', 'Recon'), template('2', 'Report')];
        render(page());

        await startRename(user);
        await user.type(titleField(), ' plan');
        await user.click(rowMenu(/Report/));
        await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
        await user.click(screen.getByRole('button', { name: 'Delete' }));

        expect(provider.deleteTemplate).toHaveBeenCalledWith('2');
        expect(titleField()).toHaveValue('Recon plan');

        await act(async () => finish());

        expect(titleField()).toHaveValue('Recon plan');
    });

    it('leaves the focus in a rename the row menu opened once the menu has finished closing', async () => {
        const user = userEvent.setup();
        const { closing, finishExit } = animateExits('dropdown-menu-content');

        provider.templates = [template('1', 'Recon')];
        render(page());

        await startRename(user);
        await waitFor(() => expect(titleField()).toHaveFocus());
        finishExit();
        await new Promise((resolve) => setTimeout(resolve, 50));

        expect(closing()).toBeNull();
        expect(titleField()).toHaveFocus();
    });

    it('hands the caret back to the row menu when its delete dialog is cancelled', async () => {
        const user = userEvent.setup();

        provider.templates = [template('1', 'Recon')];
        render(page());

        await user.click(rowMenu());
        await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
        await user.click(screen.getByRole('button', { name: 'Cancel' }));

        expect(rowMenu()).toHaveFocus();
    });
});
