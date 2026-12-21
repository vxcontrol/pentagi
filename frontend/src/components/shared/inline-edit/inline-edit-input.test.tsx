import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useState } from 'react';
import { describe, expect, it, vi } from 'vitest';

import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuTrigger } from '@/components/ui/context-menu';

import { InlineEditInput } from './inline-edit-input';

const renderInput = (busy: boolean, defaultValue = 'Alpha') => {
    const onCancel = vi.fn();
    const onSave = vi.fn();

    render(
        <InlineEditInput
            busy={busy}
            defaultValue={defaultValue}
            onCancel={onCancel}
            onSave={onSave}
        />,
    );

    return { input: screen.getByRole('textbox'), onCancel, onSave };
};

const saveButton = () => screen.getByRole('button', { name: 'Save' });

describe('InlineEditInput', () => {
    it('saves on Enter and cancels on Escape while idle', () => {
        const { input, onCancel, onSave } = renderInput(false);

        fireEvent.keyDown(input, { key: 'Enter' });
        expect(onSave).toHaveBeenCalledTimes(1);
        expect(onCancel).not.toHaveBeenCalled();

        fireEvent.keyDown(input, { key: 'Escape' });
        expect(onCancel).toHaveBeenCalledTimes(1);
    });

    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('leaves Enter and Escape to an IME composition $name', ({ press }) => {
        const { input, onCancel, onSave } = renderInput(false);

        fireEvent.keyDown(input, { ...press, key: 'Enter' });
        fireEvent.keyDown(input, { ...press, key: 'Escape' });

        expect(onSave).not.toHaveBeenCalled();
        expect(onCancel).not.toHaveBeenCalled();
    });

    it('ignores Enter while busy, matching the disabled Save button', () => {
        const { input, onSave } = renderInput(true);

        expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();

        fireEvent.keyDown(input, { key: 'Enter' });
        expect(onSave).not.toHaveBeenCalled();
    });

    it('ignores Escape while busy, matching the disabled Cancel button', () => {
        const { input, onCancel } = renderInput(true);

        expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled();

        fireEvent.keyDown(input, { key: 'Escape' });
        expect(onCancel).not.toHaveBeenCalled();
    });

    it('keeps the input editable while busy', () => {
        const { input } = renderInput(true);

        expect(input).not.toBeDisabled();
    });

    it('refuses to save a value that is only whitespace', () => {
        const { input, onSave } = renderInput(false);

        fireEvent.change(input, { target: { value: '   ' } });

        expect(saveButton()).toBeDisabled();

        fireEvent.keyDown(input, { key: 'Enter' });
        expect(onSave).not.toHaveBeenCalled();
    });

    it('offers save again once the value carries text', () => {
        const { input, onSave } = renderInput(false);

        fireEvent.change(input, { target: { value: '   ' } });
        fireEvent.change(input, { target: { value: '  Beta  ' } });

        expect(saveButton()).not.toBeDisabled();

        fireEvent.keyDown(input, { key: 'Enter' });
        expect(onSave).toHaveBeenCalledTimes(1);
    });

    it('starts with save unavailable when mounted empty', () => {
        renderInput(false, '');

        expect(saveButton()).toBeDisabled();
    });

    it('still cancels a whitespace value on Escape', () => {
        const { input, onCancel } = renderInput(false);

        fireEvent.change(input, { target: { value: '   ' } });
        fireEvent.keyDown(input, { key: 'Escape' });

        expect(onCancel).toHaveBeenCalledTimes(1);
    });
});

const RowThatRenames = () => {
    const [isEditing, setIsEditing] = useState(false);

    return (
        <ContextMenu>
            <ContextMenuTrigger asChild>
                <div>
                    {isEditing ? (
                        <InlineEditInput
                            autoFocus
                            defaultValue="Recon"
                            onCancel={vi.fn()}
                            onSave={vi.fn()}
                            placeholder="Flow title"
                        />
                    ) : (
                        'Recon'
                    )}
                </div>
            </ContextMenuTrigger>
            <ContextMenuContent>
                <ContextMenuItem onSelect={() => setIsEditing(true)}>Rename</ContextMenuItem>
            </ContextMenuContent>
        </ContextMenu>
    );
};

describe('InlineEditInput focus', () => {
    it('takes the focus once the context menu that started the edit has closed', async () => {
        const user = userEvent.setup();
        render(<RowThatRenames />);
        const trigger = document.querySelector<HTMLElement>('[data-slot="context-menu-trigger"]')!;

        await user.pointer({ keys: '[MouseRight]', target: trigger });
        await user.click(await screen.findByRole('menuitem', { name: 'Rename' }));

        await waitFor(() => expect(screen.getByPlaceholderText('Flow title')).toHaveFocus());
    });
});
