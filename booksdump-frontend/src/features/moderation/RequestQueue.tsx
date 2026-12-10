import React, { useEffect, useRef, useState } from 'react';
import { Link, useLocation, useSearchParams } from 'react-router';
import { Trans, useTranslation } from 'react-i18next';
import { ExternalLink } from 'lucide-react';

import { Button } from '@/shared/ui/button';
import { Badge } from '@/shared/ui/badge';
import { Tabs, TabsList, TabsTrigger } from '@/shared/ui/tabs';
import { isApiError } from '@/api/errors';
import {
    getModerationRequest,
    listModerationRequests,
    type ModerationMatch,
    type ModerationRequest,
    type ModerationRequestPage,
    type ModerationState,
} from '@/api/moderationRequests';
import { OPEN_STATUSES } from '@/api/requests';
import { getLanguageInfo, isLanguageSupported } from '@/shared/lib/languageUtils';
import RowMenu from '@/features/requests/RowMenu';
import { authorOrNone, day } from '@/features/requests/requestText';
import { ago, catalogBookPath } from '@/features/uploads/uploadText';
import { ActionForm, menuItems, useAct, type FormKind } from '@/features/moderation/RequestActions';

export const MODERATION_REQUESTS_PATH = '/moderation/requests';
const STATE_PARAM = 'state';

type Load = 'loading' | 'ready' | 'error';

const stateFrom = (params: URLSearchParams): ModerationState =>
    params.get(STATE_PARAM) === 'closed' ? 'closed' : 'open';

/** The request a link names, as #request-<id> (the upload detail's similar requests). */
const linkedID = (hash: string): string | null => {
    const match = /^#request-(.+)$/.exec(hash);
    return match ? decodeURIComponent(match[1]) : null;
};

/**
 * useLinkedRequest makes a link to one request land on it. A request on the
 * loaded pages is only scrolled to; one beyond them is read by its id and
 * returned, to be shown at the top of the queue, and then scrolled to. Each
 * link scrolls once: «Показать ещё» afterwards does not pull the page back.
 */
function useLinkedRequest(rows: ModerationRequest[], ready: boolean): ModerationRequest | null {
    const { hash } = useLocation();
    const id = linkedID(hash);
    const [pinned, setPinned] = useState<ModerationRequest | null>(null);
    const scrolledTo = useRef<string | null>(null);
    const onPage = id !== null && rows.some((row) => row.id === id);

    useEffect(() => {
        if (!id || !ready || onPage || pinned?.id === id) return;
        const controller = new AbortController();
        getModerationRequest(id, controller.signal).then(
            (found) => {
                if (!controller.signal.aborted) setPinned(found);
            },
            () => undefined,
        );
        return () => controller.abort();
    }, [id, ready, onPage, pinned?.id]);

    const shown = pinned !== null && pinned.id === id;
    useEffect(() => {
        if (!id || scrolledTo.current === id || !(onPage || shown)) return;
        const element = document.getElementById(`request-${id}`);
        if (!element) return;
        scrolledTo.current = id;
        element.scrollIntoView?.({ block: 'start' });
    }, [id, onPage, shown]);

    return shown ? pinned : null;
}

/** A shop link opens only when it is a web address; anything else stays text. */
const openable = (link: string) => /^https?:\/\//i.test(link.trim());

/** The words of a proposal, by how the matcher found it. */
const MATCH_KEYS: Record<ModerationMatch['verdict'], string> = {
    entity: 'moderation.requests.match',
    name: 'moderation.requests.match',
    title_only: 'moderation.requests.matchTitleOnly',
    upload_duplicate: 'moderation.requests.matchUpload',
    user_saw: 'moderation.requests.matchSaw',
};

/**
 * What the voters left for the moderators: each shop link written out in
 * full, so the address is read before it is opened, with its own open
 * control beside it; and each comment.
 */
