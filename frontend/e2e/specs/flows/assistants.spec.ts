import type { ResultOf } from '@graphql-typed-document-node/core';
import type { Page } from '@playwright/test';

import { devices } from '@playwright/test';

import type { CallAssistantDocument, DeleteAssistantDocument } from '@/graphql/types';

import { ResultType, StatusType } from '@/graphql/types';

import { expect, test } from '../../fixtures/test.ts';
import { expectCleanPage } from '../../helpers/errors.ts';
import {
    assistantsCassette,
    CREATED_ASSISTANT,
    makeAssistant,
    RUNNING_ASSISTANT,
    WAITING_ASSISTANT,
} from '../../mocks/cassettes/assistants.ts';
import { flowQueryData, makeFlow, PROVIDER } from '../../mocks/cassettes/flows.ts';

const { defaultBrowserType: _pixelBrowser, ...pixel7 } = devices['Pixel 7'];

const openAssistantTab = async (page: Page) => {
    await page.goto('/flows/5');
    await page.getByRole('tab', { name: 'Assistant' }).click();
    await expect(page.getByPlaceholder('Search messages...')).toBeVisible();
};

const openPicker = async (page: Page) => {
    await page.getByRole('button', { name: 'Select assistant' }).click();
    await expect(page.getByPlaceholder('Search assistants...')).toBeVisible();
};

const operationRequest = (page: Page, operationName: string) =>
    page.waitForRequest(
        (request) => request.method() === 'POST' && request.postDataJSON()?.operationName === operationName,
    );

