import { ApolloClient, ApolloLink, Observable } from '@apollo/client';
import { ApolloProvider } from '@apollo/client/react';
import { act, render, screen, waitFor } from '@testing-library/react';
import { useEffect } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { restResourceEntryToFragment } from '@/features/resources/resources-rest';
import { createCache, createSubscriptionCacheLink, watchQueryDefaults } from '@/lib/apollo';

const { auth, get, post } = vi.hoisted(() => ({ auth: { isSignedIn: true }, get: vi.fn(), post: vi.fn() }));

vi.mock('@/lib/axios', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/lib/axios')>();

    return { ...actual, api: { ...actual.api, get, post } };
});
vi.mock('@/providers/user-provider', () => ({
    useUser: () => ({ authInfo: { type: 'user', user: { id: 1 } }, isAuthenticated: () => auth.isSignedIn }),
}));
vi.mock('sonner', () => ({ toast: { error: vi.fn(), success: vi.fn() } }));

const { ResourcesProvider, useResources } = await import('./resources-provider');
const { useResourcesUpload } = await import('@/features/resources/use-resources-upload');

const entry = (id: number, name: string) => ({
    created_at: '2026-10-25T00:00:00Z',
    id,
    is_dir: false,
    name,
    path: name,
    size: 3,
    updated_at: '2026-10-25T00:00:00Z',
    user_id: 1,
});

const listOf = (...items: ReturnType<typeof entry>[]) => ({ data: { items, total: items.length }, status: 'success' });

const library: { upload: ((files: File[]) => Promise<unknown>) | null } = { upload: null };

function Library() {
    const { error, hasLoaded, isInitialLoading, resources } = useResources();
    const { uploadFiles } = useResourcesUpload();

    useEffect(() => {
        library.upload = uploadFiles;
    });

    return (
        <>
            {isInitialLoading && <p>loading</p>}
            {error && !hasLoaded && <p>read failed</p>}
            <ul>
                {resources.map(({ id, name }) => (
                    <li key={id}>{name}</li>
                ))}
            </ul>
        </>
    );
}

const renderLibrary = () => {
    const sources: Record<string, { next: (value: ApolloLink.Result) => void }> = {};
    const wireReads: string[] = [];
    const transport = new ApolloLink(
        (operation) =>
            new Observable((observer) => {
                const name = operation.operationName ?? '';

                if (name.startsWith('resource') && name !== 'resources') {
                    sources[name] = observer;
                } else {
                    wireReads.push(name);
                }

                return () => {};
            }),
    );
    const cache = createCache();
    const client = new ApolloClient({
        cache,
        defaultOptions: { watchQuery: watchQueryDefaults },
        link: ApolloLink.from([createSubscriptionCacheLink(cache), transport]),
    });
    const tree = () => (
        <ApolloProvider client={client}>
            <ResourcesProvider>
                <Library />
            </ResourcesProvider>
        </ApolloProvider>
    );
    const { rerender } = render(tree());

    return { client, rerender: () => rerender(tree()), sources, wireReads };
};

const readAgainHeld = (client: ApolloClient) => {
    let answer = (_value: unknown): void => undefined;

    get.mockImplementationOnce(
        () =>
            new Promise((resolve) => {
                answer = resolve;
            }),
    );
    act(() => {
        void client.refetchObservableQueries();
        window.dispatchEvent(new Event('ws:reconnected'));
    });

    return (value: unknown) => answer(value);
};

