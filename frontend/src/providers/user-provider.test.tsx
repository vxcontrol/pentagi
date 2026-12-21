import type { OperationDefinitionNode } from 'graphql';

import { ApolloClient, ApolloLink, Observable } from '@apollo/client';
import { ApolloProvider } from '@apollo/client/react';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import ProtectedRoute from '@/components/routes/protected-route';
import PublicRoute from '@/components/routes/public-route';
import { createCache, createSubscriptionCacheLink, watchQueryDefaults } from '@/lib/apollo';
import { FlowProvider, useFlow } from '@/providers/flow-provider';

const { get, post, restartSocket } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), restartSocket: vi.fn() }));

vi.mock('@/lib/axios', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/lib/axios')>();

    return { ...actual, api: { ...actual.api, get, post } };
});

vi.mock('@/lib/apollo', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/lib/apollo')>()),
    restartSocket,
}));

vi.mock('sonner', () => ({ toast: { error: vi.fn(), info: vi.fn(), success: vi.fn() } }));

import { AUTH_STORAGE_KEY, UserProvider, useUser } from './user-provider';

const session = {
    expires_at: '2099-01-01T00:00:00Z',
    type: 'user',
    user: { mail: 'me@example.com', name: 'Me', type: 'local' },
};

function Probe() {
    const { authInfo, logout, refreshAuthInfo } = useUser();
    const location = useLocation();
    const navigate = useNavigate();

    return (
        <div>
            <span data-slot="probe-mail">{authInfo?.user?.mail ?? 'none'}</span>
            <span data-slot="probe-path">{location.pathname}</span>
            <span data-slot="probe-search">{location.search}</span>
            <button onClick={() => void refreshAuthInfo()}>refresh</button>
            <button onClick={() => navigate('/dashboard')}>go</button>
            <button onClick={() => navigate('/resources?path=%2Fscans')}>go to the resources</button>
            <button onClick={() => void logout()}>log out</button>
        </div>
    );
}

function renderProvider(initialPath: string) {
    return render(
        <ApolloProvider client={new ApolloClient({ cache: createCache(), link: ApolloLink.empty() })}>
            <MemoryRouter initialEntries={[initialPath]}>
                <UserProvider>
                    <Probe />
                </UserProvider>
            </MemoryRouter>
        </ApolloProvider>,
    );
}

beforeEach(() => {
    localStorage.clear();
    get.mockReset().mockRejectedValue(new Error('network'));
    restartSocket.mockClear();
    localStorage.setItem(AUTH_STORAGE_KEY, JSON.stringify(session));
});

describe('UserProvider transient /info handling', () => {
    it('keeps the session when refreshAuthInfo hits a transient /info failure', async () => {
        const user = userEvent.setup();
        // /oauth/result is public, so neither the navigation refresh nor the /login effect fires —
        // refreshAuthInfo runs only on our explicit click.
        renderProvider('/oauth/result');

        expect(await screen.findByText('me@example.com')).toBeInTheDocument();

        await user.click(screen.getByRole('button', { name: 'refresh' }));
        await waitFor(() => expect(get).toHaveBeenCalled());

        expect(screen.getByTestId('probe-mail')).toHaveTextContent('me@example.com');
    });

    it('keeps the session and stays on the page when the navigation refresh fails transiently', async () => {
        const user = userEvent.setup();
        renderProvider('/oauth/result');

        expect(await screen.findByText('me@example.com')).toBeInTheDocument();

        await user.click(screen.getByRole('button', { name: 'go' }));
        await waitFor(() => expect(get).toHaveBeenCalled());

        expect(screen.getByTestId('probe-path')).toHaveTextContent('/dashboard');
        expect(screen.getByTestId('probe-mail')).toHaveTextContent('me@example.com');
    });
});

describe('UserProvider auth refresh', () => {
    it('asks /info once for denials that arrive while the first check is still out', async () => {
        let answer: (value: unknown) => void = () => {};

        get.mockReset().mockImplementation(() => new Promise((resolve) => (answer = resolve)));
        renderProvider('/oauth/result');
        expect(await screen.findByText('me@example.com')).toBeInTheDocument();

        window.dispatchEvent(new Event('auth:refresh'));
        window.dispatchEvent(new Event('auth:refresh'));
        await waitFor(() => expect(get).toHaveBeenCalledTimes(1));

        answer({ data: session, status: 'success' });
        await waitFor(() => expect(get).toHaveBeenCalledTimes(1));
        window.dispatchEvent(new Event('auth:refresh'));
        await waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    });
});

