export const keepFocusOnceClosed =
    <TEvent extends { preventDefault: () => void }>(isOpen: boolean, handler?: (event: TEvent) => void) =>
    (event: TEvent) => {
        handler?.(event);

        if (!isOpen) {
            event.preventDefault();
        }
    };
