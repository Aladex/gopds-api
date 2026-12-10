-- 89: the catalog writer's fence (plan 2026-12-09-user-uploads, phase 4).
--
-- One process at a time writes the catalog from archives: a scan (full,
-- single archive, intake) or the approval of an upload. It holds a
-- session-level advisory lock for that (database.TryCatalogWriter). The lock
-- alone cannot stop a writer whose session was lost while its process goes
-- on: PostgreSQL frees the lock, the next process takes it, and the old one
-- keeps writing through its other connections.
--
-- catalog_writer_fence.epoch is the fence. Each new writer advances it, with
-- NOWAIT, so it is refused while an older writer is inside a fenced section;
-- each fenced section reads it FOR SHARE in the transaction that carries the
-- section, so a section of a writer whose epoch has moved does nothing. A
-- single row, made here.

CREATE TABLE public.catalog_writer_fence (
    id    smallint PRIMARY KEY,
    epoch bigint   NOT NULL,
    CONSTRAINT catalog_writer_fence_one_row CHECK (id = 1),
    CONSTRAINT catalog_writer_fence_epoch_check CHECK (epoch >= 0)
);

INSERT INTO public.catalog_writer_fence (id, epoch) VALUES (1, 0);
