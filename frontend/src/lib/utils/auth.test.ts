import { describe, expect, it } from 'vitest';

import { getSafeReturnUrl } from './auth';

describe('getSafeReturnUrl', () => {
    it.each([
        ['/flows/5', '/flows/5'],
        ['/resources?path=%2Fscans#top', '/resources?path=%2Fscans#top'],
        ['  /dashboard  ', '/dashboard'],
    ])('returns %j as %j', (returnUrl, expected) => {
        expect(getSafeReturnUrl(returnUrl, '/flows/new')).toBe(expected);
    });

    it.each([
        null,
        '',
        'flows',
        'https://evil.example',
        '//evil.example',
        `//${window.location.host}/flows`,
        '/\\evil.example',
        '/\t/evil.example',
        '/.//evil.example',
        '/\\[',
    ])('falls back rather than return %j', (returnUrl) => {
        expect(getSafeReturnUrl(returnUrl, '/flows/new')).toBe('/flows/new');
    });
});
