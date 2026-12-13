import React, { useEffect, useMemo, useState } from 'react';
import { Link, Navigate } from 'react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { BookOpen, Download, Upload } from 'lucide-react';

import OwnPagesHeader from '@/features/requests/OwnPagesHeader';
import ResponsiveSheet from '@/shared/components/ResponsiveSheet';
import ListSheet, { LIST_SHEET_ROW_CLASS } from '@/shared/components/ListSheet';
import { Button } from '@/shared/ui/button';
import {
    DropdownMenu,
    DropdownMenuContent,
    DropdownMenuItem,
    DropdownMenuTrigger,
} from '@/shared/ui/dropdown-menu';
import { useMediaQuery } from '@/shared/hooks/useMediaQuery';
import { CONTENT_COLUMN, PHONE_QUERY } from '@/shared/layout/breakpoints';
import { downloadViaIframe } from '@/shared/lib/downloadViaIframe';
import { useAuth } from '@/context/AuthContext';
import { isApiError } from '@/api/errors';
import { uploadPreviewClient } from '@/api/preview';
import {
    getUpload,
    listUploads,
    sendUploadToKindle,
    uploadFileURL,
    withdrawUpload,
    type OwnUpload,
    type UploadFormat,
} from '@/api/uploads';
import BookPreviewDialog from '@/features/catalogue/BookPreviewDialog';
import UploadSheet, { POLL_MS } from '@/features/uploads/UploadSheet';
import {
    closeUploadsAccess,
    markUploadsSeen,
    refreshUploadsAccess,
    useUploadsAccess,
} from '@/features/uploads/uploadsAccess';
import { StatusChip, authorsLine, catalogBookPath } from '@/features/uploads/uploadText';
import { cn } from '@/shared/lib/utils';

export const UPLOADS_PATH = '/uploads';

/** The statuses an upload can be read and downloaded in, whatever else is true. */
const READABLE = new Set(['draft', 'pending', 'approved']);
const WORKING = new Set(['processing', 'sending']);
const FORMATS: UploadFormat[] = ['fb2', 'epub', 'mobi'];

type Load = 'loading' | 'ready' | 'error' | 'closed';

/**
 * DownloadChoice is the formats an upload can be had in, and the Kindle
 * send when the reader has an address: a list sheet on a phone and a menu
 * on a desktop, as a catalogue book's download is.
 */
const DownloadChoice: React.FC<{ upload: OwnUpload; title: string }> = ({ upload, title }) => {
    const { t } = useTranslation();
    const { user } = useAuth();
    const isPhone = useMediaQuery(PHONE_QUERY);
    const [open, setOpen] = useState(false);
    const kindle = Boolean(user?.kindle_email);

    const download = (format: UploadFormat) => {
        setOpen(false);
        void downloadViaIframe(uploadFileURL(upload.id, format), () =>
            toast.error(t('uploads.refused.default')),
        );
    };
    const toKindle = async () => {
        setOpen(false);
        try {
            await sendUploadToKindle(upload.id);
            toast.success(t('sendToKindle.sent'), { description: t('sendToKindle.sentHint') });
        } catch (error) {
            const code = isApiError(error)
                ? (error.body as { error?: string } | undefined)?.error
                : undefined;
            const key = `sendToKindle.error.${code ?? 'send_failed'}`;
            toast.error(t(key, { defaultValue: t('sendToKindle.error.send_failed') }));
        }
    };

    const trigger = (
        <Button variant="outline" size="sm" onClick={isPhone ? () => setOpen(true) : undefined}>
            <Download aria-hidden="true" />
            {t('uploads.download')}
        </Button>
    );

    if (isPhone) {
        return (
            <>
                {trigger}
                <ListSheet
                    open={open}
                    onOpenChange={setOpen}
                    title={t('uploads.download')}
                    description={title}
                >
                    {FORMATS.map((format) => (
                        <button
                            key={format}
                            type="button"
                            className={LIST_SHEET_ROW_CLASS}
                            onClick={() => download(format)}
                        >
                            {format.toUpperCase()}
                        </button>
                    ))}
                    {kindle && (
                        <button
                            type="button"
                            className={LIST_SHEET_ROW_CLASS}
                            onClick={() => void toKindle()}
                        >
                            {t('uploads.sendToKindle')}
                        </button>
                    )}
                </ListSheet>
            </>
        );
    }
    return (
        <DropdownMenu>
            <DropdownMenuTrigger asChild>{trigger}</DropdownMenuTrigger>
            <DropdownMenuContent align="start">
                {FORMATS.map((format) => (
                    <DropdownMenuItem key={format} onSelect={() => download(format)}>
                        {format.toUpperCase()}
                    </DropdownMenuItem>
                ))}
                {kindle && (
                    <DropdownMenuItem onSelect={() => void toKindle()}>
                        {t('uploads.sendToKindle')}
                    </DropdownMenuItem>
                )}
            </DropdownMenuContent>
        </DropdownMenu>
    );
};

