import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

const { library, setSelectedProvider, uploadParams, uploadState } = vi.hoisted(() => ({
    library: { current: [] as unknown[], error: null as Error | null, isLoading: false },
    setSelectedProvider: vi.fn(),
    uploadParams: { current: null } as { current: null | { onSuccess: (uploaded: { items: unknown[] }) => void } },
    uploadState: { isUploading: false },
}));

vi.mock('@/providers/providers-provider', () => ({
    useProviders: () => ({
        providers: [{ name: 'openai', type: 'openai' }],
        setSelectedProvider,
    }),
}));

vi.mock('@/providers/templates-provider', () => ({
    useTemplates: () => ({ templates: [] }),
}));

const SCOPE_FILE = {
    createdAt: '',
    id: '7',
    isDir: false,
    name: 'scope.txt',
    path: 'scope.txt',
    size: 12,
    updatedAt: '',
    userId: '1',
};

vi.mock('@/providers/resources-provider', () => ({
    useResources: () => ({ error: library.error, isLoading: library.isLoading, resources: library.current }),
}));

vi.mock('@/features/resources/use-resources-upload', () => ({
    useResourcesUpload: (params: { onSuccess: (uploaded: { items: unknown[] }) => void }) => {
        uploadParams.current = params;

        return { isUploading: uploadState.isUploading, uploadFiles: vi.fn() };
    },
}));

const { FlowForm } = await import('./flow-form');

const attachResource = async () => {
    await waitFor(() => expect(uploadParams.current).not.toBeNull());
    uploadParams.current!.onSuccess({ items: [{ id: 7 }] });
    await screen.findByRole('button', { name: 'Remove scope.txt' });
};

beforeEach(() => {
    library.current = [SCOPE_FILE];
    library.error = null;
    library.isLoading = false;
    uploadParams.current = null;
    uploadState.isUploading = false;
    setSelectedProvider.mockClear();
});

describe('FlowForm focus', () => {
    const form = (
        <FlowForm
            defaultValues={{ providerName: 'openai' }}
            onSubmit={vi.fn()}
            type="assistant"
        />
    );

    it('takes the focus when it opens', () => {
        render(form);

        expect(screen.getByRole('textbox')).toHaveFocus();
    });

    it('leaves the focus on a control of the page header, so that a pager can be pressed again', () => {
        render(
            <header>
                <button type="button">Next</button>
            </header>,
        );
        const next = screen.getByRole('button', { name: 'Next' });

        next.focus();
        render(form);

        expect(next).toHaveFocus();
    });

    const lockable = (isDisabled: boolean) => (
        <FlowForm
            defaultValues={{ providerName: 'openai' }}
            isDisabled={isDisabled}
            onSubmit={vi.fn()}
            type="assistant"
        />
    );

    it('takes the focus when it unlocks and nothing holds it', () => {
        const { rerender } = render(lockable(true));

        expect(document.body).toHaveFocus();

        rerender(lockable(false));

        expect(screen.getByRole('textbox')).toHaveFocus();
    });

    it('takes the focus from a control of its own when it unlocks', () => {
        const { container, rerender } = render(lockable(false));
        const own = container.querySelector<HTMLButtonElement>('form button:not(:disabled)');

        own!.focus();
        rerender(lockable(true));
        rerender(lockable(false));

        expect(screen.getByRole('textbox')).toHaveFocus();
    });

    it.each([
        {
            element: (
                <div
                    role="tabpanel"
                    tabIndex={0}
                >
                    a message
                </div>
            ),
            name: 'the tab panel a click on a message focuses',
        },
        {
            element: (
                <button
                    role="tab"
                    type="button"
                >
                    Tasks
                </button>
            ),
            name: 'a tab of the other panel',
        },
        { element: <button type="button">Copy</button>, name: 'a button of a message' },
        {
            element: (
                <textarea
                    aria-label="Terminal input"
                    readOnly
                />
            ),
            name: 'the read-only input of a terminal',
        },
    ])('takes the focus from $name when it unlocks', ({ element }) => {
        const { container } = render(element);

        container.querySelector<HTMLElement>('[tabindex], button, textarea')!.focus();
        const { container: formContainer, rerender } = render(lockable(true));

        rerender(lockable(false));

        expect(formContainer.querySelector('form textarea')).toHaveFocus();
    });

    it.each([
        { element: <input aria-label="Search messages" />, name: 'a field of the page' },
        {
            element: (
                <header>
                    <button type="button">Next</button>
                </header>
            ),
            name: 'a control of the page header',
        },
        {
            element: (
                <div role="dialog">
                    <button type="button">Confirm</button>
                </div>
            ),
            name: 'a control of an open dialog',
        },
    ])('leaves the focus on $name when it unlocks', ({ element }) => {
        const { container } = render(element);
        const holder = container.querySelector<HTMLElement>('input, button')!;

        holder.focus();
        const { rerender } = render(lockable(true));

        rerender(lockable(false));

        expect(holder).toHaveFocus();
    });
});

