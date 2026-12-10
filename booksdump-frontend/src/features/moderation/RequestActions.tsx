import React, { useEffect, useId, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';

import ResponsiveSheet from '@/shared/components/ResponsiveSheet';
import { Button } from '@/shared/ui/button';
import { Checkbox } from '@/shared/ui/checkbox';
import { Field } from '@/shared/ui/field';
import { Input } from '@/shared/ui/input';
import { Textarea } from '@/shared/ui/textarea';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/shared/ui/select';
import { useAuth } from '@/context/AuthContext';
import { isApiError } from '@/api/errors';
import { listBooks, type Book } from '@/api/books';
import {
    NOT_POSSIBLE_CLASSES,
    REMOVE_CLASSES,
    actOnRequest,
    looksPresentHits,
    type ModerationRequest,
    type RequestAction,
} from '@/api/moderationRequests';
import {
    OPEN_STATUSES,
    errorCode,
    lookup,
    type CatalogHit,
    type PublicRequest,
} from '@/api/requests';
import type { RowMenuItem } from '@/features/requests/RowMenu';
import { authorOrNone, day, waitLine } from '@/features/requests/requestText';
import { refreshRequestsAccess } from '@/features/requests/useRequestsAvailable';

/** The longest reason the server takes. */
const REASON_LIMIT = 300;
/** How long a typed book number or search waits before it is asked about. */
const TYPING_DELAY_MS = 300;

/** The forms a moderator fills in, each ending in one action. */
export type FormKind = 'not_possible' | 'remove' | 'link_catalog' | 'link_bought' | 'merge';

/** What each form is called: its heading inline, its title in a sheet. */
export const FORM_TITLES: Record<FormKind, string> = {
    not_possible: 'moderation.requests.notPossibleTitle',
    remove: 'moderation.requests.removeTitle',
    link_catalog: 'moderation.requests.alreadyThere',
    link_bought: 'moderation.requests.linkBook',
    merge: 'moderation.requests.mergeTitle',
};

export interface Act {
    busy: boolean;
    /** Why the last action did not happen, in words for the moderator. */
    error: string | null;
    /** What «Купили» found in the catalogue, from its 409 looks_present. */
    present: CatalogHit[] | null;
    run: (action: RequestAction) => Promise<boolean>;
}

/**
 * useAct runs one decision on one request, with the answers every decision
 * shares: the request as it now is, someone else having decided first (the
 * card is read again), the books «Купили» found, a refusal of the form.
 */
export function useAct(
    id: string,
    onDone: (next: ModerationRequest) => void,
    onConflict: () => void,
): Act {
    const { t } = useTranslation();
    const { user } = useAuth();
    const moderator = Boolean(user?.is_moderator || user?.is_superuser);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState<string | null>(null);
    const [present, setPresent] = useState<CatalogHit[] | null>(null);

    const run = async (action: RequestAction): Promise<boolean> => {
        setBusy(true);
        setError(null);
        try {
            const next = await actOnRequest(id, action);
            setPresent(null);
            refreshRequestsAccess(moderator);
            onDone(next);
            return true;
        } catch (failure) {
            const code = isApiError(failure) ? errorCode(failure.body) : '';
            if (code === 'looks_present') {
                setPresent(looksPresentHits(isApiError(failure) ? failure.body : null));
            } else if (isApiError(failure) && (failure.status === 409 || failure.isNotFound)) {
                setPresent(null);
                setError(t('moderation.requests.conflict'));
                onConflict();
            } else if (code === 'text_required') {
                setError(t('moderation.requests.textRequired'));
            } else if (code === 'book_not_visible') {
                setError(t('moderation.requests.bookNotFound'));
            } else {
                setError(t('moderation.requests.failed'));
            }
            return false;
        } finally {
            setBusy(false);
        }
    };

    return { busy, error, present, run };
}

/** The signer's line every form ends with. */
function useSigner(): string {
    const { user } = useAuth();
    return user?.username ?? '';
}

type FormProps = {
    request: PublicRequest;
    act: Act;
    onCancel: () => void;
    /** In a sheet the title is the sheet's, and the form leaves its own out. */
    inSheet?: boolean;
};

/** The frame of an inline form: a bordered group named by its heading. */
const FormFrame: React.FC<{
    title: string;
    inSheet?: boolean;
    children: React.ReactNode;
}> = ({ title, inSheet, children }) => {
    const id = useId();
    return (
        <div
            role="group"
            aria-labelledby={inSheet ? undefined : id}
            aria-label={inSheet ? title : undefined}
            className={
                inSheet
                    ? 'flex flex-col gap-3'
                    : 'flex flex-col gap-3 rounded-lg border border-border p-3.5'
            }
        >
            {!inSheet && (
                <b id={id} className="text-[15px]">
                    {title}
                </b>
            )}
            {children}
        </div>
    );
};

const FormButtons: React.FC<{
    onCancel: () => void;
    children: React.ReactNode;
}> = ({ onCancel, children }) => {
    const { t } = useTranslation();
    return (
        <div className="flex flex-wrap justify-end gap-2">
            <Button variant="ghost" size="sm" onClick={onCancel}>
                {t('requests.cancel')}
            </Button>
            {children}
        </div>
    );
};

const FormError: React.FC<{ act: Act }> = ({ act }) =>
    act.error ? (
        <p role="alert" className="m-0 text-sm text-destructive">
            {act.error}
        </p>
    ) : null;

/**
 * ReasonForm closes a request as «Не получится» or takes it off the list.
 * The reason is chosen from the server's classes; «другое» needs words.
 */
export const ReasonForm: React.FC<FormProps & { kind: 'not_possible' | 'remove' }> = ({
    kind,
    act,
    onCancel,
    inSheet,
}) => {
    const { t } = useTranslation();
    const signer = useSigner();
    const id = useId();
    const [reason, setReason] = useState('');
    const [text, setText] = useState('');
    const classes = kind === 'remove' ? REMOVE_CLASSES : NOT_POSSIBLE_CLASSES;
    const ready = reason !== '' && (reason !== 'other' || text.trim() !== '');

    return (
        <FormFrame title={t(FORM_TITLES[kind])} inSheet={inSheet}>
            <Field id={`${id}-reason`} label={t('moderation.requests.reason')}>
                <Select value={reason} onValueChange={setReason}>
                    <SelectTrigger id={`${id}-reason`} className="w-full">
                        <SelectValue placeholder={t('moderation.requests.chooseReason')} />
                    </SelectTrigger>
                    <SelectContent>
                        {classes.map((value) => (
                            <SelectItem key={value} value={value}>
                                {t(`requests.reason.${value}`)}
                            </SelectItem>
                        ))}
                    </SelectContent>
                </Select>
            </Field>
            <Field
                id={`${id}-text`}
                label={
                    reason === 'other'
                        ? t('moderation.requests.reasonTextRequired')
                        : t('moderation.requests.reasonText')
                }
            >
                <Textarea
                    id={`${id}-text`}
                    value={text}
                    maxLength={REASON_LIMIT}
                    onChange={(event) => setText(event.target.value)}
                />
            </Field>
            <p className="m-0 text-[13px] leading-[18px] text-muted-foreground">
                {t(
                    kind === 'remove'
                        ? 'moderation.requests.removeNote'
                        : 'moderation.requests.notPossibleNote',
                    { name: signer },
                )}
            </p>
            <FormError act={act} />
            <FormButtons onCancel={onCancel}>
                <Button
                    variant="outline"
                    size="sm"
                    className="text-destructive"
                    disabled={!ready || act.busy}
                    onClick={() => void act.run({ action: kind, class: reason, text: text.trim() })}
                >
                    {t(
                        kind === 'remove'
                            ? 'moderation.requests.removeAction'
                            : 'moderation.requests.notPossibleAction',
                    )}
                </Button>
            </FormButtons>
        </FormFrame>
    );
};

/**
 * bookNumber reads a catalogue book's number from what a moderator pastes:
 * the number itself, the book's address, or a list pinned to it.
 */
export function bookNumber(raw: string): number | null {
    const text = raw.trim();
    const found =
        /^(\d+)$/.exec(text) ?? /\/books\/book\/(\d+)/.exec(text) ?? /[?&]book_id=(\d+)/.exec(text);
    if (!found) return null;
    const value = Number(found[1]);
    return Number.isSafeInteger(value) && value > 0 ? value : null;
}

/**
 * BookLinkForm closes a request with a catalogue book: «Уже есть в
 * библиотеке» for a book the library already had, «Привязать книгу» for the
 * one bought (or found free). The number is shown as the book it names
 * before anything is linked.
 */
export const BookLinkForm: React.FC<FormProps & { kind: 'link_catalog' | 'link_bought' }> = ({
    kind,
    act,
    onCancel,
    inSheet,
}) => {
    const { t } = useTranslation();
    const signer = useSigner();
    const id = useId();
    const [raw, setRaw] = useState('');
    const [free, setFree] = useState(false);
    const number = bookNumber(raw);
    const [found, setFound] = useState<{ number: number; book: Book | null } | null>(null);

    useEffect(() => {
        if (number === null) return;
        let live = true;
        const timer = window.setTimeout(() => {
            listBooks({ book_id: number, limit: 1, offset: 0 }).then(
                (answer) => {
                    if (!live) return;
                    const book = answer.books.find((each) => each.id === number) ?? null;
                    setFound({ number, book });
                },
                () => live && setFound({ number, book: null }),
            );
        }, TYPING_DELAY_MS);
        return () => {
            live = false;
            window.clearTimeout(timer);
        };
    }, [number]);

    const shown = found && found.number === number ? found.book : null;
    const missing = found !== null && found.number === number && found.book === null;
    const authors = shown?.authors?.map((author) => author.full_name).join(', ') ?? '';
    const source = kind === 'link_catalog' ? 'catalog' : free ? 'free' : 'bought';

    return (
        <FormFrame title={t(FORM_TITLES[kind])} inSheet={inSheet}>
            <Field
                id={`${id}-book`}
                label={t('moderation.requests.bookId')}
                hint={t('moderation.requests.bookIdHint')}
            >
                <Input
                    id={`${id}-book`}
                    value={raw}
                    inputMode="numeric"
                    aria-describedby={`${id}-book-hint`}
                    onChange={(event) => setRaw(event.target.value)}
                />
            </Field>
            {shown && (
                <p className="m-0 text-sm break-words">
                    {t('moderation.requests.bookPreview', {
                        title: shown.title,
                        authors: authors ? `, ${authors}` : '',
                        date: day(shown.registerdate, true),
                    })}
                </p>
            )}
            {missing && (
                <p className="m-0 text-sm text-destructive">
                    {t('moderation.requests.bookNotFound')}
                </p>
            )}
            {kind === 'link_bought' && (
                <label className="flex items-center gap-2 text-sm">
                    <Checkbox checked={free} onCheckedChange={(value) => setFree(value === true)} />
                    {t('moderation.requests.sourceFreeLabel')}
                </label>
            )}
            <p className="m-0 text-[13px] leading-[18px] text-muted-foreground">
                {t(
                    kind === 'link_catalog'
                        ? 'moderation.requests.alreadyThereNote'
                        : 'moderation.requests.linkNote',
                    { name: signer },
                )}
            </p>
            <FormError act={act} />
            <FormButtons onCancel={onCancel}>
                <Button
                    size="sm"
                    disabled={!shown || act.busy}
                    onClick={() =>
                        shown && void act.run({ action: 'link', book_id: shown.id, source })
                    }
                >
                    {t('moderation.requests.linkAction')}
                </Button>
            </FormButtons>
        </FormFrame>
    );
};

/**
 * MergeForm folds a request into another open one, found by its words:
 * the voters move there, and nobody is written to.
 */
export const MergeForm: React.FC<FormProps> = ({ request, act, onCancel, inSheet }) => {
    const { t } = useTranslation();
    const signer = useSigner();
    const id = useId();
    const [query, setQuery] = useState('');
    const words = query.trim();
    const [found, setFound] = useState<{ words: string; items: PublicRequest[] } | null>(null);

    useEffect(() => {
        if (!words) return;
        const controller = new AbortController();
        const timer = window.setTimeout(() => {
            lookup(words, controller.signal).then(
                (answer) => setFound({ words, items: answer.items }),
                () => undefined,
            );
        }, TYPING_DELAY_MS);
        return () => {
            window.clearTimeout(timer);
            controller.abort();
        };
    }, [words]);

    const others =
        found && found.words === words
            ? found.items.filter((item) => item.id !== request.id && OPEN_STATUSES.has(item.status))
            : null;

    return (
        <FormFrame title={t(FORM_TITLES.merge)} inSheet={inSheet}>
            <Field id={`${id}-q`} label={t('moderation.requests.mergeSearch')}>
                <Input
                    id={`${id}-q`}
                    value={query}
                    onChange={(event) => setQuery(event.target.value)}
                />
            </Field>
            {others && others.length === 0 && (
                <p className="m-0 text-sm text-muted-foreground">
                    {t('moderation.requests.mergeNone')}
                </p>
            )}
            {others && others.length > 0 && (
                <ul className="m-0 flex list-none flex-col gap-2 p-0">
                    {others.map((other) => (
                        <li
                            key={other.id}
                            className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border p-2.5"
                        >
                            <div className="flex min-w-0 flex-col text-sm">
                                <b className="break-words">{other.title}</b>
                                <span className="break-words">{authorOrNone(t, other.author)}</span>
                                <span className="text-[13px] text-muted-foreground">
                                    {waitLine(t, { voters: other.voters, you_wait: false })}
                                </span>
                            </div>
                            <Button
                                variant="outline"
                                size="sm"
                                disabled={act.busy}
                                onClick={() => void act.run({ action: 'merge', into: other.id })}
                            >
                                {t('moderation.requests.mergeInto')}
                            </Button>
                        </li>
                    ))}
                </ul>
            )}
            <p className="m-0 text-[13px] leading-[18px] text-muted-foreground">
                {t('moderation.requests.mergeNote', { name: signer })}
            </p>
            <FormError act={act} />
            <FormButtons onCancel={onCancel}>{null}</FormButtons>
        </FormFrame>
    );
};

/** One form by its kind, inline in a card or alone in a sheet. */
export const ActionForm: React.FC<FormProps & { kind: FormKind }> = ({ kind, ...props }) => {
    switch (kind) {
        case 'not_possible':
        case 'remove':
            return <ReasonForm kind={kind} {...props} />;
        case 'link_catalog':
        case 'link_bought':
            return <BookLinkForm kind={kind} {...props} />;
        case 'merge':
            return <MergeForm {...props} />;
    }
};

/** The moderators' items of an open request's «···» menu. */
export function menuItems(
    t: (key: string) => string,
    open: (kind: FormKind) => void,
): RowMenuItem[] {
    return [
        {
            key: 'link_catalog',
            label: t('moderation.requests.alreadyThere'),
            onSelect: () => open('link_catalog'),
            separated: true,
        },
        {
            key: 'merge',
            label: t('moderation.requests.merge'),
            onSelect: () => open('merge'),
        },
        {
            key: 'remove',
            label: t('moderation.requests.remove'),
            onSelect: () => open('remove'),
            destructive: true,
        },
    ];
}

/**
 * useModeratorItems gives a moderator the same three decisions in the public
 * list's «···» menu that the queue has, each opening its form in the app's
 * sheet. A reader gets nothing, and a closed request has nothing to decide.
 */
export function useModeratorItems(
    request: PublicRequest,
    onDecided: () => void,
): { items: RowMenuItem[]; forms: React.ReactNode } {
    const { t } = useTranslation();
    const { user } = useAuth();
    const [kind, setKind] = useState<FormKind | null>(null);
    const close = () => setKind(null);
    const act = useAct(
        request.id,
        () => {
            close();
            toast.success(t('moderation.requests.done'));
            onDecided();
        },
        () => {
            close();
            toast.error(t('moderation.requests.conflict'));
            onDecided();
        },
    );

    const moderator = Boolean(user?.is_moderator || user?.is_superuser);
    if (!moderator || !OPEN_STATUSES.has(request.status)) return { items: [], forms: null };

    return {
        items: menuItems(t, setKind),
        forms: kind && (
            <ResponsiveSheet
                open
                onOpenChange={(open) => !open && close()}
                title={t(FORM_TITLES[kind])}
                description={request.title}
                closeLabel={t('requests.close')}
                dialogClassName="sm:max-w-lg"
            >
                <ActionForm kind={kind} request={request} act={act} onCancel={close} inSheet />
            </ResponsiveSheet>
        ),
    };
}
