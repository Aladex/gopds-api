import type { OwnRequest, PublicRequest, RequestsSummary } from '@/api/requests';
import type { ModerationRequest } from '@/api/moderationRequests';

// One anchor and offsets: no calendar literals in tests.
const now = Date.now();
export const daysAgo = (days: number) => new Date(now - days * 86_400_000).toISOString();

export const publicRequest = (over: Partial<PublicRequest> = {}): PublicRequest => ({
    id: '7e1c0d52-0000-4000-8000-000000000001',
    title: 'Оккульттрегер',
    author: 'Алексей Сальников',
    voters: 5,
    status: 'waiting',
    you_wait: false,
    ...over,
});

export const ownRequest = (over: Partial<OwnRequest> = {}): OwnRequest => ({
    ...publicRequest(),
    filed_by_you: true,
    voted_at: daysAgo(12),
    status_changed_at: daysAgo(12),
    changed: false,
    you_wait: true,
    ...over,
});

export const summary = (over: Partial<RequestsSummary> = {}): RequestsSummary => ({
    open_own: 2,
    open_limit: 10,
    changed: 0,
    can_upload: true,
    ...over,
});

export const moderationRequest = (over: Partial<ModerationRequest> = {}): ModerationRequest => ({
    ...publicRequest(),
    lang: 'ru',
    filer: { id: 7, username: 'irina_k' },
    claimed_by: null,
    claimed_at: null,
    bought_at: null,
    created_at: daysAgo(12),
    open_complaints: 0,
    pending_matches: 0,
    votes: [],
    matches: [],
    complaints: [],
    uploads: [],
    reason_class: null,
    reason_text: null,
    decided_by: null,
    ...over,
});
