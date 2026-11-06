import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { Popover, PopoverContent, PopoverTrigger } from './popover';

describe('Popover and an IME composition', () => {
    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('stays open on the Escape that cancels a composition $name', ({ press }) => {
        const onEscapeKeyDown = vi.fn();
        const onOpenChange = vi.fn();

        render(
            <Popover
                onOpenChange={onOpenChange}
                open
            >
                <PopoverTrigger>Link</PopoverTrigger>
                <PopoverContent
                    aria-label="Edit link"
                    onEscapeKeyDown={onEscapeKeyDown}
                >
                    <input aria-label="Link URL" />
                </PopoverContent>
            </Popover>,
        );

        const url = screen.getByRole('textbox', { name: 'Link URL' });

        fireEvent.keyDown(url, { key: 'Escape', ...press });
        expect(onEscapeKeyDown).not.toHaveBeenCalled();
        expect(onOpenChange).not.toHaveBeenCalled();

        fireEvent.keyDown(url, { key: 'Escape' });
        expect(onEscapeKeyDown).toHaveBeenCalledOnce();
        expect(onOpenChange).toHaveBeenCalledWith(false);
    });
});
