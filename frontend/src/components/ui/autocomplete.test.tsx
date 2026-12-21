import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { Autocomplete, AutocompleteContent, AutocompleteInput, AutocompleteItem } from './autocomplete';

describe('Autocomplete', () => {
    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('leaves Enter and Escape to an IME composition $name', ({ press }) => {
        const onCommit = vi.fn();
        const onOpenChange = vi.fn();

        render(
            <Autocomplete
                defaultOpen
                onCommit={onCommit}
                onOpenChange={onOpenChange}
            >
                <AutocompleteInput />
                <AutocompleteContent>
                    <AutocompleteItem value="/work">/work</AutocompleteItem>
                </AutocompleteContent>
            </Autocomplete>,
        );

        const path = screen.getByRole('combobox');

        fireEvent.change(path, { target: { value: '/报告' } });
        fireEvent.keyDown(path, { key: 'Enter', ...press });
        fireEvent.keyDown(path, { key: 'Escape', ...press });
        expect(onCommit).not.toHaveBeenCalled();
        expect(onOpenChange).not.toHaveBeenCalledWith(false);

        fireEvent.keyDown(path, { key: 'Enter' });
        expect(onCommit).toHaveBeenCalledWith('/报告');
    });
});
