import React, { useEffect, useState } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import { useTranslation } from 'react-i18next';
import { ShoppingCart } from 'lucide-react';

import { Button } from '@/shared/ui/button';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/shared/ui/tabs';
import { useAuth } from '@/context/AuthContext';
import { isApiError } from '@/api/errors';
import { listRequests, REQUEST_TABS, type PublicRequest, type RequestTab } from '@/api/requests';
import RequestRow from '@/features/requests/RequestRow';
import RequestSheet from '@/features/requests/RequestSheet';
import { useModeratorItems } from '@/features/moderation/RequestActions';
import {
    refreshRequestsAccess,
    useRequestsAvailable,
} from '@/features/requests/useRequestsAvailable';
import { CONTENT_COLUMN } from '@/shared/layout/breakpoints';
import { cn } from '@/shared/lib/utils';

export const REQUESTS_PATH = '/requests';

type Load = 'loading' | 'ready' | 'error' | 'closed';

const asTab = (value: string | null): RequestTab =>
    REQUEST_TABS.includes(value as RequestTab) ? (value as RequestTab) : 'waiting';

/** One row, with a moderator's own items in its menu when the reader is one. */
const Row: React.FC<{
    request: PublicRequest;
    canUpload: boolean;
    onChange: (next: PublicRequest) => void;
    onGone: (id: string) => void;
    onDecided: () => void;
}> = ({ request, canUpload, onChange, onGone, onDecided }) => {
    const { items, forms } = useModeratorItems(request, onDecided);
    return (
        <>
            <RequestRow
                request={request}
                canUpload={canUpload}
                onChange={onChange}
                onGone={onGone}
                moderatorItems={items}
            />
            {forms}
        </>
    );
};

/**
 * RequestsPage is «Мам, купи» (mockups s11, s12): what readers ask the
 * library to buy, in three tabs — the requests waiting, most wanted first;
 * those being bought; and those whose book appeared in the last month, with
 * where it came from. The tab lives in the address (?tab=), so a link and a
 * reload keep it.
 */
const RequestsPage: React.FC = () => {
    const { t } = useTranslation();
    const { user } = useAuth();
    const access = useRequestsAvailable();
    const [params, setParams] = useSearchParams();
    const tab = asTab(params.get('tab'));
    const moderator = Boolean(user?.is_moderator || user?.is_superuser);

    const [rows, setRows] = useState<PublicRequest[]>([]);
    const [counts, setCounts] = useState<Record<RequestTab, number> | null>(null);
    const [page, setPage] = useState(1);
    const [load, setLoad] = useState<Load>('loading');
    const [refresh, setRefresh] = useState(0);
    const [asking, setAsking] = useState(false);
    // A new sheet per opening: it starts over each time.
    const [opening, setOpening] = useState(0);

    useEffect(() => {
        const controller = new AbortController();
        listRequests(tab, page, controller.signal).then(
            (answer) => {
                if (controller.signal.aborted) return;
                setRows((shown) => (page === 1 ? answer.items : [...shown, ...answer.items]));
                setCounts(answer.counts);
                setLoad('ready');
            },
            (error: unknown) => {
                if (controller.signal.aborted) return;
                setLoad(isApiError(error) && error.isNotFound ? 'closed' : 'error');
            },
        );
        return () => controller.abort();
    }, [tab, page, refresh]);

    const choose = (next: string) => {
        setRows([]);
        setPage(1);
        setLoad('loading');
        setParams(next === 'waiting' ? {} : { tab: next }, { replace: true });
    };

    const reload = () => {
        setPage(1);
        setRefresh((n) => n + 1);
        refreshRequestsAccess(moderator);
    };

    const replace = (next: PublicRequest) =>
        setRows((shown) => shown.map((row) => (row.id === next.id ? next : row)));
    const drop = (id: string) => setRows((shown) => shown.filter((row) => row.id !== id));

    if ((access.known && !access.available) || load === 'closed') {
        return <Navigate to="/404" replace />;
    }

    const canUpload = access.summary?.can_upload === true;
    const hasMore = counts !== null && rows.length < counts[tab];
    const label = (key: RequestTab) =>
        key === 'appeared' || counts === null
            ? t(`requests.tab.${key}`)
            : t('requests.tabCount', { label: t(`requests.tab.${key}`), count: counts[key] });

    return (
        // The site's content column, so the page lines up with the section row.
        <div className="p-4">
            <div className={cn(CONTENT_COLUMN, 'flex flex-col gap-3')}>
                {/* From 601px the page reads like its sibling /uploads: the
                    heading, the tabs under it, then the intro with the action
                    at the right. A phone keeps the intro, the tabs and a
                    full-width action, stacked in that order. */}
                <h1 className="sr-only min-[601px]:not-sr-only min-[601px]:m-0 min-[601px]:text-xl min-[601px]:leading-7 min-[601px]:font-semibold">
                    {t('requests.section')}
                </h1>
                <Tabs value={tab} onValueChange={choose}>
                    <TabsList
                        aria-label={t('requests.tabsLabel')}
                        // Full width on a phone; from 601px only as wide as its labels.
                        className="min-[601px]:w-fit"
                    >
                        {REQUEST_TABS.map((key) => (
                            <TabsTrigger key={key} value={key}>
                                {label(key)}
                            </TabsTrigger>
                        ))}
                    </TabsList>
                    {/* A row from 601px; on a phone its box drops out and the
                        intro moves above the tabs. */}
                    <div className="contents min-[601px]:flex min-[601px]:items-center min-[601px]:justify-between min-[601px]:gap-3">
                        <p className="order-first m-0 max-w-prose text-[15px] leading-[22px] min-[601px]:order-none">
                            {t('requests.intro')}
                        </p>
                        <Button
                            variant="outline"
                            className="w-full min-[601px]:w-auto min-[601px]:flex-none"
                            onClick={() => {
                                setOpening((n) => n + 1);
                                setAsking(true);
                            }}
                        >
                            <ShoppingCart aria-hidden="true" />
                            {t('requests.ask')}
                        </Button>
                    </div>
                    <TabsContent value={tab} className="flex flex-col gap-3">
                        {tab === 'appeared' && (
                            <p className="m-0 text-[13px] text-muted-foreground">
                                {t('requests.lastMonth')}
                            </p>
                        )}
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
                        {load === 'ready' && rows.length === 0 && (
                            <p className="m-0 py-4 text-sm text-muted-foreground">
                                {t(`requests.empty.${tab}`)}
                            </p>
                        )}
                        {rows.length > 0 && (
                            <ul className="m-0 flex list-none flex-col gap-3 p-0">
                                {rows.map((row) => (
                                    <Row
                                        key={row.id}
                                        request={row}
                                        canUpload={canUpload}
                                        onChange={replace}
                                        onGone={drop}
                                        onDecided={reload}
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
                                    // Loading first: the button goes until the page
                                    // lands, so a second click cannot skip it.
                                    setLoad('loading');
                                    setPage((n) => n + 1);
                                }}
                            >
                                {t('requests.more')}
                            </Button>
                        )}
                    </TabsContent>
                </Tabs>
                {opening > 0 && (
                    <RequestSheet
                        key={opening}
                        open={asking}
                        onOpenChange={setAsking}
                        onDone={reload}
                    />
                )}
            </div>
        </div>
    );
};

export default RequestsPage;