describe('UserProvider and the Apollo store of the tab', () => {
    const accountOf = (id: number, mail: string) => ({
        expires_at: '2099-01-01T00:00:00Z',
        type: 'user',
        user: { id, mail, name: mail, type: 'local' },
    });
    const FIRST = accountOf(1, 'first@example.com');
    const SECOND = accountOf(2, 'second@example.com');
    const GUEST = {
        expires_at: '1970-01-01T00:00:00Z',
        type: 'guest',
        user: { id: 0, mail: '', name: '', type: '' },
    };

    const refused = (path: string) => ({
        data: null,
        errors: [{ extensions: { code: 'FORBIDDEN' }, message: 'not permitted', path: [path] }],
    });

    const buildServer = (signedInAs: typeof FIRST) => {
        const server = { session: signedInAs as typeof FIRST | typeof GUEST };

        const answerRead = (name: string): ApolloLink.Result => {
            const isOwner = server.session === FIRST;

            if (name === 'flow') {
                return isOwner
                    ? {
                          data: {
                              agentLogs: [],
                              flow: {
                                  __typename: 'Flow',
                                  createdAt: '2026-01-01T00:00:00Z',
                                  id: '1',
                                  provider: { __typename: 'Provider', name: 'mock', type: 'custom' },
                                  status: 'running',
                                  terminals: [],
                                  title: 'Flow of the first user',
                                  updatedAt: '2026-01-01T00:00:00Z',
                                  userId: '1',
                              },
                              messageLogs: [],
                              screenshots: [],
                              searchLogs: [],
                              tasks: [],
                              terminalLogs: [],
                              vectorStoreLogs: [],
                          },
                      }
                    : refused('flow');
            }

            return isOwner ? { data: { assistants: [] } } : refused(name);
        };

        const transport = new ApolloLink((operation) => {
            const isSubscription = operation.query.definitions.some(
                (definition): definition is OperationDefinitionNode =>
                    definition.kind === 'OperationDefinition' && definition.operation === 'subscription',
            );

            return new Observable((observer) => {
                if (isSubscription) {
                    return undefined;
                }

                const timer = setTimeout(() => {
                    observer.next(answerRead(operation.operationName ?? ''));
                    observer.complete();
                }, 0);

                return () => clearTimeout(timer);
            });
        });

        get.mockReset().mockImplementation(async () => ({ data: server.session, status: 'success' }));
        post.mockReset().mockImplementation(async (_url: string, { mail }: { mail: string }) => {
            server.session = mail === SECOND.user.mail ? SECOND : FIRST;

            return { status: 'success' };
        });
        localStorage.setItem(AUTH_STORAGE_KEY, JSON.stringify(signedInAs));

        return { server, transport };
    };

    const screensOf = (mail: string, shown: Array<{ mail?: string; title?: string }>) =>
        shown.filter((rendered) => rendered.mail === mail).map(({ title }) => title);

    const renderApp = (transport: ApolloLink) => {
        const shown: Array<{ mail?: string; title?: string }> = [];
        const cache = createCache();
        const client = new ApolloClient({
            cache,
            defaultOptions: { watchQuery: watchQueryDefaults },
            link: ApolloLink.from([createSubscriptionCacheLink(cache), transport]),
        });

        function FlowPage() {
            const { authInfo } = useUser();
            const { flowData, flowLoadError } = useFlow();

            shown.push({ mail: authInfo?.user?.mail, title: flowData?.flow?.title });

            return (
                <>
                    <h1>{flowData?.flow?.title ?? 'no flow'}</h1>
                    <p>{flowLoadError?.message}</p>
                </>
            );
        }

        function LoginPage() {
            const { login } = useUser();

            return (
                <>
                    {[FIRST, SECOND].map(({ user: { mail } }) => (
                        <button
                            key={mail}
                            onClick={() => void login({ mail, password: 'irrelevant' })}
                        >
                            {`sign in as ${mail}`}
                        </button>
                    ))}
                </>
            );
        }

        function Where() {
            const { pathname } = useLocation();

            return <output aria-label="address">{pathname}</output>;
        }

        render(
            <ApolloProvider client={client}>
                <MemoryRouter initialEntries={['/flows/1']}>
                    <UserProvider>
                        <Where />
                        <Routes>
                            <Route
                                element={
                                    <ProtectedRoute>
                                        <FlowProvider>
                                            <FlowPage />
                                        </FlowProvider>
                                    </ProtectedRoute>
                                }
                                path="/flows/:flowId"
                            />
                            <Route
                                element={
                                    <PublicRoute>
                                        <LoginPage />
                                    </PublicRoute>
                                }
                                path="/login"
                            />
                        </Routes>
                    </UserProvider>
                </MemoryRouter>
            </ApolloProvider>,
        );

        return { client, shown };
    };

    const settle = () =>
        act(async () => {
            await new Promise((resolve) => {
                setTimeout(resolve, 30);
            });
        });

    const endSession = async (server: ReturnType<typeof buildServer>['server']) => {
        server.session = GUEST;
        act(() => {
            window.dispatchEvent(new Event('auth:refresh'));
        });
        await screen.findByRole('button', { name: `sign in as ${SECOND.user.mail}` });
    };

    const signIn = async (mail: string) => {
        await userEvent.setup().click(screen.getByRole('button', { name: `sign in as ${mail}` }));
        await waitFor(() => expect(screen.getByRole('status', { name: 'address' })).toHaveTextContent('/flows/1'));
    };

    it('shows the second user nothing the first one read when a session ended without a reload', async () => {
        const { server, transport } = buildServer(FIRST);
        const { shown } = renderApp(transport);

        await screen.findByRole('heading', { name: 'Flow of the first user' });
        await endSession(server);
        await signIn(SECOND.user.mail);
        await waitFor(() => expect(screensOf(SECOND.user.mail, shown).length).toBeGreaterThan(0));
        await settle();

        expect(screensOf(SECOND.user.mail, shown)).not.toContain('Flow of the first user');
        expect(screen.getByRole('heading', { name: 'no flow' })).toBeInTheDocument();
        expect(screen.getByText('not permitted')).toBeInTheDocument();
        expect(restartSocket, 'the socket still answers as the first user').toHaveBeenCalledOnce();
    });

    it('shows the second user nothing the first one read when /info names another user on the open page', async () => {
        const { server, transport } = buildServer(FIRST);
        const { shown } = renderApp(transport);

        await screen.findByRole('heading', { name: 'Flow of the first user' });

        server.session = SECOND;
        act(() => {
            window.dispatchEvent(new Event('auth:refresh'));
        });
        await waitFor(() => expect(screensOf(SECOND.user.mail, shown).length).toBeGreaterThan(0));
        await settle();

        expect(screensOf(SECOND.user.mail, shown)).not.toContain('Flow of the first user');
        expect(screen.getByText('not permitted')).toBeInTheDocument();
        expect(restartSocket, 'the socket still answers as the first user').toHaveBeenCalledOnce();
    });

    it('keeps the store when the session of the same user is refreshed', async () => {
        const { transport } = buildServer(FIRST);
        const { client } = renderApp(transport);

        await screen.findByRole('heading', { name: 'Flow of the first user' });

        const resetStore = vi.spyOn(client, 'resetStore');

        act(() => {
            window.dispatchEvent(new Event('auth:refresh'));
        });
        await waitFor(() => expect(get).toHaveBeenCalled());
        await settle();

        expect(resetStore).not.toHaveBeenCalled();
        expect(restartSocket).not.toHaveBeenCalled();
        expect(screen.getByRole('heading', { name: 'Flow of the first user' })).toBeInTheDocument();
    });

    it('keeps the store when the same user signs in again after a session ended', async () => {
        const { server, transport } = buildServer(FIRST);
        const { shown } = renderApp(transport);

        await screen.findByRole('heading', { name: 'Flow of the first user' });
        await endSession(server);
        shown.length = 0;
        await signIn(FIRST.user.mail);

        await screen.findByRole('heading', { name: 'Flow of the first user' });

        expect(shown[0]?.title).toBe('Flow of the first user');
        expect(restartSocket).not.toHaveBeenCalled();
    });
});

