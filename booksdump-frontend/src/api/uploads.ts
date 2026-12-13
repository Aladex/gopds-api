import {
    http,
    authGeneration,
    csrfToken,
    isCurrentAuthGeneration,
    onAuthIdentityChanged,
    refreshSession,
} from '@/api/http';

/**
 * The uploader's side of user uploads: sending a file, the list of one's own
 * uploads, the draft's send and withdraw, the files and the Kindle send. The
 * server answers 404 to all of it while uploads are not open to this reader,
 * which is how the entry points know whether to show themselves.
 */

/** A status as the uploader sees it: the server folds its inner steps away. */
export type UploadStatus =
    | 'processing'
    | 'failed'
    | 'duplicate'
    | 'draft'
    | 'sending'
    | 'pending'
    | 'approved'
    | 'rejected'
    | 'withdrawn';

export interface UploadPerson {
    first?: string;
    middle?: string;
    last?: string;
    nickname?: string;
}

/** What the file says the book is, after the uploader's edits if there were any. */
export interface UploadMeta {
    title: string;
    authors?: UploadPerson[];
    translators?: UploadPerson[];
    series?: string;
    series_number?: number;
    lang?: string;
    genres?: string[];
    annotation?: string;
    publisher?: string;
    /** The edition's year (FB2 publish-info), as the file has it. */
    year?: string;
    /** The book's own year (FB2 title-info): when it was written or first published. */
    work_year?: string;
    isbn?: string;
}

/** A catalogue book that looks like the upload, shown before it is sent. */
export interface SimilarBook {
    book_id: number;
    title: string;
    authors: string;
    lang: string;
}

export interface OwnUpload {
    id: string;
    status: UploadStatus;
    error_class: string | null;
    /** The moderator's reason, on a rejected upload only. */
    reason: string | null;
    original_name: string;
    kind: 'epub' | 'fb2' | 'fb2zip';
    created_at: string;
    meta: UploadMeta | null;
    similar_books: SimilarBook[];
    can_read: boolean;
    can_edit: boolean;
    can_withdraw: boolean;
    catalog_book_id: number | null;
}

export interface UploadPage {
    uploads: OwnUpload[];
    has_more: boolean;
}

/** The fields the draft form edits; the rest stays as the file has it. */
export interface UploadEdit {
    title: string;
    authors: UploadPerson[];
    series: string;
    series_number: number;
    lang: string;
    work_year: string;
}

/** What the site answered to a file. */
export type IntakeResult =
    | { result: 'accepted'; id: string }
    | { result: 'exists'; bookId: number }
    | { result: 'exists_upload'; id: string }
    | { result: 'refused'; errorClass: string };

/** The formats an upload is read and downloaded in. */
export type UploadFormat = 'fb2' | 'epub' | 'mobi';

const UPLOADS = '/api/uploads';

/** A refusal's class when the body did not name one: a gateway's own page. */
const CLASS_BY_STATUS: Record<number, string> = {
    413: 'too_large',
    415: 'unsupported_format',
    429: 'quota_daily',
};

function parseJSON(text: string): Record<string, unknown> | null {
    try {
        const value: unknown = JSON.parse(text);
        return value && typeof value === 'object' ? (value as Record<string, unknown>) : null;
    } catch {
        return null;
    }
}

function intakeAnswer(status: number, text: string): IntakeResult {
    const body = parseJSON(text);
    if (status === 202 && typeof body?.id === 'string') {
        return { result: 'accepted', id: body.id };
    }
    if (status === 200 && body?.result === 'exists' && typeof body.book_id === 'number') {
        return { result: 'exists', bookId: body.book_id };
    }
    if (status === 200 && body?.result === 'exists_upload' && typeof body.upload_id === 'string') {
        return { result: 'exists_upload', id: body.upload_id };
    }
    const named = typeof body?.error === 'string' ? body.error : undefined;
    return { result: 'refused', errorClass: named ?? CLASS_BY_STATUS[status] ?? 'unavailable' };
}

function abortError(): DOMException {
    return new DOMException('The upload was cancelled', 'AbortError');
}

