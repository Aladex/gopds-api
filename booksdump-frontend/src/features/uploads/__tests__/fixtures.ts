import type { OwnUpload } from '@/api/uploads';

// One anchor and offsets: no calendar literals in tests.
const now = Date.now();
const minutesAgo = (minutes: number) => new Date(now - minutes * 60_000).toISOString();

export const ownUpload = (over: Partial<OwnUpload> = {}): OwnUpload => ({
    id: '0b7d2c1e-0000-4000-8000-00000000000a',
    status: 'draft',
    error_class: null,
    reason: null,
    original_name: 'glazkov-stihi.fb2',
    kind: 'fb2',
    created_at: minutesAgo(5),
    meta: {
        title: 'Стихи разных лет',
        authors: [{ first: 'Николай', middle: 'Иванович', last: 'Глазков' }],
        series: '',
        lang: 'ru',
        genres: ['poetry'],
    },
    similar_books: [],
    can_read: true,
    can_edit: true,
    can_withdraw: true,
    catalog_book_id: null,
    ...over,
});
