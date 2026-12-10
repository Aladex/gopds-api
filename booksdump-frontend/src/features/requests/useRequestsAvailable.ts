import { useEffect, useSyncExternalStore } from 'react';

import { useAuth } from '@/context/AuthContext';
import { isApiError } from '@/api/errors';
import { getSummary, type RequestsSummary } from '@/api/requests';
import { listModerationRequests } from '@/api/moderationRequests';

/**
 * Whether «Мам, купи» is open to this reader, and what its entry points
 * carry. The server decides (requests.audience): it answers the summary, or
 * 404 to a reader it does not admit, so every link to the section is drawn
 * only once the summary has answered. One store for the section row, the
 * profile, the search and the pages: the summary is asked once per account.
 *
 * Unlike the uploads store this one forgets its answer whenever the signed-in
 * identity changes (AuthContext calls resetRequestsAccess beside the
 * transport's own boundary), and an answer that arrives for an identity that
 * is gone is dropped: a logout and a login of another account never inherit
 * the section.
 */

export interface RequestsAccess {
    /** False until the server has said yes. */
    available: boolean;
    /** Undefined until the server has answered either way. */
    known: boolean;
    summary?: RequestsSummary;
    /** The moderators' queue: requests waiting for a decision. */
    queue?: number;
}

interface State {
    /** Which reset this answer belongs to: a reset makes every surface ask again. */
    epoch: number;
    account: string | null;
    available?: boolean;
    summary?: RequestsSummary;
    queue?: number;
}

let state: State = { epoch: 0, account: null };
let inFlight: string | null = null;
// Bumped by every reset: an answer asked for before it belongs to nobody.
let generation = 0;

const empty = (): State => ({ epoch: generation, account: null });
const listeners = new Set<() => void>();

function publish(next: State) {
    state = next;
    listeners.forEach((listener) => listener());
}

async function queueLength(): Promise<number | undefined> {
    try {
        const page = await listModerationRequests('open', 1);
        return page.counts.queue;
    } catch {
        return undefined;
    }
}

/**
 * loadRequestsAccess asks the server once per account; force asks again, as
 * a vote, a filing or a decision does to refresh the counts.
 */
export async function loadRequestsAccess(account: string, isModerator: boolean, force = false) {
    if (!force && (state.account === account || inFlight === account)) {
        return;
    }
    const asked = generation;
    inFlight = account;
    try {
        const summary = await getSummary();
        const queue = isModerator ? await queueLength() : undefined;
        if (asked !== generation) return;
        publish({ epoch: generation, account, available: true, summary, queue });
    } catch (error) {
        if (asked !== generation) return;
        // A 404 is the server saying no; anything else is a failed ask, and
        // the links stay away until a later mount asks again.
        publish(
            isApiError(error) && error.isNotFound
                ? { epoch: generation, account, available: false }
                : empty(),
        );
    } finally {
        if (asked === generation && inFlight === account) inFlight = null;
    }
}

/** refreshRequestsAccess asks again for the account the store holds. */
export function refreshRequestsAccess(isModerator: boolean) {
    if (state.account && state.available) {
        void loadRequestsAccess(state.account, isModerator, true);
    }
}

/** resetRequestsAccess forgets the answer: the signed-in identity changed. */
export function resetRequestsAccess() {
    generation += 1;
    inFlight = null;
    publish(empty());
}

function subscribe(listener: () => void) {
    listeners.add(listener);
    return () => listeners.delete(listener);
}

function view(current: State, account: string | null): RequestsAccess {
    if (!account || current.account !== account) return { available: false, known: false };
    return {
        available: current.available === true,
        known: current.available !== undefined,
        summary: current.summary,
        queue: current.queue,
    };
}

/**
 * useRequestsAccessFor is the store for a given reader: for a surface that
 * has the reader from elsewhere than the auth context (the profile).
 */
export function useRequestsAccessFor(
    user: { username?: string; is_moderator?: boolean; is_superuser?: boolean } | null | undefined,
): RequestsAccess {
    const account = user?.username || null;
    const isModerator = Boolean(user?.is_moderator || user?.is_superuser);
    const current = useSyncExternalStore(subscribe, () => state);
    // After a reset the effect runs again even though this surface's reader
    // did not change: the epoch is in its dependencies.
    const { epoch } = current;
    useEffect(() => {
        if (account) void loadRequestsAccess(account, isModerator);
    }, [account, isModerator, epoch]);
    return view(current, account);
}

/** useRequestsAvailable is the store for the signed-in reader. */
export function useRequestsAvailable(): RequestsAccess {
    const { user } = useAuth();
    return useRequestsAccessFor(user);
}
