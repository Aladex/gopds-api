-- 90: book purchase requests («Мам, купи», plan 2026-12-09-mom-buy, phase 2).
--
--   * book_request: one request for a book, public from the moment it is
--     filed. The CHECKs carry what a later bug must not be able to write: a
--     claim only on a claimed or bought request, a book and its source only
--     on an appeared one, a reason from the closed set of its status, a merge
--     target only on a merged one, a close time exactly on a final status, and
--     the matcher's candidate walk as all four columns or none.
--   * book_request_vote: who wants it, the filer included; voters is always
--     their count.
--   * book_request_match: a catalog book proposed for a request, the «Нет»
--     pairs a moderator rejected, and the books a reader saw in the form and
--     sent the request anyway (info, never proposed).
--   * book_request_event: the signed log; every moderator decision writes one,
--     with the moderator's login as it was then.
--   * book_request_complaint, book_request_upload: complaints, and uploads a
--     reader linked to a request.
--   * book_request_inbox: books whose matchable state may have changed, marked
--     in the transaction that changed them; every mark or refresh of one takes
--     a fresh generation from book_request_inbox_generation_seq.
--   * book_request_matcher: the matcher job's one row of counters.
--   * book_request_mail: the outbox of request mails, one per request, user
--     and kind.
--
-- Deleting an account keeps the requests it filed and the decisions it made:
-- filer_id, claimed_by, decided_by, actor_id and resolved_by go NULL, and the
-- logins kept beside them keep decisions signed. database.DeleteUser first
-- removes the account's votes, complaints and unsent mails and releases its
-- claims, so a vote or a claimed request can never lose its user.
--
-- Locks: the two parents of this file's foreign keys, auth_user then
-- book_upload, in SHARE ROW EXCLUSIVE mode (the mode their foreign keys take
-- anyway), NOWAIT, before any DDL. A writer on either makes the file fail at
-- once with lock_not_available and startup tries it again
-- (cmd/gopds/init_migrations.go); readers do not conflict with this mode. No
-- lock_timeout: nothing below waits for a lock this statement does not already
-- hold. Everything else is a new table; nothing refers to opds_catalog_book.

LOCK TABLE public.auth_user, public.book_upload IN SHARE ROW EXCLUSIVE MODE NOWAIT;

CREATE TABLE public.book_request (
    id                bigserial PRIMARY KEY,
    public_id         uuid        NOT NULL DEFAULT gen_random_uuid(),
    -- NULL once the filer's account is deleted; the request stays public.
    filer_id          integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    title             text        NOT NULL,
    author            text        NOT NULL DEFAULT '',
    lang              text        NOT NULL DEFAULT '',
    -- requestmatch.TitleKey; '' when the title may not be grouped.
    title_key         text        NOT NULL,
    -- authornorm.SearchKey(title + ' ' + author), for the lookup.
    search_text       text        NOT NULL,
    author_entity_ids uuid[]      NOT NULL DEFAULT '{}',
    status            text        NOT NULL,
    voters            integer     NOT NULL DEFAULT 0,
    claimed_by        integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    claimed_at        timestamptz,
    bought_at         timestamptz,
    book_id           integer,
    source            text,
    reason_class      text,
    reason_text       text,
    merged_into       bigint REFERENCES public.book_request (id),
    voters_at_close   integer,
    decided_by        integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    -- The deciding moderator's login as it was at the decision.
    decided_by_name   text,
    closed_at         timestamptz,
    status_changed_at timestamptz NOT NULL DEFAULT now(),
    backfilled_at     timestamptz,
    swept_at          timestamptz,
    -- The matcher's candidate walk in progress (plan Task 3.0).
    walk_kind         text,
    walk_after_title  text,
    walk_after_id     bigint,
    walk_started_at   timestamptz,
    -- Pages the walk in progress has read, over every pass it spans.
    walk_pages        integer,
    open_complaints   integer     NOT NULL DEFAULT 0,
    created_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT book_request_public_id_key UNIQUE (public_id),
    CONSTRAINT book_request_status_check CHECK (status IN ('waiting', 'claimed', 'bought', 'appeared',
        'not_possible', 'removed', 'merged', 'abandoned')),
    CONSTRAINT book_request_text_check CHECK (char_length(title) BETWEEN 1 AND 300 AND char_length(author) <= 200
        AND char_length(lang) <= 16 AND (reason_text IS NULL OR char_length(reason_text) <= 1000)),
    CONSTRAINT book_request_counts_check CHECK (voters >= 0 AND open_complaints >= 0
        AND (voters_at_close IS NULL OR voters_at_close >= 0)),
    -- A claim lives exactly on a claimed or bought request. A bought one may
    -- lose its claimer only to an account deletion; a claimed one never does
    -- (database.DeleteUser releases it first).
    CONSTRAINT book_request_claim_check CHECK ((claimed_at IS NOT NULL) = (status IN ('claimed', 'bought'))
        AND (claimed_by IS NULL OR status IN ('claimed', 'bought'))
        AND (status <> 'claimed' OR claimed_by IS NOT NULL)),
    CONSTRAINT book_request_bought_check CHECK (status <> 'bought' OR bought_at IS NOT NULL),
    CONSTRAINT book_request_appeared_check CHECK ((book_id IS NOT NULL) = (status = 'appeared')
        AND (source IS NOT NULL) = (status = 'appeared')),
    CONSTRAINT book_request_source_check CHECK (source IS NULL
        OR source IN ('bought', 'upload', 'archive', 'free', 'catalog')),
    -- coalesce: a NULL class makes IN unknown, which a CHECK would let pass.
    CONSTRAINT book_request_reason_check CHECK (coalesce(CASE status
        WHEN 'not_possible' THEN reason_class IN ('no_ebook', 'region', 'too_expensive', 'other')
        WHEN 'removed' THEN reason_class IN ('not_a_book', 'duplicate', 'rude_or_ad', 'banned', 'other')
        ELSE reason_class IS NULL AND reason_text IS NULL END, false)),
    CONSTRAINT book_request_merged_check CHECK ((merged_into IS NOT NULL) = (status = 'merged')
        AND (merged_into IS NULL OR merged_into <> id)),
    CONSTRAINT book_request_closed_check CHECK ((closed_at IS NOT NULL)
        = (status IN ('appeared', 'not_possible', 'removed', 'merged', 'abandoned'))),
    CONSTRAINT book_request_decided_check CHECK (decided_by IS NULL OR decided_by_name IS NOT NULL),
    CONSTRAINT book_request_walk_check CHECK ((walk_kind IS NULL) = (walk_after_title IS NULL)
        AND (walk_kind IS NULL) = (walk_after_id IS NULL) AND (walk_kind IS NULL) = (walk_started_at IS NULL)
        AND (walk_kind IS NULL) = (walk_pages IS NULL) AND (walk_pages IS NULL OR walk_pages > 0)
        AND (walk_kind IS NULL OR walk_kind IN ('backfill', 'sweep')))
);

