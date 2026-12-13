import { useEffect, useSyncExternalStore } from 'react';

import { useAuth } from '@/context/AuthContext';
import { isApiError } from '@/api/errors';
import { listUploads, type OwnUpload } from '@/api/uploads';
import { listModerationUploads } from '@/api/moderation';

/**
 * Whether uploads are open to this reader, and the two badges the entry
 * points carry. The server decides who may upload (uploads.audience): it
 * answers GET /api/uploads, or 404 to a reader it does not admit, so every
 * link to the feature is drawn only once that list has answered. One store
 * for the profile, the section row and the pages, so they agree and the list
 * is asked for once per account rather than once per surface.
 *
 * An answer belongs to one signed-in identity: the account and whether it
 * moderates. AuthContext calls resetUploadsAccess at every identity boundary
 * (beside the transport's own), so a logout and a login, even of the same
 * username, asks again; an answer that arrives for an identity that is gone
 * is dropped; and the uploads page closes the store when the feature itself
 * answers 404.
 */

export interface UploadsAccess {
    /** Undefined until the server has answered. */
    available?: boolean;
    /** An upload changed status since the reader last opened their uploads. */
    changed: boolean;
    /** The moderation queue's length, for moderators; "20+" past one page. */
    pending?: string;
}

interface State extends UploadsAccess {
    /** Which reset this answer belongs to: a reset makes every surface ask again. */
    epoch: number;
    account: string | null;
    /** Whether the answer was asked for a moderator: the audience may admit only them. */
    moderator: boolean;
}

const NONE: UploadsAccess = { changed: false };

// Bumped by every reset: an answer asked for before it belongs to nobody.
let generation = 0;

const empty = (): State => ({ epoch: generation, account: null, moderator: false, changed: false });

let state: State = empty();

/** The one ask that may still publish: who it is for, and its own token. */
interface Ask {
    account: string;
    moderator: boolean;
    identity: string;
    token: number;
}
let inFlight: Ask | null = null;
// Every ask gets a token of its own: an older ask for the same identity in
// the same session neither publishes over a newer one nor clears its mark.
let lastToken = 0;
const listeners = new Set<() => void>();

/** The identity an answer is for: the account and its role. */
const identityOf = (account: string, moderator: boolean) => `${moderator ? 'm' : 'r'}:${account}`;

function publish(next: State) {
    state = next;
    listeners.forEach((listener) => listener());
}

const SEEN_PREFIX = 'uploads.seen.';

/** The statuses the reader saw last time, by upload id. */
function seenStatuses(account: string): Record<string, string> {
    try {
        const raw = window.localStorage.getItem(SEEN_PREFIX + account);
        const value: unknown = raw ? JSON.parse(raw) : {};
        return value && typeof value === 'object' ? (value as Record<string, string>) : {};
    } catch {
        return {};
    }
}

/** A decided upload the reader has not seen decided is news too. */
const DECIDED = new Set(['approved', 'rejected', 'failed', 'duplicate', 'draft']);

/** changedSince is whether any upload's status differs from what was seen. */
export function changedSince(uploads: OwnUpload[], seen: Record<string, string>): boolean {
    return uploads.some((upload) =>
        upload.id in seen ? seen[upload.id] !== upload.status : DECIDED.has(upload.status),
    );
}

/**
 * markUploadsSeen records the statuses the reader is looking at, which
 * clears the badge. The uploads page calls it with every list it shows.
 */
export function markUploadsSeen(account: string, uploads: OwnUpload[]) {
    const seen = seenStatuses(account);
    for (const upload of uploads) {
        seen[upload.id] = upload.status;
    }
    try {
        window.localStorage.setItem(SEEN_PREFIX + account, JSON.stringify(seen));
    } catch {
        // A full or blocked storage costs only the badge.
    }
    if (state.account === account && state.changed) {
        publish({ ...state, changed: false });
    }
}

async function pendingCount(): Promise<string | undefined> {
    try {
        const page = await listModerationUploads('pending');
        return queueLength(page.uploads.length, page.has_more);
    } catch {
        return undefined;
    }
}

/**
 * loadUploadsAccess asks the server once per account; force asks again, as
 * a decision or an upload does to refresh the badges.
 */
