import { uploadFile, listUploads, sendUpload, uploadFileURL } from '@/api/uploads';
import { notifyAuthIdentityChanged } from '@/api/http';

// The upload goes through XMLHttpRequest, the one browser transport that
// reports how much of a body has been sent. The fake below records what the
// client asks of it and answers when the test says so.

const CSRF = 'csrf-from-cookie';

class FakeXHR {
    static last: FakeXHR | null = null;
    static all: FakeXHR[] = [];
    method = '';
    url = '';
    headers: Record<string, string> = {};
    withCredentials = false;
    body: unknown = null;
    status = 0;
    responseText = '';
    aborted = false;
    upload: { onprogress: ((event: ProgressEvent) => void) | null } = { onprogress: null };
    onload: (() => void) | null = null;
    onerror: (() => void) | null = null;
    onabort: (() => void) | null = null;

    constructor() {
        FakeXHR.last = this;
        FakeXHR.all.push(this);
    }
    open(method: string, url: string) {
        this.method = method;
        this.url = url;
    }
    setRequestHeader(name: string, value: string) {
        this.headers[name] = value;
    }
    send(body: unknown) {
        this.body = body;
    }
    abort() {
        this.aborted = true;
        this.onabort?.();
    }
    respond(status: number, body: unknown) {
        this.status = status;
        this.responseText = typeof body === 'string' ? body : JSON.stringify(body);
        this.onload?.();
    }
    progress(loaded: number, total: number) {
        this.upload.onprogress?.({ lengthComputable: true, loaded, total } as ProgressEvent);
    }
}

function setCsrfCookie(value: string | null) {
    Object.defineProperty(document, 'cookie', {
        configurable: true,
        get: () => (value === null ? '' : `other=1; csrf_token=${value}`),
        set: () => undefined,
    });
}

const book = () => new File(['<FictionBook/>'], 'Стихи разных лет.fb2', { type: '' });

let fetchSpy: ReturnType<typeof vi.fn>;

beforeEach(() => {
    FakeXHR.last = null;
    FakeXHR.all = [];
    vi.stubGlobal('XMLHttpRequest', FakeXHR);
    setCsrfCookie(CSRF);
    fetchSpy = vi.fn();
    globalThis.fetch = fetchSpy as unknown as typeof fetch;
});

afterEach(() => {
    vi.unstubAllGlobals();
});

describe('uploadFile', () => {
    it('posts the raw file with the CSRF header, the encoded name and the session cookie', async () => {
        const pending = uploadFile(book(), () => undefined, new AbortController().signal);
        const xhr = FakeXHR.last!;

        expect(xhr.method).toBe('POST');
        expect(xhr.url).toBe('/api/uploads');
        expect(xhr.headers['X-CSRF-Token']).toBe(CSRF);
        expect(xhr.headers['X-Upload-Filename']).toBe(encodeURIComponent('Стихи разных лет.fb2'));
        expect(xhr.headers['Content-Type']).toBe('application/octet-stream');
        expect(xhr.withCredentials).toBe(true);
        expect(xhr.body).toBeInstanceOf(File);

        xhr.respond(202, { id: 'u-1', status: 'processing' });
        await expect(pending).resolves.toEqual({ result: 'accepted', id: 'u-1' });
    });

    it('reports how much of the body has been sent', async () => {
        const seen: Array<[number, number]> = [];
        const pending = uploadFile(
            book(),
            (sent, total) => seen.push([sent, total]),
            new AbortController().signal,
        );
        FakeXHR.last!.progress(10, 40);
        FakeXHR.last!.progress(40, 40);
        FakeXHR.last!.respond(202, { id: 'u-2', status: 'processing' });
        await pending;
        expect(seen).toEqual([
            [10, 40],
            [40, 40],
        ]);
    });

    it('reads the two "already there" answers', async () => {
        const inCatalog = uploadFile(book(), () => undefined, new AbortController().signal);
        FakeXHR.last!.respond(200, { result: 'exists', book_id: 77 });
        await expect(inCatalog).resolves.toEqual({ result: 'exists', bookId: 77 });

        const mine = uploadFile(book(), () => undefined, new AbortController().signal);
        FakeXHR.last!.respond(200, { result: 'exists_upload', upload_id: 'u-9' });
        await expect(mine).resolves.toEqual({ result: 'exists_upload', id: 'u-9' });
    });

    it('turns a refusal into its class, from the body or from a gateway status', async () => {
        const quota = uploadFile(book(), () => undefined, new AbortController().signal);
        FakeXHR.last!.respond(429, { error: 'quota_daily' });
        await expect(quota).resolves.toEqual({ result: 'refused', errorClass: 'quota_daily' });

        // A gateway in front of the site answers 413 with a page, not JSON.
        const gateway = uploadFile(book(), () => undefined, new AbortController().signal);
        FakeXHR.last!.respond(413, '<html>Request Entity Too Large</html>');
        await expect(gateway).resolves.toEqual({ result: 'refused', errorClass: 'too_large' });

        const lost = uploadFile(book(), () => undefined, new AbortController().signal);
        FakeXHR.last!.onerror?.();
        await expect(lost).resolves.toEqual({ result: 'refused', errorClass: 'network' });
    });

    it('stops sending when the signal aborts', async () => {
        const controller = new AbortController();
        const pending = uploadFile(book(), () => undefined, controller.signal);
        controller.abort();
        expect(FakeXHR.last!.aborted).toBe(true);
        await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
    });

    it('refreshes an expired session once and sends again', async () => {
        fetchSpy.mockResolvedValue(new Response(null, { status: 200 }));
        const pending = uploadFile(book(), () => undefined, new AbortController().signal);
        const first = FakeXHR.last!;
        first.respond(401, { error: 'unauthorized' });
        await vi.waitFor(() => expect(FakeXHR.all).toHaveLength(2));
        expect(fetchSpy.mock.calls[0][0]).toBe('/api/refresh-token');
        FakeXHR.last!.respond(202, { id: 'u-3', status: 'processing' });
        await expect(pending).resolves.toEqual({ result: 'accepted', id: 'u-3' });
    });
});