test.describe('flow assistants', { tag: '@flows' }, () => {
    test.describe('create', () => {
        test.use({
            cassette: assistantsCassette({
                mutations: {
                    createAssistant: [
                        {
                            data: {
                                createAssistant: {
                                    assistant: CREATED_ASSISTANT,
                                    flow: { __typename: 'Flow', id: '5' },
                                },
                            } as never,
                            setFlag: 'assistant-created',
                            variables: { flowId: '5', input: 'plan the recon', modelProvider: PROVIDER.name },
                        },
                    ],
                },
                subscriptions: {
                    assistantCreated: [
                        {
                            frames: [
                                {
                                    payload: { data: { assistantCreated: CREATED_ASSISTANT } },
                                    whenFlag: 'assistant-created',
                                },
                            ],
                        },
                    ],
                },
            }),
        });

        test('creates an assistant from the empty composer and selects it', async ({ page, pageErrorLog }) => {
            await openAssistantTab(page);
            await openPicker(page);
            await page.getByRole('option', { name: 'Create new assistant' }).click();

            const composer = page.getByPlaceholder('Type a message to create a new assistant...');
            const picker = page.getByRole('button', { name: 'Select assistant' });

            await expect(composer).toBeVisible();
            await expect(picker).toHaveText('New');
            await composer.fill('plan the recon');

            await expect(page.getByRole('button', { name: PROVIDER.name })).toBeVisible();

            const request = operationRequest(page, 'createAssistant');

            await page.getByRole('button', { name: 'Submit' }).click();

            expect((await request).postDataJSON().variables).toEqual({
                flowId: '5',
                input: 'plan the recon',
                modelProvider: PROVIDER.name,
                useAgents: false,
            });

            // `Create new assistant` leaves the picker on an explicit "none" that the
            // fall-back-to-first selection never overrides — only the create response does.
            await expect(picker).toHaveText(/1$/);

            await openPicker(page);
            await expect(page.getByRole('option', { name: new RegExp(CREATED_ASSISTANT.title) })).toBeVisible();
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('call', () => {
        const called: ResultOf<typeof CallAssistantDocument> = { callAssistant: ResultType.Success };

        test.use({
            cassette: assistantsCassette({
                mutations: {
                    callAssistant: [
                        {
                            data: called,
                            variables: { assistantId: '11', flowId: '5', input: 'and the other ports?' },
                        },
                    ],
                },
            }),
        });

        test('sends a follow-up to the assistant the picker already selected', async ({ page, pageErrorLog }) => {
            await openAssistantTab(page);

            const composer = page.getByPlaceholder('Continue the conversation...');

            await composer.fill('and the other ports?');

            const request = operationRequest(page, 'callAssistant');

            await page.getByRole('button', { name: 'Submit' }).click();

            expect((await request).postDataJSON().variables).toEqual({
                assistantId: WAITING_ASSISTANT.id,
                flowId: '5',
                input: 'and the other ports?',
                useAgents: false,
            });
            await expect(composer).toHaveValue('');
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('stop', () => {
        test.use({
            cassette: assistantsCassette({
                mutations: {
                    stopAssistant: [
                        {
                            data: {
                                stopAssistant: makeAssistant(
                                    RUNNING_ASSISTANT.id,
                                    RUNNING_ASSISTANT.title,
                                    StatusType.Waiting,
                                ),
                            },
                            setFlag: 'assistant-stopped',
                            variables: { assistantId: '12', flowId: '5' },
                        },
                    ],
                },
                subscriptions: {
                    assistantUpdated: [
                        {
                            frames: [
                                {
                                    payload: {
                                        data: {
                                            assistantUpdated: makeAssistant(
                                                RUNNING_ASSISTANT.id,
                                                RUNNING_ASSISTANT.title,
                                                StatusType.Waiting,
                                            ),
                                        },
                                    },
                                    whenFlag: 'assistant-stopped',
                                },
                            ],
                        },
                    ],
                },
            }),
        });

        test('stops the running assistant and hands the composer back', async ({ page, pageErrorLog }) => {
            await openAssistantTab(page);
            await openPicker(page);
            await page.getByRole('option', { name: new RegExp(RUNNING_ASSISTANT.title) }).click();

            const stop = page.getByRole('button', { name: 'Stop' });

            await expect(stop).toBeVisible();

            const request = operationRequest(page, 'stopAssistant');

            await stop.click();

            expect((await request).postDataJSON().variables).toEqual({
                assistantId: RUNNING_ASSISTANT.id,
                flowId: '5',
            });
            await expect(page.getByPlaceholder('Continue the conversation...')).toBeVisible();
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('delete', () => {
        const deleted: ResultOf<typeof DeleteAssistantDocument> = { deleteAssistant: ResultType.Success };

        test.use({
            cassette: assistantsCassette({
                mutations: {
                    deleteAssistant: [
                        {
                            data: deleted,
                            setFlag: 'assistant-deleted',
                            variables: { assistantId: '12', flowId: '5' },
                        },
                    ],
                },
                subscriptions: {
                    assistantDeleted: [
                        {
                            frames: [
                                {
                                    payload: { data: { assistantDeleted: RUNNING_ASSISTANT } },
                                    whenFlag: 'assistant-deleted',
                                },
                            ],
                        },
                    ],
                },
            }),
        });

        test('deletes an assistant through the confirm dialog', async ({ page, pageErrorLog }) => {
            await openAssistantTab(page);
            await openPicker(page);

            const doomed = page.getByRole('option', { name: new RegExp(RUNNING_ASSISTANT.title) });

            await doomed.hover();
            await doomed.getByRole('button').click();

            const dialog = page.getByRole('dialog');

            await expect(dialog.getByText('Delete Assistant')).toBeVisible();

            const request = operationRequest(page, 'deleteAssistant');

            await dialog.getByRole('button', { name: 'Delete' }).click();

            expect((await request).postDataJSON().variables).toEqual({
                assistantId: RUNNING_ASSISTANT.id,
                flowId: '5',
            });

            await openPicker(page);
            await expect(page.getByRole('option', { name: new RegExp(WAITING_ASSISTANT.title) })).toBeVisible();
            await expect(page.getByRole('option', { name: new RegExp(RUNNING_ASSISTANT.title) })).toBeHidden();
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('while the list is read', () => {
        test.use({ cassette: assistantsCassette() });

        test('leaves what is typed in the message search there when the list arrives', async ({
            page,
            pageErrorLog,
        }) => {
            let releaseList = () => {};

            const listAllowed = new Promise<void>((resolve) => {
                releaseList = resolve;
            });

            await page.route('**/api/v1/graphql', async (route) => {
                if (route.request().postDataJSON()?.operationName === 'assistants') {
                    await listAllowed;
                }

                await route.fallback();
            });

            await page.goto('/flows/5?tab=assistant');

            const search = page.getByPlaceholder('Search messages...');
            const composer = page.getByPlaceholder(/^(Loading assistants|Continue the conversation|Type a message)/);

            await expect(composer).toBeDisabled();
            await search.click();
            await page.keyboard.type('nm');

            releaseList();

            await expect(composer).toBeEnabled();
            await page.keyboard.type('ap');

            await expect(search).toHaveValue('nmap');
            await expect(composer).toHaveValue('');
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('after a failed start', () => {
        const failed = makeAssistant('14', 'E2E Assistant Failed', StatusType.Failed);

        test.use({
            cassette: assistantsCassette({
                mutations: {
                    createAssistant: [
                        {
                            data: {
                                createAssistant: {
                                    assistant: CREATED_ASSISTANT,
                                    flow: { __typename: 'Flow', id: '5' },
                                },
                            } as never,
                            setFlag: 'assistant-created',
                            variables: {
                                flowId: '5',
                                input: 'try the recon again',
                                modelProvider: PROVIDER.name,
                                useAgents: false,
                            },
                        },
                    ],
                },
                queries: {
                    assistantLogs: [
                        { data: { assistantLogs: [] }, variables: { assistantId: '14', flowId: '5' } },
                        { data: { assistantLogs: [] }, variables: { assistantId: '13', flowId: '5' } },
                    ],
                    assistants: [{ data: { assistants: [failed] }, variables: { flowId: '5' } }],
                },
                subscriptions: {
                    assistantCreated: [
                        {
                            frames: [
                                {
                                    payload: { data: { assistantCreated: CREATED_ASSISTANT } },
                                    whenFlag: 'assistant-created',
                                },
                            ],
                        },
                    ],
                },
            }),
        });

        test('offers a new assistant and the delete when the only one failed to start', async ({
            page,
            pageErrorLog,
        }) => {
            await openAssistantTab(page);
            await expect(
                page.getByPlaceholder('This assistant session has ended. Create a new one to continue.'),
            ).toBeDisabled();

            await openPicker(page);

            const option = page.getByRole('option', { name: new RegExp(failed.title) });

            await option.hover();
            await expect(option.getByRole('button', { name: `Delete ${failed.title}` })).toBeVisible();
            await page.getByRole('option', { name: 'Create new assistant' }).click();

            const composer = page.getByPlaceholder('Type a message to create a new assistant...');

            await expect(composer).toBeEnabled();
            await composer.fill('try the recon again');

            const request = operationRequest(page, 'createAssistant');

            await page.getByRole('button', { name: 'Submit' }).click();

            expect((await request).postDataJSON().variables).toEqual({
                flowId: '5',
                input: 'try the recon again',
                modelProvider: PROVIDER.name,
                useAgents: false,
            });
            expectCleanPage(pageErrorLog);
        });

        test.describe('on a touch phone', () => {
            test.use({ ...pixel7 });

            test('shows the delete beside the check of the selected assistant without a hover', async ({
                page,
                pageErrorLog,
            }) => {
                await page.goto('/flows/5?tab=assistant');
                await page.getByRole('button', { name: 'Select assistant' }).tap();

                const option = page.getByRole('option', { name: new RegExp(failed.title) });
                const remove = option.getByRole('button', { name: `Delete ${failed.title}` });
                const check = option.locator(':scope > svg').last();

                await expect(remove).toHaveCSS('opacity', '1');
                await expect(check).toHaveCSS('opacity', '1');

                const [removeBox, checkBox] = await Promise.all([remove.boundingBox(), check.boundingBox()]);

                expect(removeBox && checkBox && removeBox.x - (checkBox.x + checkBox.width)).toBeGreaterThanOrEqual(0);
                expectCleanPage(pageErrorLog);
            });

            test.describe('narrower than the list', () => {
                test.use({ viewport: { height: 780, width: 360 } });

                test('keeps the delete of the selected assistant on the screen', async ({ page, pageErrorLog }) => {
                    await page.goto('/flows/5?tab=assistant');
                    await page.getByRole('button', { name: 'Select assistant' }).tap();

                    const option = page.getByRole('option', { name: new RegExp(failed.title) });

                    await expect(option.getByRole('button', { name: `Delete ${failed.title}` })).toBeInViewport({
                        ratio: 1,
                    });
                    expectCleanPage(pageErrorLog);
                });
            });
        });
    });

    test.describe('on a flow that failed', () => {
        const failedFlow = flowQueryData(makeFlow('5', 'E2E Alpha', StatusType.Failed), []);
        const endedComposer = 'This flow has ended. Create a new one to continue.';

        test.describe('with an assistant that failed with it', () => {
            const failed = makeAssistant('14', 'E2E Assistant Failed', StatusType.Failed);

            test.use({
                cassette: assistantsCassette({
                    queries: {
                        assistantLogs: [{ data: { assistantLogs: [] }, variables: { assistantId: '14', flowId: '5' } }],
                        assistants: [{ data: { assistants: [failed] }, variables: { flowId: '5' } }],
                        flow: [{ data: failedFlow, variables: { id: '5' } }],
                    },
                }),
            });

            test('says the flow has ended and offers neither a new assistant nor the delete', async ({
                page,
                pageErrorLog,
            }) => {
                await openAssistantTab(page);
                await expect(page.getByPlaceholder(endedComposer)).toBeDisabled();

                await openPicker(page);

                const option = page.getByRole('option', { name: new RegExp(failed.title) });

                await option.hover();
                await expect(option.getByRole('button', { name: `Delete ${failed.title}` })).toHaveCount(0);
                await expect(page.getByRole('option', { name: 'Create new assistant' })).toHaveCount(0);
                expectCleanPage(pageErrorLog);
            });
        });

        test.describe('without an assistant', () => {
            test.use({
                cassette: assistantsCassette({
                    queries: {
                        assistants: [{ data: { assistants: [] }, variables: { flowId: '5' } }],
                        flow: [{ data: failedFlow, variables: { id: '5' } }],
                    },
                }),
            });

            test('says the flow has ended in the composer and the empty state', async ({ page, pageErrorLog }) => {
                await openAssistantTab(page);

                await expect(page.getByPlaceholder(endedComposer)).toBeDisabled();
                await expect(page.getByText('No assistant', { exact: true })).toBeVisible();
                await expect(
                    page.getByText('This flow has ended. Create a new one to talk to an assistant.'),
                ).toBeVisible();
                await expect(page.getByText('New assistant', { exact: true })).toHaveCount(0);
                expectCleanPage(pageErrorLog);
            });
        });
    });
});
