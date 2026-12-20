import { render, screen } from '@testing-library/react';
import { useForm } from 'react-hook-form';
import { describe, expect, it } from 'vitest';

import { Form } from '@/components/ui/form';
import { KnowledgeAnswerType, KnowledgeDocType } from '@/graphql/types';

import type { FormValues } from './knowledge-form';

import { KnowledgeMetaFields } from './knowledge-form-controls';

const MetaFields = () => {
    const form = useForm<FormValues>({
        defaultValues: {
            answerType: KnowledgeAnswerType.Other,
            codeLang: '',
            content: '',
            description: '',
            docType: KnowledgeDocType.Answer,
            guideType: undefined,
            question: '',
        },
    });

    return (
        <Form {...form}>
            <KnowledgeMetaFields
                control={form.control}
                isNew={false}
                isSaving={false}
            />
        </Form>
    );
};

describe('KnowledgeMetaFields', () => {
    it('names the question and the description fields by their labels', () => {
        render(<MetaFields />);

        expect(screen.getByRole('textbox', { name: 'Question' })).toHaveAttribute(
            'placeholder',
            'Short title or question this document answers',
        );
        expect(screen.getByRole('textbox', { name: 'Description (optional)' })).toHaveAttribute(
            'placeholder',
            'Optional short description',
        );
    });
});