describe('FlowForm attachments', () => {
    it('clears the attached resources after a submit', async () => {
        const user = userEvent.setup({ delay: null });
        const onSubmit = vi.fn().mockResolvedValue(true);

        render(
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={onSubmit}
                type="assistant"
            />,
        );

        await attachResource();

        await user.type(screen.getByRole('textbox'), 'scan it');
        await user.click(screen.getByRole('button', { name: 'Submit' }));

        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
        expect(onSubmit.mock.calls[0]?.[0]).toMatchObject({ message: 'scan it', resourceIds: ['7'] });

        await waitFor(() => expect(screen.queryByRole('button', { name: 'Remove scope.txt' })).not.toBeInTheDocument());
    });

    it('does not resend the previous attachments on the next submit', async () => {
        const user = userEvent.setup({ delay: null });
        const onSubmit = vi.fn().mockResolvedValue(true);

        render(
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={onSubmit}
                type="assistant"
            />,
        );

        await attachResource();

        await user.type(screen.getByRole('textbox'), 'first');
        await user.click(screen.getByRole('button', { name: 'Submit' }));
        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());

        await user.type(screen.getByRole('textbox'), 'second');
        await user.click(screen.getByRole('button', { name: 'Submit' }));

        await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(2));
        expect(onSubmit.mock.calls[1]?.[0]).toMatchObject({ message: 'second', resourceIds: [] });
    });

    it('keeps the message and the attachments when the submit is not accepted', async () => {
        const user = userEvent.setup({ delay: null });
        const onSubmit = vi.fn().mockResolvedValue(false);

        render(
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={onSubmit}
                type="automation"
            />,
        );

        await attachResource();

        await user.type(screen.getByRole('textbox'), 'scan it');
        await user.click(screen.getByRole('button', { name: 'Submit' }));

        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
        expect(screen.getByRole('textbox')).toHaveValue('scan it');
        expect(screen.getByRole('button', { name: 'Remove scope.txt' })).toBeInTheDocument();
    });

    it('adopts resourceIds that arrive through defaultValues after mount', async () => {
        const { rerender } = render(
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={vi.fn()}
                type="assistant"
            />,
        );

        rerender(
            <FlowForm
                defaultValues={{ providerName: 'openai', resourceIds: ['7'] }}
                onSubmit={vi.fn()}
                type="assistant"
            />,
        );

        expect(await screen.findByRole('button', { name: 'Remove scope.txt' })).toBeInTheDocument();
    });

    it('lets go of an attachment whose resource was deleted, so the message still goes out', async () => {
        const user = userEvent.setup({ delay: null });
        const onSubmit = vi.fn().mockResolvedValue(true);
        const composer = () => (
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={onSubmit}
                type="assistant"
            />
        );
        const { rerender } = render(composer());

        await attachResource();
        await user.type(screen.getByRole('textbox'), 'use the attached scope file');
        library.current = [];
        rerender(composer());

        await waitFor(() => expect(screen.queryByRole('button', { name: 'Remove scope.txt' })).not.toBeInTheDocument());
        await user.click(screen.getByRole('button', { name: 'Submit' }));
        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
        expect(onSubmit.mock.calls[0]?.[0]).toMatchObject({ message: 'use the attached scope file', resourceIds: [] });
    });

    it('holds the message on Enter while a file uploads, as Submit does, and sends it with the file afterwards', async () => {
        const user = userEvent.setup({ delay: null });
        const onSubmit = vi.fn().mockResolvedValue(true);
        const composer = () => (
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={onSubmit}
                type="assistant"
            />
        );

        uploadState.isUploading = true;

        const { rerender } = render(composer());
        const textbox = screen.getByRole('textbox');

        await user.type(textbox, 'scan it');
        await user.keyboard('{Enter}');

        expect(screen.getByRole('button', { name: 'Submit' })).toBeDisabled();
        expect(textbox).toHaveValue('scan it');

        uploadState.isUploading = false;
        rerender(composer());
        await attachResource();
        await user.keyboard('{Enter}');

        await waitFor(() => expect(onSubmit).toHaveBeenCalled());
        expect(onSubmit.mock.calls.map(([{ message, resourceIds }]) => ({ message, resourceIds }))).toEqual([
            { message: 'scan it', resourceIds: ['7'] },
        ]);
    });

    it.each([
        { case: 'is still loading', state: { error: null, isLoading: true } },
        { case: 'could not be read', state: { error: new Error('down'), isLoading: false } },
    ])('keeps the attachments while the library $case', async ({ state }) => {
        const user = userEvent.setup({ delay: null });
        const onSubmit = vi.fn().mockResolvedValue(true);
        const composer = () => (
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={onSubmit}
                type="assistant"
            />
        );
        const { rerender } = render(composer());

        await attachResource();
        await user.type(screen.getByRole('textbox'), 'use the attached scope file');
        library.current = [];
        Object.assign(library, state);
        rerender(composer());

        await user.click(screen.getByRole('button', { name: 'Submit' }));
        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
        expect(onSubmit.mock.calls[0]?.[0]).toMatchObject({
            message: 'use the attached scope file',
            resourceIds: ['7'],
        });
    });
});

describe('FlowForm Return key', () => {
    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('keeps the message on the Enter that confirms a word of an input method $name', async ({ press }) => {
        const onSubmit = vi.fn().mockResolvedValue(true);

        render(
            <FlowForm
                defaultValues={{ providerName: 'openai' }}
                onSubmit={onSubmit}
                type="automation"
            />,
        );

        const composer = screen.getByRole('textbox');

        fireEvent.change(composer, { target: { value: 'スキャン' } });
        fireEvent.keyDown(composer, { key: 'Enter', ...press });
        await act(() => new Promise((resolve) => setTimeout(resolve, 0)));

        expect(onSubmit).not.toHaveBeenCalled();
        expect(composer).toHaveValue('スキャン');

        fireEvent.keyDown(composer, { key: 'Enter' });

        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
        expect(onSubmit.mock.calls[0]?.[0]).toMatchObject({ message: 'スキャン' });
    });
});
