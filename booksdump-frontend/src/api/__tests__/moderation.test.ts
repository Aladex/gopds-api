import {
    listModerationUploads,
    getModerationUpload,
    decideUpload,
    originalFileURL,
} from '@/api/moderation';

const CSRF = 'csrf-from-cookie';

let fetchSpy: ReturnType<typeof vi.fn>;

const ok = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });

beforeEach(() => {
    Object.defineProperty(document, 'cookie', {
        configurable: true,
        get: () => `csrf_token=${CSRF}`,
        set: () => undefined,
    });
    fetchSpy = vi.fn().mockResolvedValue(ok({ uploads: [], has_more: false }));
    globalThis.fetch = fetchSpy as unknown as typeof fetch;
});

describe('moderation client', () => {
    it('lists one status, a page at a time', async () => {
        await listModerationUploads('approval_failed', 3);
        expect(fetchSpy.mock.calls[0][0]).toBe(
            '/api/moderation/uploads?status=approval_failed&page=3',
        );
    });

    it('reads one upload by its public id', async () => {
        fetchSpy.mockResolvedValue(ok({ id: 'u-1' }));
        await getModerationUpload('u-1');
        expect(fetchSpy.mock.calls[0][0]).toBe('/api/moderation/uploads/u-1');
    });

    it('posts a decision with its reason and the CSRF header', async () => {
        fetchSpy.mockResolvedValue(ok({ id: 'u-1' }));
        await decideUpload('u-1', 'reject', 'Этот перевод уже есть');
        const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
        expect(url).toBe('/api/moderation/uploads/u-1/verdict');
        expect(init.method).toBe('POST');
        expect(new Headers(init.headers).get('X-CSRF-Token')).toBe(CSRF);
        expect(JSON.parse(init.body as string)).toEqual({
            decision: 'reject',
            reason: 'Этот перевод уже есть',
        });
    });

    it('builds the original file address', () => {
        expect(originalFileURL('u-1')).toBe('/api/moderation/uploads/u-1/original');
    });
});
