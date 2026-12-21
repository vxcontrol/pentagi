import type { OperationDefinitionNode } from 'graphql';

import { ApolloClient, ApolloLink, Observable } from '@apollo/client';
import { ApolloProvider } from '@apollo/client/react';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { lazy, Suspense } from 'react';
import { createMemoryRouter, Outlet, RouterProvider } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { DocumentTitle } from '@/components/shared/document-title';
import { TooltipProvider } from '@/components/ui/tooltip';
import { createCache, createSubscriptionCacheLink, watchQueryDefaults } from '@/lib/apollo';
import { routeTitles } from '@/lib/route-titles';
import { FlowProvider } from '@/providers/flow-provider';
import { FlowsProvider } from '@/providers/flows-provider';

const { toasts } = vi.hoisted(() => ({ toasts: [] as string[] }));

const paneProbe = async (name: string) => {
    const { useState } = await import('react');
    const { useFlow } = await import('@/providers/flow-provider');

    return function PaneProbe() {
        const { flowId } = useFlow();
        const [openedFor] = useState(flowId);

        return <output aria-label={name}>{`${openedFor} ${flowId}`}</output>;
    };
};

vi.mock('sonner', () => ({
    toast: Object.fromEntries(
        ['error', 'loading', 'success'].map((level) => [
            level,
            (message: string) => {
                toasts.push(`${level}: ${message}`);

                return level;
            },
        ]),
    ),
}));
vi.mock('@/components/layouts/app/app-header', () => {
    const Pass = ({ children }: { children?: React.ReactNode }) => <div>{children}</div>;

    return { AppHeader: Pass, AppHeaderAction: () => null, AppHeaderActions: Pass, AppHeaderContent: Pass };
});
vi.mock('@/components/shared/detail-navigation', () => ({
    DetailNavigationButtons: () => null,
    DetailNavigationSheet: () => null,
    DetailNavigationToolbar: () => null,
}));
vi.mock('@/components/ui/resizable', () => {
    const Pass = ({ children }: { children?: React.ReactNode }) => <div>{children}</div>;

    return { ResizableHandle: () => null, ResizablePanel: Pass, ResizablePanelGroup: Pass };
});
vi.mock('@/hooks/use-breakpoint', () => ({ useBreakpoint: () => ({ isDesktop: true, isMobile: false }) }));
vi.mock('@/hooks/use-flow-tab-detection', () => ({
    FLOW_TAB_VALUES: [],
    useFlowSideTab: () => ({ handleTabChange: vi.fn(), resolvedTab: 'files' }),
    useFlowTabDetection: () => ({ handleTabChange: vi.fn(), resolvedTab: 'automation' }),
}));
vi.mock('@/hooks/use-is-own-flow', () => ({ useIsOwnFlow: () => () => true }));
vi.mock('@/features/flows/use-flow-detail-navigation', () => ({ useFlowDetailNavigation: () => ({}) }));
vi.mock('@/features/flows/flow-central-tabs', async () => ({ default: await paneProbe('Central tabs') }));
vi.mock('@/features/flows/flow-tabs', async () => ({ default: await paneProbe('Side tabs') }));
vi.mock('@/providers/favorites-provider', () => ({
    useFavorites: () => ({
        canToggleFavorite: () => false,
        isFavoriteFlow: () => false,
        isLoading: false,
        toggleFavoriteFlow: vi.fn(),
    }),
}));
vi.mock('@/providers/providers-provider', () => ({ useProviders: () => ({ providers: [] }) }));

const { default: Flow } = await import('./flow');

const flowRow = (id: string) => ({
    __typename: 'Flow',
    createdAt: '2026-01-01T00:00:00Z',
    id,
    provider: { __typename: 'Provider', name: 'mock', type: 'custom' },
    status: 'running',
    terminals: [],
    title: `Flow ${id}`,
    updatedAt: '2026-01-01T00:00:00Z',
    userId: '1',
});

const notFound = (path: string) => ({
    data: null,
    errors: [{ extensions: { code: 'NOT_FOUND' }, message: 'not found', path: [path] }],
});

