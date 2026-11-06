import { expect, type Page, test } from '@playwright/test';
import { execFileSync } from 'node:child_process';

interface Task {
    status: string;
}

const everything = '?page=1&pageSize=-1&type=init';

const read = <T>(page: Page, path: string): Promise<null | T> =>
    page.evaluate(async (url) => {
        try {
            const response = await fetch(url, { credentials: 'include' });

            return response.ok ? (await response.json()).data : null;
        } catch {
            return null;
        }
    }, path);

test.describe('real backend restart', { tag: '@real' }, () => {
    test('a flow whose task the restart cut off during creation comes back waiting and takes a message', async ({
        page,
    }) => {
        test.setTimeout(330_000);

        await page.goto('/flows/new');
        await page
            .getByPlaceholder(/Describe what you would like PentAGI to test/)
            .fill('Check the sandbox E2E_RESTART_DURING_PLAN');

        const submit = page.getByRole('button', { name: 'Submit' });

        await expect(submit).toBeEnabled({ timeout: 60_000 });
        await submit.click();
        await expect(page).toHaveURL(/\/flows\/\d+/, { timeout: 30_000 });

        const flowId = new URL(page.url()).pathname.match(/\d+/)?.[0] ?? '';
        const flowStatus = async () => (await read<{ status: string }>(page, `/api/v1/flows/${flowId}`))?.status;
        const taskStatuses = async () =>
            (await read<{ tasks: Task[] }>(page, `/api/v1/flows/${flowId}/tasks/${everything}`))?.tasks.map(
                ({ status }) => status,
            );

        await expect.poll(taskStatuses, { timeout: 120_000 }).toEqual(['created']);
        expect(await flowStatus()).toBe('running');

        execFileSync('docker', ['restart', '--time', '1', 'pentagi-e2e']);

        await expect
            .poll(flowStatus, { message: 'nothing runs, yet the composer stays disabled', timeout: 120_000 })
            .toBe('waiting');

        const composer = page.getByPlaceholder(/Provide additional context or instructions/);

        await expect(composer).toBeEnabled({ timeout: 60_000 });
        await composer.fill('Check the sandbox in two steps E2E_TWO_STEPS');
        await composer.press('Enter');

        await expect.poll(taskStatuses, { timeout: 180_000 }).toContain('finished');
        await expect.poll(flowStatus, { timeout: 60_000 }).toBe('waiting');
    });
});
