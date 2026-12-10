import * as uploadsApi from '@/api/uploads';
import * as moderationApi from '@/api/moderation';
import { ApiError } from '@/api/errors';
import {
    changedSince,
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

const current = () => renderHook(() => useUploadsAccessFor(reader)).result.current;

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
        expect(current().available).toBe(false);
    });

    it('clears the changed mark once the uploads are seen', async () => {
        const list = [ownUpload({ status: 'rejected' })];
        uploads.listUploads.mockResolvedValue({ uploads: list, has_more: false });
        await act(() => loadUploadsAccess('irina_k', false, true));
        expect(current().changed).toBe(true);
        act(() => markUploadsSeen('irina_k', list));
        expect(current().changed).toBe(false);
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
});
