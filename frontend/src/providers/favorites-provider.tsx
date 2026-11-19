import { CombinedGraphQLErrors, ServerError, ServerParseError } from '@apollo/client/errors';
import { useMutation, useQuery, useSubscription } from '@apollo/client/react';
import {
    createContext,
    type ReactNode,
    startTransition,
    useCallback,
    useContext,
    useEffect,
    useMemo,
    useOptimistic,
    useRef,
} from 'react';
import { toast } from 'sonner';

import {
    AddFavoriteFlowDocument,
    DeleteFavoriteFlowDocument,
    SettingsUserDocument,
    SettingsUserUpdatedDocument,
} from '@/graphql/types';
import { Log } from '@/lib/log';
import { useUser } from '@/providers/user-provider';

interface FavoritesContextValue {
    addFavoriteFlow: (flowId: number | string) => Promise<void>;
    canToggleFavorite: (flow: { id: number | string; userId: string }) => boolean;
    favoriteFlowIds: number[];
    isFavoriteFlow: (flowId: number | string) => boolean;
    isLoading: boolean;
    removeFavoriteFlow: (flowId: number | string) => Promise<void>;
    toggleFavoriteFlow: (flowId: number | string) => Promise<void>;
}

interface FavoritesProviderProps {
    children: ReactNode;
}

const FavoritesContext = createContext<FavoritesContextValue | undefined>(undefined);

const FAVORITES_STORAGE_KEY = 'favorites';

// A request that got no answer, a 5xx, or a GraphQL INTERNAL error (the backend's own outage, sent over HTTP 200)
// may pass on a later load. Any other refusal (a flow that is gone, one the user may not see) comes back the same on
// every load, so keeping the favorite would resend it forever.
const isTransientFailure = (error: unknown) => {
    if (CombinedGraphQLErrors.is(error)) {
        return error.errors.some((graphqlError) => graphqlError.extensions?.code === 'INTERNAL');
    }

    if (ServerError.is(error) || ServerParseError.is(error)) {
        return error.statusCode >= 500;
    }

    return true;
};

