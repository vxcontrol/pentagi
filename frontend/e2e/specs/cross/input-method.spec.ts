import type { CDPSession } from '@playwright/test';

import { expect, test } from '../../fixtures/test.ts';
import { expectCleanPage } from '../../helpers/errors.ts';
import { flowsCassette, PROVIDER } from '../../mocks/cassettes/flows.ts';
import { knowledgesCassette } from '../../mocks/cassettes/knowledges.ts';
import { resourcesCassette } from '../../mocks/cassettes/resources.ts';

const WORD = 'けんさく';
const PICKED = '検索';

const compose = (cdp: CDPSession, text: string) =>
    cdp.send('Input.imeSetComposition', { selectionEnd: text.length, selectionStart: text.length, text });

test.describe('a word being typed through an input method', { tag: '@cross' }, () => {
    test.describe('on a new flow', () => {
        test.use({ cassette: flowsCassette({ queries: { providers: [{ data: { providers: [PROVIDER] } }] } }) });

        test('holds Enter in the composer and Escape in its menu while a word is being picked', async ({
            page,
            pageErrorLog,
        }) => {
            await page.goto('/flows/new');
            await expect(page.getByText(PROVIDER.name)).toBeVisible();

            const cdp = await page.context().newCDPSession(page);

            await test.step('sends nothing on the Enter that picks a word', async () => {
                const sent: string[] = [];

                page.on('request', (request) => {
                    if (request.postData()?.includes('createFlow')) {
                        sent.push(request.url());
                    }
                });

                const composer = page.getByPlaceholder(/Describe what you would like PentAGI to test/);

                await composer.click();
                await compose(cdp, WORD);
                await page.keyboard.press('Enter');
                await cdp.send('Input.insertText', { text: PICKED });

                await expect(composer).toHaveValue(new RegExp(PICKED));
                await expect(page).toHaveURL(/\/flows\/new$/);
                expect(sent, 'the Enter that picked the word sent nothing').toEqual([]);
            });

            await test.step('keeps the menu and its search on the Escape that cancels the word', async () => {
                await page.getByRole('button', { name: 'Templates and resources' }).click();

                const menu = page.getByRole('menu');
                const search = menu.getByPlaceholder('Search...');

                await search.click();
                await compose(cdp, WORD);
                await page.keyboard.press('Escape');

                await expect(menu).toHaveAttribute('data-state', 'open');
                await expect(search).toHaveValue(WORD);
            });

            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('in a dialog', () => {
        test.use({
            cassette: resourcesCassette({
                rest: {
                    'POST /api/v1/resources/mkdir': [
                        { body: { data: {}, status: 'success' }, bodySubset: { path: PICKED } },
                    ],
                },
            }),
        });

        test('stays open on the Escape that cancels the word and creates only what was picked', async ({
            page,
            pageErrorLog,
        }) => {
            await page.goto('/resources');
            await page.getByRole('button', { name: 'New folder' }).click();

            const dialog = page.getByRole('dialog', { name: 'Create directory' });
            const path = dialog.getByLabel('Path');
            const cdp = await page.context().newCDPSession(page);

            await path.fill('');
            await compose(cdp, WORD);
            await page.keyboard.press('Escape');

            await expect(dialog).toBeVisible();
            await expect(path).toHaveValue(WORD);

            await cdp.send('Input.insertText', { text: PICKED });
            await page.keyboard.press('Enter');

            await expect(dialog).toBeHidden();
            await expect(page.getByText('Directory created')).toBeVisible();
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('on Knowledges', () => {
        test.use({ cassette: knowledgesCassette() });

        test('holds Enter and Escape in a rename until the word is picked', async ({ page, pageErrorLog }) => {
            await page.goto('/knowledges');

            const row = page.getByRole('row', { name: /E2E Seed Question/ });

            await row.hover();
            await row.getByRole('button', { name: 'Open menu' }).click();
            await page.getByRole('menuitem', { name: 'Rename' }).click();

            const editor = page.getByRole('row').getByRole('textbox');

            await expect(editor).toBeFocused();

            const cdp = await page.context().newCDPSession(page);

            await editor.fill('');
            await compose(cdp, WORD);
            await page.keyboard.press('Enter');
            await page.keyboard.press('Escape');

            await expect(editor).toHaveValue(WORD);
            expectCleanPage(pageErrorLog);
        });

        test('keeps the search on the Escape that cancels the word', async ({ page, pageErrorLog }) => {
            await page.goto('/knowledges');
            await page.getByRole('button', { name: 'Search knowledge documents' }).click();

            const search = page.getByPlaceholder('Semantic search...');
            const cdp = await page.context().newCDPSession(page);

            await search.click();
            await compose(cdp, WORD);
            await page.keyboard.press('Escape');

            await expect(search).toHaveValue(WORD);
            expectCleanPage(pageErrorLog);
        });
    });
});
