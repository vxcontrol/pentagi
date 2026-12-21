import type { WebSocket } from '@playwright/test';

import { expect, test } from '@playwright/test';

const ADMIN_USER = process.env.E2E_USER ?? 'admin@pentagi.com';
const ADMIN_PASSWORD = process.env.E2E_PASSWORD ?? 'admin';
const SECOND_PASSWORD = 'SecondUser1!e2e';

test.describe('a second user in the same browser', { tag: '@real' }, () => {
    test('closes the socket of the first user and opens another for the second', async ({ page }) => {
        test.setTimeout(120_000);

        const sockets: WebSocket[] = [];

        page.on('websocket', (socket) => sockets.push(socket));

        await page.goto('/flows');
        await expect.poll(() => sockets.length, { timeout: 30_000 }).toBeGreaterThan(0);

        const first = sockets[0] as WebSocket;
        const stamp = Date.now();
        const mail = `e2e-second-${stamp}@pentagi.com`;
        const created = await page.request.post('/api/v1/users/', {
            data: {
                mail,
                name: `e2esecond${stamp}`,
                password: SECOND_PASSWORD,
                role_id: 2,
                status: 'active',
                type: 'local',
            },
        });

        expect(created.status(), 'the second user').toBe(201);

        const { hash } = (await created.json()).data as { hash: string };

        try {
            const signedIn = await page.request.post('/api/v1/auth/login', {
                data: { mail, password: SECOND_PASSWORD },
            });

            expect(signedIn.status(), 'another tab signs in over the same cookie').toBe(200);

            await page.evaluate(() => window.dispatchEvent(new Event('auth:refresh')));

            await expect.poll(() => first.isClosed(), { timeout: 30_000 }).toBe(true);
            await expect
                .poll(() => sockets.filter((socket) => !socket.isClosed()).length, { timeout: 30_000 })
                .toBeGreaterThan(0);
        } finally {
            const admin = await page.request.post('/api/v1/auth/login', {
                data: { mail: ADMIN_USER, password: ADMIN_PASSWORD },
            });

            expect(admin.status(), 'the admin signs back in').toBe(200);
            await page.request.delete(`/api/v1/users/${hash}`);
        }
    });
});
