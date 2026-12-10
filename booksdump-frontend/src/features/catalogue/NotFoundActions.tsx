import React, { useEffect, useState } from 'react';
import { useLocation } from 'react-router';
import { Trans, useTranslation } from 'react-i18next';
import { ShoppingCart, Upload, Users } from 'lucide-react';

import { Button } from '@/shared/ui/button';
import { lookup, type PublicRequest } from '@/api/requests';
import { isSearchPath } from '@/features/catalogue/addresses';
import { useRequestsAvailable } from '@/features/requests/useRequestsAvailable';
import { useUploadsAccess } from '@/features/uploads/uploadsAccess';
import RequestSheet from '@/features/requests/RequestSheet';
import UploadSheet from '@/features/uploads/UploadSheet';
import { FileButton, VoteButton } from '@/features/requests/RequestRow';
import { authorOrNone, waitLine } from '@/features/requests/requestText';

/** How long the words have to stay put before the list of requests is asked. */
const LOOKUP_DELAY_MS = 300;

/** The words of a search of books, from the address; empty anywhere else. */
function useSearchWords(): string {
    const { pathname, search } = useLocation();
    if (!isSearchPath(pathname)) return '';
    const params = new URLSearchParams(search);
    if (params.get('type') === 'authors') return '';
    return (params.get('q') ?? '').trim();
}

/** What each feature lets this reader do, each on its own. */
function useEntryPoints() {
    const requests = useRequestsAvailable();
    const uploads = useUploadsAccess();
    return { canAsk: requests.available, canUpload: uploads.available === true };
}

/**
 * The two sheets the entry points open, mounted only while open and keyed per
 * opening, so each starts empty.
 */
function useSheets(words: string) {
    const [asking, setAsking] = useState(0);
    const [uploading, setUploading] = useState(0);
    const sheets = (
        <>
            {asking > 0 && (
                <RequestSheet
                    key={`ask-${asking}`}
                    open
                    query={words}
                    onOpenChange={(open) => !open && setAsking(0)}
                />
            )}
            {uploading > 0 && (
                <UploadSheet
                    key={`upload-${uploading}`}
                    open
                    onOpenChange={(open) => !open && setUploading(0)}
                    onChanged={() => undefined}
                />
            )}
        </>
    );
    return {
        ask: () => setAsking((n) => n + 1),
        upload: () => setUploading((n) => n + 1),
        sheets,
    };
}

/** A link in a sentence that opens a sheet: a button, since it goes nowhere. */
const InlineAction: React.FC<{ onClick: () => void; children?: React.ReactNode }> = ({
    onClick,
    children,
}) => (
    <Button
        variant="link"
        className="h-auto p-0 align-baseline text-[length:inherit] font-semibold whitespace-normal"
        onClick={onClick}
    >
        {children}
    </Button>
);

/**
 * NotFoundActions is what an empty search offers beyond its own card (mockups
 * s1, s1b): ask the library to buy the book, or upload a file. Each feature
 * stands alone: either may be closed to this reader, and then its half is
 * simply not there. When an open request already matches the words, it is
 * shown instead, with «Я тоже жду».
 */
