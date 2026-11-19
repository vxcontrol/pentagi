import type { ReactNode } from 'react';

import { ApolloClient, ApolloLink } from '@apollo/client';
import { ApolloProvider, useQuery } from '@apollo/client/react';
import { act, renderHook, waitFor } from '@testing-library/react';
import { useEffect, useState } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ResourcesDocument } from '@/graphql/types';
import { createCache, watchQueryDefaults } from '@/lib/apollo';

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }));

vi.mock('@/lib/axios', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/lib/axios')>();

    return { ...actual, api: { ...actual.api, get, post } };
});

vi.mock('sonner', () => ({ toast: { error: vi.fn(), success: vi.fn() } }));

vi.mock('@/providers/user-provider', () => ({
    useUser: () => ({ authInfo: { type: 'user', user: { id: 1 } }, isAuthenticated: () => true }),
}));

const { useResourcesUpload } = await import('./use-resources-upload');
const { ResourcesProvider, useResources } = await import('@/providers/resources-provider');

const uploaded = {
    created_at: '2026-10-26T00:00:00Z',
    id: 9,
    is_dir: false,
    name: 'scope.txt',
    path: 'scope.txt',
    size: 12,
    updated_at: '2026-10-26T00:00:00Z',
    user_id: 1,
};

describe('useResourcesUpload', () => {
    beforeEach(() => {
        get.mockReset();
        post.mockReset().mockResolvedValue({ data: { items: [uploaded], total: 1 }, status: 'success' });
    });

    it('has the library show what it uploaded in the render that hears of the upload', async () => {
        const client = new ApolloClient({
            cache: createCache(),
            defaultOptions: { watchQuery: watchQueryDefaults },
            link: ApolloLink.empty(),
        });

        client.writeQuery({ data: { resources: [] }, query: ResourcesDocument, variables: { recursive: true } });

        const missed: string[][] = [];
        const wrapper = ({ children }: { children: ReactNode }) => (
            <ApolloProvider client={client}>{children}</ApolloProvider>
        );
        const { result } = renderHook(
            () => {
                const { data } = useQuery(ResourcesDocument, {
                    fetchPolicy: 'cache-only',
                    nextFetchPolicy: 'cache-only',
                    variables: { recursive: true },
                });
                const library = (data?.resources ?? []).map(({ id }) => String(id));
                const [attached, setAttached] = useState<string[]>([]);
                const upload = useResourcesUpload({
                    onSuccess: ({ items }) => setAttached(items.map(({ id }) => String(id))),
                });

                useEffect(() => {
                    if (attached.some((id) => !library.includes(id))) {
                        missed.push(attached);
                    }
                }, [attached, library]);

                return upload;
            },
            { wrapper },
        );

        await act(() => result.current.uploadFiles([new File(['10.0.0.0/24'], 'scope.txt', { type: 'text/plain' })]));

        expect(missed, 'no render saw the upload attached but missing from the library').toEqual([]);
        expect(client.readQuery({ query: ResourcesDocument, variables: { recursive: true } })?.resources).toHaveLength(
            1,
        );
    });

    it('reads the whole library again after an upload into a library whose first read failed', async () => {
        const notes = { ...uploaded, id: 3, name: 'notes.md', path: 'notes.md' };

        get.mockRejectedValueOnce(new Error('Network Error')).mockResolvedValue({
            data: { items: [notes, uploaded], total: 2 },
            status: 'success',
        });

        const client = new ApolloClient({
            cache: createCache(),
            defaultOptions: { watchQuery: watchQueryDefaults },
            link: ApolloLink.empty(),
        });
        const wrapper = ({ children }: { children: ReactNode }) => (
            <ApolloProvider client={client}>
                <ResourcesProvider>{children}</ResourcesProvider>
            </ApolloProvider>
        );
        const { result } = renderHook(() => ({ library: useResources(), upload: useResourcesUpload() }), { wrapper });

        await waitFor(() => expect(result.current.library.error).not.toBeNull());

        await act(() => result.current.upload.uploadFiles([new File(['10.0.0.0/24'], 'scope.txt')]));

        await waitFor(() =>
            expect(result.current.library.resources.map(({ name }) => name)).toEqual(['notes.md', 'scope.txt']),
        );
        expect(result.current.library.error).toBeNull();
    });
});
