-- 88: user book uploads (plan 2026-12-09-user-uploads, phase 3) and the
-- moderator flag.
--
--   * auth_user.is_moderator: who may moderate uploads. A superuser counts
--     as a moderator in code (database.IsModeratorByID, utils.CreateTokenPair);
--     the flag is for everyone else.
--   * book_upload: one reader's upload and its state machine
--     (models.UploadStatus). The CHECKs carry what a later bug must not be able
--     to write: a closed status, error class and kind; a lease only as an
--     owner/expiry pair and only on a leased status; a decision only with the
--     hash it decided on and its moderator's name; a sent file before anything
--     that judges it; no uploader only on a record nobody waits on.
--     Deleting an account keeps its uploads and decisions: uploader_id and
--     decided_by go NULL (database.DeleteUser withdraws the open uploads
--     first), and decided_by_name keeps the verdict signed.
--   * book_upload_attempt: every leased attempt, one open at a time.
--   * book_upload_object: the storage ledger. Every object a stage may write
--     is reserved here first under a fresh generation from
--     book_upload_generation_seq, so its key is never reused, and keeps
--     counting toward the quotas unless it is proven absent (released).
--   * book_upload_mail: the outbox of decision mails, one per upload and kind.
--
-- Locks: auth_user ACCESS EXCLUSIVE, NOWAIT, held until this file commits.
-- Any session using auth_user makes the file fail at once with
-- lock_not_available and startup tries it again (cmd/gopds/init_migrations.go),
-- so no reader ever queues behind it. The ADD COLUMN has a constant default,
-- which PostgreSQL 15 keeps in the catalog: no row is rewritten and the lock is
-- held for the milliseconds the rest of this file takes. Everything else is a
-- new table; their foreign keys to auth_user need no other lock than the one
-- already held.

SET LOCAL lock_timeout = '5s';

LOCK TABLE public.auth_user IN ACCESS EXCLUSIVE MODE NOWAIT;

ALTER TABLE public.auth_user ADD COLUMN is_moderator boolean NOT NULL DEFAULT false;

CREATE TABLE public.book_upload (
    id                  bigserial PRIMARY KEY,
    public_id           uuid        NOT NULL DEFAULT gen_random_uuid(),
    -- NULL once the uploader's account is deleted (database.DeleteUser
    -- withdraws the open uploads first; book_upload_uploader_check).
    uploader_id         integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    status              text        NOT NULL,
    error_class         text,
    original_name       text        NOT NULL,
    kind                text        NOT NULL,
    original_size       bigint      NOT NULL,
    original_sha256     bytea       NOT NULL,
    original_md5        text        NOT NULL,
    same_file_upload_id bigint REFERENCES public.book_upload (id),
    converted_gen       bigint,
    sent_gen            bigint,
    sent_sha256         bytea,
    served_md5          text,
    report              jsonb,
    extracted_meta      jsonb,
    edited_meta         jsonb,
    final_meta          jsonb,
    similar_books       jsonb,
    other_edition       boolean     NOT NULL DEFAULT false,
    decided_by          integer REFERENCES public.auth_user (id) ON DELETE SET NULL,
    -- The deciding moderator's login as it was at the decision: the verdict
    -- stays signed after their account is deleted.
    decided_by_name     text,
    decided_at          timestamptz,
    decision_reason     text,
    decided_sha256      bytea,
    catalog_book_id     integer,
    archive_sha256      bytea,
    lease_owner         uuid,
    lease_expires_at    timestamptz,
    -- The attempt holding the lease. The fence reads it from this row, which
    -- the fenced statements lock: after a lock wait PostgreSQL re-checks
    -- only the locked row, so the attempt must not come from another table.
    lease_attempt       integer,
    attempt_count       integer     NOT NULL DEFAULT 0,
    next_attempt_at     timestamptz NOT NULL DEFAULT now(),
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    sent_at             timestamptz,
    finished_at         timestamptz,
    CONSTRAINT book_upload_public_id_key UNIQUE (public_id),
    CONSTRAINT book_upload_status_check CHECK (status IN ('receiving', 'processing', 'failed', 'duplicate', 'draft',
        'sending', 'pending', 'approving', 'approved', 'approval_failed', 'rejected', 'withdrawn')),
    CONSTRAINT book_upload_error_class_check CHECK (error_class IS NULL OR error_class IN ('not_epub', 'drm',
        'no_text', 'no_language', 'too_large', 'bad_archive', 'not_fb2', 'unsafe_only', 'processing_failed',
        'intake_lost', 'expired', 'genre_missing', 'scan_failed', 'account_deleted')),
    CONSTRAINT book_upload_kind_check CHECK (kind IN ('epub', 'fb2', 'fb2zip')),
    CONSTRAINT book_upload_original_name_check CHECK (octet_length(original_name) <= 255),
    CONSTRAINT book_upload_attempt_count_check CHECK (attempt_count >= 0),
    CONSTRAINT book_upload_lease_pair_check CHECK ((lease_owner IS NULL) = (lease_expires_at IS NULL)),
    CONSTRAINT book_upload_lease_attempt_check
        CHECK ((lease_owner IS NULL) = (lease_attempt IS NULL) AND (lease_attempt IS NULL OR lease_attempt > 0)),
    CONSTRAINT book_upload_lease_status_check CHECK (lease_owner IS NULL OR status IN ('processing', 'sending')),
    CONSTRAINT book_upload_decided_sha256_check
        CHECK (decided_sha256 IS NOT NULL OR status NOT IN ('approving', 'approved', 'approval_failed')),
    CONSTRAINT book_upload_sent_gen_check
        CHECK (sent_gen IS NOT NULL OR status NOT IN ('pending', 'approving', 'approved', 'approval_failed', 'rejected')),
    -- Only a record nobody waits on loses its uploader: a final one, or one
    -- a moderator's approval already owns. An account deletion that misses
    -- an open upload fails here instead of leaving it open with no owner.
    CONSTRAINT book_upload_uploader_check
        CHECK (uploader_id IS NOT NULL OR status IN ('failed', 'duplicate', 'approving', 'approved', 'approval_failed',
            'rejected', 'withdrawn')),
    CONSTRAINT book_upload_decided_by_name_check CHECK ((decided_at IS NULL) = (decided_by_name IS NULL))
);