const NotFoundActions: React.FC = () => {
    const { t } = useTranslation();
    const words = useSearchWords();
    const { canAsk, canUpload } = useEntryPoints();
    const { ask, upload, sheets } = useSheets(words);
    const [hits, setHits] = useState<{ words: string; items: PublicRequest[] } | null>(null);

    useEffect(() => {
        if (!canAsk || !words) return;
        const controller = new AbortController();
        const timer = window.setTimeout(() => {
            lookup(words, controller.signal)
                .then((answer) => setHits({ words, items: answer.items }))
                .catch(() => setHits({ words, items: [] }));
        }, LOOKUP_DELAY_MS);
        return () => {
            window.clearTimeout(timer);
            controller.abort();
        };
    }, [canAsk, words]);

    if (!words || (!canAsk && !canUpload)) return null;

    const matched = canAsk && hits?.words === words ? hits.items : [];
    const replace = (next: PublicRequest) =>
        setHits(
            (held) =>
                held && {
                    ...held,
                    items: held.items.map((item) => (item.id === next.id ? next : item)),
                },
        );

    const line =
        canAsk && canUpload
            ? 'requests.notFound.line'
            : canAsk
              ? 'requests.notFound.lineAsk'
              : 'requests.notFound.lineUpload';

    return (
        <div className="mt-6 border-t border-border pt-5">
            {matched.length > 0 ? (
                <>
                    <ul className="m-0 flex list-none flex-col gap-3 p-0">
                        {matched.map((request) => (
                            <li key={request.id}>
                                <div
                                    role="group"
                                    aria-label={t('requests.notFound.asked')}
                                    className="flex flex-col gap-2 rounded-lg border border-border p-3.5 text-left"
                                >
                                    <span className="text-[13px] text-muted-foreground">
                                        {t('requests.notFound.asked')}
                                    </span>
                                    <b className="text-base leading-[21px] break-words">
                                        {request.title}
                                    </b>
                                    <span className="-mt-1 text-sm break-words">
                                        {authorOrNone(t, request.author)}
                                    </span>
                                    <span className="flex items-center gap-1.5 text-sm">
                                        <Users aria-hidden="true" className="size-4 shrink-0" />
                                        {waitLine(t, request)}
                                    </span>
                                    <div className="mt-0.5 flex flex-wrap gap-2">
                                        <VoteButton request={request} onChange={replace} />
                                        {canUpload && <FileButton request={request} />}
                                    </div>
                                </div>
                            </li>
                        ))}
                    </ul>
                    <p className="mt-3.5 mb-0 text-sm leading-5">
                        <Trans
                            i18nKey={
                                canUpload
                                    ? 'requests.notFound.notThisBoth'
                                    : 'requests.notFound.notThisAsk'
                            }
                            components={{
                                ask: <InlineAction onClick={ask} />,
                                upload: <InlineAction onClick={upload} />,
                            }}
                        />
                    </p>
                </>
            ) : (
                <>
                    <p className="mt-0 mb-3.5 text-sm leading-5">{t(line)}</p>
                    <div className="mx-auto flex max-w-sm flex-col gap-2">
                        {canAsk && (
                            <Button variant="outline" className="w-full" onClick={ask}>
                                <ShoppingCart aria-hidden="true" />
                                {t('requests.notFound.ask')}
                            </Button>
                        )}
                        {canUpload && (
                            <Button variant="outline" className="w-full" onClick={upload}>
                                <Upload aria-hidden="true" />
                                {t('requests.notFound.upload')}
                            </Button>
                        )}
                    </div>
                </>
            )}
            {sheets}
        </div>
    );
};

/**
 * SearchTail stands under the last page of a search (mockup s2), for the
 * reader who did not find the book among the results. Never in favourites or
 * a collection, and with nothing open to this reader, not at all.
 */
export const SearchTail: React.FC<{ page: number; totalPages: number }> = ({
    page,
    totalPages,
}) => {
    const { t } = useTranslation();
    const words = useSearchWords();
    const { canAsk, canUpload } = useEntryPoints();
    const { ask, upload, sheets } = useSheets(words);

    if (!words || page < totalPages || (!canAsk && !canUpload)) return null;

    const key =
        canAsk && canUpload
            ? 'requests.tail.both'
            : canAsk
              ? 'requests.tail.ask'
              : 'requests.tail.upload';

    return (
        <section className="px-3 pt-6 pb-2 text-center">
            <h2 className="mt-0 mb-1.5 text-base leading-[22px] font-semibold">
                {t('requests.tail.title')}
            </h2>
            <p className="m-0 text-[15px] leading-[22px]">
                <Trans
                    i18nKey={key}
                    components={{
                        ask: <InlineAction onClick={ask} />,
                        upload: <InlineAction onClick={upload} />,
                    }}
                />
            </p>
            {sheets}
        </section>
    );
};

export default NotFoundActions;
