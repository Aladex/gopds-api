import { http } from '@/api/http';
import type { SimilarBook, UploadMeta } from '@/api/uploads';

/**
 * The moderators' side of user uploads: the queue by status, one upload with
 * everything known about it, the original file and the verdict. Only the
 * verdict and the original re-read the moderator flag from the database; the
 * reads go by the token's claim.
 */

/** Every status an upload can be in, as moderators see them. */
export type ModerationStatus =
    | 'receiving'
    | 'processing'
    | 'failed'
    | 'duplicate'
    | 'draft'
    | 'sending'
    | 'pending'
    | 'approving'
    | 'approved'
    | 'approval_failed'
    | 'rejected'
    | 'withdrawn';

/** The statuses the queue filters by, the waiting ones first. */
export const MODERATION_FILTERS: readonly ModerationStatus[] = [
    'pending',
    'approval_failed',
    'approved',
    'rejected',
    'withdrawn',
];

export interface ModerationUser {
    id: number;
    username: string;
}

/** A dropped picture, a dropped field or a warning from the parse. */
export interface UploadReport {
    dropped_images?: { id: string; reason: string }[];
    dropped_meta?: { field: string; reason: string }[];
    missing_words?: number;
    missing_sample?: string[];
    warnings?: string[];
}

export interface ModerationUpload {
    id: string;
    status: ModerationStatus;
    error_class: string | null;
    original_name: string;
    kind: 'epub' | 'fb2' | 'fb2zip';
    original_size: number;
    created_at: string;
    sent_at: string | null;
    /** Null once the uploader's account is gone. */
    uploader: ModerationUser | null;
    meta: UploadMeta | null;
    /** The detail only: what the file said, what the uploader made of it, what was published. */
    extracted_meta?: UploadMeta | null;
    edited_meta?: UploadMeta | null;
    final_meta?: UploadMeta | null;
    report?: UploadReport | null;
    similar_books: SimilarBook[];
    other_edition: boolean;
    same_file_upload_id: string | null;
    catalog_book_id: number | null;
    decided_by: number | null;
    decided_by_name: string | null;
    decided_at: string | null;
    decision_reason: string | null;
    can_read: boolean;
    can_approve: boolean;
    can_reject: boolean;
    can_retry: boolean;
    /** The catalogue's titles of the metadata's genre codes; an untitled code is not in it. */
    genre_titles?: Record<string, string>;
    /**
     * The detail only, and only while book requests are open to the
     * moderator: the request the uploader linked, and the open ones the file
     * looks like.
     */
    requests?: {
        linked: UploadRequest | null;
        similar: UploadRequest[];
    };
}

/** A book request as an upload's detail names it. */
export interface UploadRequest {
    id: string;
    title: string;
    author: string;
    voters: number;
    status: string;
}

export interface ModerationPage {
    uploads: ModerationUpload[];
    has_more: boolean;
}

export type Verdict = 'approve' | 'reject' | 'retry';

const BASE = '/moderation/uploads';

export const listModerationUploads = (status: ModerationStatus, page = 1, signal?: AbortSignal) =>
    http.get<ModerationPage>(BASE, { query: { status, page }, signal });

export const getModerationUpload = (id: string, signal?: AbortSignal) =>
    http.get<ModerationUpload>(`${BASE}/${encodeURIComponent(id)}`, { signal });

/** decideUpload records a verdict; a rejection needs its reason. */
export const decideUpload = (id: string, decision: Verdict, reason = '') =>
    http.post<ModerationUpload>(`${BASE}/${encodeURIComponent(id)}/verdict`, { decision, reason });

/** originalFileURL is the uploaded file as it came, for a moderator to download. */
export const originalFileURL = (id: string) =>
    `${import.meta.env.VITE_API_URL ?? ''}/api${BASE}/${encodeURIComponent(id)}/original`;