const VoterNotes: React.FC<{ request: ModerationRequest }> = ({ request }) => {
    const { t } = useTranslation();
    const votes = request.votes ?? [];
    const links = votes.filter((vote) => vote.link.trim() !== '');
    const comments = votes.filter((vote) => vote.comment.trim() !== '');
    if (links.length === 0 && comments.length === 0) return null;
    return (
        <div className="flex flex-col gap-1.5 text-sm">
            {links.length > 0 && (
                <ul
                    aria-label={t('moderation.requests.shopLinks')}
                    className="m-0 flex list-none flex-col gap-1 p-0"
                >
                    {links.map((vote) => (
                        <li key={`${vote.user_id}-link`} className="flex items-start gap-1.5">
                            <span className="min-w-0 break-all">{vote.link}</span>
                            {openable(vote.link) && (
                                <a
                                    href={vote.link.trim()}
                                    target="_blank"
                                    rel="noopener noreferrer nofollow"
                                    aria-label={t('moderation.requests.openLink')}
                                    title={t('moderation.requests.openLink')}
                                    className="inline-flex size-6 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-focus focus-visible:outline-none"
                                >
                                    <ExternalLink aria-hidden="true" className="size-4" />
                                </a>
                            )}
                        </li>
                    ))}
                </ul>
            )}
            {comments.map((vote) => (
                <p key={`${vote.user_id}-comment`} className="m-0 leading-5 break-words">
                    <span className="text-muted-foreground">
                        {t('moderation.requests.comment')}
                    </span>{' '}
                    «{vote.comment}»
                </p>
            ))}
        </div>
    );
};

/** The reports readers filed on a request, and the way to keep it. */
const Complaints: React.FC<{
    request: ModerationRequest;
    onDismiss: () => void;
    busy: boolean;
}> = ({ request, onDismiss, busy }) => {
    const { t, i18n } = useTranslation();
    const open = (request.complaints ?? []).filter((complaint) => !complaint.resolved);
    if (open.length === 0) return null;
    return (
        <div className="flex flex-col gap-1.5 rounded-lg border border-border p-3 text-sm">
            <b>{t('moderation.requests.complaints')}</b>
            <ul className="m-0 flex list-none flex-col gap-1 p-0">
                {open.map((complaint, index) => (
                    <li key={index} className="break-words">
                        {complaint.note.trim() || (
                            <span className="text-muted-foreground">
                                {t('moderation.requests.complaintNoNote')}
                            </span>
                        )}
                        <span className="text-muted-foreground">
                            {' '}
                            (
                            {t('moderation.requests.complaintFrom', {
                                name: complaint.username,
                                when: ago(complaint.at, i18n?.language ?? 'ru'),
                            })}
                            )
                        </span>
                    </li>
                ))}
            </ul>
            <Button
                variant="outline"
                size="sm"
                className="self-start"
                disabled={busy}
                onClick={onDismiss}
            >
                {t('moderation.requests.dismiss')}
            </Button>
        </div>
    );
};

/**
 * QueueCard is one request in the moderators' queue (mockup s9). The list
 * carries no votes, proposals or reports, so each card reads its own
 * detail. A proposal from the catalogue is decided first; otherwise the
 * actions are the state's: take it to buy, mark it bought, link the book.
 */
