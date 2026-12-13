import React, { useEffect, useMemo, useState } from 'react';
import { Link, useParams } from 'react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { BookOpen, Check, ChevronLeft, Download } from 'lucide-react';

import { Button } from '@/shared/ui/button';
import { Textarea } from '@/shared/ui/textarea';
import { cn } from '@/shared/lib/utils';
import { getLanguageInfo, isLanguageSupported } from '@/shared/lib/languageUtils';
import { useAuth } from '@/context/AuthContext';
import { isApiError } from '@/api/errors';
import { uploadPreviewClient } from '@/api/preview';
import type { UploadMeta } from '@/api/uploads';
import {
    decideUpload,
    getModerationUpload,
    originalFileURL,
    type ModerationUpload,
    type UploadReport,
    type Verdict,
} from '@/api/moderation';
import BookPreviewDialog from '@/features/catalogue/BookPreviewDialog';
import { MODERATION_UPLOADS_PATH } from '@/features/moderation/ModerationQueue';
import { MODERATION_REQUESTS_PATH } from '@/features/moderation/RequestQueue';
import {
    StatusChip,
    ago,
    authorsLine,
    catalogBookPath,
    formatSize,
    personName,
} from '@/features/uploads/uploadText';
import { refreshUploadsAccess } from '@/features/uploads/uploadsAccess';
import { POLL_MS } from '@/features/uploads/UploadSheet';

/** The server's cap on a reason, mirrored so the field stops where it would refuse. */
const MAX_REASON = 1000;

/** The catalogue's titles of genre codes, as the server resolved them. */
type GenreTitles = Record<string, string>;

type MetaRow = { key: string; value: (meta: UploadMeta, genres: GenreTitles) => string };

/** The fields a moderator compares, in the order the catalogue card shows them. */
const META_ROWS: MetaRow[] = [
    { key: 'title', value: (m) => m.title ?? '' },
    { key: 'authors', value: (m) => authorsLine(m) },
    { key: 'translators', value: (m) => (m.translators ?? []).map(personName).join(', ') },
    {
        key: 'series',
        value: (m) =>
            m.series ? (m.series_number ? `${m.series}, ${m.series_number}` : m.series) : '',
    },
    {
        key: 'lang',
        value: (m) =>
            m.lang && isLanguageSupported(m.lang) ? getLanguageInfo(m.lang).name : (m.lang ?? ''),
    },
    {
        key: 'genres',
        value: (m, genres) => (m.genres ?? []).map((code) => genres[code] ?? code).join(', '),
    },
    { key: 'work_year', value: (m) => m.work_year ?? '' },
    { key: 'year', value: (m) => m.year ?? '' },
    { key: 'publisher', value: (m) => m.publisher ?? '' },
    { key: 'isbn', value: (m) => m.isbn ?? '' },
];

/** A section of the detail: a plain heading, no eyebrow above it. */
const Section: React.FC<React.PropsWithChildren<{ title: string }>> = ({ title, children }) => (
    <section className="flex flex-col gap-2 border-t border-border pt-4">
        <h3 className="m-0 text-base font-semibold">{title}</h3>
        {children}
    </section>
);

/**
 * MetaTable lays what the file said, what the uploader changed and what the
 * file sent for review says, side by side, one column each, so a changed name stands next to
 * the name it replaced. A version the upload does not have yet is left out,
 * and one that says the same as the one before shares its column, under
 * both names: most uploaders change nothing, and a phone has room for one
 * column of values, not three of the same.
 */
