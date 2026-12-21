import { AxiosError, type InternalAxiosRequestConfig } from 'axios';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { api, resolveApiErrorMessage } from './axios';

const apiError = (code: string, msg: string) => ({ response: { data: { code, msg, status: 'error' } } });
const messages = { 'Users.NotFound': 'User not found' };

describe('resolveApiErrorMessage', () => {
    it('prefers a mapped code over the raw server message', () => {
        expect(resolveApiErrorMessage(apiError('Users.NotFound', 'user not found'), messages, 'fallback')).toBe(
            'User not found',
        );
    });

    it('falls back to the server message for an unmapped code', () => {
        expect(resolveApiErrorMessage(apiError('Some.Other.Code', 'raw server message'), messages, 'fallback')).toBe(
            'raw server message',
        );
    });

    it('uses the fallback when there is neither a mapped code nor a server message', () => {
        expect(resolveApiErrorMessage({}, messages, 'fallback')).toBe('fallback');
    });

    it('shows a request the server gave up on in words', () => {
        const timedOut = apiError(
            'RequestTimeout',
            'the server took too long to answer; the action may still be running',
        );

        expect(resolveApiErrorMessage(timedOut, messages, 'fallback')).toBe(
            'the server took too long to answer; the action may still be running',
        );
    });
});

describe('response interceptor on the page the session ended at', () => {
    const originalLocation = window.location;

    const refuse = (status: number, data: unknown) => (config: InternalAxiosRequestConfig) =>
        Promise.reject(
            new AxiosError('Request failed', 'ERR_BAD_REQUEST', config, null, {
                config,
                data,
                headers: {},
                status,
                statusText: '',
            }),
        );

    // jsdom cannot navigate, so the sign-in page the browser is sent to is read from a plain object.
    beforeEach(() => {
        Object.defineProperty(window, 'location', {
            configurable: true,
            value: { ...originalLocation, href: '', pathname: '/resources', search: '?path=%2Fscans' },
            writable: true,
        });
    });

    afterEach(() => {
        Object.defineProperty(window, 'location', { configurable: true, value: originalLocation, writable: true });
    });

    it.each([
        { code: undefined, refusal: '401', status: 401 },
        { code: 'AuthRequired', refusal: '403 AuthRequired', status: 403 },
    ])('sends the browser to sign in with the query kept after a $refusal', async ({ code, status }) => {
        await expect(api.get('/flows', { adapter: refuse(status, { code, status: 'error' }) })).rejects.toMatchObject({
            statusCode: status,
        });

        expect(window.location.href).toBe('/login?returnUrl=%2Fresources%3Fpath%3D%252Fscans');
    });
});
