import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useRef } from 'react';
import { describe, expect, it, vi } from 'vitest';

import { animateExits } from '@/test-utils/exit-animation';

import {
    ContextMenu,
    ContextMenuCheckboxItem,
    ContextMenuContent,
    ContextMenuItem,
    ContextMenuRadioGroup,
    ContextMenuRadioItem,
    ContextMenuSub,
    ContextMenuSubContent,
    ContextMenuSubTrigger,
    ContextMenuTrigger,
} from './context-menu';

const renderMenu = ({ isDisabled, onClick }: { isDisabled: boolean; onClick: () => void }) =>
    render(
        <ContextMenu>
            <ContextMenuTrigger>Row</ContextMenuTrigger>
            <ContextMenuContent>
                <ContextMenuItem
                    disabled={isDisabled}
                    onClick={onClick}
                >
                    Delete
                </ContextMenuItem>
            </ContextMenuContent>
        </ContextMenu>,
    );

describe('ContextMenuItem', () => {
    it('ignores a click on a disabled item, as a screen reader sends it', async () => {
        const onClick = vi.fn();
        renderMenu({ isDisabled: true, onClick });

        fireEvent.contextMenu(screen.getByText('Row'));
        const item = await screen.findByRole('menuitem', { name: 'Delete' });
        expect(item).toHaveAttribute('aria-disabled', 'true');
        fireEvent.click(item);

        expect(onClick).not.toHaveBeenCalled();
    });

    it('runs the click of an enabled item', async () => {
        const onClick = vi.fn();
        renderMenu({ isDisabled: false, onClick });

        fireEvent.contextMenu(screen.getByText('Row'));
        fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete' }));

        expect(onClick).toHaveBeenCalledTimes(1);
    });
});

const RowWithNotes = () => {
    const notes = useRef<HTMLTextAreaElement>(null);

    return (
        <>
            <ContextMenu>
                <ContextMenuTrigger>Recon</ContextMenuTrigger>
                <ContextMenuContent>
                    <ContextMenuItem onSelect={() => setTimeout(() => notes.current?.focus(), 0)}>
                        Write a note
                    </ContextMenuItem>
                    <ContextMenuCheckboxItem>Pinned</ContextMenuCheckboxItem>
                    <ContextMenuRadioGroup value="newest">
                        <ContextMenuRadioItem value="newest">Newest first</ContextMenuRadioItem>
                    </ContextMenuRadioGroup>
                    <ContextMenuSub>
                        <ContextMenuSubTrigger>Move to</ContextMenuSubTrigger>
                        <ContextMenuSubContent>
                            <ContextMenuItem>Archive</ContextMenuItem>
                        </ContextMenuSubContent>
                    </ContextMenuSub>
                </ContextMenuContent>
            </ContextMenu>
            <textarea
                aria-label="Notes"
                ref={notes}
            />
        </>
    );
};

const afterFocusRestore = () => new Promise((resolve) => setTimeout(resolve, 50));

describe('ContextMenu focus on close', () => {
    it('leaves the focus with the element the chosen item moved it to', async () => {
        const user = userEvent.setup();
        render(<RowWithNotes />);
        const trigger = document.querySelector<HTMLElement>('[data-slot="context-menu-trigger"]')!;

        await user.pointer({ keys: '[MouseRight]', target: trigger });
        await user.click(await screen.findByRole('menuitem', { name: 'Write a note' }));
        await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument());
        await afterFocusRestore();

        expect(screen.getByRole('textbox', { name: 'Notes' })).toHaveFocus();
    });

    it('returns the focus to the trigger when the menu closes without moving it', async () => {
        const user = userEvent.setup();
        render(<RowWithNotes />);
        const trigger = document.querySelector<HTMLElement>('[data-slot="context-menu-trigger"]')!;

        await user.pointer({ keys: '[MouseRight]', target: trigger });
        await screen.findByRole('menu');
        await user.keyboard('{Escape}');
        await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument());
        await afterFocusRestore();

        expect(trigger).toHaveFocus();
    });

    it.each(['Write a note', 'Pinned', 'Newest first', 'Move to'])(
        'gives the focus to %s under the pointer while the menu is open',
        async (item) => {
            const user = userEvent.setup();
            render(<RowWithNotes />);

            await user.pointer({
                keys: '[MouseRight]',
                target: document.querySelector<HTMLElement>('[data-slot="context-menu-trigger"]')!,
            });
            const crossed = within(await screen.findByRole('menu')).getByText(item);

            fireEvent.pointerMove(crossed, { pointerType: 'mouse' });

            expect(crossed).toHaveFocus();
        },
    );

    it.each(['Write a note', 'Pinned', 'Newest first', 'Move to'])(
        'leaves the focus with the element an item moved it to while the pointer crosses %s as the menu animates out',
        async (item) => {
            const user = userEvent.setup();
            const { closing, finishExit } = animateExits('context-menu-content');
            render(<RowWithNotes />);
            const notes = screen.getByRole('textbox', { name: 'Notes' });
            const trigger = document.querySelector<HTMLElement>('[data-slot="context-menu-trigger"]')!;

            await user.pointer({ keys: '[MouseRight]', target: trigger });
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
