import { http } from '@/api/http';
import type { CatalogHit, PublicRequest, RequestSource } from '@/api/requests';

/**
 * The moderators' side of «Мам, купи»: the queue and the history, one
 * request with everything known about it, and the decisions. Every action
 * answers with the request as it is after it, or the reason it did not
 * happen: 409 conflict (someone decided first), 409 looks_present with the
 * catalogue books «Купили» found, 422 for a bad book or a missing text.
 */

export interface ModerationPerson {
    id: number;
    username: string;
}

export interface ModerationVote {
    user_id: number;
    username: string;
    link: string;
    comment: string;
    at: string;
}

export type MatchVerdict = 'entity' | 'name' | 'title_only' | 'upload_duplicate' | 'user_saw';
export type MatchState = 'pending' | 'confirmed' | 'rejected' | 'superseded' | 'info';

export interface ModerationMatch {
    id: number;
    book_id: number;
    title: string;
    authors: string;
    lang: string;
    added?: string;
    verdict: MatchVerdict;
    state: MatchState;
}

export interface ModerationComplaint {
    username: string;
    note: string;
    at: string;
    resolved: boolean;
}

export interface ModerationRequest extends PublicRequest {
    lang: string;
    filer: ModerationPerson | null;
    claimed_by: ModerationPerson | null;
    claimed_at: string | null;
    bought_at: string | null;
    created_at: string;
    open_complaints: number;
    pending_matches: number;
    votes?: ModerationVote[];
    matches?: ModerationMatch[];
    complaints?: ModerationComplaint[];
    uploads?: { upload_id: string; status: string }[];
    reason_class: string | null;
    reason_text: string | null;
    decided_by: string | null;
}

export type ModerationState = 'open' | 'closed';

export interface ModerationRequestPage {
    items: ModerationRequest[];
    counts: { open: number; closed: number; queue: number };
}

/** The reason classes of each closing, as the server knows them. */
export const NOT_POSSIBLE_CLASSES = ['no_ebook', 'region', 'too_expensive', 'other'] as const;
export const REMOVE_CLASSES = ['not_a_book', 'duplicate', 'rude_or_ad', 'banned', 'other'] as const;

export type RequestAction =
    | { action: 'claim' }
    | { action: 'release' }
    | { action: 'bought'; force?: boolean }
    | { action: 'link'; book_id: number; source: RequestSource }
    | { action: 'confirm_match'; match_id: number }
    | { action: 'reject_match'; match_id: number }
    | { action: 'not_possible'; class: string; text: string }
    | { action: 'remove'; class: string; text: string }
    | { action: 'merge'; into: string }
    | { action: 'dismiss_complaints' };

const BASE = '/moderation/requests';
const one = (id: string) => `${BASE}/${encodeURIComponent(id)}`;

export const listModerationRequests = (state: ModerationState, page = 1, signal?: AbortSignal) =>
    http.get<ModerationRequestPage>(BASE, { query: { state, page }, signal });

export const getModerationRequest = (id: string, signal?: AbortSignal) =>
    http.get<ModerationRequest>(one(id), { signal });

export const actOnRequest = (id: string, action: RequestAction) =>
    http.post<ModerationRequest>(`${one(id)}/action`, action);

/** The books «Купили» found in the catalogue, from its 409 looks_present. */
export function looksPresentHits(body: unknown): CatalogHit[] {
    if (body && typeof body === 'object' && 'catalog' in body) {
        const hits = (body as { catalog: unknown }).catalog;
        if (Array.isArray(hits)) return hits as CatalogHit[];
    }
    return [];
}