// A file chosen while one reader is signed in must never be sent under
// another: the upload belongs to the auth identity it started in, as every
// request through http.ts does.
describe('uploadFile across an auth identity change', () => {
    const flush = async () => {
        for (let i = 0; i < 8; i++) await Promise.resolve();
    };

    // The reviewer's probe (phase 8 review, B2): the identity is replaced
    // while the file is on its way, then the old request's 401 arrives.
    it('does not send the file again after the identity was replaced before the answer', async () => {
        fetchSpy.mockResolvedValue(new Response(null, { status: 200 }));
        const pending = uploadFile(book(), () => undefined, new AbortController().signal);
        const first = FakeXHR.last!;
        notifyAuthIdentityChanged();
        first.respond(401, { error: 'unauthorized' });
        await flush();
        FakeXHR.all[1]?.respond(202, { id: 'accepted-under-new-session', status: 'processing' });
        await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
        expect(FakeXHR.all).toHaveLength(1);
        expect(fetchSpy).not.toHaveBeenCalled();
    });

    it('stops the file on its way up the moment the identity changes', async () => {
        const pending = uploadFile(book(), () => undefined, new AbortController().signal);
        notifyAuthIdentityChanged();
        expect(FakeXHR.last!.aborted).toBe(true);
        await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
    });

    it('does not refresh for a 401 whose identity was replaced before the client read it', async () => {
        fetchSpy.mockResolvedValue(new Response(null, { status: 200 }));
        const pending = uploadFile(book(), () => undefined, new AbortController().signal);
        FakeXHR.last!.respond(401, { error: 'unauthorized' });
        // Replaced after the answer came in, before the upload reacted to it.
        notifyAuthIdentityChanged();
        await flush();
        expect(fetchSpy).not.toHaveBeenCalled();
        expect(FakeXHR.all).toHaveLength(1);
        await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
    });

    it('does not send the file again when the identity changes during the refresh', async () => {
        let refreshed!: (response: Response) => void;
        fetchSpy.mockReturnValue(new Promise<Response>((resolve) => (refreshed = resolve)));
        const pending = uploadFile(book(), () => undefined, new AbortController().signal);
        FakeXHR.last!.respond(401, { error: 'unauthorized' });
        await vi.waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1));
        notifyAuthIdentityChanged();
        refreshed(new Response(null, { status: 200 }));
        await flush();
        expect(FakeXHR.all).toHaveLength(1);
        await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
    });
});

describe('upload owner calls', () => {
    it('lists a page of uploads', async () => {
        fetchSpy.mockResolvedValue(
            new Response(JSON.stringify({ uploads: [], has_more: false }), { status: 200 }),
        );
        await listUploads(2);
        expect(fetchSpy.mock.calls[0][0]).toBe('/api/uploads?page=2');
    });

    it('sends the edited fields with the other-edition mark and the CSRF header', async () => {
        fetchSpy.mockResolvedValue(new Response(JSON.stringify({ id: 'u-1' }), { status: 200 }));
        const meta = {
            title: 'T',
            authors: [{ first: 'A', last: 'B' }],
            series: '',
            series_number: 0,
            lang: 'ru',
            work_year: String(new Date().getFullYear() - 90),
        };
        await sendUpload('u-1', meta, true);
        const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
        expect(url).toBe('/api/uploads/u-1/send');
        expect(init.method).toBe('POST');
        expect(new Headers(init.headers).get('X-CSRF-Token')).toBe(CSRF);
        expect(JSON.parse(init.body as string)).toEqual({ meta, other_edition: true });
    });

    it('builds the file address of a format', () => {
        expect(uploadFileURL('u-1', 'epub')).toBe('/api/uploads/u-1/file/epub');
    });
});
