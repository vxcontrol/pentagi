import { act, renderHook } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

import { useTheme } from '@/hooks/use-theme';

import { ThemeProvider } from './theme-provider';

afterEach(() => {
    vi.unstubAllGlobals();
    localStorage.removeItem('theme');
    document.documentElement.classList.remove('light', 'dark');
});

it('tracks system changes until an explicit theme is selected and resumes on system', () => {
    const media = Object.assign(new EventTarget(), { matches: false });
    vi.stubGlobal('matchMedia', () => media);
    const { result, unmount } = renderHook(useTheme, { wrapper: ThemeProvider });
    const root = document.documentElement;

    expect(root).toHaveClass('light');
    media.matches = true;
    media.dispatchEvent(new Event('change'));
    expect(root).toHaveClass('dark');
    expect(root).not.toHaveClass('light');
    expect(localStorage.getItem('theme')).toBeNull();

    act(() => result.current.setTheme('dark'));
    media.matches = false;
    media.dispatchEvent(new Event('change'));
    expect(root).toHaveClass('dark');

    act(() => result.current.setTheme('system'));
    expect(root).toHaveClass('light');
    unmount();
    media.matches = true;
    media.dispatchEvent(new Event('change'));
    expect(root).toHaveClass('light');
});
