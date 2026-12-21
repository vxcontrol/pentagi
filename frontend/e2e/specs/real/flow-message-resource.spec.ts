import { expect, type Page, test } from '@playwright/test';

interface Answer<T> {
    data: T;
    status: number;
}

interface File {
    name: string;
    path: string;
}

const BOUNDARY = 'e2e-attached-boundary';

const call = <T>(page: Page, method: string, path: string, body?: unknown): Promise<Answer<T>> =>
    page.evaluate(
        async ({ body, method, path }) => {
            const response = await fetch(`/api/v1${path}`, {
                body: body === undefined ? undefined : JSON.stringify(body),
                credentials: 'include',
                headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
                method,
            });
            const { data } = await response.json();

            return { data, status: response.status };
        },
        { body, method, path },
    );

const sendMessage = (page: Page, flowId: number, input: string, resourceId: number) =>
    page.evaluate(
        async (variables) => {
            const response = await fetch('/api/v1/graphql', {
                body: JSON.stringify({
                    query: `mutation ($flowId: ID!, $input: String!, $resourceIds: [ID!]) {
                        putUserInput(flowId: $flowId, input: $input, resourceIds: $resourceIds)
                    }`,
                    variables,
                }),
                credentials: 'include',
                headers: { 'Content-Type': 'application/json' },
                method: 'POST',
            });

            return response.json();
        },
        { flowId: String(flowId), input, resourceIds: [String(resourceId)] },
    );

test.describe('a message with an attachment on the real backend', { tag: '@real' }, () => {
    test('puts the file in the sandbox, lists it and goes on with the message', async ({ page, request }) => {
        test.setTimeout(300_000);

        await page.goto('/flows');

        const name = `e2e-attached-${Date.now()}.txt`;
        const uploaded = await request.post('/api/v1/resources/', {
            data: Buffer.from(
                `--${BOUNDARY}\r\nContent-Disposition: form-data; name="files"; filename="${name}"\r\n` +
                    `Content-Type: application/octet-stream\r\n\r\nalpha\r\n--${BOUNDARY}--\r\n`,
            ),
            headers: { 'content-type': `multipart/form-data; boundary=${BOUNDARY}` },
        });

        expect(uploaded.ok(), 'the upload').toBe(true);

        const library = await request.get('/api/v1/resources/', { params: { recursive: 'true' } });
        const resource = ((await library.json()).data.items as Array<{ id: number; path: string }>).find(
            (item) => item.path === name,
        );

        expect(resource, 'the file in the library').toBeDefined();

        const { data: flow, status } = await call<{ id: number }>(page, 'POST', '/flows/', {
            input: 'Say hello',
            provider: 'custom',
        });

        expect(status).toBe(201);

        const flowStatus = async () => (await call<{ status: string }>(page, 'GET', `/flows/${flow.id}`)).data.status;

        await expect.poll(flowStatus, { timeout: 180_000 }).toBe('waiting');

        const answer = await sendMessage(page, flow.id, 'Say hello', resource?.id ?? 0);

        expect(answer.errors, 'the message with its attachment').toBeUndefined();

        await expect
            .poll(
                async () =>
                    (
                        await call<{ files?: File[] }>(
                            page,
                            'GET',
                            `/flows/${flow.id}/files/container?path=/work/resources`,
                        )
                    ).data.files?.map((file) => file.name) ?? [],
                { timeout: 60_000 },
            )
            .toContain(name);

        const files = await call<{ files?: File[] }>(page, 'GET', `/flows/${flow.id}/files/`);

        expect(files.data.files?.map((file) => file.path)).toContain(`resources/${name}`);

        const tasks = async () =>
            (await call<{ tasks?: unknown[] }>(page, 'GET', `/flows/${flow.id}/tasks/?page=1&pageSize=-1&type=init`))
                .data.tasks?.length ?? 0;

        await expect.poll(tasks, { timeout: 120_000 }).toBe(2);
    });
});
