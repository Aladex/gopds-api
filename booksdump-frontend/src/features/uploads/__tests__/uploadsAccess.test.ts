import * as uploadsApi from '@/api/uploads';
import * as moderationApi from '@/api/moderation';
import { ApiError } from '@/api/errors';
import {
    changedSince,
    closeUploadsAccess,
    loadUploadsAccess,
    markUploadsSeen,
    notePending,
    resetUploadsAccess,
    useUploadsAccessFor,
} from '@/features/uploads/uploadsAccess';
import { ownUpload } from '@/features/uploads/__tests__/fixtures';
import { renderHook, act } from '@testing-library/react';

vi.mock('@/api/uploads', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/api/uploads')>();
    return { ...actual, listUploads: vi.fn() };
});
vi.mock('@/api/moderation', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/api/moderation')>();
    return { ...actual, listModerationUploads: vi.fn() };
});

const uploads = vi.mocked(uploadsApi);
const moderation = vi.mocked(moderationApi);
const reader = { username: 'irina_k', is_moderator: true };

const ordinary = { username: 'irina_k', is_moderator: false };

const current = (user: { username: string; is_moderator: boolean } = reader) =>
    renderHook(() => useUploadsAccessFor(user)).result.current;

type Reader = { username: string; is_moderator: boolean } | null;

/** A list answer the test releases when it chooses. */
function deferred<T>() {
    let resolve!: (value: T) => void;
    let reject!: (reason: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
    });
    return { promise, resolve, reject };
}

const notFound = () => new ApiError('not_found', 404, { body: { error: 'not_found' } });

const settle = () =>
    act(async () => {
        for (let i = 0; i < 6; i++) await Promise.resolve();
    });