CREATE INDEX book_request_open_voters_idx ON public.book_request (status, voters DESC, id)
    WHERE status IN ('waiting', 'claimed', 'bought');
CREATE INDEX book_request_open_title_key_idx ON public.book_request (title_key)
    WHERE status IN ('waiting', 'claimed', 'bought');
CREATE INDEX book_request_filer_idx ON public.book_request (filer_id, status);
CREATE INDEX book_request_appeared_idx ON public.book_request (status, closed_at DESC) WHERE status = 'appeared';
CREATE INDEX book_request_merged_into_idx ON public.book_request (merged_into) WHERE merged_into IS NOT NULL;
-- Deleting an account nulls these through the indexes.
CREATE INDEX book_request_claimed_by_idx ON public.book_request (claimed_by) WHERE claimed_by IS NOT NULL;
CREATE INDEX book_request_decided_by_idx ON public.book_request (decided_by) WHERE decided_by IS NOT NULL;

CREATE TABLE public.book_request_vote (
    request_id bigint      NOT NULL REFERENCES public.book_request (id),
    user_id    integer     NOT NULL REFERENCES public.auth_user (id),
    link       text        NOT NULL DEFAULT '',
    comment    text        NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    seen_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT book_request_vote_pkey PRIMARY KEY (request_id, user_id),
    CONSTRAINT book_request_vote_text_check CHECK (char_length(link) <= 500 AND char_length(comment) <= 1000)
);

CREATE INDEX book_request_vote_user_idx ON public.book_request_vote (user_id);

CREATE TABLE public.book_request_match (
    id         bigserial PRIMARY KEY,
    request_id bigint      NOT NULL REFERENCES public.book_request (id),
    book_id    integer     NOT NULL,
    verdict    text        NOT NULL,
    state      text        NOT NULL,
    found_at   timestamptz NOT NULL DEFAULT now(),
    decided_by integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    decided_at timestamptz,
    CONSTRAINT book_request_match_pair_key UNIQUE (request_id, book_id),
    CONSTRAINT book_request_match_verdict_check CHECK (verdict IN ('entity', 'name', 'title_only',
        'upload_duplicate', 'user_saw')),
    CONSTRAINT book_request_match_state_check CHECK (state IN ('pending', 'confirmed', 'rejected', 'superseded',
        'info')),
    -- A moderator's answer has its time; a pending, superseded or info row
    -- has none.
    CONSTRAINT book_request_match_decided_check CHECK ((decided_at IS NOT NULL) = (state IN ('confirmed', 'rejected'))
        AND (decided_by IS NULL OR decided_at IS NOT NULL))
);