const buildWire = () => {
    const gone = new Set<string>();
    const reads: string[] = [];
    const subscribers = new Map<string, Set<{ next: (value: ApolloLink.Result) => void }>>();
    let answerDelete: (isDeleted: boolean) => void = () => undefined;

    const answerRead = (name: string, id: string): ApolloLink.Result => {
        if (name === 'flow') {
            return gone.has(id)
                ? notFound('flow')
                : {
                      data: {
                          agentLogs: [],
                          flow: flowRow(id),
                          messageLogs: [],
                          screenshots: [],
                          searchLogs: [],
                          tasks: [],
                          terminalLogs: [],
                          vectorStoreLogs: [],
                      },
                  };
        }

        if (name === 'assistants') {
            return gone.has(id) ? notFound('assistants') : { data: { assistants: [] } };
        }

        return { data: name === 'flows' ? { flows: ['5', '6'].filter((row) => !gone.has(row)).map(flowRow) } : {} };
    };

    const transport = new ApolloLink((operation) => {
        const name = operation.operationName ?? '';
        const isSubscription = operation.query.definitions.some(
            (definition): definition is OperationDefinitionNode =>
                definition.kind === 'OperationDefinition' && definition.operation === 'subscription',
        );

        return new Observable((observer) => {
            if (isSubscription) {
                const listening = subscribers.get(name) ?? new Set();

                listening.add(observer);
                subscribers.set(name, listening);

                return () => listening.delete(observer);
            }

            reads.push(name);

            if (name === 'deleteFlow') {
                answerDelete = (isDeleted) => {
                    if (!isDeleted) {
                        observer.error(new Error('the delete failed'));

                        return;
                    }

                    observer.next({ data: { deleteFlow: 'success' } });
                    observer.complete();
                };

                return undefined;
            }

            const { flowId, id } = operation.variables as { flowId?: string; id?: string };
            const timer = setTimeout(() => {
                observer.next(answerRead(name, String(id ?? flowId)));
                observer.complete();
            }, 0);

            return () => clearTimeout(timer);
        });
    });

    const cache = createCache();

    return {
        answerDelete: (isDeleted: boolean) => answerDelete(isDeleted),
        client: new ApolloClient({
            cache,
            defaultOptions: { watchQuery: watchQueryDefaults },
            link: ApolloLink.from([createSubscriptionCacheLink(cache), transport]),
        }),
        hasFlowDeletedSubscriber: () => (subscribers.get('flowDeleted')?.size ?? 0) > 0,
        pushDeleted: (id: string) => {
            gone.add(id);
            subscribers.get('flowUpdated')?.forEach((sink) => sink.next({ data: { flowUpdated: flowRow(id) } }));
            subscribers.get('flowDeleted')?.forEach((sink) => sink.next({ data: { flowDeleted: flowRow(id) } }));
        },
        reads,
    };
};

function ListPage() {
    return <main aria-label="Flow list">list page</main>;
}

const shownFlowTitle = () => screen.getByRole('link', { current: 'page' });

const renderFlowPage = async (wire: ReturnType<typeof buildWire>) => {
    let loadListChunk: () => void = () => undefined;
    const listChunk = new Promise<{ default: typeof ListPage }>((resolve) => {
        loadListChunk = () => resolve({ default: ListPage });
    });
    const LazyListPage = lazy(() => listChunk);
    const router = createMemoryRouter(
        [
            {
                children: [
                    {
                        children: [
                            { element: <LazyListPage />, path: 'flows' },
                            {
                                element: (
                                    <FlowProvider>
                                        <Flow />
                                    </FlowProvider>
                                ),
                                handle: routeTitles.flow,
                                path: 'flows/:flowId',
                            },
                        ],
                        element: (
                            <FlowsProvider>
                                <Outlet />
                            </FlowsProvider>
                        ),
                    },
                ],
                element: (
                    <>
                        <DocumentTitle />
                        <Suspense fallback={<p>page loader</p>}>
                            <Outlet />
                        </Suspense>
                    </>
                ),
            },
        ],
        { initialEntries: ['/flows/5'] },
    );

    render(
        <ApolloProvider client={wire.client}>
            <TooltipProvider>
                <RouterProvider router={router} />
            </TooltipProvider>
        </ApolloProvider>,
    );

    await waitFor(() => expect(shownFlowTitle()).toHaveTextContent('Flow 5'));
    await waitFor(() => expect(wire.hasFlowDeletedSubscriber()).toBe(true));
    await settle();

    return { loadListChunk, router };
};

const settle = () =>
    act(async () => {
        await new Promise((resolve) => {
            setTimeout(resolve, 30);
        });
    });

