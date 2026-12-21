import type { Page } from '@playwright/test';

import { devices } from '@playwright/test';

import { expect, test } from '../../fixtures/test.ts';
import { expectCleanPage } from '../../helpers/errors.ts';
import { flowsCassette } from '../../mocks/cassettes/flows.ts';
import { knowledgesCassette } from '../../mocks/cassettes/knowledges.ts';
import { PROMPT_DETAIL_AGENT, promptDetailCassette } from '../../mocks/cassettes/settings-prompts.ts';
import { populatedSettingsProvidersCassette } from '../../mocks/cassettes/settings-providers.ts';
import { TEMPLATE_DETAIL, templateDetailCassette } from '../../mocks/cassettes/templates.ts';

const hasHorizontalOverflow = () => document.documentElement.scrollWidth > document.documentElement.clientWidth + 1;

const smallTextFields = () =>
    [
        ...document.querySelectorAll<HTMLElement>(
            'input:not([type="checkbox"]):not([type="radio"]):not([type="hidden"]), textarea, [contenteditable="true"]',
        ),
    ]
        .map((field) => ({
            field: field.getAttribute('placeholder') ?? field.getAttribute('aria-label') ?? field.tagName,
            size: getComputedStyle(field).fontSize,
        }))
        .filter(({ size }) => Number.parseFloat(size) < 16);

const openRawSource = async (page: Page, actions: string, editor: string) => {
    await page.getByRole('button', { name: actions }).click();
    await page.getByLabel('Raw source').click();
    await page.keyboard.press('Escape');
    await expect(page.getByRole('textbox', { name: editor })).toBeVisible();
};

const openExtraBody = async (page: Page) => {
    await page.goto('/settings/providers/new?type=anthropic');
    await page.getByRole('button', { name: /^Adviser/ }).click();
    await expect(page.getByLabel('Extra Body (JSON)')).toBeVisible();
};

const { defaultBrowserType: _defaultBrowserType, ...pixel7 } = devices['Pixel 7'];

