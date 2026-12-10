import React, { useEffect, useState } from 'react';
import { Link, Navigate } from 'react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { BookOpen, ShoppingCart } from 'lucide-react';

import { Button } from '@/shared/ui/button';
import { useAuth } from '@/context/AuthContext';
import { isApiError } from '@/api/errors';
import {
    OPEN_STATUSES,
    getRequest,
    listMine,
    markMineSeen,
    unvote,
    getSummary,
    type MinePage,
    type OwnRequest,
} from '@/api/requests';
import BookPreviewDialog from '@/features/catalogue/BookPreviewDialog';
import RequestSheet from '@/features/requests/RequestSheet';
import RequestStatusChip from '@/features/requests/RequestStatusChip';
import OwnPagesHeader, { MY_REQUESTS_PATH } from '@/features/requests/OwnPagesHeader';
import { authorOrNone, day } from '@/features/requests/requestText';
import {
    refreshRequestsAccess,
    useRequestsAvailable,
} from '@/features/requests/useRequestsAvailable';
import { ago } from '@/features/uploads/uploadText';
import { CONTENT_COLUMN } from '@/shared/layout/breakpoints';
import { cn } from '@/shared/lib/utils';

type Load = 'loading' | 'ready' | 'error' | 'closed';

/** The anchor of a row, so a merged request can point at the one it joined. */
const anchor = (id: string) => `request-${id}`;

/**
 * MergedLine says which request this one was folded into. The target is
 * usually in the same list, since the reader's vote moved with it; when it is
 * not, its title is asked for.
 */
const MergedLine: React.FC<{ into: string; rows: OwnRequest[] }> = ({ into, rows }) => {
    const { t } = useTranslation();
    const here = rows.find((row) => row.id === into);
    const [title, setTitle] = useState<string | null>(null);

    useEffect(() => {
        if (here) return;
        let live = true;
        getRequest(into).then(
            (target) => live && setTitle(target.title),
            () => undefined,
        );
        return () => {
            live = false;
        };
    }, [into, here]);

    if (here) {
        return (
            <Link to={`${MY_REQUESTS_PATH}#${anchor(into)}`} className="text-sm">
                {t('requests.mine.mergedInto', { title: here.title })}
            </Link>
        );
    }
    return (
        <span className="text-sm">
            {title !== null
                ? t('requests.mine.mergedInto', { title })
                : t('requests.mine.mergedIntoLink')}
        </span>
    );
};

const MyRequestRow: React.FC<{
    request: OwnRequest;
    rows: OwnRequest[];
    withdrawn: boolean;
    onWithdraw: (request: OwnRequest) => void;
    onRead: (request: OwnRequest) => void;
}> = ({ request, rows, withdrawn, onWithdraw, onRead }) => {
    const { t, i18n } = useTranslation();
    const language = i18n?.language ?? 'ru';
    const [busy, setBusy] = useState(false);
    const open = OPEN_STATUSES.has(request.status);
    const others = request.voters - (request.you_wait ? 1 : 0);

    const withdraw = async () => {
        setBusy(true);
        try {
            await unvote(request.id);
            onWithdraw(request);
        } catch {
            toast.error(t('requests.mine.withdrawFailed'));
        } finally {
            setBusy(false);
        }
    };

    const reason =
        request.reason_text?.trim() ||
        (request.reason_class ? t(`requests.reason.${request.reason_class}`) : '');

    return (
        <li
            id={anchor(request.id)}
            className="flex scroll-mt-4 flex-col gap-2 rounded-md border border-border bg-card p-4"
        >
            <div className="flex flex-col gap-0.5">
                <h3 className="m-0 text-base leading-snug font-semibold break-words">
                    {request.title}
                </h3>
                <span className="text-sm break-words">{authorOrNone(t, request.author)}</span>
            </div>

            {withdrawn ? (
                <p className="m-0 text-sm text-muted-foreground">{t('requests.mine.withdrawn')}</p>
            ) : (
                <>
                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                            <RequestStatusChip status={request.status} />
                            {(request.status === 'waiting' || request.status === 'claimed') &&
                                others > 0 && (
                                    <span className="text-[13px] text-muted-foreground">
                                        {t('requests.mine.others', { count: others })}
                                    </span>
                                )}
                            {request.status === 'bought' && (
                                <span className="text-[13px] text-muted-foreground">
                                    {ago(request.status_changed_at, language)}
                                </span>
                            )}
                        </div>
                        {request.status === 'appeared' && request.book_id && (
                            <Button size="sm" onClick={() => onRead(request)}>
                                <BookOpen aria-hidden="true" />
                                {t('requests.read')}
                            </Button>
                        )}
                    </div>

                    {reason && (
                        <p className="m-0 text-sm leading-5 break-words">
                            <span className="text-muted-foreground">
                                {t('requests.mine.answer')}
                            </span>{' '}
                            {reason}
                        </p>
                    )}
                    {request.status === 'merged' && request.merged_into && (
                        <MergedLine into={request.merged_into} rows={rows} />
                    )}

                    {open && (
                        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-[13px]">
                            <span className="text-muted-foreground">
                                {request.filed_by_you
                                    ? t('requests.mine.filedOn', {
                                          date: day(request.voted_at, true),
                                      })
                                    : t('requests.mine.joinedOn', {
                                          date: day(request.voted_at, true),
                                      })}
                            </span>
                            <Button
                                variant="link"
                                className="h-auto p-0 text-[13px]"
                                disabled={busy}
                                onClick={() => void withdraw()}
                            >
                                {t('requests.mine.withdraw')}
                            </Button>
                        </div>
                    )}
                </>
            )}
        </li>
    );
};