const confirmDelete = async (wire: ReturnType<typeof buildWire>) => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    wire.reads.length = 0;
    await user.click(screen.getByRole('button', { name: 'Flow actions' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Delete' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(wire.reads).toEqual(['deleteFlow']));
};

describe('Flow', () => {
    beforeEach(() => {
        toasts.length = 0;
    });

    it('gives every flow panes of its own, so nothing typed or checked in one reaches the next', async () => {
        const { router } = await renderFlowPage(buildWire());

        await act(() => router.navigate('/flows/6'));
        await waitFor(() => expect(shownFlowTitle()).toHaveTextContent('Flow 6'));

        for (const pane of ['Central tabs', 'Side tabs']) {
            expect(screen.getByRole('status', { name: pane })).toHaveTextContent('6 6');
        }
    });

    describe('deleted from its own page', () => {
        it.each([
            { isFrameFirst: true, order: 'the frames before the answer' },
            { isFrameFirst: false, order: 'the answer before the frames' },
        ])(
            'reports only the delete and stays on the flow until the list has loaded, $order',
            async ({ isFrameFirst }) => {
                const wire = buildWire();
                const { loadListChunk, router } = await renderFlowPage(wire);

                await confirmDelete(wire);

                for (const step of isFrameFirst ? ['frames', 'answer'] : ['answer', 'frames']) {
                    await act(async () => (step === 'frames' ? wire.pushDeleted('5') : wire.answerDelete(true)));
                    await settle();
                }

                expect(router.state.location.pathname).toBe('/flows');
                expect(toasts).toEqual(['loading: Deleting flow...', 'success: Flow deleted successfully']);
                expect(wire.reads).toEqual(['deleteFlow']);
                expect(shownFlowTitle()).toHaveTextContent('Flow 5');

                await act(async () => loadListChunk());
                await screen.findByRole('main', { name: 'Flow list' });
                await settle();

                expect(toasts).toEqual(['loading: Deleting flow...', 'success: Flow deleted successfully']);
                expect(wire.reads).toEqual(['deleteFlow']);
            },
        );

        it('asks the server when the user comes back to it, and leaves with the toast', async () => {
            const wire = buildWire();
            const { loadListChunk, router } = await renderFlowPage(wire);

            await confirmDelete(wire);
            await act(async () => {
                wire.pushDeleted('5');
                wire.answerDelete(true);
            });
            await act(async () => loadListChunk());
            await screen.findByRole('main', { name: 'Flow list' });
            toasts.length = 0;

            await act(() => router.navigate('/flows/5'));

            await waitFor(() => expect(toasts).toEqual(['error: Flow not found']));
            await waitFor(() => expect(router.state.location.pathname).toBe('/flows'));
        });

        it('asks the server about it when another flow was opened in between and the user comes back', async () => {
            const wire = buildWire();
            const { router } = await renderFlowPage(wire);

            await confirmDelete(wire);
            await act(async () => {
                wire.pushDeleted('5');
                wire.answerDelete(true);
            });
            await settle();

            await act(() => router.navigate('/flows/6'));
            await waitFor(() => expect(shownFlowTitle()).toHaveTextContent('Flow 6'));
            toasts.length = 0;

            await act(() => router.navigate('/flows/5'));

            await waitFor(() => expect(toasts).toEqual(['error: Flow not found']));
        });

        it('keeps the page and goes on watching the flow after a delete that failed', async () => {
            const wire = buildWire();
            const { router } = await renderFlowPage(wire);

            await confirmDelete(wire);
            await act(async () => wire.answerDelete(false));
            await settle();

            expect(toasts).toEqual(['loading: Deleting flow...', 'error: the delete failed']);
            expect(router.state.location.pathname).toBe('/flows/5');
            expect(shownFlowTitle()).toHaveTextContent('Flow 5');

            toasts.length = 0;
            await act(async () => wire.pushDeleted('5'));

            await waitFor(() => expect(toasts).toEqual(['error: Flow not found']));
            await waitFor(() => expect(router.state.location.pathname).toBe('/flows'));
        });

        it('says the flow is gone when the delete reports a failure after its frames arrived', async () => {
            const wire = buildWire();
            const { router } = await renderFlowPage(wire);

            await confirmDelete(wire);
            await act(async () => wire.pushDeleted('5'));
            await settle();
            await act(async () => wire.answerDelete(false));

            await waitFor(() =>
                expect(toasts).toEqual([
                    'loading: Deleting flow...',
                    'error: the delete failed',
                    'error: Flow not found',
                ]),
            );
            await waitFor(() => expect(router.state.location.pathname).toBe('/flows'));
        });
    });

    it('leaves the page with a toast when the flow is deleted elsewhere', async () => {
        const wire = buildWire();
        const { loadListChunk, router } = await renderFlowPage(wire);

        wire.reads.length = 0;
        await act(async () => wire.pushDeleted('5'));

        await waitFor(() => expect(toasts).toEqual(['error: Flow not found']));
        await waitFor(() => expect(router.state.location.pathname).toBe('/flows'));
        expect(wire.reads).toContain('flow');

        await act(async () => loadListChunk());
        await screen.findByRole('main', { name: 'Flow list' });
    });
});
