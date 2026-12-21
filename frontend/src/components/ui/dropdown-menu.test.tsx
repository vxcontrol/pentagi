import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useRef } from 'react';
import { describe, expect, it, vi } from 'vitest';

import { animateExits } from '@/test-utils/exit-animation';

import {
    DropdownMenu,
    DropdownMenuCheckboxItem,
    DropdownMenuContent,
    DropdownMenuItem,
    DropdownMenuRadioGroup,
    DropdownMenuRadioItem,
    DropdownMenuSub,
    DropdownMenuSubContent,
    DropdownMenuSubTrigger,
    DropdownMenuTrigger,
} from './dropdown-menu';

const renderMenu = ({ isDisabled, onClick }: { isDisabled: boolean; onClick: () => void }) =>
    render(
        <DropdownMenu>
            <DropdownMenuTrigger>Actions</DropdownMenuTrigger>
            <DropdownMenuContent>
                <DropdownMenuItem
                    disabled={isDisabled}
                    onClick={onClick}
                >
                    Delete
                </DropdownMenuItem>
            </DropdownMenuContent>
        </DropdownMenu>,
    );

describe('DropdownMenuItem', () => {
    it('ignores a click on a disabled item, as a screen reader sends it', async () => {
        const onClick = vi.fn();
        renderMenu({ isDisabled: true, onClick });

        await userEvent.click(screen.getByRole('button', { name: 'Actions' }));
        const item = await screen.findByRole('menuitem', { name: 'Delete' });
        expect(item).toHaveAttribute('aria-disabled', 'true');
        fireEvent.click(item);

        expect(onClick).not.toHaveBeenCalled();
    });

    it('runs the click of an enabled item', async () => {
        const onClick = vi.fn();
        renderMenu({ isDisabled: false, onClick });

        await userEvent.click(screen.getByRole('button', { name: 'Actions' }));
        fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete' }));

        expect(onClick).toHaveBeenCalledTimes(1);
    });
});

describe('DropdownMenu and an IME composition', () => {
    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('stays open on the Escape that cancels a composition $name', ({ press }) => {
        const onEscapeKeyDown = vi.fn();
        const onOpenChange = vi.fn();

        render(
            <DropdownMenu
                onOpenChange={onOpenChange}
                open
            >
                <DropdownMenuTrigger>Templates and resources</DropdownMenuTrigger>
                <DropdownMenuContent onEscapeKeyDown={onEscapeKeyDown}>
                    <input aria-label="Search templates" />
                    <DropdownMenuItem>Recon</DropdownMenuItem>
                </DropdownMenuContent>
            </DropdownMenu>,
        );

        const search = screen.getByRole('textbox', { name: 'Search templates' });

        fireEvent.keyDown(search, { key: 'Escape', ...press });
        expect(onEscapeKeyDown).not.toHaveBeenCalled();
        expect(onOpenChange).not.toHaveBeenCalled();

        fireEvent.keyDown(search, { key: 'Escape' });
        expect(onEscapeKeyDown).toHaveBeenCalledOnce();
        expect(onOpenChange).toHaveBeenCalledWith(false);
    });
});

const RowWithNotes = () => {
    const notes = useRef<HTMLTextAreaElement>(null);

    return (
        <>
            <DropdownMenu>
                <DropdownMenuTrigger>Row actions</DropdownMenuTrigger>
                <DropdownMenuContent>
                    <DropdownMenuItem onSelect={() => setTimeout(() => notes.current?.focus(), 0)}>
                        Write a note
                    </DropdownMenuItem>
                    <DropdownMenuCheckboxItem>Pinned</DropdownMenuCheckboxItem>
                    <DropdownMenuRadioGroup value="newest">
                        <DropdownMenuRadioItem value="newest">Newest first</DropdownMenuRadioItem>
                    </DropdownMenuRadioGroup>
                    <DropdownMenuSub>
                        <DropdownMenuSubTrigger>Move to</DropdownMenuSubTrigger>
                        <DropdownMenuSubContent>
                            <DropdownMenuItem>Archive</DropdownMenuItem>
                        </DropdownMenuSubContent>
                    </DropdownMenuSub>
                </DropdownMenuContent>
            </DropdownMenu>
            <textarea
                aria-label="Notes"
                ref={notes}
            />
        </>
    );
};

const afterFocusRestore = () => new Promise((resolve) => setTimeout(resolve, 50));

describe('DropdownMenu focus', () => {
    it('leaves the focus with the element the chosen item moved it to', async () => {
        const user = userEvent.setup();
        render(<RowWithNotes />);

        await user.click(screen.getByRole('button', { name: 'Row actions' }));
        await user.click(await screen.findByRole('menuitem', { name: 'Write a note' }));
        await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument());
        await afterFocusRestore();

        expect(screen.getByRole('textbox', { name: 'Notes' })).toHaveFocus();
    });

    it('returns the focus to the trigger when the menu closes without moving it', async () => {
        const user = userEvent.setup();
        render(<RowWithNotes />);
        const trigger = screen.getByRole('button', { name: 'Row actions' });

        await user.click(trigger);
        await screen.findByRole('menu');
        await user.keyboard('{Escape}');
        await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument());
        await afterFocusRestore();

        expect(trigger).toHaveFocus();
    });

    it('lets the handler it was given keep the focus from the trigger', async () => {
        const user = userEvent.setup();
        const keepFromTrigger = vi.fn((event: Event) => event.preventDefault());

        render(
            <DropdownMenu>
                <DropdownMenuTrigger>Row actions</DropdownMenuTrigger>
                <DropdownMenuContent onCloseAutoFocus={keepFromTrigger}>
                    <DropdownMenuItem>Rename</DropdownMenuItem>
                </DropdownMenuContent>
            </DropdownMenu>,
        );
        const trigger = screen.getByRole('button', { name: 'Row actions' });

        await user.click(trigger);
        await screen.findByRole('menu');
        await user.keyboard('{Escape}');
        await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument());
        await afterFocusRestore();

        expect(keepFromTrigger).toHaveBeenCalledTimes(1);
        expect(trigger).not.toHaveFocus();
    });

    it.each(['Write a note', 'Pinned', 'Newest first', 'Move to'])(
        'gives the focus to %s under the pointer while the menu is open',
        async (item) => {
            const user = userEvent.setup();
            render(<RowWithNotes />);

            await user.click(screen.getByRole('button', { name: 'Row actions' }));
            const crossed = within(await screen.findByRole('menu')).getByText(item);

            fireEvent.pointerMove(crossed, { pointerType: 'mouse' });

            expect(crossed).toHaveFocus();
        },
    );

    it.each(['Write a note', 'Pinned', 'Newest first', 'Move to'])(
        'leaves the focus with the element an item moved it to while the pointer crosses %s as the menu animates out',
        async (item) => {
            const user = userEvent.setup();
            const { closing, finishExit } = animateExits('dropdown-menu-content');
            render(<RowWithNotes />);
            const notes = screen.getByRole('textbox', { name: 'Notes' });

            await user.click(screen.getByRole('button', { name: 'Row actions' }));
            await user.click(await screen.findByRole('menuitem', { name: 'Write a note' }));
            await waitFor(() => expect(notes).toHaveFocus());

            const crossed = within(closing()!).getByText(item);

            fireEvent.pointerMove(crossed, { pointerType: 'mouse' });
            fireEvent.pointerLeave(crossed, { pointerType: 'mouse' });
            finishExit();
            await afterFocusRestore();

            expect(closing()).toBeNull();
            expect(notes).toHaveFocus();
        },
    );
});