export async function loadUploadsAccess(account: string, isModerator: boolean, force = false) {
    const identity = identityOf(account, isModerator);
    const held = state.account !== null && identityOf(state.account, state.moderator) === identity;
    if (!force && (held || inFlight?.identity === identity)) {
        return;
    }
    const asked = generation;
    const ask: Ask = { account, moderator: isModerator, identity, token: ++lastToken };
    inFlight = ask;
    // Only the latest ask may publish: an older session's, one overtaken by
    // a later ask, or one a definitive 404 retired belongs to nobody.
    const current = () => asked === generation && inFlight?.token === ask.token;
    try {
        const page = await listUploads(1);
        const pending = isModerator ? await pendingCount() : undefined;
        if (!current()) return;
        publish({
            epoch: generation,
            account,
            moderator: isModerator,
            available: true,
            changed: changedSince(page.uploads, seenStatuses(account)),
            pending,
        });
    } catch (error) {
        if (!current()) return;
        // A 404 is the server saying no; anything else is a failed ask, and
        // the links stay away until a later mount asks again.
        publish(
            isApiError(error) && error.isNotFound
                ? {
                      epoch: generation,
                      account,
                      moderator: isModerator,
                      available: false,
                      changed: false,
                  }
                : empty(),
        );
    } finally {
        if (current()) inFlight = null;
    }
}

/** refreshUploadsAccess asks again for the identity the store holds, as a decision or an upload does. */
export function refreshUploadsAccess() {
    if (state.account && state.available) {
        void loadUploadsAccess(state.account, state.moderator, true);
    }
}

/**
 * closeUploadsAccess is the feature's own 404, met on its pages: the server
 * no longer admits this reader, so every entry point goes at once.
 */
export function closeUploadsAccess(account: string) {
    // The ask still out for this reader would answer from before the 404:
    // it is retired. An ask for anyone else is not this page's to touch.
    const pending = inFlight?.account === account ? inFlight : null;
    if (pending) inFlight = null;
    if (state.account === account) {
        if (state.available !== false) {
            publish({ ...state, available: false, changed: false, pending: undefined });
        }
        return;
    }
    // Nothing is stored yet (the first ask is still out): the denial is
    // recorded for the identity that ask was for. A store holding another
    // account, or no ask for this one, is left alone.
    if (state.account === null && pending) {
        publish({
            epoch: generation,
            account,
            moderator: pending.moderator,
            available: false,
            changed: false,
        });
    }
}

/** queueLength is how the badges write the queue: "20+" past one page, nothing at zero. */
function queueLength(shown: number, hasMore: boolean): string | undefined {
    if (shown === 0) return undefined;
    return hasMore ? `${shown}+` : String(shown);
}

/**
 * notePending takes the queue length from the queue's own first page, which
 * is newer than the one asked for when the store loaded.
 */
export function notePending(account: string, shown: number, hasMore: boolean) {
    if (state.account !== account || !state.available) return;
    const pending = queueLength(shown, hasMore);
    if (pending !== state.pending) publish({ ...state, pending });
}

/** resetUploadsAccess forgets the answer: the signed-in identity changed. */
export function resetUploadsAccess() {
    generation += 1;
    inFlight = null;
    publish(empty());
}

function subscribe(listener: () => void) {
    listeners.add(listener);
    return () => listeners.delete(listener);
}

/**
 * useUploadsAccessFor is the store for a given reader: for a surface that
 * has the reader from elsewhere than the auth context (the profile, from
 * its form).
 */
export function useUploadsAccessFor(
    user: { username?: string; is_moderator?: boolean; is_superuser?: boolean } | null | undefined,
): UploadsAccess {
    const account = user?.username || null;
    const isModerator = Boolean(user?.is_moderator || user?.is_superuser);
    const current = useSyncExternalStore(subscribe, () => state);
    // After a reset the effect runs again even though this surface's reader
    // did not change: the epoch is in its dependencies.
    const { epoch } = current;
    useEffect(() => {
        if (account) void loadUploadsAccess(account, isModerator);
    }, [account, isModerator, epoch]);
    if (!account || current.account !== account || current.moderator !== isModerator) return NONE;
    return {
        available: current.available,
        changed: current.changed,
        pending: current.pending,
    };
}

/** useUploadsAccess is the store for the signed-in reader. */
export function useUploadsAccess(): UploadsAccess {
    const { user } = useAuth();
    return useUploadsAccessFor(user);
}