/** One XHR of the file; resolves with the status and the body text. */
function sendOnce(
    file: File,
    onProgress: (sent: number, total: number) => void,
    signal: AbortSignal,
): Promise<{ status: number; text: string }> {
    return new Promise((resolve, reject) => {
        if (signal.aborted) {
            reject(abortError());
            return;
        }
        const xhr = new XMLHttpRequest();
        const stop = () => xhr.abort();
        signal.addEventListener('abort', stop, { once: true });
        const done = () => signal.removeEventListener('abort', stop);

        xhr.open('POST', `${import.meta.env.VITE_API_URL ?? ''}${UPLOADS}`);
        xhr.withCredentials = true;
        xhr.setRequestHeader('Content-Type', 'application/octet-stream');
        // The name is for display only; the header carries it percent-encoded
        // because a header cannot hold the Cyrillic most names are written in.
        xhr.setRequestHeader('X-Upload-Filename', encodeURIComponent(file.name));
        const token = csrfToken();
        if (token) {
            xhr.setRequestHeader('X-CSRF-Token', token);
        }
        xhr.upload.onprogress = (event) => {
            if (event.lengthComputable) {
                onProgress(event.loaded, event.total);
            }
        };
        xhr.onload = () => {
            done();
            resolve({ status: xhr.status, text: xhr.responseText });
        };
        xhr.onerror = () => {
            done();
            resolve({ status: 0, text: '' });
        };
        xhr.onabort = () => {
            done();
            reject(abortError());
        };
        xhr.send(file);
    });
}

/**
 * uploadFile sends a book file to the site and says what became of it.
 *
 * XMLHttpRequest rather than fetch: fetch reports nothing about a body on its
 * way up, and a 60 MB book on a slow line needs a bar that moves. The access
 * cookie lives minutes, so a 401 refreshes it once and sends the file again,
 * as every other request does through http.ts. A dropped connection is a
 * refusal of its own class, so the sheet can offer to try again; cancelling
 * rejects with an AbortError.
 */
export async function uploadFile(
    file: File,
    onProgress: (sent: number, total: number) => void,
    signal: AbortSignal,
): Promise<IntakeResult> {
    // The file belongs to the identity signed in when it was chosen, which
    // is when the sheet starts it. A change of identity stops the request on
    // its way up, and a 401 is refreshed and the file sent again only while
    // that identity is still the installed one, checked before the refresh
    // and again before the replay, as request() does for every other call.
    const generation = authGeneration();
    const controller = new AbortController();
    const stop = () => controller.abort();
    if (signal.aborted) stop();
    signal.addEventListener('abort', stop, { once: true });
    const unsubscribe = onAuthIdentityChanged(stop);
    try {
        let answer = await sendOnce(file, onProgress, controller.signal);
        if (answer.status === 401) {
            if (!isCurrentAuthGeneration(generation)) throw abortError();
            if (await refreshSession()) {
                if (!isCurrentAuthGeneration(generation)) throw abortError();
                answer = await sendOnce(file, onProgress, controller.signal);
            }
        }
        if (answer.status === 0) {
            return { result: 'refused', errorClass: 'network' };
        }
        return intakeAnswer(answer.status, answer.text);
    } finally {
        unsubscribe();
        signal.removeEventListener('abort', stop);
    }
}

/** listUploads is a page of the reader's own uploads, newest first. */
export const listUploads = (page = 1, signal?: AbortSignal) =>
    http.get<UploadPage>('/uploads', { query: { page }, signal });

/** getUpload is one of the reader's uploads as it is now. */
export const getUpload = (id: string, signal?: AbortSignal) =>
    http.get<OwnUpload>(`/uploads/${encodeURIComponent(id)}`, { signal });

/** sendUpload sends a draft to the moderators with the reader's edits. */
export const sendUpload = (id: string, meta: UploadEdit, otherEdition: boolean) =>
    http.post<OwnUpload>(`/uploads/${encodeURIComponent(id)}/send`, {
        meta,
        other_edition: otherEdition,
    });

/** withdrawUpload takes a draft or a pending upload back. */
export const withdrawUpload = (id: string) =>
    http.post<OwnUpload>(`/uploads/${encodeURIComponent(id)}/withdraw`);

/** sendUploadToKindle mails the upload's EPUB to the reader's Kindle address. */
export const sendUploadToKindle = (id: string) =>
    http.post<{ status: string }>(`/uploads/${encodeURIComponent(id)}/kindle`);

/** uploadFileURL is where a format of the upload is downloaded from. */
export const uploadFileURL = (id: string, format: UploadFormat) =>
    `${import.meta.env.VITE_API_URL ?? ''}${UPLOADS}/${encodeURIComponent(id)}/file/${format}`;