const MetaTable: React.FC<{ upload: ModerationUpload }> = ({ upload }) => {
    const { t } = useTranslation();
    const genres = upload.genre_titles ?? {};
    const versions = [
        { key: 'colExtracted', meta: upload.extracted_meta ?? upload.meta },
        { key: 'colEdited', meta: upload.edited_meta },
        { key: 'colFinal', meta: upload.final_meta },
    ].filter((version): version is { key: string; meta: UploadMeta } => Boolean(version.meta));
    const same = (a: UploadMeta, b: UploadMeta) =>
        META_ROWS.every((row) => row.value(a, genres) === row.value(b, genres));
    const columns: { keys: string[]; meta: UploadMeta }[] = [];
    for (const version of versions) {
        const last = columns[columns.length - 1];
        if (last && same(last.meta, version.meta)) {
            last.keys.push(version.key);
        } else {
            columns.push({ keys: [version.key], meta: version.meta });
        }
    }
    const rows = META_ROWS.filter((row) =>
        columns.some((column) => row.value(column.meta, genres) !== ''),
    );
    if (columns.length === 0) return null;
    const first = columns[0].meta;

    return (
        <div className="-mx-1 overflow-x-auto px-1">
            <table
                className={cn(
                    'w-full border-collapse text-sm',
                    columns.length > 1 && 'min-w-[28rem]',
                )}
            >
                <thead>
                    <tr className="text-left text-xs text-muted-foreground">
                        <th scope="col" className="w-28 py-1.5 pr-3 font-medium">
                            <span className="sr-only">{t('moderation.bookData')}</span>
                        </th>
                        {columns.map((column) => (
                            <th
                                key={column.keys[0]}
                                scope="col"
                                className="py-1.5 pr-3 font-medium"
                            >
                                {column.keys.map((key) => t(`moderation.${key}`)).join(' / ')}
                            </th>
                        ))}
                    </tr>
                </thead>
                <tbody>
                    {rows.map((row) => (
                        <tr key={row.key} className="border-t border-border/70 align-top">
                            <th
                                scope="row"
                                className="py-2 pr-3 text-left font-normal text-muted-foreground"
                            >
                                {t(`moderation.meta.${row.key}`)}
                            </th>
                            {columns.map((column, index) => {
                                const value = row.value(column.meta, genres);
                                // A value that differs from the file's is the
                                // one to look at, so it is the one in weight.
                                const changed = index > 0 && value !== row.value(first, genres);
                                return (
                                    <td
                                        key={column.keys[0]}
                                        className={cn(
                                            'py-2 pr-3 break-words',
                                            changed && 'font-semibold',
                                        )}
                                    >
                                        {value}
                                    </td>
                                );
                            })}
                        </tr>
                    ))}
                </tbody>
            </table>
        </div>
    );
};

/** ReportLines is what the parse removed or warned about, one line each. */
const ReportLines: React.FC<{ report?: UploadReport | null }> = ({ report }) => {
    const { t } = useTranslation();
    const lines: string[] = [];
    if (report?.dropped_images?.length) {
        lines.push(t('moderation.report.droppedImages', { count: report.dropped_images.length }));
    }
    if (report?.dropped_meta?.length) {
        // The fields by the names the table gives them, the server's own where it has none.
        const fields = Array.from(new Set(report.dropped_meta.map((entry) => entry.field))).map(
            (field) => t(`moderation.meta.${field}`, { defaultValue: field }),
        );
        lines.push(t('moderation.report.droppedMeta', { fields: fields.join(', ') }));
    }
    if (report?.missing_words) {
        lines.push(t('moderation.report.missingWords', { count: report.missing_words }));
    }
    for (const warning of report?.warnings ?? []) {
        lines.push(warning);
    }
    if (lines.length === 0) {
        return <p className="text-sm text-muted-foreground">{t('moderation.report.none')}</p>;
    }
    return (
        <ul className="flex list-disc flex-col gap-1 pl-5 text-sm">
            {lines.map((line, index) => (
                <li key={index} className="break-words">
                    {line}
                </li>
            ))}
        </ul>
    );
};

type Load = 'loading' | 'ready' | 'notFound' | 'error';

