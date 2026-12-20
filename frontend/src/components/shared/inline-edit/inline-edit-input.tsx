import { Check, X } from 'lucide-react';
import { type ChangeEvent, type KeyboardEvent, type Ref, useEffect, useMemo, useRef, useState } from 'react';

import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from '@/components/ui/input-group';
import { Spinner } from '@/components/ui/spinner';
import { composeRefs } from '@/lib/compose-refs';
import { isComposingKey } from '@/lib/send-key';
import { cn } from '@/lib/utils';

interface InlineEditInputProps {
    /**
     * Auto-focus the input on mount. Needed for table-cell call sites that
     * switch into edit mode in-place: the parent flips a flag (e.g.
     * `editingFlowId === flow.id`) and this component is freshly mounted,
     * so focus must be requested explicitly.
     */
    autoFocus?: boolean;
    /**
     * Inert Save + Cancel while a mutation is in flight — both the buttons and
     * the `Enter`/`Escape` shortcuts. The input itself stays editable.
     */
    busy?: boolean;
    /** Optional className passed through to the outer `<InputGroup>`. */
    className?: string;
    /** Initial value rendered inside the uncontrolled input. */
    defaultValue?: string;
    /** Ref to the underlying `<input>` element. Pair with `useInlineEdit().inputRef`. */
    inputRef?: Ref<HTMLInputElement>;
    /**
     * Max length applied via the native HTML `maxLength` attribute. Defaults
     * to a UX-safe `200` to prevent accidental paste-bombs that would break
     * truncation in tables and breadcrumbs. Override per call site when a
     * stricter or looser constraint applies; the browser silently stops
     * typing past the limit without altering programmatically-set
     * `defaultValue`, so this is a guard rather than a validation gate.
     */
    maxLength?: number;
    onCancel: () => void;
    /**
     * Save handler. Read the latest text from the bound `inputRef` — kept
     * uncontrolled because most callers commit on Enter or click and have
     * no need to reflect every keystroke into React state.
     */
    onSave: () => void;
    placeholder?: string;
}

/**
 * Generic inline-edit input used inside table cells and detail-page
 * breadcrumbs (rename flows, quick-create entries, in-place note edits).
 *
 * Pairs with {@link useInlineEdit} — the parent owns the open/close state
 * and supplies a ref via that hook; this component owns the presentation
 * (input + Save/Cancel addon buttons), keyboard semantics (`Enter` saves,
 * `Escape` cancels), and the loading spinner during save.
 *
 * The input is uncontrolled (`defaultValue`) to match the pattern across
 * the codebase: callers read the value at submit time from `inputRef.current`,
 * not from React state, which avoids a re-render per keystroke for a value
 * that's only relevant once.
 */
export function InlineEditInput({
    autoFocus = false,
    busy = false,
    className,
    defaultValue,
    inputRef,
    maxLength = 200,
    onCancel,
    onSave,
    placeholder,
}: InlineEditInputProps) {
    const [isBlank, setIsBlank] = useState(() => !defaultValue?.trim());
    const ownRef = useRef<HTMLInputElement>(null);
    const ref = useMemo(() => composeRefs(inputRef, ownRef), [inputRef]);

    useEffect(() => {
        if (!autoFocus) {
            return undefined;
        }

        const frame = requestAnimationFrame(() => ownRef.current?.focus());

        return () => cancelAnimationFrame(frame);
    }, [autoFocus]);

    const handleChange = (event: ChangeEvent<HTMLInputElement>) => {
        setIsBlank(!event.target.value.trim());
    };

    const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
        if (busy || isComposingKey(event)) {
            return;
        }

        if (event.key === 'Enter') {
            event.preventDefault();

            if (!isBlank) {
                onSave();
            }

            return;
        }

        if (event.key === 'Escape') {
            event.preventDefault();
            onCancel();
        }
    };

    return (
        <InputGroup className={cn('h-8', className)}>
            <InputGroupInput
                className="text-foreground"
                defaultValue={defaultValue}
                maxLength={maxLength}
                onChange={handleChange}
                onKeyDown={handleKeyDown}
                placeholder={placeholder}
                ref={ref}
            />
            <InputGroupAddon
                align="inline-end"
                className="gap-0 pr-2"
            >
                <InputGroupButton
                    aria-label="Save"
                    disabled={busy || isBlank}
                    onClick={onSave}
                >
                    {busy ? <Spinner variant="circle" /> : <Check />}
                </InputGroupButton>
                <InputGroupButton
                    aria-label="Cancel"
                    disabled={busy}
                    onClick={onCancel}
                >
                    <X />
                </InputGroupButton>
            </InputGroupAddon>
        </InputGroup>
    );
}