describe('uploadsAccess', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        window.localStorage.clear();
        resetUploadsAccess();
    });

    it('calls a status the reader has not seen news, and a seen one not', () => {
        const draft = ownUpload({ id: 'a', status: 'draft' });
        expect(changedSince([draft], {})).toBe(true);
        expect(changedSince([draft], { a: 'draft' })).toBe(false);
        expect(changedSince([draft], { a: 'processing' })).toBe(true);
        expect(changedSince([ownUpload({ id: 'b', status: 'processing' })], {})).toBe(false);
    });

    it('opens to a reader the list answers, with the queue length for a moderator', async () => {
        uploads.listUploads.mockResolvedValue({
            uploads: [ownUpload({ status: 'draft' })],
            has_more: false,
        });
        moderation.listModerationUploads.mockResolvedValue({
            uploads: Array(20).fill(null),
            has_more: true,
        });
        await act(() => loadUploadsAccess('irina_k', true, true));
        expect(current()).toMatchObject({ available: true, changed: true, pending: '20+' });
    });

    it('stays closed to a reader the list answers 404', async () => {
        uploads.listUploads.mockRejectedValue(
            new ApiError('not_found', 404, { body: { error: 'not_found' } }),
        );
        await act(() => loadUploadsAccess('irina_k', false, true));
        expect(current(ordinary).available).toBe(false);
    });

    it('clears the changed mark once the uploads are seen', async () => {
        const list = [ownUpload({ status: 'rejected' })];
        uploads.listUploads.mockResolvedValue({ uploads: list, has_more: false });
        await act(() => loadUploadsAccess('irina_k', false, true));
        expect(current(ordinary).changed).toBe(true);
        act(() => markUploadsSeen('irina_k', list));
        expect(current(ordinary).changed).toBe(false);
    });

    it('takes the queue length from the queue page itself, which is newer', async () => {
        uploads.listUploads.mockResolvedValue({ uploads: [], has_more: false });
        moderation.listModerationUploads.mockResolvedValue({
            uploads: Array(3).fill(null),
            has_more: false,
        });
        await act(() => loadUploadsAccess('irina_k', true, true));
        expect(current().pending).toBe('3');

        act(() => notePending('irina_k', 4, false));
        expect(current().pending).toBe('4');
        act(() => notePending('irina_k', 0, false));
        expect(current().pending).toBeUndefined();
        act(() => notePending('someone_else', 7, false));
        expect(current().pending).toBeUndefined();
    });

    // The reviewer's probe (phase 8 review, B1): the same username signs back
    // in without its moderator role, under an audience that admits only
    // moderators. The allow it had must not outlive the role.
    it('retires the allow when the same account signs back in without its moderator role', async () => {
        uploads.listUploads.mockResolvedValue({ uploads: [], has_more: false });
        moderation.listModerationUploads.mockResolvedValue({ uploads: [], has_more: false });
        await act(() => loadUploadsAccess('irina_k', true, true));
        const hook = renderHook(({ user }: { user: Reader }) => useUploadsAccessFor(user), {
            initialProps: { user: reader as Reader },
        });
        expect(hook.result.current.available).toBe(true);

        uploads.listUploads.mockRejectedValue(notFound());
        act(() => hook.rerender({ user: null }));
        act(() => hook.rerender({ user: ordinary }));
        await settle();
        expect(hook.result.current.available).toBe(false);
        expect(uploads.listUploads).toHaveBeenCalledTimes(2);
    });

    it('asks again for the same reader once the signed-in identity changed', async () => {
        uploads.listUploads.mockResolvedValue({ uploads: [], has_more: false });
        moderation.listModerationUploads.mockResolvedValue({ uploads: [], has_more: false });
        await act(() => loadUploadsAccess('irina_k', true, true));
        const hook = renderHook(() => useUploadsAccessFor(reader));
        expect(hook.result.current.available).toBe(true);

        uploads.listUploads.mockRejectedValue(notFound());
        act(() => resetUploadsAccess());
        await settle();
        expect(uploads.listUploads).toHaveBeenCalledTimes(2);
        expect(hook.result.current.available).toBe(false);
    });

    it('drops an answer asked for under an identity that is gone', async () => {
        const older = deferred<{ uploads: never[]; has_more: boolean }>();
        const newer = deferred<{ uploads: never[]; has_more: boolean }>();
        uploads.listUploads.mockReturnValueOnce(older.promise).mockReturnValueOnce(newer.promise);
        moderation.listModerationUploads.mockResolvedValue({ uploads: [], has_more: false });

        const hook = renderHook(() => useUploadsAccessFor(ordinary));
        await settle();
        expect(uploads.listUploads).toHaveBeenCalledTimes(1);
        act(() => resetUploadsAccess());
        await settle();
        expect(uploads.listUploads).toHaveBeenCalledTimes(2);

        // The older session's allow lands first, then the current one's no.
        older.resolve({ uploads: [], has_more: false });
        await settle();
        newer.reject(notFound());
        await settle();
        expect(hook.result.current.available).toBe(false);
    });

    it('closes for the reader once the feature itself answers 404', async () => {
        uploads.listUploads.mockResolvedValue({ uploads: [], has_more: false });
        await act(() => loadUploadsAccess('irina_k', false, true));
        const hook = renderHook(() => useUploadsAccessFor(ordinary));
        expect(hook.result.current.available).toBe(true);

        act(() => closeUploadsAccess('irina_k'));
        expect(hook.result.current.available).toBe(false);
        act(() => closeUploadsAccess('someone_else'));
        expect(hook.result.current.available).toBe(false);
        expect(uploads.listUploads).toHaveBeenCalledTimes(1);
    });

    // Review round 2, R1: the page's 404 arrives while the hook's first ask
    // is still out, before any answer is stored.
    it('keeps the page 404 over an older first ask that answers allow later', async () => {
        const older = deferred<{ uploads: never[]; has_more: boolean }>();
        uploads.listUploads.mockReturnValueOnce(older.promise);
        const hook = renderHook(() => useUploadsAccessFor(ordinary));
        await settle();
        expect(uploads.listUploads).toHaveBeenCalledTimes(1);

        act(() => closeUploadsAccess('irina_k'));
        expect(hook.result.current.available).toBe(false);
        older.resolve({ uploads: [], has_more: false });
        await settle();
        expect(hook.result.current.available).toBe(false);
        expect(uploads.listUploads).toHaveBeenCalledTimes(1);
    });

    it('lets no other account close a first ask still out', async () => {
        const pending = deferred<{ uploads: never[]; has_more: boolean }>();
        uploads.listUploads.mockReturnValueOnce(pending.promise);
        const hook = renderHook(() => useUploadsAccessFor(ordinary));
        await settle();

        act(() => closeUploadsAccess('someone_else'));
        pending.resolve({ uploads: [], has_more: false });
        await settle();
        expect(hook.result.current.available).toBe(true);
    });

    // Review round 2, R2: two forced asks for the same identity in one
    // session; the older allow lands first, then the newer 404.
    it('keeps the newer of two forced asks when the older answers first', async () => {
        uploads.listUploads.mockResolvedValueOnce({ uploads: [], has_more: false });
        await act(() => loadUploadsAccess('irina_k', false, true));
        const hook = renderHook(() => useUploadsAccessFor(ordinary));
        expect(hook.result.current.available).toBe(true);

        const older = deferred<{ uploads: never[]; has_more: boolean }>();
        const newer = deferred<{ uploads: never[]; has_more: boolean }>();
        uploads.listUploads.mockReturnValueOnce(older.promise).mockReturnValueOnce(newer.promise);
        let first!: Promise<void>;
        let second!: Promise<void>;
        act(() => {
            first = loadUploadsAccess('irina_k', false, true);
            second = loadUploadsAccess('irina_k', false, true);
        });
        older.resolve({ uploads: [], has_more: false });
        await act(() => first);
        newer.reject(notFound());
        await act(() => second);
        expect(hook.result.current.available).toBe(false);
    });
});
