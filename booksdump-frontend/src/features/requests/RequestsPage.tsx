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
        <div className="mx-auto flex w-full max-w-3xl flex-col gap-3 p-4">
            <h1 className="sr-only">{t('requests.section')}</h1>
            <p className="m-0 text-[15px] leading-[22px]">{t('requests.intro')}</p>
            <Tabs value={tab} onValueChange={choose}>
                <TabsList aria-label={t('requests.tabsLabel')}>
                    {REQUEST_TABS.map((key) => (
                        <TabsTrigger key={key} value={key}>
                            {label(key)}
                        </TabsTrigger>
                    ))}
                </TabsList>
                <Button
                    variant="outline"
                    className="w-full"
                    onClick={() => {
                        setOpening((n) => n + 1);
                        setAsking(true);
                    }}
                >
                    <ShoppingCart aria-hidden="true" />
                    {t('requests.ask')}
                </Button>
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
    );
};

export default RequestsPage;
