import type { KeyboardEvent as ReactKeyboardEvent } from 'react';

import { describe, expect, it, vi } from 'vitest';

import { isComposingKey, keepOpenWhileComposing } from './send-key';

const keydown = (init: KeyboardEventInit & { keyCode?: number }) => new KeyboardEvent('keydown', init);

describe('isComposingKey', () => {
    it.each([
        { expected: true, init: { isComposing: true, key: 'Enter' }, name: 'a key marked as composing, as in Chrome' },
        { expected: true, init: { key: 'Enter', keyCode: 229 }, name: 'a key sent with keyCode 229, as in Safari' },
        { expected: false, init: { key: 'Enter', keyCode: 13 }, name: 'a plain Enter' },
    ])('reads $name as $expected, on a DOM event and on a React event', ({ expected, init }) => {
        const nativeEvent = keydown(init);
        const reactEvent = { keyCode: nativeEvent.keyCode, nativeEvent } as unknown as ReactKeyboardEvent;

        expect(isComposingKey(nativeEvent)).toBe(expected);
        expect(isComposingKey(reactEvent)).toBe(expected);
    });
});

describe('keepOpenWhileComposing', () => {
    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('cancels the dismissal and skips the handler for a composing Escape $name', ({ press }) => {
        const onEscapeKeyDown = vi.fn();
        const event = keydown({ cancelable: true, key: 'Escape', ...press });

        keepOpenWhileComposing(onEscapeKeyDown)(event);

        expect(event.defaultPrevented).toBe(true);
        expect(onEscapeKeyDown).not.toHaveBeenCalled();
    });

    it('leaves a plain Escape to the handler and to the dismissal', () => {
        const onEscapeKeyDown = vi.fn();
        const event = keydown({ cancelable: true, key: 'Escape' });

        keepOpenWhileComposing(onEscapeKeyDown)(event);

        expect(event.defaultPrevented).toBe(false);
        expect(onEscapeKeyDown).toHaveBeenCalledExactlyOnceWith(event);
    });

    it('leaves a plain Escape to the dismissal without a handler', () => {
        const event = keydown({ cancelable: true, key: 'Escape' });

        keepOpenWhileComposing()(event);

        expect(event.defaultPrevented).toBe(false);
    });
});
