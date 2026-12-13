import React, { useId, useState } from 'react';
import { Link } from 'react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { formatDistanceToNowStrict } from 'date-fns';
import { enGB, ru } from 'date-fns/locale';
import { BookOpen, Users } from 'lucide-react';

import ResponsiveSheet from '@/shared/components/ResponsiveSheet';
import { Badge } from '@/shared/ui/badge';
import { Button } from '@/shared/ui/button';
import { Field } from '@/shared/ui/field';
import { Input } from '@/shared/ui/input';
import { Textarea } from '@/shared/ui/textarea';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/shared/ui/select';
import { getLanguageInfo, isLanguageSupported } from '@/shared/lib/languageUtils';
import { useAuth } from '@/context/AuthContext';
import { useSearchBar } from '@/context/SearchBarContext';
import { isApiError } from '@/api/errors';
import {
    check,
    createRequest,
    errorCode,
    fieldCodes,
    vote,
    type CatalogHit,
    type PublicRequest,
    type RequestForm,
} from '@/api/requests';
import { bookPath } from '@/features/catalogue/addresses';
import { authorOrNone, day, statusLabel } from '@/features/requests/requestText';
import {
    refreshRequestsAccess,
    useRequestsAvailable,
} from '@/features/requests/useRequestsAvailable';
import { MY_REQUESTS_PATH } from '@/features/requests/OwnPagesHeader';

type Stage =
    | { kind: 'form' }
    | { kind: 'waiting'; request: PublicRequest }
    | { kind: 'exists'; hits: CatalogHit[] };

/** Why the form cannot be sent now, beyond a field. */
type Limit = { kind: 'open' } | { kind: 'daily'; when?: string } | null;

type RequestSheetProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    /** A request was filed or joined: the lists ask again. */
    onDone?: () => void;
    /** The search's words, which become the title. */
    query?: string;
};

// The library's own language, the server's last resort too.
const FALLBACK_LANG = 'ru';

/**
 * RequestSheet is «Попросить купить» (mockups s4, s5, s5b), in the app's
 * dialog-or-sheet. Before anything is filed the form is checked: a book
 * already asked for turns the action into «Я тоже жду», which joins that
 * request with the reader's link and comment; a book the catalogue seems to
 * have is shown with «Открыть», which goes to the book's own page, and «Всё
 * равно отправить» files anyway, naming the books the reader saw. Otherwise
 * the request is filed. The server's refusals land at their fields; the
 * limits say what they mean.
 */