CREATE INDEX book_request_match_pending_idx ON public.book_request_match (request_id) WHERE state = 'pending';
CREATE INDEX book_request_match_decided_by_idx ON public.book_request_match (decided_by) WHERE decided_by IS NOT NULL;

CREATE TABLE public.book_request_event (
    id         bigserial PRIMARY KEY,
    request_id bigint      NOT NULL REFERENCES public.book_request (id),
    -- NULL is the system, or an account deleted since; actor_name keeps the
    -- login the actor had.
    actor_id   integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    actor_name text,
    action     text        NOT NULL,
    detail     jsonb       NOT NULL DEFAULT '{}',
    at         timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT book_request_event_action_check CHECK (action ~ '^[a-z][a-z_]{0,39}$'),
    CONSTRAINT book_request_event_actor_check CHECK (actor_id IS NULL OR actor_name IS NOT NULL)
);

CREATE INDEX book_request_event_request_idx ON public.book_request_event (request_id, at);
CREATE INDEX book_request_event_actor_idx ON public.book_request_event (actor_id) WHERE actor_id IS NOT NULL;

CREATE TABLE public.book_request_complaint (
    request_id  bigint      NOT NULL REFERENCES public.book_request (id),
    user_id     integer     NOT NULL REFERENCES public.auth_user (id),
    note        text        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz,
    resolved_by integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    CONSTRAINT book_request_complaint_pkey PRIMARY KEY (request_id, user_id),
    CONSTRAINT book_request_complaint_note_check CHECK (char_length(note) <= 1000),
    CONSTRAINT book_request_complaint_resolved_check CHECK (resolved_by IS NULL OR resolved_at IS NOT NULL)
);

CREATE INDEX book_request_complaint_user_idx ON public.book_request_complaint (user_id);
CREATE INDEX book_request_complaint_resolved_by_idx ON public.book_request_complaint (resolved_by)
    WHERE resolved_by IS NOT NULL;

CREATE TABLE public.book_request_upload (
    upload_id   bigint      PRIMARY KEY REFERENCES public.book_upload (id),
    request_id  bigint      NOT NULL REFERENCES public.book_request (id),
    user_id     integer     NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz,
    outcome     text
);

CREATE INDEX book_request_upload_request_idx ON public.book_request_upload (request_id);

CREATE SEQUENCE public.book_request_inbox_generation_seq;

CREATE TABLE public.book_request_inbox (
    book_id         bigint      PRIMARY KEY,
    generation      bigint      NOT NULL DEFAULT nextval('public.book_request_inbox_generation_seq'),
    marked_at       timestamptz NOT NULL DEFAULT now(),
    attempts        integer     NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_reason     text,
    CONSTRAINT book_request_inbox_attempts_check CHECK (attempts >= 0)
);

ALTER SEQUENCE public.book_request_inbox_generation_seq OWNED BY public.book_request_inbox.generation;

CREATE INDEX book_request_inbox_due_idx ON public.book_request_inbox (next_attempt_at, book_id);

CREATE TABLE public.book_request_matcher (
    only_row          boolean     PRIMARY KEY DEFAULT true,
    last_pass_at      timestamptz,
    last_pass_books   integer,
    last_pass_errors  integer,
    last_pass_gave_up integer,
    gave_up_total     bigint      NOT NULL DEFAULT 0,
    last_sweep_at     timestamptz,
    CONSTRAINT book_request_matcher_only_row_check CHECK (only_row)
);

INSERT INTO public.book_request_matcher DEFAULT VALUES;

-- Last on purpose: the migration test makes this CREATE fail to prove that a
-- late error rolls the whole file back.
CREATE TABLE public.book_request_mail (
    id               bigserial PRIMARY KEY,
    request_id       bigint      NOT NULL REFERENCES public.book_request (id),
    user_id          integer     NOT NULL,
    kind             text        NOT NULL,
    lease_owner      uuid,
    lease_expires_at timestamptz,
    attempt_count    integer     NOT NULL DEFAULT 0,
    next_attempt_at  timestamptz NOT NULL DEFAULT now(),
    sent_at          timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT book_request_mail_kind_key UNIQUE (request_id, user_id, kind),
    CONSTRAINT book_request_mail_kind_check CHECK (kind IN ('appeared', 'not_possible', 'removed')),
    CONSTRAINT book_request_mail_lease_pair_check CHECK ((lease_owner IS NULL) = (lease_expires_at IS NULL))
);

CREATE INDEX book_request_mail_unsent_idx ON public.book_request_mail (next_attempt_at, id) WHERE sent_at IS NULL;
CREATE INDEX book_request_mail_user_sent_idx ON public.book_request_mail (user_id, sent_at) WHERE sent_at IS NOT NULL;