type RowProps = {
    upload: OwnUpload;
    onContinue: (upload: OwnUpload) => void;
    onWithdraw: (upload: OwnUpload) => void;
    onRead: (upload: OwnUpload) => void;
};

/** UploadRow is one upload as mockup s8 draws it: the book, its status, what it allows. */
const UploadRow: React.FC<RowProps> = ({ upload, onContinue, onWithdraw, onRead }) => {
    const { t } = useTranslation();
    const title = upload.meta?.title || upload.original_name || t('uploads.untitled');
    const authors = authorsLine(upload.meta);
    const readable = upload.can_read && READABLE.has(upload.status);
    const failure =
        upload.status === 'failed'
            ? t(`uploads.refused.${upload.error_class ?? 'default'}`, {
                  defaultValue: t('uploads.refused.default'),
              })
            : null;

    return (
        <li className="flex flex-col gap-2 rounded-md border border-border bg-card p-4">
            <div className="flex flex-col gap-0.5">
                <h3 className="m-0 text-base leading-snug font-semibold break-words">{title}</h3>
                <span className={authors ? 'text-sm break-words' : 'text-sm text-muted-foreground'}>
                    {authors || t('uploads.authorUnknown')}
                </span>
            </div>
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <StatusChip status={upload.status} labelKey="uploads.status" />
                {upload.status === 'pending' && (
                    <span className="text-[13px] text-muted-foreground">
                        {t('uploads.pendingHint')}
                    </span>
                )}
            </div>
            {upload.status === 'draft' && (
                <p className="m-0 text-sm text-muted-foreground">{t('uploads.draftHint')}</p>
            )}
            {upload.status === 'rejected' && upload.reason && (
                <p className="m-0 text-sm break-words">{upload.reason}</p>
            )}
            {failure && <p className="m-0 text-sm text-destructive">{failure}</p>}

            {(upload.can_edit ||
                readable ||
                upload.can_withdraw ||
                upload.catalog_book_id !== null) && (
                <div className="flex flex-wrap items-center gap-2 pt-1">
                    {upload.can_edit && upload.status === 'draft' && (
                        <Button size="sm" onClick={() => onContinue(upload)}>
                            {t('uploads.continue')}
                        </Button>
                    )}
                    {readable && (
                        <Button
                            variant={upload.status === 'approved' ? 'default' : 'outline'}
                            size="sm"
                            onClick={() => onRead(upload)}
                        >
                            <BookOpen aria-hidden="true" />
                            {t('uploads.read')}
                        </Button>
                    )}
                    {readable && <DownloadChoice upload={upload} title={title} />}
                    {upload.catalog_book_id !== null && (
                        <Link
                            to={catalogBookPath(upload.catalog_book_id)}
                            className="inline-flex min-h-8 items-center text-sm"
                        >
                            {t('uploads.openBook')}
                        </Link>
                    )}
                    {upload.can_withdraw && (
                        <Button
                            variant="link"
                            size="sm"
                            className="px-2 text-destructive"
                            onClick={() => onWithdraw(upload)}
                        >
                            {t('uploads.withdraw')}
                        </Button>
                    )}
                </div>
            )}
        </li>
    );
};

