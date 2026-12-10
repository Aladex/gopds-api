import { http } from '@/api/http';

/**
 * «Мам, купи»: readers' requests to buy a book for the library. The server
 * answers 404 to all of it while requests are not open to this reader
 * (requests.audience), which is how the entry points know whether to show
 * themselves. Every view is the public or the owner's one: who filed or
 * voted, links and comments are never in them.
 */

export type RequestStatus =
    | 'waiting'
    | 'claimed'
    | 'bought'
    | 'appeared'
    | 'not_possible'
    | 'removed'
    | 'merged'
    | 'abandoned';

/** How an appeared request's book came: the line the «Появились» tab writes. */
export type RequestSource = 'bought' | 'upload' | 'archive' | 'free' | 'catalog';

/** The three public tabs. */
export type RequestTab = 'waiting' | 'buying' | 'appeared';

export const REQUEST_TABS: readonly RequestTab[] = ['waiting', 'buying', 'appeared'];

/** The statuses a request is still open in. */
export const OPEN_STATUSES: ReadonlySet<RequestStatus> = new Set(['waiting', 'claimed', 'bought']);

/** A request as any admitted reader sees it. */
export interface PublicRequest {
    id: string;
    title: string;
    author: string;
    voters: number;
    status: RequestStatus;
    you_wait: boolean;
    merged_into?: string;
    book_id?: number;
    source?: RequestSource;
    closed_at?: string;
    voters_at_close?: number;
}

/** A request in its filer's or a voter's own list. */
export interface OwnRequest extends PublicRequest {
    filed_by_you: boolean;
    voted_at?: string;
    status_changed_at: string;
    changed: boolean;
    reason_class?: string;
    reason_text?: string;
}

/** What the section asks first; a 404 hides it. */
export interface RequestsSummary {
    open_own: number;
    open_limit: number;
    /** The reader's requests that changed since they last looked. */
    changed: number;
    /** Whether uploads are open to this reader: «У меня есть файл». */
    can_upload: boolean;
}

export interface RequestPage {
    items: PublicRequest[];
    counts: Record<RequestTab, number>;
}

/** A catalogue book the form shows before sending. */
export interface CatalogHit {
    book_id: number;
    title: string;
    authors: string;
    lang: string;
    added: string;
}

export interface CheckAnswer {
    catalog: CatalogHit[];
    /** The open request a create would join, if any. */
    request: PublicRequest | null;
    open_own: number;
    open_limit: number;
}

export interface RequestForm {
    title: string;
    author: string;
    link: string;
    comment: string;
    /** The language the reader wants the book in; left out, their books language. */
    lang?: string;
    /** The catalogue books the reader saw and sent anyway. */
    saw_book_ids?: number[];
}

export interface CreateAnswer {
    result: 'created' | 'joined';
    request: OwnRequest;
}

export interface MinePage {
    items: OwnRequest[];
    open_own: number;
    open_limit: number;
}

const BASE = '/requests';
const one = (id: string) => `${BASE}/${encodeURIComponent(id)}`;

export const getSummary = (signal?: AbortSignal) =>
    http.get<RequestsSummary>(`${BASE}/summary`, { signal });

export const listRequests = (tab: RequestTab, page = 1, signal?: AbortSignal) =>
    http.get<RequestPage>(BASE, { query: { tab, page }, signal });

export const getRequest = (id: string, signal?: AbortSignal) =>
    http.get<PublicRequest>(one(id), { signal });

/** lookup is the search card's «эту книгу уже просили купить». */
export const lookup = (q: string, signal?: AbortSignal) =>
    http.get<{ items: PublicRequest[] }>(`${BASE}/lookup`, { query: { q }, signal });

export const check = (title: string, author: string, lang?: string) =>
    http.post<CheckAnswer>(`${BASE}/check`, lang ? { title, author, lang } : { title, author });

export const createRequest = (body: RequestForm) => http.post<CreateAnswer>(BASE, body);

/** vote is «Я тоже жду», with the voter's own link and comment if given. */
export const vote = (id: string, body?: { link?: string; comment?: string }) =>
    http.post<{ request: OwnRequest }>(`${one(id)}/vote`, body);

/** unvote is «Мне уже не нужно». */
export const unvote = (id: string) => http.delete<{ result: string }>(`${one(id)}/vote`);

export const complain = (id: string, note: string) =>
    http.post<{ result: string }>(`${one(id)}/complaint`, { note });

export const listMine = (signal?: AbortSignal) => http.get<MinePage>(`${BASE}/mine`, { signal });

export const markMineSeen = () => http.post<{ result: string }>(`${BASE}/mine/seen`);

/** linkUpload ties one of the reader's uploads to an open request. */
export const linkUpload = (id: string, uploadId: string) =>
    http.post<{ result: string }>(`${one(id)}/uploads`, { upload_id: uploadId });

/** The code a refused request route answers with, if it said one. */
export function errorCode(body: unknown): string | undefined {
    if (body && typeof body === 'object' && 'error' in body) {
        const code = (body as { error: unknown }).error;
        return typeof code === 'string' ? code : undefined;
    }
    return undefined;
}

/** The per-field codes of a 422 answer. */
export function fieldCodes(body: unknown): Record<string, string> {
    if (body && typeof body === 'object' && 'fields' in body) {
        const fields = (body as { fields: unknown }).fields;
        if (fields && typeof fields === 'object') return fields as Record<string, string>;
    }
    return {};
}