export function FavoritesProvider({ children }: FavoritesProviderProps) {
    const { authInfo, isAuthenticated } = useUser();

    const shouldFetchPreferences = Boolean(authInfo && authInfo.type !== 'guest' && isAuthenticated());

    const { data: userPreferencesData, loading: isLoadingPreferences } = useQuery(SettingsUserDocument, {
        fetchPolicy: 'cache-and-network',
        skip: !shouldFetchPreferences,
    });

    const [addFavoriteFlowMutation] = useMutation(AddFavoriteFlowDocument);
    const [deleteFavoriteFlowMutation] = useMutation(DeleteFavoriteFlowDocument);

    useSubscription(SettingsUserUpdatedDocument, {
        skip: !shouldFetchPreferences,
    });

    const actualFavoriteFlowIds = useMemo(() => {
        const ids = userPreferencesData?.settingsUser?.favoriteFlows ?? [];

        return ids.map((id) => +id);
    }, [userPreferencesData?.settingsUser?.favoriteFlows]);

    // React rolls back to `actualFavoriteFlowIds` automatically if the transition's action throws.
    const [favoriteFlowIds, applyOptimisticFavorite] = useOptimistic(
        actualFavoriteFlowIds,
        (current: number[], action: { id: number; type: 'add' | 'remove' }) => {
            if (action.type === 'add') {
                return current.includes(action.id) ? current : [...current, action.id];
            }

            return current.filter((id) => id !== action.id);
        },
    );

    const isMigrationStarted = useRef(false);

    useEffect(() => {
        const migrateLocalStorageFavorites = async () => {
            try {
                const stored = localStorage.getItem(FAVORITES_STORAGE_KEY);

                if (!stored) {
                    return;
                }

                const parsed = JSON.parse(stored);

                if (typeof parsed !== 'object' || !parsed) {
                    return;
                }

                const userIds = Object.keys(parsed);

                if (userIds.length === 0) {
                    localStorage.removeItem(FAVORITES_STORAGE_KEY);

                    return;
                }

                const userId = userIds[0];

                if (!userId) {
                    localStorage.removeItem(FAVORITES_STORAGE_KEY);

                    return;
                }

                const localFavorites = parsed[userId]?.flows ?? [];

                if (localFavorites.length === 0) {
                    localStorage.removeItem(FAVORITES_STORAGE_KEY);

                    return;
                }

                const keptFavorites: unknown[] = [];

                for (const flow of localFavorites) {
                    if (!favoriteFlowIds.includes(flow.id)) {
                        try {
                            await addFavoriteFlowMutation({
                                variables: { flowId: flow.id },
                            });
                        } catch (error) {
                            if (isTransientFailure(error)) {
                                keptFavorites.push(flow);
                            }

                            Log.error('Error migrating favorite flow:', error);
                        }
                    }
                }

                if (keptFavorites.length > 0) {
                    localStorage.setItem(
                        FAVORITES_STORAGE_KEY,
                        JSON.stringify({ [userId]: { ...parsed[userId], flows: keptFavorites } }),
                    );

                    return;
                }

                localStorage.removeItem(FAVORITES_STORAGE_KEY);
                Log.info('Successfully migrated favorites from localStorage to backend');
            } catch (error) {
                Log.error('Error during favorites migration:', error);
            }
        };

        // Once per load: every favorite the migration adds changes the dependencies, and a run started on
        // each change would send the same favorites again while the first is still sending them.
        if (!isMigrationStarted.current && !isLoadingPreferences && userPreferencesData && shouldFetchPreferences) {
            isMigrationStarted.current = true;
            migrateLocalStorageFavorites();
        }
    }, [isLoadingPreferences, userPreferencesData, favoriteFlowIds, addFavoriteFlowMutation, shouldFetchPreferences]);

    const addFavoriteFlow = useCallback(
        async (flowId: number | string) => {
            const id = typeof flowId === 'string' ? flowId : flowId.toString();
            const numericId = typeof flowId === 'string' ? +flowId : flowId;

            startTransition(async () => {
                applyOptimisticFavorite({ id: numericId, type: 'add' });

                try {
                    await addFavoriteFlowMutation({
                        variables: { flowId: id },
                    });
                } catch (error) {
                    const errorMessage = error instanceof Error ? error.message : 'Failed to add favorite';
                    toast.error('Failed to add to favorites', {
                        description: errorMessage,
                    });
                    Log.error('Error adding favorite flow:', error);
                }
            });
        },
        [addFavoriteFlowMutation, applyOptimisticFavorite],
    );

    const removeFavoriteFlow = useCallback(
        async (flowId: number | string) => {
            const id = typeof flowId === 'string' ? flowId : flowId.toString();
            const numericId = typeof flowId === 'string' ? +flowId : flowId;

            startTransition(async () => {
                applyOptimisticFavorite({ id: numericId, type: 'remove' });

                try {
                    await deleteFavoriteFlowMutation({
                        variables: { flowId: id },
                    });
                } catch (error) {
                    const errorMessage = error instanceof Error ? error.message : 'Failed to remove favorite';
                    toast.error('Failed to remove from favorites', {
                        description: errorMessage,
                    });
                    Log.error('Error removing favorite flow:', error);
                }
            });
        },
        [applyOptimisticFavorite, deleteFavoriteFlowMutation],
    );

    const toggleFavoriteFlow = useCallback(
        async (flowId: number | string) => {
            const numId = typeof flowId === 'string' ? +flowId : flowId;
            const isFavorite = favoriteFlowIds.includes(numId);

            if (isFavorite) {
                await removeFavoriteFlow(flowId);
            } else {
                await addFavoriteFlow(flowId);
            }
        },
        [favoriteFlowIds, addFavoriteFlow, removeFavoriteFlow],
    );

    const isFavoriteFlow = useCallback(
        (flowId: number | string) => {
            const numId = typeof flowId === 'string' ? +flowId : flowId;

            return favoriteFlowIds.includes(numId);
        },
        [favoriteFlowIds],
    );

    const canToggleFavorite = useCallback(
        (flow: { id: number | string; userId: string }) => {
            const currentUserId = userPreferencesData?.settingsUser?.id;

            return currentUserId != null && (flow.userId === currentUserId || isFavoriteFlow(flow.id));
        },
        [userPreferencesData?.settingsUser?.id, isFavoriteFlow],
    );

    const isLoading = isLoadingPreferences && !userPreferencesData;

    const value = useMemo(
        () => ({
            addFavoriteFlow,
            canToggleFavorite,
            favoriteFlowIds,
            isFavoriteFlow,
            isLoading,
            removeFavoriteFlow,
            toggleFavoriteFlow,
        }),
        [
            addFavoriteFlow,
            canToggleFavorite,
            favoriteFlowIds,
            isFavoriteFlow,
            isLoading,
            removeFavoriteFlow,
            toggleFavoriteFlow,
        ],
    );

    return <FavoritesContext.Provider value={value}>{children}</FavoritesContext.Provider>;
}

export function useFavorites() {
    const context = useContext(FavoritesContext);

    if (context === undefined) {
        throw new Error('useFavorites must be used within FavoritesProvider');
    }

    return context;
}