test.describe('responsive', { tag: '@cross' }, () => {
    test.use({ cassette: flowsCassette() });

    test.describe('mobile (real touch device profile)', () => {
        test.use(pixel7);

        test('collapses to the mobile shell without horizontal overflow', async ({ page, pageErrorLog }) => {
            await page.goto('/flows');

            await expect(page.getByRole('button', { name: 'Toggle Sidebar' })).toBeVisible();
            // Owned by the mobile shell: the sidebar collapses to an off-canvas sheet, so its
            // nav links are hidden until the trigger opens it (they are inline-visible on desktop).
            await expect(page.getByRole('link', { name: 'Dashboard' })).toBeHidden();
            expect(await page.evaluate(hasHorizontalOverflow)).toBe(false);

            await page.getByRole('row', { name: /E2E Alpha/ }).click();
            await expect(page.locator('header').getByText('E2E Alpha')).toBeVisible();
            await expect(page.getByRole('button', { name: 'Flow actions' })).toBeVisible();
            expect(await page.evaluate(hasHorizontalOverflow)).toBe(false);

            await page.getByRole('button', { name: 'Flow actions' }).click();
            await expect(page.getByRole('menuitem', { name: /Flows/ })).toBeVisible();
            await expect(page.getByRole('menuitem', { name: /favorites/ })).toBeVisible();
            await page.keyboard.press('Escape');

            expectCleanPage(pageErrorLog);
        });

        test('keeps every text field at 16px so the phone does not zoom in on focus', async ({
            page,
            pageErrorLog,
        }) => {
            await page.goto('/flows');
            await page.getByRole('row', { name: /E2E Alpha/ }).click();
            await page.getByRole('button', { name: 'Filter tasks' }).first().click();
            await expect(page.getByPlaceholder('Search tasks...')).toBeVisible();

            expect(await page.evaluate(smallTextFields)).toEqual([]);
            expectCleanPage(pageErrorLog);
        });

        test.describe('a knowledge document', () => {
            test.use({ cassette: knowledgesCassette() });

            test('keeps its rich text at 16px so the phone does not zoom in on focus', async ({
                page,
                pageErrorLog,
            }) => {
                await page.goto('/knowledges/new');
                await expect(page.locator('[contenteditable="true"]').first()).toBeVisible();

                expect(await page.evaluate(smallTextFields)).toEqual([]);
                expectCleanPage(pageErrorLog);
            });
        });

        test.describe('a template', () => {
            test.use({ cassette: templateDetailCassette() });

            test('keeps its rich text and its raw source at 16px so the phone does not zoom in on focus', async ({
                page,
                pageErrorLog,
            }) => {
                await page.goto(`/templates/${TEMPLATE_DETAIL.id}`);
                await expect(page.locator('[contenteditable="true"]')).toBeVisible();

                expect(await page.evaluate(smallTextFields)).toEqual([]);

                await openRawSource(page, 'Template actions', 'Template content');

                expect(await page.evaluate(smallTextFields)).toEqual([]);
                expectCleanPage(pageErrorLog);
            });
        });

        test.describe('a prompt', () => {
            test.use({ cassette: promptDetailCassette() });

            test('keeps its rich text and its raw source at 16px so the phone does not zoom in on focus', async ({
                page,
                pageErrorLog,
            }) => {
                await page.goto(`/settings/prompts/${PROMPT_DETAIL_AGENT}`);
                await expect(page.locator('[contenteditable="true"]')).toBeVisible();

                expect(await page.evaluate(smallTextFields)).toEqual([]);

                await openRawSource(page, 'Prompt actions', 'System prompt template');

                expect(await page.evaluate(smallTextFields)).toEqual([]);
                expectCleanPage(pageErrorLog);
            });
        });

        test.describe('a provider', () => {
            test.use({ cassette: populatedSettingsProvidersCassette() });

            test('keeps the Extra Body of an agent at 16px so the phone does not zoom in on focus', async ({
                page,
                pageErrorLog,
            }) => {
                await openExtraBody(page);

                expect(await page.evaluate(smallTextFields)).toEqual([]);
                expectCleanPage(pageErrorLog);
            });
        });
    });

    test.describe('touch screen wide enough for the desktop layout', () => {
        test.use({ hasTouch: true, viewport: { height: 820, width: 1180 } });

        test('keeps every text field of a flow at 16px', async ({ page, pageErrorLog }) => {
            await page.goto('/flows');
            await page.getByRole('row', { name: /E2E Alpha/ }).click();
            await page.getByRole('button', { name: 'Filter tasks' }).first().click();
            await expect(page.getByPlaceholder('Search tasks...')).toBeVisible();

            expect(await page.evaluate(smallTextFields)).toEqual([]);
            expectCleanPage(pageErrorLog);
        });

        test.describe('a template', () => {
            test.use({ cassette: templateDetailCassette() });

            test('keeps its title, its rich text and its raw source at 16px', async ({ page, pageErrorLog }) => {
                await page.goto(`/templates/${TEMPLATE_DETAIL.id}`);
                await expect(page.locator('[contenteditable="true"]')).toBeVisible();

                expect(await page.evaluate(smallTextFields)).toEqual([]);

                await openRawSource(page, 'Template actions', 'Template content');

                expect(await page.evaluate(smallTextFields)).toEqual([]);
                expectCleanPage(pageErrorLog);
            });
        });

        test.describe('a provider', () => {
            test.use({ cassette: populatedSettingsProvidersCassette() });

            test('keeps the Extra Body of an agent at 16px', async ({ page, pageErrorLog }) => {
                await openExtraBody(page);

                expect(await page.evaluate(smallTextFields)).toEqual([]);
                expectCleanPage(pageErrorLog);
            });
        });
    });

    test.describe('desktop (mouse)', () => {
        test.use({ cassette: templateDetailCassette() });

        test('keeps the title and the rich text of a template at 14px', async ({ page, pageErrorLog }) => {
            await page.goto(`/templates/${TEMPLATE_DETAIL.id}`);

            await expect(page.getByPlaceholder('A short name for this template')).toHaveCSS('font-size', '14px');
            await expect(page.locator('[contenteditable="true"]')).toHaveCSS('font-size', '14px');
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('a window under 768 px with a mouse', () => {
        test.use({ viewport: { height: 800, width: 767 } });

        test.describe('a template', () => {
            test.use({ cassette: templateDetailCassette() });

            test('keeps its rich text and its raw source at 16px, as its title', async ({ page, pageErrorLog }) => {
                await page.goto(`/templates/${TEMPLATE_DETAIL.id}`);

                await expect(page.getByPlaceholder('A short name for this template')).toHaveCSS('font-size', '16px');
                await expect(page.locator('[contenteditable="true"]')).toHaveCSS('font-size', '16px');

                await openRawSource(page, 'Template actions', 'Template content');

                await expect(page.getByRole('textbox', { name: 'Template content' })).toHaveCSS('font-size', '16px');
                expectCleanPage(pageErrorLog);
            });
        });

        test.describe('a provider', () => {
            test.use({ cassette: populatedSettingsProvidersCassette() });

            test('keeps the Extra Body of an agent at 16px', async ({ page, pageErrorLog }) => {
                await openExtraBody(page);

                await expect(page.getByLabel('Extra Body (JSON)')).toHaveCSS('font-size', '16px');
                expectCleanPage(pageErrorLog);
            });
        });
    });

    test.describe('sidebar boundary', () => {
        test('768 keeps the sidebar inline, 767 collapses it to the mobile sheet', async ({ page, pageErrorLog }) => {
            await page.setViewportSize({ height: 800, width: 768 });
            await page.goto('/flows');
            await expect(page.getByRole('link', { name: 'Dashboard' })).toBeVisible();

            await page.setViewportSize({ height: 800, width: 767 });
            // `hidden md:block` hides the desktop tree either way, so its absence — the closed mobile
            // sheet renders nothing — is the only reading that tells the hook's answer from the CSS.
            await expect(page.locator('[data-sidebar="sidebar"]')).toHaveCount(0);
            await expect(page.getByRole('link', { name: 'Dashboard' })).toBeHidden();
            expect(await page.evaluate(hasHorizontalOverflow)).toBe(false);
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('split boundary', () => {
        test('1280 shows the resizable split, 1279 merges into one tab row', async ({ page, pageErrorLog }) => {
            await page.setViewportSize({ height: 800, width: 1280 });
            await page.goto('/flows');
            await page.getByRole('row', { name: /E2E Alpha/ }).click();
            await expect(page.getByRole('separator').first()).toBeVisible();
            // Split layout: the central panel and the right rail are two separate tab rows.
            await expect(page.getByRole('tablist')).toHaveCount(2);

            await page.setViewportSize({ height: 800, width: 1279 });
            await expect(page.getByRole('separator')).toBeHidden();
            // Merged: the two tab groups collapse into a single tab row.
            await expect(page.getByRole('tablist')).toHaveCount(1);
            expect(await page.evaluate(hasHorizontalOverflow)).toBe(false);
            expectCleanPage(pageErrorLog);
        });
    });
});
