import { createContext, useEffect, useState } from 'react';

const themes = ['dark', 'light', 'system'] as const;

export type Theme = (typeof themes)[number];

const isThemeValid = (value: unknown): value is Theme => typeof value === 'string' && themes.includes(value as Theme);

interface ThemeProviderProps {
    children: React.ReactNode;
    defaultTheme?: Theme;
    storageKey?: string;
}

interface ThemeProviderState {
    setTheme: (theme: Theme) => void;
    theme: Theme;
}

const initialState: ThemeProviderState = {
    setTheme: () => null,
    theme: 'system',
};

export const ThemeProviderContext = createContext<ThemeProviderState>(initialState);

export function ThemeProvider({
    children,
    defaultTheme = 'system',
    storageKey = 'theme',
    ...props
}: ThemeProviderProps) {
    const [theme, setTheme] = useState<Theme>(() => {
        const storedTheme = localStorage.getItem(storageKey);

        if (!storedTheme) {
            return 'system';
        }

        return isThemeValid(storedTheme) ? storedTheme : defaultTheme;
    });

    useEffect(() => {
        const root = window.document.documentElement;

        const applyTheme = (mode: 'dark' | 'light') => {
            root.classList.toggle('dark', mode === 'dark');
            root.classList.toggle('light', mode === 'light');
        };

        if (theme !== 'system') {
            applyTheme(theme);

            return;
        }

        const media = window.matchMedia('(prefers-color-scheme: dark)');
        const syncTheme = () => applyTheme(media.matches ? 'dark' : 'light');

        syncTheme();
        media.addEventListener('change', syncTheme);

        return () => media.removeEventListener('change', syncTheme);
    }, [theme]);

    const value = {
        setTheme: (theme: Theme) => {
            if (theme === 'system') {
                localStorage.removeItem(storageKey);
            } else {
                localStorage.setItem(storageKey, theme);
            }

            setTheme(theme);
        },
        theme,
    };

    return (
        <ThemeProviderContext.Provider
            {...props}
            value={value}
        >
            {children}
        </ThemeProviderContext.Provider>
    );
}
