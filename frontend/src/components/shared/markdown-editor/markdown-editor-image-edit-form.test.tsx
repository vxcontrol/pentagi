import { fireEvent, render, screen } from '@testing-library/react';
import { Editor } from '@tiptap/core';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';

import { createMarkdownExtensions } from './markdown-editor-extensions';
import { ImageEditForm } from './markdown-editor-image-edit-form';
import { setupEditorJsdom } from './markdown-editor-test-setup';

beforeAll(setupEditorJsdom);

const editors: Editor[] = [];

afterEach(() => editors.splice(0).forEach((editor) => editor.destroy()));

describe('ImageEditForm', () => {
    it.each([
        { name: 'in Chrome', press: { isComposing: true } },
        { name: 'in Safari', press: { keyCode: 229 } },
    ])('leaves the Enter that confirms an IME word to the IME $name', ({ press }) => {
        const editor = new Editor({
            content: 'Topology',
            contentType: 'markdown',
            extensions: createMarkdownExtensions(),
        });
        const onDone = vi.fn();

        editors.push(editor);
        render(
            <ImageEditForm
                editor={editor}
                initialAlt=""
                initialSrc=""
                isEditing={false}
                onDone={onDone}
            />,
        );

        const alt = screen.getByRole('textbox', { name: 'Alt text (optional)' });

        fireEvent.change(screen.getByRole('textbox', { name: 'Image URL' }), {
            target: { value: 'https://example.com/net.png' },
        });
        fireEvent.change(alt, { target: { value: '網図' } });
        fireEvent.keyDown(alt, { key: 'Enter', ...press });
        expect(onDone).not.toHaveBeenCalled();
        expect(editor.getMarkdown()).toBe('Topology');

        fireEvent.keyDown(alt, { key: 'Enter' });
        expect(onDone).toHaveBeenCalledOnce();
        expect(editor.getMarkdown()).toContain('![網図](https://example.com/net.png)');
    });
});
