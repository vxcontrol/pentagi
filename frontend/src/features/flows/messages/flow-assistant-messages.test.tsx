import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { TooltipProvider } from '@/components/ui/tooltip';
import { StatusType } from '@/graphql/types';

const { flowState, formProps, providersState } = vi.hoisted(() => ({
    flowState: { current: {} as Record<string, unknown> },
    formProps: [] as { isDisabled?: boolean; placeholder?: string }[],
    providersState: { current: {} as Record<string, unknown> },
}));

vi.mock('@/hooks/use-auto-scroll', () => ({
    useAutoScroll: () => ({
        containerRef: () => {},
        endRef: { current: null },
        hasNewMessages: false,
        isScrolledToBottom: false,
        scrollToEnd: vi.fn(),
    }),
}));

vi.mock('@/providers/flow-provider', () => ({ useFlow: () => flowState.current }));
vi.mock('@/providers/providers-provider', () => ({ useProviders: () => providersState.current }));
vi.mock('@/providers/system-settings-provider', () => ({ useSystemSettings: () => ({ settings: null }) }));

vi.mock('../flow-form', () => ({
    FlowForm: (props: { isDisabled?: boolean; placeholder?: string }) => {
        formProps.push(props);

        return <div />;
    },
}));
vi.mock('./flow-message', () => ({ default: () => <div /> }));

const { default: FlowAssistantMessages } = await import('./flow-assistant-messages');

const page = (state: Record<string, unknown>) => {
    providersState.current = {
        providers: [{ name: 'custom', type: 'custom' }],
        selectedProvider: { name: 'custom', type: 'custom' },
    };
    flowState.current = {
        assistantLogs: [],
        assistants: [],
        createAssistant: vi.fn(),
        deleteAssistant: vi.fn(),
        flowId: '42',
        flowStatus: StatusType.Running,
        initiateAssistantCreation: vi.fn(),
        isAssistantListFailed: false,
        isAssistantListLoading: false,
        selectAssistant: vi.fn(),
        selectedAssistantId: null,
        stopAssistant: vi.fn(),
        submitAssistantMessage: vi.fn(),
        ...state,
    };

    return (
        <TooltipProvider>
            <FlowAssistantMessages />
        </TooltipProvider>
    );
};

const openList = async (state: Record<string, unknown>) => {
    const user = userEvent.setup({ delay: null });

    formProps.length = 0;
    render(page(state));
    await user.click(screen.getByRole('button', { name: /^Select assistant/ }));

    return formProps.at(-1);
};

describe('FlowAssistantMessages composer', () => {
    it.each([
        {
            loaded: {
                assistants: [{ id: '5', provider: { name: 'custom' }, status: StatusType.Waiting, title: 'Recon' }],
                selectedAssistantId: '5',
            },
            placeholder: 'Continue the conversation...',
        },
        { loaded: {}, placeholder: 'Type a message to create a new assistant...' },
    ])(
        'takes no message until the list of assistants arrives, then offers "$placeholder"',
        ({ loaded, placeholder }) => {
            formProps.length = 0;
            const { rerender } = render(page({ isAssistantListLoading: true }));

            expect(formProps.at(-1)).toMatchObject({ isDisabled: true, placeholder: 'Loading assistants...' });

            rerender(page({ ...loaded, isAssistantListLoading: false }));

            expect(formProps.at(-1)).toMatchObject({ isDisabled: false, placeholder });
        },
    );

    it('takes no message when the list could not be read, since a send would open a second assistant', () => {
        formProps.length = 0;
        render(page({ isAssistantListFailed: true }));

        expect(formProps.at(-1)).toMatchObject({
            isDisabled: true,
            placeholder: 'Could not load the assistants. Reload the page to continue.',
        });
    });

    it.each([
        { flowStatus: StatusType.Finished, status: StatusType.Finished },
        { flowStatus: StatusType.Failed, status: StatusType.Failed },
        { flowStatus: StatusType.Finished, status: StatusType.Waiting },
        { flowStatus: StatusType.Failed, status: StatusType.Running },
    ])(
        'says the flow has ended when it is $flowStatus with a selected assistant that is $status',
        ({ flowStatus, status }) => {
            formProps.length = 0;
            render(
                page({
                    assistants: [{ id: '5', provider: { name: 'custom' }, status, title: 'Recon' }],
                    flowStatus,
                    selectedAssistantId: '5',
                }),
            );

            expect(formProps.at(-1)).toMatchObject({
                isDisabled: true,
                placeholder: 'This flow has ended. Create a new one to continue.',
            });
        },
    );

    it.each([StatusType.Finished, StatusType.Failed])(
        'says the flow has ended, in the composer and the empty state, when it is %s without an assistant',
        (flowStatus) => {
            formProps.length = 0;
            render(page({ flowStatus }));

            expect(formProps.at(-1)).toMatchObject({
                isDisabled: true,
                placeholder: 'This flow has ended. Create a new one to continue.',
            });
            expect(screen.getByText('No assistant')).toBeInTheDocument();
            expect(
                screen.getByText('This flow has ended. Create a new one to talk to an assistant.'),
            ).toBeInTheDocument();
            expect(screen.queryByText('New assistant')).not.toBeInTheDocument();
        },
    );

    it.each([
        { flowStatus: StatusType.Waiting, status: StatusType.Failed },
        { flowStatus: StatusType.Running, status: StatusType.Finished },
    ])(
        'says the session has ended when the flow is $flowStatus and the selected assistant is $status',
        ({ flowStatus, status }) => {
            formProps.length = 0;
            render(
                page({
                    assistants: [{ id: '5', provider: { name: 'custom' }, status, title: 'Recon' }],
                    flowStatus,
                    selectedAssistantId: '5',
                }),
            );

            expect(formProps.at(-1)).toMatchObject({
                isDisabled: true,
                placeholder: 'This assistant session has ended. Create a new one to continue.',
            });
        },
    );
});

describe('FlowAssistantMessages assistant list', () => {
    it.each([StatusType.Failed, StatusType.Finished])(
        'offers a new assistant and the delete of the old one when the selected assistant is %s on an open flow',
        async (status) => {
            const form = await openList({
                assistants: [{ id: '5', provider: { name: 'custom' }, status, title: 'Recon assistant' }],
                selectedAssistantId: '5',
            });

            expect(screen.getByRole('option', { name: 'Create new assistant' })).toBeInTheDocument();
            expect(screen.getByRole('button', { name: 'Delete Recon assistant' })).toBeInTheDocument();
            expect(form?.isDisabled).toBe(true);
        },
    );

    it.each([StatusType.Finished, StatusType.Failed])(
        'offers neither a new assistant nor a delete once the flow is %s',
        async (flowStatus) => {
            await openList({
                assistants: [
                    { id: '5', provider: { name: 'custom' }, status: StatusType.Waiting, title: 'Recon assistant' },
                ],
                flowStatus,
                selectedAssistantId: '5',
            });

            expect(screen.queryByRole('option', { name: 'Create new assistant' })).not.toBeInTheDocument();
            expect(screen.queryByRole('button', { name: 'Delete Recon assistant' })).not.toBeInTheDocument();
        },
    );
});