describe('UserProvider expired session on navigation', () => {
    it('sends the user to sign in with the query of the page kept', async () => {
        const user = userEvent.setup();
        get.mockResolvedValue({ data: session, status: 'success' });
        renderProvider('/oauth/result');
        expect(await screen.findByText('me@example.com')).toBeInTheDocument();

        get.mockResolvedValue({ status: 'error' });
        await user.click(screen.getByRole('button', { name: 'go to the resources' }));

        await waitFor(() => expect(screen.getByTestId('probe-path')).toHaveTextContent('/login'));
        expect(screen.getByTestId('probe-search')).toHaveTextContent('?returnUrl=%2Fresources%3Fpath%3D%252Fscans');
    });
});

describe('UserProvider logout', () => {
    const originalLocation = window.location;

    // jsdom cannot navigate, so the page the logout sends the browser to is read from a plain object.
    beforeEach(() => {
        Object.defineProperty(window, 'location', {
            configurable: true,
            value: { ...originalLocation },
            writable: true,
        });
    });

    afterEach(() => {
        Object.defineProperty(window, 'location', { configurable: true, value: originalLocation, writable: true });
    });

    it.each([
        ['/resources?path=%2Fscans', '/login?returnUrl=%2Fresources%3Fpath%3D%252Fscans'],
        ['/flows/new?template=7', '/login'],
    ])('sends a user who logs out at %s to %s', async (path, login) => {
        const user = userEvent.setup();
        post.mockResolvedValue({ status: 'success' });
        renderProvider(path);
        expect(await screen.findByText('me@example.com')).toBeInTheDocument();

        await user.click(screen.getByRole('button', { name: 'log out' }));

        await waitFor(() => expect(window.location.href).toBe(login));
    });
});
