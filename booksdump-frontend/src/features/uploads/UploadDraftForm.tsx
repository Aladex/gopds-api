import React, { useId, useState } from 'react';
import { Link } from 'react-router';
import { useTranslation } from 'react-i18next';
import { X } from 'lucide-react';

import { Button } from '@/shared/ui/button';
import { Field } from '@/shared/ui/field';
import { Input } from '@/shared/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/shared/ui/select';
import { useSearchBar } from '@/context/SearchBarContext';
import { isApiError } from '@/api/errors';
import { getLanguageInfo, isLanguageSupported } from '@/shared/lib/languageUtils';
import { sendUpload, type OwnUpload, type UploadPerson } from '@/api/uploads';
import { catalogBookPath, personName } from '@/features/uploads/uploadText';

/** The server's own field names, as a 422 lists them. */
type FieldName =
    | 'title'
    | 'authors'
    | 'series'
    | 'series_number'
    | 'lang'
    | 'work_year'
    | 'other_edition'
    | string;

/** The fields this form draws; an error on any other is said above the actions. */
const SHOWN: ReadonlySet<string> = new Set([
    'title',
    'authors',
    'series',
    'series_number',
    'lang',
    'work_year',
]);

/**
 * readPerson turns what a reader typed into a person. A name the reader did
 * not touch is sent as the file had it, middle name and all; a typed one is
 * split the way a name is usually written, the last word being the surname.
 */
export function readPerson(text: string): UploadPerson {
    const words = text.trim().split(/\s+/).filter(Boolean);
    if (words.length <= 1) return { last: words[0] ?? '' };
    return { first: words.slice(0, -1).join(' '), last: words[words.length - 1] };
}

type AuthorEntry = { text: string; original?: UploadPerson };

function fieldMessage(t: (key: string) => string, field: FieldName, reason: string): string {
    if (reason === 'required' && ['title', 'authors'].includes(field)) {
        return t(`uploads.field.${field}.required`);
    }
    const key = `uploads.field.${field}`;
    const known = t(key);
    return known === key ? t('uploads.field.default') : known;
}

type UploadDraftFormProps = {
    upload: OwnUpload;
    onSent: (upload: OwnUpload) => void;
    onCancel: () => void;
};

/**
 * UploadDraftForm is the parsed book as the reader can correct it before
 * sending it to the moderators (mockup s6): the title, the authors one per
 * line, the series and its number, and the language from the library's own
 * list. When the catalogue already has something like it, the books are
 * listed and the send waits for «my edition or translation is different»:
 * the plan takes no byte-for-byte duplicates, and asks about near ones.
 *
 * The actions stay at the foot of the sheet while the fields scroll, as the
 * app's sheets keep them. A 422 names its fields, and each message is shown
 * at its field.
 */
