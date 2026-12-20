import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { Knowledge } from '@/providers/knowledges-provider';

import { SidebarProvider } from '@/components/ui/sidebar';
import { TooltipProvider } from '@/components/ui/tooltip';
import { KnowledgeAnswerType, KnowledgeDocType } from '@/graphql/types';

import Knowledges from './knowledges';

const provider = vi.hoisted(() => ({
    deleteKnowledge: vi.fn(async () => undefined),
    knowledges: [] as Knowledge[],
    refetch: vi.fn(),
    renameKnowledge: vi.fn(async () => undefined),
}));

vi.mock('@/providers/knowledges-provider', () => ({
    useKnowledges: () => ({ ...provider, error: undefined, isLoading: false }),
}));

const knowledge = (id: string, question: string): Knowledge => ({
    answerType: KnowledgeAnswerType.Guide,
    codeLang: null,
    content: `How to ${question}`,
    description: null,
    docType: KnowledgeDocType.Answer,
    flowId: null,
    guideType: null,
    id,
    manual: true,
    partSize: 1,
    question,
    subtaskId: null,
    taskId: null,
    totalSize: 1,
    userId: '1',
});

const UrlSearch = () => <output aria-label="URL search">{useLocation().search}</output>;

const page = () => (
    <MemoryRouter initialEntries={['/knowledges']}>
        <SidebarProvider>
            <TooltipProvider>
                <Knowledges />
                <UrlSearch />
            </TooltipProvider>
        </SidebarProvider>
    </MemoryRouter>
);

const rowMenu = (name = /scan ports/) =>
    within(screen.getByRole('row', { name })).getByRole('button', { name: 'Open menu' });

const startRename = async (user: ReturnType<typeof userEvent.setup>) => {
    await user.click(rowMenu());
    await user.click(screen.getByRole('menuitem', { name: 'Rename' }));
};

const questionField = () => screen.getByPlaceholderText('Knowledge question');

describe('Knowledges', () => {
    beforeEach(() => {
        vi.clearAllMocks();
    });

    it('keeps a question being typed in a row while an agent adds a document', async () => {
        const user = userEvent.setup();

        provider.knowledges = [knowledge('1', 'scan ports')];

        const { rerender } = render(page());

        await user.click(rowMenu());
        await user.click(screen.getByRole('menuitem', { name: 'Rename' }));
        await user.type(screen.getByPlaceholderText('Knowledge question'), ' quietly');

        provider.knowledges = [knowledge('2', 'list services'), knowledge('1', 'scan ports')];
        rerender(page());

        expect(screen.getByPlaceholderText('Knowledge question')).toHaveValue('scan ports quietly');
        expect(screen.getByPlaceholderText('Knowledge question')).toHaveFocus();
    });

    it('keeps a question being typed in a row while the filter narrows the list', async () => {
        const user = userEvent.setup();

        provider.knowledges = [knowledge('1', 'scan ports'), knowledge('2', 'list services')];
        render(page());

        await startRename(user);
        await user.type(questionField(), ' quietly');
        await user.type(screen.getByPlaceholderText('Filter knowledge documents...'), 'scan');

        await waitFor(() => expect(screen.getByLabelText('URL search')).toHaveTextContent('?q=scan'), {
            timeout: 3000,
        });
        expect(screen.queryByText('list services')).not.toBeInTheDocument();
        expect(questionField()).toHaveValue('scan ports quietly');
        await act(async () => {
            await new Promise(requestAnimationFrame);
        });
        expect(screen.getByPlaceholderText('Filter knowledge documents...')).toHaveFocus();
    });

    it('keeps a typed question while its rename is saved and after the save fails, and Enter saves it again', async () => {
        const user = userEvent.setup();

        let refuse = (_reason: Error) => {};

        provider.renameKnowledge.mockImplementationOnce(
            () =>
                new Promise((_resolve, reject) => {
                    refuse = reject;
                }),
        );
        provider.knowledges = [knowledge('1', 'scan ports')];
        render(page());

        await startRename(user);
        await user.type(questionField(), ' quietly{Enter}');

        expect(questionField()).toHaveValue('scan ports quietly');
        expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();

        await act(async () => refuse(new Error('refused')));

        expect(questionField()).toHaveValue('scan ports quietly');
        expect(questionField()).toHaveFocus();
        expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled();

        await user.keyboard('{Enter}');

        expect(provider.renameKnowledge).toHaveBeenCalledTimes(2);
        expect(provider.renameKnowledge).toHaveBeenLastCalledWith('1', 'scan ports quietly');
    });

    it('keeps a question being typed in a row while another row is deleted', async () => {
        const user = userEvent.setup();

        let finish = () => {};

        provider.deleteKnowledge.mockImplementationOnce(
            () =>
                new Promise((resolve) => {
                    finish = () => resolve(undefined);
                }),
        );
        provider.knowledges = [knowledge('1', 'scan ports'), knowledge('2', 'list services')];
        render(page());

        await startRename(user);
        await user.type(questionField(), ' quietly');
        await user.click(rowMenu(/list services/));
        await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
        await user.click(screen.getByRole('button', { name: 'Delete' }));

        expect(provider.deleteKnowledge).toHaveBeenCalledWith('2');
        expect(questionField()).toHaveValue('scan ports quietly');

        await act(async () => finish());

        expect(questionField()).toHaveValue('scan ports quietly');
    });

    it('hands the caret back to the row menu when its delete dialog is cancelled', async () => {
        const user = userEvent.setup();

        provider.knowledges = [knowledge('1', 'scan ports')];
        render(page());

        await user.click(rowMenu());
        await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
        await user.click(screen.getByRole('button', { name: 'Cancel' }));

        expect(rowMenu()).toHaveFocus();
    });
});
