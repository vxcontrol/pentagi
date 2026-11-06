import { fireEvent } from '@testing-library/react';
import { onTestFinished, vi } from 'vitest';

export function animateExits(slot: string) {
    const style = document.createElement('style');

    style.textContent = `[data-slot="${slot}"][data-state="open"] { animation-name: enter } [data-slot="${slot}"][data-state="closed"] { animation-name: exit }`;
    document.head.append(style);

    const computed = window.getComputedStyle.bind(window);
    const spy = vi.spyOn(window, 'getComputedStyle').mockImplementation(
        (element, pseudo) =>
            new Proxy({} as CSSStyleDeclaration, {
                get: (_, property) => {
                    const declaration = computed(element, pseudo);
                    const value: unknown = Reflect.get(declaration, property);

                    return typeof value === 'function' ? value.bind(declaration) : value;
                },
            }),
    );

    onTestFinished(() => {
        spy.mockRestore();
        style.remove();
    });

    const closing = () => document.querySelector<HTMLElement>(`[data-slot="${slot}"][data-state="closed"]`);

    return {
        closing,
        finishExit: () => {
            const layer = closing();

            if (layer) {
                fireEvent(layer, Object.assign(new Event('animationend'), { animationName: 'exit' }));
            }
        },
    };
}
