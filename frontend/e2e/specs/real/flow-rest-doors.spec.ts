import { expect, type Page, test } from '@playwright/test';

interface Answer<T> {
    code?: string;
    data: T;
    status: number;
}

interface Flow {
    deleted_at?: null | string;
    id: number;
    status: string;
    title: string;
}

const call = <T>(page: Page, method: string, path: string, body?: unknown): Promise<Answer<T>> =>
    page.evaluate(
        async ({ body, method, path }) => {
            const response = await fetch(`/api/v1${path}`, {
                body: body === undefined ? undefined : JSON.stringify(body),
                credentials: 'include',
                headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
                method,
            });
            const { code, data } = await response.json();

            return { code, data, status: response.status };
        },
        { body, method, path },
    );

const everything = '?page=1&pageSize=-1&type=init';

const filtered = (path: string, filter: object) =>
    `${path}?page=1&pageSize=-1&type=filter&filters[]=${encodeURIComponent(JSON.stringify(filter))}`;

const startFlow = async (page: Page) => {
    const { data, status } = await call<Flow>(page, 'POST', '/flows/', { input: 'Say hello', provider: 'custom' });

    expect(status).toBe(201);
    await expect
        .poll(async () => (await call<Flow>(page, 'GET', `/flows/${data.id}`)).data.status, { timeout: 180_000 })
        .toBe('waiting');

    return data.id;
};

test.describe('real backend REST doors', { tag: '@real' }, () => {
    test('lists and flow actions answer as documented on a real database', async ({ page }) => {
        test.setTimeout(480_000);

        await page.goto('/flows');

        const kept = await startFlow(page);
        const other = await startFlow(page);

        const flowIds = async (filter: object) => {
            const { data, status } = await call<{ flows: Flow[] }>(page, 'GET', filtered('/flows/', filter));

            expect(status).toBe(200);

            return data.flows.map(({ id }) => id);
        };

        const excluded = await flowIds({ field: 'id', operator: '!=', value: [kept] });

        expect(excluded).toContain(other);
        expect(excluded, 'a list with != answered with the row it excludes').not.toContain(kept);
        expect(
            await flowIds({ field: 'status', operator: '=', value: 'WAITING' }),
            'text equality depends on case',
        ).toEqual(expect.arrayContaining([kept, other]));
        expect(await flowIds({ field: 'id', value: kept }), 'an id without an operator means equality').toEqual([kept]);

        for (const [filter, code] of [
            [{ field: 'id', operator: '=', value: 'abc' }, 'Filters.InvalidValue'],
            [{ field: 'status', operator: 'in', value: [] }, 'Flows.InvalidRequest'],
            [{ field: 'id', operator: '<', value: [1, 2] }, 'Flows.InvalidRequest'],
        ] as const) {
            const answer = await call(page, 'GET', filtered('/flows/', filter));

            expect([answer.status, answer.code], JSON.stringify(filter)).toEqual([400, code]);
        }

        const toolcalls = async (filter: object) => {
            const { data, status } = await call<{ toolcalls?: unknown[] }>(
                page,
                'GET',
                filtered(`/flows/${kept}/toolcalls/`, filter),
            );

            expect(status, JSON.stringify(filter)).toBe(200);

            return data.toolcalls ?? [];
        };

        expect(
            await toolcalls({ field: 'duration_seconds', operator: '>=', value: 0 }),
            'seconds compare as text',
        ).not.toEqual([]);
        expect(
            await toolcalls({ field: 'call_id', operator: 'like', value: 'CALL' }),
            'a call id is not searched',
        ).not.toEqual([]);

        const refused = await call(page, 'PUT', `/flows/${kept}`, { action: 'bogus' });

        expect([refused.status, refused.code]).toEqual([400, 'Flows.InvalidData']);

        const tooMany = await call(page, 'POST', '/flows/', {
            input: 'Say hello',
            provider: 'custom',
            resource_ids: Array.from({ length: 10_001 }, () => 1),
        });

        expect([tooMany.status, tooMany.code]).toEqual([400, 'Flows.InvalidData']);

        const { data: assistant } = await call<{ id: number }>(page, 'POST', `/flows/${kept}/assistants/`, {
            input: 'Say hello',
            provider: 'custom',
            use_agents: false,
        });
        const assistantLogs = async () =>
            (await call<{ assistantlogs?: unknown[] }>(page, 'GET', `/flows/${kept}/assistantlogs/${everything}`)).data
                .assistantlogs?.length ?? 0;

        await expect.poll(assistantLogs, { timeout: 60_000 }).toBeGreaterThan(0);
        await expect
            .poll(async () => (await call(page, 'DELETE', `/flows/${kept}/assistants/${assistant.id}`)).status, {
                timeout: 60_000,
            })
            .toBe(200);
        expect(await assistantLogs(), 'the logs of a deleted assistant stay readable').toBe(0);

        expect((await call(page, 'PUT', `/flows/${kept}`, { action: 'finish' })).status).toBe(200);
        await expect
            .poll(async () => (await call<Flow>(page, 'GET', `/flows/${kept}`)).data.status, { timeout: 120_000 })
            .toBe('finished');

        const renamed = await call(page, 'PUT', `/flows/${kept}`, { action: 'rename', name: 'Renamed after the run' });

        expect(renamed.status, 'a finished flow has no worker to rename it').toBe(200);
        expect((await call<Flow>(page, 'GET', `/flows/${kept}`)).data.title).toBe('Renamed after the run');

        const deleted = await call<Flow>(page, 'DELETE', `/flows/${other}`);

        expect(deleted.status).toBe(200);
        expect(deleted.data.status, 'the answer carries the status from before the finish').toBe('finished');
        expect(deleted.data.deleted_at, 'the answer says the flow is not deleted').toBeTruthy();
    });
});
