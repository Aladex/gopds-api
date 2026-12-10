package requestmatcher

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"gopds-api/database"

	"github.com/go-pg/pg/v10"
)

// Phase 3 review, B1 and B3: a pass writes only while its own session holds
// the matcher's lock, and gives the lock back when it ends.

// matcherLockKey is the advisory lock TryRequestMatcherLock takes: class
// 'rqmt', object 1.
const matcherLockKey = 0x72716d74

func await(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("the matcher did not reach its barrier")
	}
}

// lockHolder is the backend that holds the matcher's lock, or 0.
func (w *world) lockHolder() int {
	w.t.Helper()
	var pid int
	_, err := w.db.QueryOne(pg.Scan(&pid), `SELECT coalesce(max(pid), 0) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND classid::bigint = ? AND objid = 1
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, matcherLockKey)
	if err != nil {
		w.t.Fatal(err)
	}
	return pid
}

type passOutcome struct {
	r   PassResult
	err error
}

// parkedPass runs m's pass in the background and parks it after it loaded
// the open requests; resume lets it go on.
func parkedPass(ctx context.Context, t *testing.T, m *Matcher) (done <-chan passOutcome, resume func()) {
	t.Helper()
	inside, release := make(chan struct{}), make(chan struct{})
	resume = sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	m.hooks.afterLoad = func() {
		close(inside)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	out := make(chan passOutcome, 1)
	go func() {
		r, err := m.RunOnce(ctx)
		out <- passOutcome{r, err}
	}()
	await(t, inside)
	return out, resume
}

// The reviewer's schedule: pass A's lock session is terminated, pass B takes
// the lock, and A resumes while B holds it. A writes nothing and ends with
// the ownership error.
func TestLostLockStopsTheOldPass(t *testing.T) {
	w := newWorld(t)
	req := w.file(occultTitle, occultAuthor)
	book := w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()

	firstDone, resumeFirst := parkedPass(ctx, t, w.m)
	owner := w.lockHolder()
	var killed bool
	if _, err := w.db.QueryOne(pg.Scan(&killed), `SELECT pg_terminate_backend(?)`, owner); err != nil || !killed {
		t.Fatalf("terminating the lock session: %v, %v", killed, err)
	}
	for deadline := time.Now().Add(5 * time.Second); w.lockHolder() != 0; {
		if time.Now().After(deadline) {
			t.Fatal("the terminated session kept the lock")
		}
		time.Sleep(time.Millisecond)
	}

	secondPool := connect(w.db.Options().Database)
	defer func() { _ = secondPool.Close() }()
	secondDone, resumeSecond := parkedPass(ctx, t, w.matcher(secondPool))
	replacement := w.lockHolder()

	resumeFirst()
	var first passOutcome
	select {
	case first = <-firstDone:
	case <-ctx.Done():
		t.Fatal("the old pass did not stop")
	}
	pending, marked := w.pending(req), w.marked(book)
	if !errors.Is(first.err, database.ErrMatcherLockLost) {
		t.Errorf("the old pass ended with %v, want the ownership error", first.err)
	}
	if len(pending) != 0 || !marked || first.r.Proposals != 0 {
		t.Errorf("the old pass wrote under owner %d (it was %d): proposals %v, mark present %v, result %+v",
			replacement, owner, pending, marked, first.r)
	}

	resumeSecond()
	if second := <-secondDone; second.err != nil || !slices.Equal(w.pending(req), []int64{book}) {
		t.Errorf("the new owner: %+v, proposals %v", second, w.pending(req))
	}
}

// A session that is alive but no longer holds the lock, which is what a
// pool's replacement connection would be, writes nothing of any kind: the
// fence runs inside each write transaction. Each case makes a different
// write the pass's first.
func TestPassWithoutTheLockWritesNothing(t *testing.T) {
	cases := []struct {
		name  string
		setup func(w *world) (check func() string)
	}{
		{"proposal", func(w *world) func() string {
			req := w.file(occultTitle, occultAuthor)
			w.exec(`UPDATE book_request SET backfilled_at = now() WHERE id = ?`, req.ID)
			w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}})
			return func() string {
				if n := len(w.proposals(req)); n != 0 {
					return "a proposal was written"
				}
				return ""
			}
		}},
		{"retire", func(w *world) func() string {
			book := w.scanBook(&bookSpec{title: occultTitle, authors: []string{occultAuthor}, hidden: true})
			return func() string {
				if !w.marked(book) {
					return "a mark was retired"
				}
				return ""
			}
		}},
		{"defer", func(w *world) func() string {
			book := w.scanBook(&bookSpec{title: occultTitle})
			return func() string {
				if n := w.count(`SELECT attempts FROM book_request_inbox WHERE book_id = ?`, book); n != 0 {
					return "a mark was deferred"
				}
				return ""
			}
		}},
		{"give up", func(w *world) func() string {
			book := w.scanBook(&bookSpec{title: occultTitle})
			w.advance(w.cfg.MatchGiveUp + time.Minute)
			return func() string {
				if !w.marked(book) || w.count(`SELECT gave_up_total FROM book_request_matcher`) != 0 {
					return "a mark was given up"
				}
				return ""
			}
		}},
		{"walk", func(w *world) func() string {
			w.bulkBooks(600, occultTitle, "Иван Иванов")
			req := w.file(occultTitle, occultAuthor)
			return func() string {
				if s := w.walk(req); s.Kind != nil || s.Backfilled != nil {
					return "the walk moved"
				}
				return ""
			}
		}},
		{"bookkeeping", func(w *world) func() string {
			return func() string {
				if w.count(`SELECT count(*) FROM book_request_matcher WHERE last_pass_at IS NOT NULL`) != 0 {
					return "the pass was recorded"
				}
				return ""
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			check := c.setup(w)
			// The session stays alive and gives the lock up, as a fresh
			// physical connection behind the same handle would not hold it.
			w.m.hooks.locked = func(s *database.MatcherSession) {
				if _, err := s.DB().Exec(`SELECT pg_advisory_unlock(?, 1)`, matcherLockKey); err != nil {
					t.Error(err)
				}
			}
			r, err := w.m.RunOnce(w.ctx)
			if !errors.Is(err, database.ErrMatcherLockLost) {
				t.Errorf("the pass ended with %v (%+v), want the ownership error", err, r)
			}
			// The lost lock ends the pass at once; it is no book's failure.
			if r.Errors != 0 || r.Deferred != 0 {
				t.Errorf("the pass went on after the lock went: %d errors, %d deferred", r.Errors, r.Deferred)
			}
			if msg := check(); msg != "" {
				t.Error(msg)
			}
		})
	}
}

// B3: a pass gives the lock back when it ends, to another pool, while its
// own pool stays open: returning the session to the pool keeps its lock.
func TestPassReleasesTheLock(t *testing.T) {
	w := newWorld(t)
	w.pass()
	if holder := w.lockHolder(); holder != 0 {
		t.Errorf("backend %d still holds the lock after the pass", holder)
	}
	other := connect(w.db.Options().Database)
	defer func() { _ = other.Close() }()
	s, ok, err := database.TryRequestMatcherLock(w.ctx, other)
	if err != nil || !ok {
		t.Fatalf("another pool after the pass: %v, %v", ok, err)
	}
	s.Release()
}
