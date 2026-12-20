import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { ScreenshotFragmentFragment } from '@/graphql/types';

import { TooltipProvider } from '@/components/ui/tooltip';

import FlowScreenshot from './flow-screenshot';

const screenshot: ScreenshotFragmentFragment = {
    createdAt: '2026-09-22T10:00:00Z',
    flowId: '5',
    id: '71',
    name: 'login-page',
    subtaskId: null,
    taskId: null,
    url: 'https://target.example/login',
};

const show = () =>
    render(
        <MemoryRouter>
            <TooltipProvider>
                <FlowScreenshot screenshot={screenshot} />
            </TooltipProvider>
        </MemoryRouter>,
    );

describe('FlowScreenshot', () => {
    beforeEach(() => {
        vi.stubGlobal(
            'IntersectionObserver',
            class {
                constructor(private readonly callback: IntersectionObserverCallback) {}

                disconnect() {}

                observe() {
                    this.callback(
                        [{ isIntersecting: true } as IntersectionObserverEntry],
                        this as unknown as IntersectionObserver,
                    );
                }
            },
        );
    });

    afterEach(() => {
        vi.unstubAllGlobals();
    });

    it('zooms the image in and out from the keyboard', async () => {
        const user = userEvent.setup({ delay: null });
        show();

        await user.tab();
        await user.tab();

        const zoom = screen.getByRole('button', { name: 'Zoom login-page' });
        expect(zoom).toHaveFocus();
        expect(zoom).toHaveAttribute('aria-pressed', 'false');
        expect(zoom).toHaveClass('h-[240px]', 'w-[320px]');

        await user.keyboard('{Enter}');
        expect(zoom).toHaveAttribute('aria-pressed', 'true');
        expect(zoom).toHaveClass('size-full');

        await user.keyboard(' ');
        expect(zoom).toHaveAttribute('aria-pressed', 'false');
        expect(zoom).toHaveClass('h-[240px]', 'w-[320px]');
    });
});