const RequestSheet: React.FC<RequestSheetProps> = ({ open, onOpenChange, onDone, query }) => {
    const { t, i18n } = useTranslation();
    const { user } = useAuth();
    const access = useRequestsAvailable();
    const id = useId();
    const formId = `${id}-form`;
    const language = i18n?.language ?? 'ru';
    const moderator = Boolean(user?.is_moderator || user?.is_superuser);

    const prefilled = (query ?? '').trim();
    const [title, setTitle] = useState(prefilled);
    const [author, setAuthor] = useState('');
    const [link, setLink] = useState('');
    const [comment, setComment] = useState('');
    // The language of the book wanted: the reader's books language unless
    // they choose another, from the library's languages as the upload
    // draft offers them. Only real languages: a books language of «all»
    // (the catalogue filter, review 10.12) gives way to the interface
    // language, then to the library's own.
    const { languages } = useSearchBar();
    const [lang, setLang] = useState(
        () =>
            [user?.books_lang, i18n.language?.split('-')[0]].find(
                (code): code is string => !!code && isLanguageSupported(code),
            ) ?? FALLBACK_LANG,
    );
    const offered = Array.from(new Set([lang, ...languages])).filter(isLanguageSupported);
    const languageName = (code: string) => getLanguageInfo(code).name;
    const [stage, setStage] = useState<Stage>({ kind: 'form' });
    const [errors, setErrors] = useState<Record<string, string>>({});
    const [limit, setLimit] = useState<Limit>(null);
    const [busy, setBusy] = useState(false);

    const summary = access.summary;
    const atOpenLimit =
        limit?.kind === 'open' || (summary !== undefined && summary.open_own >= summary.open_limit);

    const form = (): RequestForm => ({
        title: title.trim(),
        author: author.trim(),
        link: link.trim(),
        comment: comment.trim(),
        ...(lang ? { lang } : {}),
    });

    const finish = (key: string) => {
        toast.success(t(key));
        refreshRequestsAccess(moderator);
        onDone?.();
        onOpenChange(false);
    };

    // A refusal back on the form: fields at their fields, limits as a line.
    const refused = (error: unknown) => {
        setStage({ kind: 'form' });
        if (isApiError(error)) {
            const code = errorCode(error.body);
            if (error.status === 422) {
                setErrors(fieldCodes(error.body));
                return;
            }
            if (code === 'open_limit') {
                setLimit({ kind: 'open' });
                return;
            }
            if (code === 'daily_limit') {
                // Said when the refusal came: the sentence names a moment, and
                // the render reads no clock.
                const body = error.body as { retry_after?: unknown };
                setLimit({
                    kind: 'daily',
                    when:
                        typeof body.retry_after === 'number' && body.retry_after > 0
                            ? formatDistanceToNowStrict(Date.now() + body.retry_after * 1000, {
                                  addSuffix: true,
                                  locale: language.startsWith('ru') ? ru : enGB,
                              })
                            : undefined,
                });
                return;
            }
        }
        toast.error(t('requests.form.failed'));
    };

    const create = async (saw?: number[]) => {
        setBusy(true);
        try {
            const answer = await createRequest(saw ? { ...form(), saw_book_ids: saw } : form());
            finish(answer.result === 'joined' ? 'requests.form.joined' : 'requests.form.created');
        } catch (error) {
            refused(error);
        } finally {
            setBusy(false);
        }
    };

    const submit = async (event: React.FormEvent) => {
        event.preventDefault();
        setErrors({});
        setLimit(null);
        setBusy(true);
        try {
            const answer = await check(form().title, form().author, form().lang);
            if (answer.request) {
                setStage({ kind: 'waiting', request: answer.request });
            } else if (answer.catalog.length > 0) {
                setStage({ kind: 'exists', hits: answer.catalog });
            } else {
                setBusy(false);
                await create();
                return;
            }
        } catch (error) {
            refused(error);
        }
        setBusy(false);
    };

    const join = async (request: PublicRequest) => {
        setBusy(true);
        try {
            const { link: shop, comment: note } = form();
            await vote(request.id, { link: shop, comment: note });
            finish('requests.form.joined');
        } catch (error) {
            refused(error);
        } finally {
            setBusy(false);
        }
    };

    const errorOf = (field: string) =>
        errors[field]
            ? t(`requests.form.field.${errors[field]}`, {
                  defaultValue: t('requests.form.field.invalid'),
              })
            : undefined;
    const described = (field: string, hint?: boolean) =>
        errors[field] || hint ? `${id}-${field}-hint` : undefined;

    const optional = (label: string) => (
        <>
            {label} <span className="text-muted-foreground">{t('requests.form.optional')}</span>
        </>
    );

    const limitLine = (() => {
        if (atOpenLimit) {
            return (
                <p role="alert" className="m-0 text-sm">
                    {t('requests.form.openLimit', { limit: summary?.open_limit ?? 10 })}{' '}
                    <Link to={MY_REQUESTS_PATH} onClick={() => onOpenChange(false)}>
                        {t('requests.form.openLimitLink')}
                    </Link>
                </p>
            );
        }
        if (limit?.kind === 'daily') {
            return (
                <p role="alert" className="m-0 text-sm">
                    {limit.when
                        ? t('requests.form.dailyLimit', { when: limit.when })
                        : t('requests.form.dailyLimitSoon')}
                </p>
            );
        }
        return null;
    })();

    const cancel = (
        <Button variant="outline" onClick={() => onOpenChange(false)}>
            {t('requests.cancel')}
        </Button>
    );

    const primary = (() => {
        switch (stage.kind) {
            case 'waiting':
                return (
                    <Button disabled={busy} onClick={() => void join(stage.request)}>
                        {t('requests.vote')}
                    </Button>
                );
            case 'exists':
                return (
                    <Button
                        variant="outline"
                        disabled={busy || atOpenLimit}
                        onClick={() => void create(stage.hits.map((hit) => hit.book_id))}
                    >
                        {t('requests.exists.sendAnyway')}
                    </Button>
                );
            default:
                return (
                    <Button type="submit" form={formId} disabled={busy || atOpenLimit}>
                        {t('requests.form.send')}
                    </Button>
                );
        }
    })();

    return (
        <ResponsiveSheet
            open={open}
            onOpenChange={onOpenChange}
            title={t('requests.sheet.title')}
            description={stage.kind === 'form' ? t('requests.sheet.intro') : ''}
            closeLabel={t('requests.close')}
            dialogClassName="sm:max-w-lg"
            data-testid="request-sheet"
            primary={primary}
            secondary={cancel}
        >
            {stage.kind === 'form' && (
                <form id={formId} onSubmit={submit} noValidate className="flex flex-col gap-4">
                    <Field
                        id={`${id}-title`}
                        label={t('requests.form.title')}
                        error={errorOf('title')}
                        hint={prefilled ? t('requests.form.fromSearch') : undefined}
                    >
                        <Input
                            id={`${id}-title`}
                            value={title}
                            aria-invalid={errors.title ? true : undefined}
                            aria-describedby={described('title', Boolean(prefilled))}
                            onChange={(event) => setTitle(event.target.value)}
                        />
                    </Field>
                    <Field
                        id={`${id}-author`}
                        label={t('requests.form.author')}
                        error={errorOf('author')}
                    >
                        <Input
                            id={`${id}-author`}
                            value={author}
                            aria-invalid={errors.author ? true : undefined}
                            aria-describedby={described('author')}
                            onChange={(event) => setAuthor(event.target.value)}
                        />
                    </Field>
                    <Field
                        id={`${id}-lang`}
                        label={t('requests.form.lang')}
                        error={errorOf('lang')}
                    >
                        <Select value={lang} onValueChange={setLang}>
                            <SelectTrigger
                                id={`${id}-lang`}
                                aria-label={t('requests.form.lang')}
                                aria-invalid={errors.lang ? true : undefined}
                                aria-describedby={described('lang')}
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
                        id={`${id}-link`}
                        label={optional(t('requests.form.link'))}
                        error={errorOf('link')}
                    >
                        <Input
                            id={`${id}-link`}
                            value={link}
                            inputMode="url"
                            aria-invalid={errors.link ? true : undefined}
                            aria-describedby={described('link')}
                            onChange={(event) => setLink(event.target.value)}
                        />
                    </Field>
                    <Field
                        id={`${id}-comment`}
                        label={optional(t('requests.form.comment'))}
                        error={errorOf('comment')}
                    >
                        <Textarea
                            id={`${id}-comment`}
                            value={comment}
                            aria-invalid={errors.comment ? true : undefined}
                            aria-describedby={described('comment')}
                            onChange={(event) => setComment(event.target.value)}
                        />
                    </Field>
                    {summary && !atOpenLimit && (
                        <p className="m-0 text-xs text-muted-foreground">
                            {t('requests.form.openCount', {
                                count: summary.open_own,
                                limit: summary.open_limit,
                            })}
                        </p>
                    )}
                    {limitLine}
                </form>
            )}

            {stage.kind === 'waiting' && (
                <div className="flex flex-col gap-3">
                    <div className="flex flex-col gap-3 rounded-lg border border-border p-4">
                        <div className="flex items-start gap-3">
                            <Users aria-hidden="true" className="mt-0.5 size-5 shrink-0" />
                            <div>
                                <h3 className="m-0 mb-1 text-base leading-[22px] font-semibold">
                                    {t('requests.waiting.title', { count: stage.request.voters })}
                                </h3>
                                <p className="m-0 text-sm leading-5 text-muted-foreground">
                                    {t('requests.waiting.text')}
                                </p>
                            </div>
                        </div>
                        <div className="flex flex-col gap-1.5 border-t border-border pt-3">
                            <b className="text-base break-words">{stage.request.title}</b>
                            <span className="text-sm break-words">
                                {authorOrNone(t, stage.request.author)}
                            </span>
                            <Badge
                                variant="secondary"
                                className="mt-1 h-6 self-start px-2.5 text-[13px] font-normal"
                            >
                                {statusLabel(t, stage.request.status)}
                            </Badge>
                        </div>
                    </div>
                    <p className="m-0 text-sm leading-5">{t('requests.waiting.note')}</p>
                </div>
            )}

            {stage.kind === 'exists' && (
                <div className="flex flex-col gap-3">
                    <div className="flex flex-col gap-1.5 text-sm">
                        <span className="text-muted-foreground">{t('requests.exists.asking')}</span>
                        <b className="text-base break-words">{form().title}</b>
                        {form().author && <span className="break-words">{form().author}</span>}
                    </div>
                    <div className="flex flex-col gap-3 rounded-lg border border-border p-4">
                        <h3 className="m-0 text-base leading-[22px] font-semibold">
                            {t('requests.exists.title')}
                        </h3>
                        <ul className="m-0 flex list-none flex-col gap-3 p-0">
                            {stage.hits.map((hit) => (
                                <li key={hit.book_id} className="flex flex-col gap-1 text-sm">
                                    <b className="text-[15px] leading-5 break-words">{hit.title}</b>
                                    {hit.authors && (
                                        <span className="break-words">{hit.authors}</span>
                                    )}
                                    <span className="text-[13px] text-muted-foreground">
                                        {t('requests.exists.added', { date: day(hit.added, true) })}
                                    </span>
                                    {/* A link, so the book's page can be
                                        opened beside the sheet as well; taken
                                        here, the sheet closes on the way. */}
                                    <Button size="sm" className="mt-1 self-start" asChild>
                                        <Link
                                            to={bookPath(hit.book_id)}
                                            onClick={() => onOpenChange(false)}
                                        >
                                            <BookOpen aria-hidden="true" />
                                            {t('requests.open')}
                                        </Link>
                                    </Button>
                                </li>
                            ))}
                        </ul>
                    </div>
                    <p className="m-0 text-sm leading-5">{t('requests.exists.hint')}</p>
                    {limitLine}
                </div>
            )}
        </ResponsiveSheet>
    );
};

export default RequestSheet;