/**
 * ModerationDetail is one upload as a moderator decides it (mockup s10):
 * the book's data from the file, the uploader's edits and what was
 * published, the parse's report, the similar books, and beside it who
 * uploaded it and the decision. A rejection needs a reason, which the
 * uploader reads in the email; the server re-checks the moderator right on
 * every decision, and one taken by someone else first is shown as it is now.
 */
const ModerationDetail: React.FC = () => {
    const { id = '' } = useParams();
    const { t, i18n } = useTranslation();
    const { user } = useAuth();
    const [upload, setUpload] = useState<ModerationUpload | null>(null);
    const [load, setLoad] = useState<Load>('loading');
    const [reason, setReason] = useState('');
    const [busy, setBusy] = useState<Verdict | null>(null);
    const [reasonError, setReasonError] = useState<string | undefined>();
    const [reading, setReading] = useState(false);
    const client = useMemo(() => uploadPreviewClient(id), [id]);

    const fetchUpload = (signal?: AbortSignal) =>
        getModerationUpload(id, signal).then(
            (answer) => {
                if (signal?.aborted) return;
                setUpload(answer);
                setLoad('ready');
            },
            (error: unknown) => {
                if (signal?.aborted) return;
                setLoad(isApiError(error) && error.isNotFound ? 'notFound' : 'error');
            },
        );

    useEffect(() => {
        // A new id is a new mount (ModerationPage keys the detail by it), so
        // the first state is already «loading».
        const controller = new AbortController();
        void fetchUpload(controller.signal);
        return () => controller.abort();
        // fetchUpload reads only id, which is listed.
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [id]);

    // An approval is published by the coordinator a little later: the page
    // asks again while it is, as the uploader's sheet does while parsing.
    useEffect(() => {
        if (upload?.status !== 'approving') return;
        const controller = new AbortController();
        const timer = setTimeout(() => void fetchUpload(controller.signal), POLL_MS);
        return () => {
            clearTimeout(timer);
            controller.abort();
        };
        // Each answer is a new upload, which schedules the next ask.
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [upload]);

    const decide = async (decision: Verdict) => {
        setBusy(decision);
        setReasonError(undefined);
        try {
            const answer =
                decision === 'reject'
                    ? await decideUpload(id, decision, reason.trim())
                    : await decideUpload(id, decision);
            setUpload(answer);
            setReason('');
            // The queue's count in the tabs, the section row and the profile.
            refreshUploadsAccess();
            toast.success(
                t(
                    decision === 'approve'
                        ? 'moderation.approved'
                        : decision === 'reject'
                          ? 'moderation.rejected'
                          : 'moderation.retried',
                ),
            );
        } catch (error) {
            if (isApiError(error) && error.status === 409) {
                toast.info(t('moderation.conflict'));
                await fetchUpload();
            } else if (isApiError(error) && error.status === 422) {
                setReasonError(t('uploads.field.default'));
            } else {
                toast.error(t('moderation.verdictFailed'));
            }
        } finally {
            setBusy(null);
        }
    };

    const language = i18n?.language ?? 'ru';

    if (load === 'loading') {
        return <p className="text-sm text-muted-foreground">{t('loading')}</p>;
    }
    if (load === 'notFound' || (load === 'error' && !upload)) {
        return (
            <div className="flex flex-col items-start gap-3 text-sm">
                <p role="alert">
                    {t(load === 'notFound' ? 'moderation.notFound' : 'moderation.loadError')}
                </p>
                <BackLink />
            </div>
        );
    }
    if (!upload) return null;

    const title = upload.meta?.title || upload.original_name;
    const authors = authorsLine(upload.meta);
    const canReject = upload.can_reject && reason.trim() !== '';
    const failure = upload.error_class
        ? // A class the page has no words for yet reads as the general failure, never as a code.
          t(`uploads.refused.${upload.error_class}`, { defaultValue: t('uploads.refused.default') })
        : null;

    return (
        <div className="flex flex-col gap-4">
            <BackLink />
            <div className="grid items-start gap-5 min-[1000px]:grid-cols-[minmax(0,1fr)_22rem]">
                <article className="flex min-w-0 flex-col gap-4 rounded-md border border-border bg-card p-4 sm:p-6">
                    <header className="flex flex-col gap-1">
                        {/* The page's own heading is «Модерация»; the book is the next level. */}
                        <h2 className="m-0 text-2xl leading-tight font-semibold break-words">
                            {title}
                        </h2>
                        {authors && <p className="text-base break-words">{authors}</p>}
                        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1">
                            <StatusChip status={upload.status} labelKey="moderation.status" />
                            <span className="text-sm text-muted-foreground">
                                {t('moderation.uploadedAgo', {
                                    ago: ago(upload.created_at, language),
                                })}
                            </span>
                        </div>
                        {failure && (
                            <p className="text-sm text-destructive">
                                {t('moderation.failure', { reason: failure })}
                            </p>
                        )}
                    </header>

                    <Section title={t('moderation.bookData')}>
                        <MetaTable upload={upload} />
                        <p className="text-sm">
                            <span className="text-muted-foreground">{t('moderation.file')}: </span>
                            <span className="break-all">{upload.original_name}</span>
                            {`, ${formatSize(upload.original_size, language)}`}
                        </p>
                        <div className="flex flex-wrap gap-2">
                            {upload.can_read && (
                                <Button
                                    variant="outline"
                                    size="sm"
                                    onClick={() => setReading(true)}
                                >
                                    <BookOpen aria-hidden="true" />
                                    {t('moderation.read')}
                                </Button>
                            )}
                            <Button variant="outline" size="sm" asChild>
                                <a href={originalFileURL(upload.id)} download>
                                    <Download aria-hidden="true" />
                                    {t('moderation.downloadOriginal')}
                                </a>
                            </Button>
                        </div>
                    </Section>

                    <Section title={t('moderation.report')}>
                        <ReportLines report={upload.report} />
                    </Section>

                    <Section title={t('moderation.similar')}>
                        {upload.similar_books.length === 0 ? (
                            <p className="text-sm text-muted-foreground">
                                {t('moderation.similarNone')}
                            </p>
                        ) : (
                            <ul className="flex flex-col gap-1.5 text-sm">
                                {upload.similar_books.map((book) => (
                                    <li key={book.book_id}>
                                        <Link
                                            to={catalogBookPath(book.book_id)}
                                            className="inline-flex min-h-8 items-center break-words"
                                        >
                                            {[book.title, book.authors].filter(Boolean).join(', ')}
                                        </Link>
                                    </li>
                                ))}
                            </ul>
                        )}
                        {upload.other_edition && (
                            <p className="text-sm text-muted-foreground">
                                {t('moderation.otherEdition')}
                            </p>
                        )}
                        {upload.same_file_upload_id && (
                            <Link
                                to={`${MODERATION_UPLOADS_PATH}/${encodeURIComponent(upload.same_file_upload_id)}`}
                                className="self-start text-sm"
                            >
                                {t('moderation.sameFile', { id: upload.same_file_upload_id })}
                            </Link>
                        )}
                    </Section>
                </article>

                <aside className="flex flex-col gap-4 rounded-md border border-border bg-muted/40 p-4">
                    <div className="flex flex-col gap-0.5 text-sm">
                        <span className="text-muted-foreground">{t('moderation.uploader')}</span>
                        <span className="text-base font-semibold break-words">
                            {upload.uploader?.username ?? t('moderation.accountDeleted')}
                        </span>
                    </div>

                    {upload.requests &&
                        (upload.requests.linked || upload.requests.similar.length > 0) && (
                            <div className="flex flex-col gap-1.5 border-t border-border pt-3 text-sm leading-5">
                                {upload.requests.linked && (
                                    <span className="break-words">
                                        {t('moderation.upload.linked', {
                                            title: upload.requests.linked.title,
                                            count: upload.requests.linked.voters,
                                        })}
                                    </span>
                                )}
                                {upload.requests.similar.map((request) => (
                                    <Link
                                        key={request.id}
                                        to={`${MODERATION_REQUESTS_PATH}#request-${encodeURIComponent(request.id)}`}
                                        className="break-words"
                                    >
                                        {t('moderation.upload.similar', {
                                            title: request.title,
                                            count: request.voters,
                                        })}
                                    </Link>
                                ))}
                            </div>
                        )}

                    {upload.decided_by_name && upload.decided_at && (
                        <div className="flex flex-col gap-1 border-t border-border pt-3 text-sm">
                            <span>
                                {t('moderation.decided', {
                                    name: upload.decided_by_name,
                                    when: ago(upload.decided_at, language),
                                })}
                            </span>
                            {upload.decision_reason && (
                                <span className="break-words">
                                    {t('moderation.decisionReason', {
                                        reason: upload.decision_reason,
                                    })}
                                </span>
                            )}
                        </div>
                    )}

                    {upload.catalog_book_id !== null && (
                        <Link
                            to={catalogBookPath(upload.catalog_book_id)}
                            className="inline-flex min-h-8 items-center self-start text-sm"
                        >
                            {t('moderation.catalogBook')}
                        </Link>
                    )}

                    {upload.can_approve && (
                        <div className="border-t border-border pt-3">
                            <Button
                                className="w-full"
                                disabled={busy !== null}
                                onClick={() => decide('approve')}
                            >
                                <Check aria-hidden="true" />
                                {t('moderation.approve')}
                            </Button>
                        </div>
                    )}

                    {upload.can_retry && (
                        <div className="border-t border-border pt-3">
                            <Button
                                className="w-full"
                                disabled={busy !== null}
                                onClick={() => decide('retry')}
                            >
                                {t('moderation.retry')}
                            </Button>
                        </div>
                    )}

                    {upload.can_reject && (
                        <div className="flex flex-col gap-2 border-t border-border pt-3">
                            <label
                                htmlFor="moderation-reason"
                                className="text-xs text-muted-foreground"
                            >
                                {t('moderation.reason')}
                            </label>
                            <Textarea
                                id="moderation-reason"
                                value={reason}
                                maxLength={MAX_REASON}
                                aria-describedby="moderation-reason-hint"
                                aria-invalid={reasonError ? true : undefined}
                                onChange={(event) => setReason(event.target.value)}
                            />
                            <p
                                id="moderation-reason-hint"
                                role={reasonError ? 'alert' : undefined}
                                className={cn(
                                    'text-xs',
                                    reasonError ? 'text-destructive' : 'text-muted-foreground',
                                )}
                            >
                                {reasonError ?? t('moderation.reasonHint')}
                            </p>
                            <Button
                                variant="outline"
                                className="w-full text-destructive hover:text-destructive"
                                disabled={!canReject || busy !== null}
                                onClick={() => decide('reject')}
                            >
                                {t('moderation.reject')}
                            </Button>
                        </div>
                    )}

                    {(upload.can_approve || upload.can_reject || upload.can_retry) &&
                        user?.username && (
                            <p className="text-xs text-muted-foreground">
                                {t('moderation.signature', { name: user.username })}
                            </p>
                        )}
                </aside>
            </div>

            <BookPreviewDialog
                open={reading}
                bookId={reading ? upload.id : null}
                bookLang={upload.meta?.lang}
                client={client}
                onClose={() => setReading(false)}
            />
        </div>
    );
};

const BackLink: React.FC = () => {
    const { t } = useTranslation();
    return (
        <Link
            to={MODERATION_UPLOADS_PATH}
            className="inline-flex min-h-8 items-center gap-1 self-start text-sm"
        >
            <ChevronLeft aria-hidden="true" className="size-4" />
            {t('moderation.back')}
        </Link>
    );
};

export default ModerationDetail;