const QueueCard: React.FC<{ item: ModerationRequest }> = ({ item }) => {
    const { t, i18n } = useTranslation();
    const language = i18n?.language ?? 'ru';
    const [request, setRequest] = useState(item);
    const [reads, setReads] = useState(0);
    const [form, setForm] = useState<FormKind | null>(null);

    useEffect(() => {
        const controller = new AbortController();
        getModerationRequest(item.id, controller.signal).then(
            (detail) => !controller.signal.aborted && setRequest(detail),
            () => undefined,
        );
        return () => controller.abort();
    }, [item.id, reads]);

    const act = useAct(
        request.id,
        (next) => {
            // The card shows the request as the decision left it; the list
            // is read afresh on the next visit, not under the moderator.
            setForm(null);
            setRequest(next);
        },
        () => {
            setForm(null);
            setReads((n) => n + 1);
        },
    );

    const open = OPEN_STATUSES.has(request.status);
    const pending = open
        ? (request.matches ?? []).filter((match) => match.state === 'pending')
        : [];
    const outcome = t(`moderation.requests.closedAs.${request.status}`, {
        defaultValue: t(`requests.status.${request.status}`),
    });
    const reason =
        request.reason_text?.trim() ||
        (request.reason_class ? t(`requests.reason.${request.reason_class}`) : '');

    const stateActions = (() => {
        if (!open || form) return null;
        if (pending.length > 0) {
            const match = pending[0];
            return (
                <div className="flex flex-wrap gap-2 md:justify-end">
                    <Button
                        size="sm"
                        disabled={act.busy}
                        onClick={() =>
                            void act.run({ action: 'confirm_match', match_id: match.id })
                        }
                    >
                        {t('moderation.requests.matchYes')}
                    </Button>
                    <Button
                        variant="outline"
                        size="sm"
                        disabled={act.busy}
                        onClick={() => void act.run({ action: 'reject_match', match_id: match.id })}
                    >
                        {t('moderation.requests.matchNo')}
                    </Button>
                </div>
            );
        }
        switch (request.status) {
            case 'waiting':
                return (
                    <div className="flex flex-wrap items-center gap-2 md:justify-end">
                        <Button
                            size="sm"
                            disabled={act.busy}
                            onClick={() => void act.run({ action: 'claim' })}
                        >
                            {t('moderation.requests.claim')}
                        </Button>
                        <Button variant="outline" size="sm" onClick={() => setForm('not_possible')}>
                            {t('moderation.requests.notPossible')}
                        </Button>
                        <RowMenu items={menuItems(t, setForm)} subject={request.title} />
                    </div>
                );
            case 'claimed':
                return (
                    <div className="flex flex-col gap-2 md:items-end">
                        {act.present ? null : (
                            <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                                <Button
                                    size="sm"
                                    disabled={act.busy}
                                    onClick={() => void act.run({ action: 'bought' })}
                                >
                                    {t('moderation.requests.bought')}
                                </Button>
                                <Button
                                    variant="link"
                                    className="h-auto p-0 text-sm"
                                    disabled={act.busy}
                                    onClick={() => void act.run({ action: 'release' })}
                                >
                                    {t('moderation.requests.release')}
                                </Button>
                            </div>
                        )}
                        <span className="text-[13px] leading-[18px] text-muted-foreground md:text-right">
                            {t('moderation.requests.recheckNote')}
                        </span>
                    </div>
                );
            case 'bought':
                return (
                    <div className="flex md:justify-end">
                        <Button size="sm" onClick={() => setForm('link_bought')}>
                            {t('moderation.requests.linkBook')}
                        </Button>
                    </div>
                );
            default:
                return null;
        }
    })();

    return (
        <article
            id={`request-${request.id}`}
            className="flex scroll-mt-4 flex-col gap-3 border-b border-border px-4 py-4 last:border-b-0 md:grid md:grid-cols-[minmax(0,1fr)_96px_140px_minmax(0,280px)] md:gap-x-5"
        >
            <div className="flex min-w-0 flex-col gap-2">
                <div>
                    <h3 className="m-0 text-base leading-snug font-semibold break-words">
                        {request.title}
                    </h3>
                    <span
                        className={
                            request.author.trim()
                                ? 'text-sm break-words'
                                : 'text-sm text-muted-foreground'
                        }
                    >
                        {authorOrNone(t, request.author)}
                    </span>
                    {/* Its own line under the author (review 10.12: inline, it
                        ran into «Автор не указан»). */}
                    {request.lang && (
                        <p className="m-0 text-sm text-muted-foreground">
                            {t('moderation.requests.lang', {
                                name: isLanguageSupported(request.lang)
                                    ? getLanguageInfo(request.lang).name
                                    : request.lang,
                            })}
                        </p>
                    )}
                </div>
                {request.status === 'claimed' && request.claimed_by && (
                    <div className="flex flex-wrap items-center gap-2 text-sm">
                        <Badge variant="secondary" className="h-6 px-2.5 text-[13px] font-normal">
                            {t('moderation.requests.claimedBy', {
                                name: request.claimed_by.username,
                            })}
                        </Badge>
                        {request.claimed_at && (
                            <span className="text-muted-foreground">
                                {ago(request.claimed_at, language)}
                            </span>
                        )}
                    </div>
                )}
                {request.status === 'bought' && request.bought_at && (
                    <span className="text-sm text-muted-foreground">
                        {t('moderation.requests.boughtOn', {
                            when: ago(request.bought_at, language),
                        })}
                    </span>
                )}
                {pending.map((match) => (
                    <p
                        key={match.id}
                        className="m-0 rounded-lg bg-muted px-3.5 py-3 text-sm leading-5"
                    >
                        <Trans
                            i18nKey={MATCH_KEYS[match.verdict]}
                            values={{
                                date: day(match.added),
                                title: match.title,
                                authors: match.authors ? `, ${match.authors}` : '',
                            }}
                            components={{
                                b: <b />,
                                book: (
                                    <Link
                                        to={catalogBookPath(match.book_id)}
                                        target="_blank"
                                        rel="noopener noreferrer"
                                        className="underline underline-offset-2"
                                    />
                                ),
                            }}
                        />
                    </p>
                ))}
                <VoterNotes request={request} />
                {open && (
                    <Complaints
                        request={request}
                        busy={act.busy}
                        onDismiss={() => void act.run({ action: 'dismiss_complaints' })}
                    />
                )}
                {!open && (
                    <p className="m-0 text-sm">
                        {request.decided_by
                            ? t('moderation.requests.decided', {
                                  outcome,
                                  name: request.decided_by,
                                  when: request.closed_at ? ago(request.closed_at, language) : '',
                              })
                            : t('moderation.requests.decidedNobody', {
                                  outcome,
                                  when: request.closed_at ? ago(request.closed_at, language) : '',
                              })}
                        {reason && <span className="text-muted-foreground">{` ${reason}`}</span>}
                    </p>
                )}
            </div>

            {/* On a phone the columns stack, so each names itself. */}
            <div className="text-sm">
                <span className="text-muted-foreground md:hidden">{`${t('moderation.requests.colWaiting')}: `}</span>
                <span className="tabular-nums">
                    {t('moderation.requests.people', {
                        count: open ? request.voters : (request.voters_at_close ?? request.voters),
                    })}
                </span>
            </div>

            <div className="text-sm leading-5">
                <span className="text-muted-foreground md:hidden">{`${t('moderation.requests.colFirst')}: `}</span>
                {ago(request.created_at, language)}
                <span className="md:hidden">, </span>
                <span className="text-muted-foreground md:block">
                    {day(request.created_at, true)}
                </span>
            </div>

            <div className="flex min-w-0 flex-col gap-2">
                {act.error && (
                    <p role="alert" className="m-0 text-sm text-destructive">
                        {act.error}
                    </p>
                )}
                {act.present && (
                    <div className="flex flex-col gap-2 rounded-lg border border-border p-3 text-sm">
                        <b>{t('moderation.requests.looksPresent')}</b>
                        <ul className="m-0 flex list-none flex-col gap-2 p-0">
                            {act.present.map((hit) => (
                                <li
                                    key={hit.book_id}
                                    className="flex flex-wrap items-center justify-between gap-2"
                                >
                                    <span className="min-w-0 break-words">
                                        <Link
                                            to={catalogBookPath(hit.book_id)}
                                            target="_blank"
                                            rel="noopener noreferrer"
                                            className="underline underline-offset-2"
                                        >
                                            {hit.title}
                                        </Link>
                                        {hit.authors && `, ${hit.authors}`}
                                    </span>
                                    <Button
                                        size="sm"
                                        disabled={act.busy}
                                        onClick={() =>
                                            void act.run({
                                                action: 'link',
                                                book_id: hit.book_id,
                                                source: 'catalog',
                                            })
                                        }
                                    >
                                        {t('moderation.requests.itIsThis')}
                                    </Button>
                                </li>
                            ))}
                        </ul>
                        <Button
                            variant="outline"
                            size="sm"
                            className="self-start"
                            disabled={act.busy}
                            onClick={() => void act.run({ action: 'bought', force: true })}
                        >
                            {t('moderation.requests.boughtAnyway')}
                        </Button>
                    </div>
                )}
                {stateActions}
                {form && (
                    <ActionForm
                        key={form}
                        kind={form}
                        request={request}
                        act={act}
                        onCancel={() => setForm(null)}
                    />
                )}
            </div>
        </article>
    );
};

