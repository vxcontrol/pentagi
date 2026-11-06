import type { KeyboardEvent } from 'react';

export const isComposingKey = (event: globalThis.KeyboardEvent | KeyboardEvent) =>
    ('nativeEvent' in event ? event.nativeEvent : event).isComposing || event.keyCode === 229;

export const keepOpenWhileComposing =
    (onEscapeKeyDown?: (event: globalThis.KeyboardEvent) => void) => (event: globalThis.KeyboardEvent) => {
        if (isComposingKey(event)) {
            event.preventDefault();

            return;
        }

        onEscapeKeyDown?.(event);
    };