const UploadDraftForm: React.FC<UploadDraftFormProps> = ({ upload, onSent, onCancel }) => {
    const { t } = useTranslation();
    const { languages } = useSearchBar();
    const id = useId();
    const meta = upload.meta;

    const [title, setTitle] = useState(meta?.title ?? '');
    const [authors, setAuthors] = useState<AuthorEntry[]>(() => {
        const people = (meta?.authors ?? []).map((person) => ({
            text: personName(person),
            original: person,
        }));
        return people.length > 0 ? people : [{ text: '' }];
    });
    const [series, setSeries] = useState(meta?.series ?? '');
    const [number, setNumber] = useState(meta?.series_number ? String(meta.series_number) : '');
    const [lang, setLang] = useState(meta?.lang ?? '');
    // The book's own year; the edition's stays as the file has it.
    const [workYear, setWorkYear] = useState(meta?.work_year ?? '');
    const [otherEdition, setOtherEdition] = useState(false);
    const [errors, setErrors] = useState<Record<string, string>>({});
    const [sending, setSending] = useState(false);
    const [failure, setFailure] = useState<string | null>(null);

    const hasSimilar = upload.similar_books.length > 0;
    const canSend = !sending && (!hasSimilar || otherEdition);

    // The library's languages, and the file's own if the library has none
    // of it yet, named by their own name and never by a flag.
    const offered = Array.from(new Set([...(lang ? [lang] : []), ...languages])).filter(
        (code) => code === lang || isLanguageSupported(code),
    );
    const languageName = (code: string) =>
        isLanguageSupported(code) ? getLanguageInfo(code).name : code;

    const setAuthor = (index: number, text: string) =>
        setAuthors((list) => list.map((entry, i) => (i === index ? { text } : entry)));

    const submit = async (event: React.FormEvent) => {
        event.preventDefault();
        if (!canSend) return;
        setSending(true);
        setErrors({});
        setFailure(null);
        const people = authors
            .filter((entry) => entry.text.trim() !== '')
            .map((entry) => entry.original ?? readPerson(entry.text));
        const parsed = Number.parseInt(number, 10);
        try {
            const sent = await sendUpload(
                upload.id,
                {
                    title: title.trim(),
                    authors: people,
                    series: series.trim(),
                    series_number: Number.isFinite(parsed) ? parsed : 0,
                    lang,
                    work_year: workYear,
                },
                otherEdition,
            );
            onSent(sent);
        } catch (error) {
            const body = isApiError(error)
                ? (error.body as { fields?: Record<string, string> })
                : null;
            if (isApiError(error) && error.status === 422 && body?.fields) {
                setErrors(body.fields);
            } else if (isApiError(error) && error.status === 409) {
                setFailure(t('uploads.form.conflict'));
            } else {
                setFailure(t('uploads.form.sendFailed'));
            }
        } finally {
            setSending(false);
        }
    };

    const errorOf = (field: string) =>
        errors[field] ? fieldMessage(t, field, errors[field]) : undefined;
    const elsewhere = Object.keys(errors).filter(
        (field) => !SHOWN.has(field) && !(field === 'other_edition' && hasSimilar),
    );

    return (
        <form onSubmit={submit} noValidate className="flex flex-col gap-4">
            <Field id={`${id}-title`} label={t('uploads.form.title')} error={errorOf('title')}>
                <Input
                    id={`${id}-title`}
                    value={title}
                    aria-invalid={errors.title ? true : undefined}
                    onChange={(event) => setTitle(event.target.value)}
                />
            </Field>

            <fieldset
                aria-labelledby={`${id}-authors`}
                role="group"
                className="flex min-w-0 flex-col gap-2 border-0 p-0"
            >
                <div className="flex items-baseline justify-between gap-3">
                    <span id={`${id}-authors`} className="text-xs text-muted-foreground">
                        {t('uploads.form.authors')}
                    </span>
                    <Button
                        type="button"
                        variant="link"
                        size="sm"
                        className="h-8 px-0"
                        onClick={() => setAuthors((list) => [...list, { text: '' }])}
                    >
                        {t('uploads.form.addAuthor')}
                    </Button>
                </div>
                {authors.map((entry, index) => {
                    const label = t('uploads.form.author', { n: index + 1 });
                    return (
                        <div key={index} className="flex items-center gap-2">
                            <label htmlFor={`${id}-author-${index}`} className="sr-only">
                                {label}
                            </label>
                            <Input
                                id={`${id}-author-${index}`}
                                value={entry.text}
                                aria-invalid={errors.authors ? true : undefined}
                                onChange={(event) => setAuthor(index, event.target.value)}
                            />
                            {authors.length > 1 && (
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="icon"
                                    aria-label={t('uploads.form.removeAuthor', { n: index + 1 })}
                                    onClick={() =>
                                        setAuthors((list) => list.filter((_, i) => i !== index))
                                    }
                                >
                                    <X aria-hidden="true" />
                                </Button>
                            )}
                        </div>
                    );
                })}
                {errors.authors && (
                    <p role="alert" className="text-xs text-destructive">
                        {errorOf('authors')}
                    </p>
                )}
            </fieldset>

            <div className="flex gap-2">
                <Field
                    id={`${id}-series`}
                    label={t('uploads.form.series')}
                    error={errorOf('series')}
                    className="min-w-0 flex-1"
                >
                    <Input
                        id={`${id}-series`}
                        value={series}
                        placeholder={t('uploads.form.noSeries')}
                        aria-invalid={errors.series ? true : undefined}
                        onChange={(event) => setSeries(event.target.value)}
                    />
                </Field>
                <Field
                    id={`${id}-number`}
                    label={t('uploads.form.number')}
                    error={errorOf('series_number')}
                    className="w-20 flex-none"
                >
                    <Input
                        id={`${id}-number`}
                        value={number}
                        inputMode="numeric"
                        aria-invalid={errors.series_number ? true : undefined}
                        onChange={(event) => setNumber(event.target.value.replace(/\D/g, ''))}
                    />
                </Field>
            </div>

            <div className="flex gap-2">
                <Field
                    id={`${id}-lang`}
                    label={t('uploads.form.lang')}
                    error={errorOf('lang')}
                    className="min-w-0 flex-1"
                >
                    <Select value={lang} onValueChange={setLang}>
                        <SelectTrigger
                            id={`${id}-lang`}
                            aria-label={t('uploads.form.lang')}
                            aria-invalid={errors.lang ? true : undefined}
                            className="w-full"
                        >
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                            {offered.map((code) => (
                                <SelectItem key={code} value={code}>
                                    {languageName(code)}
                                </SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                </Field>
                <Field
                    id={`${id}-work-year`}
                    label={t('uploads.form.workYear')}
                    error={errorOf('work_year')}
                    className="w-32 flex-none"
                >
                    <Input
                        id={`${id}-work-year`}
                        value={workYear}
                        inputMode="numeric"
                        maxLength={4}
                        aria-invalid={errors.work_year ? true : undefined}
                        onChange={(event) => setWorkYear(event.target.value.replace(/\D/g, ''))}
                    />
                </Field>
            </div>

            {hasSimilar && (
                <div className="flex flex-col gap-2.5 rounded-md border border-border p-3">
                    <span className="text-[15px] font-semibold">{t('uploads.form.similar')}</span>
                    <ul className="flex flex-col gap-1.5 text-sm">
                        {upload.similar_books.map((book) => (
                            <li key={book.book_id}>
                                {/* A box, not a run of text: a wrapped title stays one target. */}
                                <Link
                                    to={catalogBookPath(book.book_id)}
                                    className="inline-flex min-h-8 items-center break-words"
                                >
                                    {[book.title, book.authors].filter(Boolean).join(', ')}
                                </Link>
                            </li>
                        ))}
                    </ul>
                    <label className="flex min-h-10 items-center gap-2.5 text-[15px]">
                        <input
                            type="checkbox"
                            checked={otherEdition}
                            onChange={(event) => setOtherEdition(event.target.checked)}
                            className="size-5 flex-none accent-primary"
                        />
                        {t('uploads.form.otherEdition')}
                    </label>
                    {errors.other_edition && (
                        <p role="alert" className="text-xs text-destructive">
                            {errorOf('other_edition')}
                        </p>
                    )}
                </div>
            )}

            <p className="text-[13px] text-muted-foreground">{t('uploads.form.hint')}</p>

            {(elsewhere.length > 0 || failure) && (
                <div role="alert" className="flex flex-col gap-1 text-sm text-destructive">
                    {elsewhere.map((field) => (
                        <p key={field}>{fieldMessage(t, field, errors[field])}</p>
                    ))}
                    {failure && <p>{failure}</p>}
                </div>
            )}

            {/* The way on and the way out stay on screen while the fields
                scroll, as a sheet's footer does. */}
            <div className="sticky bottom-0 -mx-1 flex flex-col-reverse gap-2 bg-popover px-1 py-3 sm:flex-row sm:justify-end">
                <Button type="button" variant="outline" onClick={onCancel}>
                    {t('uploads.sheet.cancel')}
                </Button>
                <Button type="submit" disabled={!canSend}>
                    {t('uploads.form.send')}
                </Button>
            </div>
        </form>
    );
};

export default UploadDraftForm;
