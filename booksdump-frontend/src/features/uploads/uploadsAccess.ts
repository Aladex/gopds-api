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
    account: string | null;
}

const EMPTY: State = { account: null, changed: false };

let state: State = EMPTY;
let inFlight: string | null = null;
const listeners = new Set<() => void>();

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
    if (!force && (state.account === account || inFlight === account)) {
        return;
    }
    inFlight = account;
    try {
        const page = await listUploads(1);
        const pending = isModerator ? await pendingCount() : undefined;
        if (inFlight !== account) return;
        publish({
            account,
            available: true,
            changed: changedSince(page.uploads, seenStatuses(account)),
            pending,
        });
    } catch (error) {
        if (inFlight !== account) return;
        // A 404 is the server saying no; anything else is a failed ask, and
        // the links stay away until a later mount asks again.
        publish(
            isApiError(error) && error.isNotFound
                ? { account, available: false, changed: false }
                : EMPTY,
        );
    } finally {
        if (inFlight === account) inFlight = null;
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

/** resetUploadsAccess forgets the answer, for tests and a logout. */
export function resetUploadsAccess() {
    inFlight = null;
    publish(EMPTY);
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
    useEffect(() => {
        if (account) void loadUploadsAccess(account, isModerator);
    }, [account, isModerator]);
    const current = useSyncExternalStore(subscribe, () => state);
    return current.account === account ? current : EMPTY;
}

/** useUploadsAccess is the store for the signed-in reader. */
export function useUploadsAccess(): UploadsAccess {
    const { user } = useAuth();
    return useUploadsAccessFor(user);
}
