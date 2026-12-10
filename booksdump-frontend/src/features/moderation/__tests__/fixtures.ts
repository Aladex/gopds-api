import type { ModerationUpload } from '@/api/moderation';

// One anchor and offsets: no calendar literals in tests.
const now = Date.now();
const hoursAgo = (hours: number) => new Date(now - hours * 3_600_000).toISOString();

export const moderationUpload = (over: Partial<ModerationUpload> = {}): ModerationUpload => ({
    id: '6f1c2b1e-0000-4000-8000-000000000001',
    status: 'pending',
    error_class: null,
    original_name: 'glazkov-stihi.fb2',
    kind: 'fb2',
    original_size: 1_258_291,
    created_at: hoursAgo(2),
    sent_at: hoursAgo(1),
    uploader: { id: 7, username: 'irina_k' },
    meta: {
        title: 'Стихи разных лет',
        authors: [{ first: 'Николай', last: 'Глазков' }],
        lang: 'ru',
    },
    similar_books: [],
    other_edition: false,
    same_file_upload_id: null,
    catalog_book_id: null,
    decided_by: null,
    decided_by_name: null,
    decided_at: null,
    decision_reason: null,
    can_read: true,
    can_approve: true,
    can_reject: true,
    can_retry: false,
    ...over,
});
