import React, { useEffect, useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import { useTranslation } from 'react-i18next';

import { Button } from '@/shared/ui/button';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/shared/ui/select';
import {
    MODERATION_FILTERS,
    listModerationUploads,
    type ModerationStatus,
    type ModerationUpload,
} from '@/api/moderation';
import { ago, authorsLine } from '@/features/uploads/uploadText';
import { notePending } from '@/features/uploads/uploadsAccess';
import { useAuth } from '@/context/AuthContext';

/** The queue's address keeps its filter, so Back from an upload returns to it. */
export const MODERATION_UPLOADS_PATH = '/moderation/uploads';
const STATUS_PARAM = 'status';

function statusFrom(params: URLSearchParams): ModerationStatus {
    const asked = params.get(STATUS_PARAM) as ModerationStatus | null;
    return asked && MODERATION_FILTERS.includes(asked) ? asked : 'pending';
}

type Load = 'loading' | 'ready' | 'error';

/**
 * ModerationQueue is the uploads waiting for moderators, by status: the
 * pending ones unless the filter asks for another. Each row names the book,
 * its authors, who uploaded it and how long ago, and opens the upload. No
 * bulk actions and no statistics: each upload is decided on its own page.
 *
 * Everything shown comes from the uploader's file or their edits, so it is
 * written as text by React and never as markup.
 */
const ModerationQueue: React.FC = () => {
    const { t, i18n } = useTranslation();
    const [params, setParams] = useSearchParams();
    const status = statusFrom(params);
    const account = useAuth().user?.username ?? '';

    const [rows, setRows] = useState<ModerationUpload[]>([]);
    const [page, setPage] = useState(1);
    const [hasMore, setHasMore] = useState(false);
    const [load, setLoad] = useState<Load>('loading');
    const [attempt, setAttempt] = useState(0);

    useEffect(() => {
        const controller = new AbortController();
        listModerationUploads(status, page, controller.signal).then(
            (answer) => {
                if (controller.signal.aborted) return;
                setRows((shown) => (page === 1 ? answer.uploads : [...shown, ...answer.uploads]));
                setHasMore(answer.has_more);
                setLoad('ready');
                if (status === 'pending' && page === 1 && account) {
                    notePending(account, answer.uploads.length, answer.has_more);
                }
            },
            () => {
                if (!controller.signal.aborted) setLoad('error');
            },
        );
        return () => controller.abort();
    }, [status, page, attempt, account]);

    // Each ask says it is loading where it is made, not in the effect.
    const choose = (next: string) => {
        setRows([]);
        setPage(1);
        setLoad('loading');
        setParams(next === 'pending' ? {} : { [STATUS_PARAM]: next }, { replace: true });
    };

    const language = i18n?.language ?? 'ru';

    return (
        <div className="flex flex-col gap-3">
            <Select value={status} onValueChange={choose}>
                <SelectTrigger aria-label={t('moderation.filter')} className="w-full sm:w-64">
                    <SelectValue />
                </SelectTrigger>
                <SelectContent>
                    {MODERATION_FILTERS.map((value) => (
                        <SelectItem key={value} value={value}>
                            {t(`moderation.status.${value}`)}
                        </SelectItem>
                    ))}
                </SelectContent>
            </Select>

            {load === 'error' && (
                <div className="flex flex-wrap items-center gap-3 text-sm">
                    <p role="alert" className="text-destructive">
                        {t('moderation.loadError')}
                    </p>
                    <Button
                        variant="outline"
                        size="sm"
                        onClick={() => {
                            setLoad('loading');
                            setAttempt((n) => n + 1);
                        }}
                    >
                        {t('uploads.retry')}
                    </Button>
                </div>
            )}

            {load === 'ready' && rows.length === 0 && (
                <p role="status" className="py-6 text-sm text-muted-foreground">
                    {t(status === 'pending' ? 'moderation.emptyPending' : 'moderation.empty')}
                </p>
            )}

            {rows.length > 0 && (
                <ul className="flex flex-col divide-y divide-border rounded-md border border-border bg-card">
                    {rows.map((row) => {
                        const authors = authorsLine(row.meta);
                        return (
                            <li key={row.id}>
                                <Link
                                    to={`${MODERATION_UPLOADS_PATH}/${encodeURIComponent(row.id)}`}
                                    className="flex min-h-14 flex-col gap-0.5 px-4 py-3 text-foreground no-underline outline-none hover:bg-accent focus-visible:ring-[3px] focus-visible:ring-focus"
                                >
                                    <span className="font-medium break-words">
                                        {row.meta?.title || row.original_name}
                                    </span>
                                    {authors && (
                                        <span className="text-sm break-words">{authors}</span>
                                    )}
                                    <span className="flex flex-wrap gap-x-3 text-[13px] text-muted-foreground">
                                        <span>
                                            {row.uploader
                                                ? t('moderation.uploadedBy', {
                                                      name: row.uploader.username,
                                                  })
                                                : t('moderation.accountDeleted')}
                                        </span>
                                        <span>{ago(row.created_at, language)}</span>
                                    </span>
                                </Link>
                            </li>
                        );
                    })}
                </ul>
            )}

            {load === 'loading' && <p className="text-sm text-muted-foreground">{t('loading')}</p>}

            {load === 'ready' && hasMore && (
                <Button
                    variant="outline"
                    className="self-start"
                    onClick={() => {
                        setLoad('loading');
                        setPage((n) => n + 1);
                    }}
                >
                    {t('uploads.more')}
                </Button>
            )}
        </div>
    );
};

export default ModerationQueue;
