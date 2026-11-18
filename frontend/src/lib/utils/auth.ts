/**
 * Generates return URL parameter for login redirect
 * @param currentPath - Pathname and query to return to after login; the pages never returned to are matched on the
 * pathname alone
 * @returns URL parameter string (empty string or ?returnUrl=...)
 */
export const getReturnUrlParam = (currentPath: string): string => {
    const [pathname] = currentPath.split(/[?#]/, 1);

    if (pathname === '/flows/new' || pathname === '/login') {
        return '';
    }

    return `?returnUrl=${encodeURIComponent(currentPath)}`;
};

/**
 * The path, query and hash `returnUrl` leads to when that is a page of this app, otherwise `fallback`. The value is
 * resolved the way the browser will resolve it: `/\host` and a tab inside `//` start like a path but lead to another
 * origin, and `/.//host` normalises to `//host`, which does as soon as it is navigated to.
 * @param returnUrl - Raw return URL from the address bar or the router state
 * @param fallback - Fallback path when returnUrl is invalid
 */
export const getSafeReturnUrl = (returnUrl: null | string, fallback: string): string => {
    if (!returnUrl || typeof returnUrl !== 'string') {
        return fallback;
    }

    const trimmed = returnUrl.trim();

    if (!trimmed.startsWith('/') || trimmed.startsWith('//')) {
        return fallback;
    }

    try {
        const url = new URL(trimmed, window.location.origin);

        return url.origin === window.location.origin && !url.pathname.startsWith('//')
            ? `${url.pathname}${url.search}${url.hash}`
            : fallback;
    } catch {
        return fallback;
    }
};
