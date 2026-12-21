import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';

vi.mock('@/providers/user-provider', () => ({
    useUser: () => ({ isAuthenticated: () => false, isLoading: false }),
}));

import ProtectedRoute from './protected-route';

function Location() {
    const { pathname, search } = useLocation();

    return <output data-slot="location">{`${pathname}${search}`}</output>;
}

describe('ProtectedRoute', () => {
    it.each([
        ['/resources?path=%2Fscans', '/login?returnUrl=%2Fresources%3Fpath%3D%252Fscans'],
        ['/flows/new?template=7', '/login'],
    ])('sends a signed-out user at %s to %s', (path, login) => {
        render(
            <MemoryRouter initialEntries={[path]}>
                <Routes>
                    <Route
                        element={
                            <ProtectedRoute>
                                <span>signed-in page</span>
                            </ProtectedRoute>
                        }
                        path="*"
                    />
                    <Route
                        element={<span>login page</span>}
                        path="/login"
                    />
                </Routes>
                <Location />
            </MemoryRouter>,
        );

        expect(screen.getByTestId('location').textContent).toBe(login);
        expect(screen.getByText('login page')).toBeInTheDocument();
        expect(screen.queryByText('signed-in page')).not.toBeInTheDocument();
    });
});