/**
 * MyRequestsTab is the reader's own requests (mockup s7), the first tab of
 * «Заявки и загрузки»: how many are open of the limit, each request's step in
 * the design's words, the moderator's answer where there is one, and the way
 * to stop waiting. Opening it marks what changed as seen.
 */
const MyRequestsTab: React.FC = () => {
    const { t } = useTranslation();
    const { user } = useAuth();
    const access = useRequestsAvailable();
    const moderator = Boolean(user?.is_moderator || user?.is_superuser);

    const [page, setPage] = useState<MinePage | null>(null);
    const [load, setLoad] = useState<Load>('loading');
    const [refresh, setRefresh] = useState(0);
    const [withdrawn, setWithdrawn] = useState<ReadonlySet<string>>(new Set());
    const [asking, setAsking] = useState(0);
    const [reading, setReading] = useState<OwnRequest | null>(null);

    useEffect(() => {
        const controller = new AbortController();
        listMine(controller.signal).then(
            (answer) => {
                if (controller.signal.aborted) return;
                setPage(answer);
                setWithdrawn(new Set());
                setLoad('ready');
                markMineSeen().then(
                    () => refreshRequestsAccess(moderator),
                    () => undefined,
                );
            },
            (error: unknown) => {
                if (controller.signal.aborted) return;
                setLoad(isApiError(error) && error.isNotFound ? 'closed' : 'error');
            },
        );
        return () => controller.abort();
    }, [refresh, moderator]);

    if ((access.known && !access.available) || load === 'closed') {
        return <Navigate to="/404" replace />;
    }

    const reload = () => {
        setLoad('loading');
        setRefresh((n) => n + 1);
    };

    const onWithdraw = (request: OwnRequest) => {
        setWithdrawn((held) => new Set(held).add(request.id));
        // The open count is of the reader's own filed requests still open: a
        // withdrawal frees a slot only when it closed one of them, which the
        // server knows and this page does not. Ask it again.
        getSummary().then(
            (next) =>
                setPage(
                    (held) =>
                        held && { ...held, open_own: next.open_own, open_limit: next.open_limit },
                ),
            () => undefined,
        );
        refreshRequestsAccess(moderator);
    };

    const rows = page?.items ?? [];

    return (
        // The site's content column, so the page lines up with the section row.
        <div className="p-4">
            <div className={cn(CONTENT_COLUMN, 'flex flex-col gap-4')}>
                <OwnPagesHeader />
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <span className="text-sm text-muted-foreground">
                        {page &&
                            t('requests.mine.openCount', {
                                count: page.open_own,
                                limit: page.open_limit,
                            })}
                    </span>
                    <Button variant="outline" size="sm" onClick={() => setAsking((n) => n + 1)}>
                        <ShoppingCart aria-hidden="true" />
                        {t('requests.mine.new')}
                    </Button>
                </div>

                {load === 'error' && (
                    <div className="flex flex-wrap items-center gap-3 text-sm">
                        <p role="alert" className="m-0 text-destructive">
                            {t('requests.loadError')}
                        </p>
                        <Button variant="outline" size="sm" onClick={reload}>
                            {t('requests.retry')}
                        </Button>
                    </div>
                )}
                {load === 'loading' && (
                    <p className="m-0 text-sm text-muted-foreground">{t('loading')}</p>
                )}
                {load === 'ready' && rows.length === 0 && (
                    <p className="m-0 py-4 text-sm text-muted-foreground">
                        {t('requests.mine.empty')}
                    </p>
                )}

                {rows.length > 0 && (
                    <ul className="m-0 flex list-none flex-col gap-3 p-0">
                        {rows.map((row) => (
                            <MyRequestRow
                                key={row.id}
                                request={row}
                                rows={rows}
                                withdrawn={withdrawn.has(row.id)}
                                onWithdraw={onWithdraw}
                                onRead={setReading}
                            />
                        ))}
                    </ul>
                )}

                {asking > 0 && (
                    <RequestSheet
                        key={asking}
                        open
                        onOpenChange={(open) => !open && setAsking(0)}
                        onDone={reload}
                    />
                )}
                <BookPreviewDialog
                    open={reading !== null}
                    bookId={reading?.book_id ?? null}
                    onClose={() => setReading(null)}
                />
            </div>
        </div>
    );
};

export default MyRequestsTab;
