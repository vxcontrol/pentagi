import { fireEvent, render, screen } from '@testing-library/react';
import { Editor } from '@tiptap/core';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';

import { createMarkdownExtensions } from './markdown-editor-extensions';
import { LinkEditForm } from './markdown-editor-link-edit-form';
import { setupEditorJsdom } from './markdown-editor-test-setup';

beforeAll(setupEditorJsdom);

const editors: Editor[] = [];

afterEach(() => editors.splice(0).forEach((editor) => editor.destroy()));

describe('LinkEditForm', () => {
    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('leaves the Enter that confirms an IME word to the IME $name', ({ press }) => {
        const editor = new Editor({
            content: 'Read the report',
            contentType: 'markdown',
            extensions: createMarkdownExtensions(),
        });
        const onDone = vi.fn();

        editors.push(editor);
        editor.commands.setTextSelection({ from: 1, to: 5 });
        render(
            <LinkEditForm
                editor={editor}
                initialUrl=""
                isActive={false}
                onDone={onDone}
            />,
        );

        const url = screen.getByRole('textbox', { name: 'Link URL' });

        fireEvent.change(url, { target: { value: 'https://example.com/報告' } });
        fireEvent.keyDown(url, { key: 'Enter', ...press });
        expect(onDone).not.toHaveBeenCalled();
        expect(editor.getMarkdown()).toBe('Read the report');

        fireEvent.keyDown(url, { key: 'Enter' });
        expect(onDone).toHaveBeenCalledOnce();
        expect(editor.getMarkdown()).toBe('[Read](https://example.com/報告) the report');
    });
});