/**
 * UploadsPage is the reader's own uploads (mockup s8), as a tabbed page
 * with one tab, so book requests become the second one later. Each upload
 * says where it is and what can be done with it: continue a draft, read
 * and download what is not withdrawn or refused, take back what is not yet
 * decided. Opening the page clears the «changed» badge in the profile.
 */
const UploadsPage: React.FC = () => {
    const { t } = useTranslation();
    const { user } = useAuth();
    const access = useUploadsAccess();
    const account = user?.username ?? '';

    const [rows, setRows] = useState<OwnUpload[]>([]);
    const [page, setPage] = useState(1);
    const [hasMore, setHasMore] = useState(false);
    const [load, setLoad] = useState<Load>('loading');
    const [refresh, setRefresh] = useState(0);
    const [sheetOpen, setSheetOpen] = useState(false);
    // A new key per opening: the sheet starts over each time.
    const [opening, setOpening] = useState(0);
    const [resume, setResume] = useState<OwnUpload | null>(null);
    const [withdrawing, setWithdrawing] = useState<OwnUpload | null>(null);
    const [busy, setBusy] = useState(false);
    const [reading, setReading] = useState<OwnUpload | null>(null);
    const readingId = reading?.id ?? '';
    const client = useMemo(() => uploadPreviewClient(readingId), [readingId]);

    useEffect(() => {
        const controller = new AbortController();
        listUploads(page, controller.signal).then(
            (answer) => {
                if (controller.signal.aborted) return;
                setRows((shown) => (page === 1 ? answer.uploads : [...shown, ...answer.uploads]));
                setHasMore(answer.has_more);
                setLoad('ready');
                if (account) markUploadsSeen(account, answer.uploads);
            },
            (error: unknown) => {
                if (controller.signal.aborted) return;
                const closed = isApiError(error) && error.isNotFound;
                setLoad(closed ? 'closed' : 'error');
                // The feature's own no: the profile and the section row drop
                // their links too, whatever they were told before.
                if (closed && account) closeUploadsAccess(account);
            },
        );
        return () => controller.abort();
    }, [page, refresh, account]);

    // An upload still being parsed or sent is asked about again, by its id, as
    // the sheet does, and its row is replaced in place. A poll never reads a
    // list page: after «more» that would append the page again and leave the
    // upload on the first page unasked.
    const working = rows
        .filter((row) => WORKING.has(row.status))
        .map((row) => row.id)
        .join(',');
    const [poll, setPoll] = useState(0);
    useEffect(() => {
        if (!working) return;
        const controller = new AbortController();
        const timer = setTimeout(() => {
            const ids = working.split(',');
            void Promise.all(
                ids.map((id) =>
                    getUpload(id, controller.signal).then(
                        (next): OwnUpload | 'gone' | null => next,
                        // A lost intake is gone; any other failure is asked again.
                        (error: unknown) => (isApiError(error) && error.isNotFound ? 'gone' : null),
                    ),
                ),
            ).then((answers) => {
                if (controller.signal.aborted) return;
                const fresh = new Map<string, OwnUpload | 'gone'>();
                answers.forEach((answer, i) => {
                    if (answer) fresh.set(ids[i], answer);
                });
                setRows((shown) =>
                    shown.flatMap((row) => {
                        const next = fresh.get(row.id);
                        if (next === 'gone') return [];
                        return [next ?? row];
                    }),
                );
                const seen = [...fresh.values()].filter(
                    (answer): answer is OwnUpload => answer !== 'gone',
                );
                if (account && seen.length > 0) markUploadsSeen(account, seen);
                setPoll((n) => n + 1);
            });
        }, POLL_MS);
        return () => {
            clearTimeout(timer);
            controller.abort();
        };
    }, [working, poll, account]);

    const reload = () => {
        setPage(1);
        setRefresh((n) => n + 1);
        refreshUploadsAccess();
    };

    const replace = (next: OwnUpload) =>
        setRows((shown) => shown.map((row) => (row.id === next.id ? next : row)));

    const withdraw = async () => {
        if (!withdrawing) return;
        setBusy(true);
        try {
            replace(await withdrawUpload(withdrawing.id));
            toast.success(t('uploads.withdrawn'));
            setWithdrawing(null);
        } catch (error) {
            if (isApiError(error) && error.status === 409) {
                setWithdrawing(null);
                reload();
            }
            toast.error(t('uploads.withdrawFailed'));
        } finally {
            setBusy(false);
        }
    };

    if (access.available === false || load === 'closed') {
        return <Navigate to="/404" replace />;
    }

    return (
        // The site's content column, so the page lines up with the section row.
        <div className="p-4">
            <div className={cn(CONTENT_COLUMN, 'flex flex-col gap-4')}>
                <OwnPagesHeader />
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <span className="text-[13px] text-muted-foreground">
                        {t('uploads.formats')}
                    </span>
                    <Button
                        variant="outline"
                        size="sm"
                        onClick={() => {
                            setResume(null);
                            setOpening((n) => n + 1);
                            setSheetOpen(true);
                        }}
                    >
                        <Upload aria-hidden="true" />
                        {t('uploads.uploadButton')}
                    </Button>
                </div>

                {load === 'error' && (
                    <div className="flex flex-wrap items-center gap-3 text-sm">
                        <p role="alert" className="m-0 text-destructive">
                            {t('uploads.loadError')}
                        </p>
                        <Button variant="outline" size="sm" onClick={reload}>
                            {t('uploads.retry')}
                        </Button>
                    </div>
                )}
                {load === 'ready' && rows.length === 0 && (
                    <p className="m-0 py-4 text-sm text-muted-foreground">{t('uploads.empty')}</p>
                )}

                {rows.length > 0 && (
                    <ul className="m-0 flex list-none flex-col gap-3 p-0">
                        {rows.map((row) => (
                            <UploadRow
                                key={row.id}
                                upload={row}
                                onContinue={(upload) => {
                                    setResume(upload);
                                    setOpening((n) => n + 1);
                                    setSheetOpen(true);
                                }}
                                onWithdraw={setWithdrawing}
                                onRead={setReading}
                            />
                        ))}
                    </ul>
                )}
                {/* Under the rows, where the next page will land. */}
                {load === 'loading' && (
                    <p className="m-0 text-sm text-muted-foreground">{t('loading')}</p>
                )}
                {load === 'ready' && hasMore && (
                    <Button
                        variant="outline"
                        className="self-start"
                        onClick={() => {
                            // Loading first: the button goes until the page lands,
                            // so a second click cannot skip it.
                            setLoad('loading');
                            setPage((n) => n + 1);
                        }}
                    >
                        {t('uploads.more')}
                    </Button>
                )}

                <UploadSheet
                    key={opening}
                    open={sheetOpen}
                    onOpenChange={setSheetOpen}
                    resume={resume}
                    onChanged={reload}
                />

                <ResponsiveSheet
                    open={withdrawing !== null}
                    onOpenChange={(open) => !open && setWithdrawing(null)}
                    title={t('uploads.withdrawTitle')}
                    description={t('uploads.withdrawText')}
                    closeLabel={t('uploads.sheet.close')}
                    dialogClassName="sm:max-w-md"
                    primary={
                        <Button
                            variant="destructive"
                            disabled={busy}
                            onClick={() => void withdraw()}
                        >
                            {t('uploads.withdraw')}
                        </Button>
                    }
                    secondary={
                        <Button variant="outline" onClick={() => setWithdrawing(null)}>
                            {t('uploads.sheet.cancel')}
                        </Button>
                    }
                />

                <BookPreviewDialog
                    open={reading !== null}
                    bookId={reading ? reading.id : null}
                    bookLang={reading?.meta?.lang}
                    client={client}
                    onClose={() => setReading(null)}
                />
            </div>
        </div>
    );
};

export default UploadsPage;
