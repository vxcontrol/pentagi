import { expect, type Page, test } from '@playwright/test';

interface Msglog {
    message: string;
    type: string;
}

interface Subtask {
    id: number;
    result: string;
    status: string;
}

interface Task {
    status: string;
}

const everything = '?page=1&pageSize=-1&type=init';

const read = <T>(page: Page, path: string): Promise<T> =>
    page.evaluate(async (url) => (await (await fetch(url, { credentials: 'include' })).json()).data, path);

test.describe('real backend stop between subtasks', { tag: '@real' }, () => {
    test('a message to a flow stopped between subtasks continues its task and reaches the next agent', async ({
        page,
    }) => {
        test.setTimeout(330_000);

        const pageErrors: string[] = [];

        page.on('pageerror', (error) => pageErrors.push(String(error)));

        await page.goto('/flows/new');
        await page
            .getByPlaceholder(/Describe what you would like PentAGI to test/)
            .fill('Check the sandbox in two steps E2E_TWO_STEPS');

        const submit = page.getByRole('button', { name: 'Submit' });

        await expect(submit).toBeEnabled({ timeout: 60_000 });
        await submit.click();
        await expect(page).toHaveURL(/\/flows\/\d+/, { timeout: 30_000 });

        const flowId = new URL(page.url()).pathname.match(/\d+/)?.[0] ?? '';
        const subtasks = async () =>
            (
                await read<{ subtasks: Subtask[] }>(page, `/api/v1/flows/${flowId}/subtasks/${everything}`)
            ).subtasks.toSorted((first, second) => first.id - second.id);
        const subtaskStatuses = async () => (await subtasks()).map(({ status }) => status);
        const taskStatuses = async () =>
            (await read<{ tasks: Task[] }>(page, `/api/v1/flows/${flowId}/tasks/${everything}`)).tasks.map(
                ({ status }) => status,
            );

        // The scenario holds the refinement after the first subtask for 30 s; Stop lands in it.
        await expect.poll(subtaskStatuses, { timeout: 120_000 }).toEqual(['finished', 'created']);
        await page.getByRole('button', { exact: true, name: 'Stop' }).click();
        await expect
            .poll(async () => (await read<{ status: string }>(page, `/api/v1/flows/${flowId}`)).status, {
                timeout: 60_000,
            })
            .toBe('waiting');
        expect(await taskStatuses(), 'a task stopped between subtasks waits for the operator').toEqual(['waiting']);

        const composer = page.getByPlaceholder(/Provide additional context or instructions/);

        await composer.fill('Also print the date');
        await composer.press('Enter');

        await expect.poll(subtaskStatuses, { timeout: 120_000 }).toEqual(['finished', 'finished']);

        const [first, second] = await subtasks();

        expect(first?.result).toBe('Step done');
        expect(second?.result, 'the agent the resumed run started did not read the message').toBe(
            'Read the message of the operator',
        );

        const inputs = (
            await read<{ msglogs: Msglog[] }>(page, `/api/v1/flows/${flowId}/msglogs/${everything}`)
        ).msglogs.filter(({ message, type }) => type === 'input' && message === 'Also print the date');

        expect(inputs, 'the message of the operator is on the log once').toHaveLength(1);
        await expect(page.getByText('Also print the date').first()).toBeVisible();
        await expect.poll(taskStatuses, { timeout: 120_000 }).toEqual(['finished']);
        expect(pageErrors, 'uncaught errors during the run').toEqual([]);
    });
});