/**
 * RequestQueue is the moderators' «Заявки» tab (mockup s9): the open
 * requests, what waits for a decision first, then the most wanted; and the
 * closed ones, each with how it ended and who decided. The tab lives in the
 * address (?state=), so Back returns to it.
 */
const RequestQueue: React.FC = () => {
    const { t } = useTranslation();
    const [params, setParams] = useSearchParams();
    const state = stateFrom(params);

    const [answer, setAnswer] = useState<ModerationRequestPage | null>(null);
    const [rows, setRows] = useState<ModerationRequest[]>([]);
    const [page, setPage] = useState(1);
    const [load, setLoad] = useState<Load>('loading');
    const [refresh, setRefresh] = useState(0);

    useEffect(() => {
        const controller = new AbortController();
        listModerationRequests(state, page, controller.signal).then(
            (next) => {
                if (controller.signal.aborted) return;
                setAnswer(next);
                setRows((shown) => (page === 1 ? next.items : [...shown, ...next.items]));
                setLoad('ready');
            },
            (error: unknown) => {
                if (controller.signal.aborted) return;
                setLoad(isApiError(error) && error.isNotFound ? 'ready' : 'error');
            },
        );
        return () => controller.abort();
    }, [state, page, refresh]);

    const choose = (next: string) => {
        setPage(1);
        setRows([]);
        setLoad('loading');
        setParams(next === 'closed' ? { [STATE_PARAM]: 'closed' } : {}, { replace: true });
    };

    const counts = answer?.counts;
    const label = (key: 'open' | 'closed') =>
        counts
            ? t('requests.tabCount', { label: t(`moderation.requests.${key}`), count: counts[key] })
            : t(`moderation.requests.${key}`);
    const more = counts !== undefined && rows.length < counts[state];
    // A linked request beyond the loaded pages, at the top; when its own page
    // comes, it stays there and is not drawn twice.
    const pinned = useLinkedRequest(rows, load !== 'loading' || rows.length > 0);
    const listed = pinned ? [pinned, ...rows.filter((row) => row.id !== pinned.id)] : rows;

    return (
        <div className="flex flex-col gap-4">
            <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
                <p className="m-0 max-w-prose text-sm text-muted-foreground">
                    {t('moderation.requests.intro')}
                </p>
                <Tabs value={state} onValueChange={choose}>
                    <TabsList aria-label={t('moderation.requests.stateLabel')}>
                        <TabsTrigger value="open">{label('open')}</TabsTrigger>
                        <TabsTrigger value="closed">{label('closed')}</TabsTrigger>
                    </TabsList>
                </Tabs>
            </div>

            {load === 'error' && (
                <div className="flex flex-wrap items-center gap-3 text-sm">
                    <p role="alert" className="m-0 text-destructive">
                        {t('requests.loadError')}
                    </p>
                    <Button variant="outline" size="sm" onClick={() => setRefresh((n) => n + 1)}>
                        {t('requests.retry')}
                    </Button>
                </div>
            )}
            {load === 'ready' && rows.length === 0 && (
                <p className="m-0 py-4 text-sm text-muted-foreground">
                    {t(`moderation.requests.empty.${state}`)}
                </p>
            )}

            {listed.length > 0 && (
                <div className="rounded-md border border-border bg-card">
                    <div
                        aria-hidden="true"
                        className="hidden border-b border-border px-4 pt-3.5 pb-2.5 text-xs text-muted-foreground md:grid md:grid-cols-[minmax(0,1fr)_96px_140px_minmax(0,280px)] md:gap-x-5"
                    >
                        <span>{t('moderation.requests.colRequest')}</span>
                        <span>{t('moderation.requests.colWaiting')}</span>
                        <span>{t('moderation.requests.colFirst')}</span>
                        <span />
                    </div>
                    {listed.map((row) => (
                        <QueueCard key={`${state}-${row.id}`} item={row} />
                    ))}
                </div>
            )}
            {/* Under the rows, where the next page will land. */}
            {load === 'loading' && (
                <p className="m-0 text-sm text-muted-foreground">{t('loading')}</p>
            )}
            {more && load === 'ready' && (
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
                    {t('requests.more')}
                </Button>
            )}
        </div>
    );
};

export default RequestQueue;