describe('ResourcesProvider', () => {
    beforeEach(() => {
        auth.isSignedIn = true;
        get.mockReset();
        post.mockReset();
    });

    it('keeps a file uploaded during the first read, and shows the library loading until that read answers', async () => {
        let answerFirstRead = (_value: unknown): void => undefined;

        get.mockImplementationOnce(
            () =>
                new Promise((resolve) => {
                    answerFirstRead = resolve;
                }),
        );
        renderLibrary();
        await waitFor(() => expect(get).toHaveBeenCalledTimes(1));

        post.mockResolvedValueOnce(listOf(entry(9, 'scope.txt')));
        await act(async () => {
            await library.upload!([new File(['10.0.0.0/24'], 'scope.txt')]);
        });

        expect(screen.getByText('loading')).toBeInTheDocument();

        await act(async () => answerFirstRead(listOf(entry(5, 'notes.txt'))));

        expect(screen.queryByText('loading')).not.toBeInTheDocument();
        expect(screen.getByText('scope.txt')).toBeInTheDocument();
        expect(screen.getByText('notes.txt')).toBeInTheDocument();
    });

    it('keeps the failed first read in view when an upload lands during it', async () => {
        let failFirstRead = (_reason: unknown): void => undefined;

        get.mockImplementationOnce(
            () =>
                new Promise((_resolve, reject) => {
                    failFirstRead = reject;
                }),
        );
        renderLibrary();
        await waitFor(() => expect(get).toHaveBeenCalledTimes(1));

        post.mockResolvedValueOnce(listOf(entry(9, 'scope.txt')));
        await act(async () => {
            await library.upload!([new File(['10.0.0.0/24'], 'scope.txt')]);
        });
        await act(async () => failFirstRead(new Error('Gateway Timeout')));

        expect(screen.getByText('read failed')).toBeInTheDocument();
    });

    it('shows no loading while a library it has read is read again', async () => {
        get.mockResolvedValueOnce(listOf(entry(5, 'notes.txt')));

        const { client } = renderLibrary();

        await screen.findByText('notes.txt');

        readAgainHeld(client);
        await waitFor(() => expect(get).toHaveBeenCalledTimes(2));

        expect(screen.queryByText('loading')).not.toBeInTheDocument();
        expect(screen.getByText('notes.txt')).toBeInTheDocument();
    });

    it('shows no loading once the first read of the library has failed', async () => {
        get.mockRejectedValueOnce(new Error('Gateway Timeout'));
        renderLibrary();
        await waitFor(() => expect(get).toHaveBeenCalledTimes(1));
        await act(async () => {
            await get.mock.results[0]!.value.catch(() => undefined);
        });

        expect(screen.queryByText('loading')).not.toBeInTheDocument();
    });

    it('keeps a file uploaded while the library was being read again', async () => {
        get.mockResolvedValueOnce(listOf(entry(5, 'notes.txt')));

        const { client } = renderLibrary();

        await screen.findByText('notes.txt');

        const answerReread = readAgainHeld(client);

        await waitFor(() => expect(get).toHaveBeenCalledTimes(2));
        post.mockResolvedValueOnce(listOf(entry(9, 'scope.txt')));
        await act(async () => {
            await library.upload!([new File(['10.0.0.0/24'], 'scope.txt')]);
        });
        expect(screen.getByText('scope.txt')).toBeInTheDocument();

        await act(async () => answerReread(listOf(entry(5, 'notes.txt'))));

        expect(screen.getByText('scope.txt')).toBeInTheDocument();
        expect(screen.getByText('notes.txt')).toBeInTheDocument();
    });

    it('keeps a file deleted while the library was being read again out of it', async () => {
        get.mockResolvedValueOnce(listOf(entry(5, 'notes.txt'), entry(6, 'old.txt')));

        const { client, sources } = renderLibrary();

        await screen.findByText('old.txt');
        await waitFor(() => expect(sources.resourceDeleted).toBeDefined());

        const answerReread = readAgainHeld(client);

        await waitFor(() => expect(get).toHaveBeenCalledTimes(2));
        act(() => {
            sources.resourceDeleted!.next({
                data: {
                    resourceDeleted: {
                        ...restResourceEntryToFragment(entry(6, 'old.txt')),
                        __typename: 'UserResource',
                    },
                },
            });
        });
        await waitFor(() => expect(screen.queryByText('old.txt')).not.toBeInTheDocument());

        await act(async () => answerReread(listOf(entry(5, 'notes.txt'), entry(6, 'old.txt'))));

        expect(screen.queryByText('old.txt')).not.toBeInTheDocument();
        expect(screen.getByText('notes.txt')).toBeInTheDocument();
    });

    it('takes the answer for a file nothing wrote since the library was read', async () => {
        get.mockResolvedValueOnce(listOf(entry(5, 'notes.txt'), entry(7, 'stale.txt')));

        const { client } = renderLibrary();

        await screen.findByText('stale.txt');

        const answerReread = readAgainHeld(client);

        await act(async () => answerReread(listOf(entry(5, 'notes.txt'))));

        await waitFor(() => expect(screen.queryByText('stale.txt')).not.toBeInTheDocument());
        expect(screen.getByText('notes.txt')).toBeInTheDocument();
    });

    it('reads the library again when the store is reset', async () => {
        get.mockResolvedValueOnce(listOf(entry(5, 'notes.txt')));

        const { client } = renderLibrary();

        await screen.findByText('notes.txt');

        get.mockResolvedValueOnce(listOf(entry(7, 'theirs.txt')));
        await act(() => client.resetStore());

        await screen.findByText('theirs.txt');
        expect(screen.queryByText('notes.txt')).not.toBeInTheDocument();
    });

    it('shows the library loading after a store reset, and the error when that read fails', async () => {
        get.mockResolvedValueOnce(listOf(entry(5, 'notes.txt')));

        const { client } = renderLibrary();

        await screen.findByText('notes.txt');

        let failReread = (_reason: unknown): void => undefined;

        get.mockImplementationOnce(
            () =>
                new Promise((_resolve, reject) => {
                    failReread = reject;
                }),
        );
        await act(() => client.resetStore());
        await waitFor(() => expect(get).toHaveBeenCalledTimes(2));

        expect(screen.getByText('loading')).toBeInTheDocument();

        await act(async () => failReread(new Error('Gateway Timeout')));

        expect(screen.queryByText('loading')).not.toBeInTheDocument();
        expect(screen.getByText('read failed')).toBeInTheDocument();
    });

    it.each([
        { isSignedInAtMount: true, when: 'signed in from the start' },
        { isSignedInAtMount: false, when: 'signed in after it mounted' },
    ])('reads the library over REST alone on a reconnect, $when', async ({ isSignedInAtMount }) => {
        auth.isSignedIn = isSignedInAtMount;
        get.mockResolvedValue(listOf(entry(5, 'notes.txt')));

        const { client, rerender, wireReads } = renderLibrary();

        auth.isSignedIn = true;
        rerender();
        await screen.findByText('notes.txt');

        readAgainHeld(client);
        await waitFor(() => expect(get).toHaveBeenCalledTimes(2));

        expect(wireReads).toEqual([]);
    });
});