CREATE INDEX book_upload_uploader_created_idx ON public.book_upload (uploader_id, created_at DESC);
CREATE INDEX book_upload_claim_idx ON public.book_upload (status, next_attempt_at, id);
CREATE INDEX book_upload_original_sha256_idx ON public.book_upload (original_sha256);
CREATE INDEX book_upload_pending_idx ON public.book_upload (status, created_at) WHERE status = 'pending';
-- Deleting a moderator's account nulls their decisions through this.
CREATE INDEX book_upload_decided_by_idx ON public.book_upload (decided_by) WHERE decided_by IS NOT NULL;

CREATE TABLE public.book_upload_attempt (
    upload_id   bigint      NOT NULL REFERENCES public.book_upload (id),
    attempt_no  integer     NOT NULL,
    stage       text        NOT NULL,
    owner       uuid,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    outcome     text,
    error_class text,
    CONSTRAINT book_upload_attempt_pkey PRIMARY KEY (upload_id, attempt_no),
    CONSTRAINT book_upload_attempt_stage_check CHECK (stage IN ('process', 'send', 'approve')),
    CONSTRAINT book_upload_attempt_error_class_check
        CHECK (error_class IS NULL OR error_class ~ '^[a-z][a-z0-9_]{0,63}$')
);

-- One open attempt per upload: the lease functions close the abandoned one
-- before they open the next.
CREATE UNIQUE INDEX book_upload_attempt_one_open ON public.book_upload_attempt (upload_id) WHERE finished_at IS NULL;

CREATE SEQUENCE public.book_upload_generation_seq;

CREATE TABLE public.book_upload_object (
    id             bigserial PRIMARY KEY,
    upload_id      bigint      NOT NULL REFERENCES public.book_upload (id),
    kind           text        NOT NULL,
    generation     bigint      NOT NULL DEFAULT nextval('public.book_upload_generation_seq'),
    object_key     text        NOT NULL,
    reserved_bytes bigint      NOT NULL,
    size           bigint,
    sha256         bytea,
    state          text        NOT NULL,
    -- The attempt that reserved a derived object (NULL for the original):
    -- only that attempt may write it or make it its output.
    attempt_no     integer,
    -- When the one writer the ledger admits began its PUT: from then on the
    -- object may land in the store, so the row keeps counting.
    write_started_at timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT book_upload_object_key_key UNIQUE (object_key),
    CONSTRAINT book_upload_object_generation_key UNIQUE (upload_id, kind, generation),
    CONSTRAINT book_upload_object_kind_check CHECK (kind IN ('original', 'converted_fb2', 'converted_epub',
        'converted_mobi', 'sent_fb2', 'sent_epub', 'sent_mobi', 'archive')),
    CONSTRAINT book_upload_object_state_check
        CHECK (state IN ('reserved', 'writing', 'written', 'committed', 'released')),
    -- Nothing is in the store without a writer the ledger admitted first.
    CONSTRAINT book_upload_object_write_check
        CHECK (state IN ('reserved', 'released') OR write_started_at IS NOT NULL),
    CONSTRAINT book_upload_object_attempt_fkey FOREIGN KEY (upload_id, attempt_no)
        REFERENCES public.book_upload_attempt (upload_id, attempt_no),
    CONSTRAINT book_upload_object_bytes_check CHECK (reserved_bytes >= 0 AND (size IS NULL OR size >= 0))
);

ALTER SEQUENCE public.book_upload_generation_seq OWNED BY public.book_upload_object.generation;

CREATE INDEX book_upload_object_state_idx ON public.book_upload_object (state, created_at);

CREATE TABLE public.book_upload_mail (
    id               bigserial PRIMARY KEY,
    upload_id        bigint      NOT NULL REFERENCES public.book_upload (id),
    kind             text        NOT NULL,
    lease_owner      uuid,
    lease_expires_at timestamptz,
    attempt_count    integer     NOT NULL DEFAULT 0,
    next_attempt_at  timestamptz NOT NULL DEFAULT now(),
    sent_at          timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT book_upload_mail_kind_key UNIQUE (upload_id, kind),
    CONSTRAINT book_upload_mail_kind_check CHECK (kind IN ('approved', 'rejected', 'duplicate')),
    CONSTRAINT book_upload_mail_lease_pair_check CHECK ((lease_owner IS NULL) = (lease_expires_at IS NULL))
);

CREATE INDEX book_upload_mail_unsent_idx ON public.book_upload_mail (next_attempt_at, id) WHERE sent_at IS NULL;
