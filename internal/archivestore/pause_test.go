package archivestore

import (
	"context"
	"errors"
	"testing"
	"time"
)

// readDeadlineOf is the moment a context's read runs out, and whether it has one.
func readDeadlineOf(ctx context.Context) (time.Time, bool) {
	deadline, timed := ctx.Value(readDeadline{}).(time.Time)
	return deadline, timed
}

// A paused read keeps what it had left. The wait between the pause and the
// resume — a place in a queue — is any length and costs the read nothing:
// resumed, the read has the budget it had left, from then.
func TestPausedReadKeepsWhatItHadLeft(t *testing.T) {
	fx := newFixture(t, &Config{ReadBudget: time.Second}, buildArchive(t, 1, 1000, 7))
	clock := time.Now()
	fx.store.now = func() time.Time { return clock }

	read := fx.store.StartRead(context.Background())
	clock = clock.Add(400 * time.Millisecond) // a check took some of the budget
	paused := fx.store.PauseRead(read)
	if paused.left != 600*time.Millisecond {
		t.Fatalf("paused with %s left, want 600ms", paused.left)
	}

	clock = clock.Add(time.Hour) // the queue
	resumed, done := fx.store.ResumeRead(paused, context.Background())
	defer done()
	deadline, timed := readDeadlineOf(resumed)
	if !timed || !deadline.Equal(clock.Add(600*time.Millisecond)) {
		t.Fatalf("resumed with the deadline %v (timed %t), want the 600ms left, from the resume", deadline, timed)
	}

	// And the store bounds a read made with it by that, not by a budget of its own.
	bounded, cancel := fx.store.bound(resumed)
	defer cancel()
	if got, ok := bounded.Deadline(); !ok || !got.Equal(deadline) {
		t.Fatalf("the store bounds by %v (ok %t), want the resumed deadline %v", got, ok, deadline)
	}
}

// A read paused with nothing left of its budget resumes with nothing left: a
// check that spent the whole budget leaves the book none, as it always did.
func TestPausedReadWithNothingLeft(t *testing.T) {
	fx := newFixture(t, &Config{ReadBudget: time.Second}, buildArchive(t, 1, 1000, 7))
	clock := time.Now()
	fx.store.now = func() time.Time { return clock }
	read := fx.store.StartRead(context.Background())

	clock = clock.Add(2 * time.Second)
	resumed, done := fx.store.ResumeRead(fx.store.PauseRead(read), context.Background())
	defer done()
	// A deadline that has passed is a deadline all the same: the context's
	// error is set on the runtime's schedule, the deadline is there at once.
	deadline, timed := readDeadlineOf(resumed)
	if !timed || deadline.After(clock) {
		t.Fatalf("a read paused after its budget ran out resumes with a deadline at %v, not later than now (%v)", deadline, clock)
	}
	bounded, cancel := fx.store.bound(resumed)
	defer cancel()
	if got, ok := bounded.Deadline(); !ok || got.After(clock) {
		t.Fatalf("the store bounds the read by %v (ok %t), want a deadline that has passed", got, ok)
	}
}

// A resumed read ends with the conversion it was resumed on, and with the
// context it was started on: whichever ends first. A read that outlives the
// one that asked holds a place in the conversion gate for nothing.
func TestResumedReadEndsWithEitherContext(t *testing.T) {
	fx := newFixture(t, &Config{ReadBudget: time.Second}, buildArchive(t, 1, 1000, 7))

	started, endStarted := context.WithCancel(context.Background())
	onConversion, endConversion := context.WithCancel(context.Background())
	resumed, done := fx.store.ResumeRead(fx.store.PauseRead(started), onConversion)
	endConversion()
	if !errors.Is(resumed.Err(), context.Canceled) {
		t.Fatalf("the conversion ended, the read goes on: %v", resumed.Err())
	}
	endStarted()
	done()

	started, endStarted = context.WithCancel(context.Background())
	onConversion, endConversion = context.WithCancel(context.Background())
	resumed, done = fx.store.ResumeRead(fx.store.PauseRead(started), onConversion)
	defer done()
	endStarted()
	// The started context's end reaches the read through a function of its
	// own, which runs on its own schedule: waited for, not assumed.
	deadline := time.Now().Add(settleLimit)
	for resumed.Err() == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the one that asked went away, the read goes on")
		}
		time.Sleep(time.Millisecond)
	}
	endConversion()

	// One that had already gone away leaves the read ended from the start.
	away, endAway := context.WithCancel(context.Background())
	endAway()
	resumed, done = fx.store.ResumeRead(fx.store.PauseRead(away), context.Background())
	defer done()
	if !errors.Is(resumed.Err(), context.Canceled) {
		t.Fatalf("a read resumed for a caller that had gone away is %v", resumed.Err())
	}
}

// No read resumes as its parent. A read with no clock to stop pauses as
// itself: no deadline written, and only the end of the one that asked
// carried over.
func TestPauseReadWithoutAClock(t *testing.T) {
	fx := newFixture(t, &Config{ReadBudget: time.Second}, buildArchive(t, 1, 1000, 7))
	parent := context.Background()

	resumed, done := fx.store.ResumeRead(PausedRead{}, parent)
	done()
	if resumed != parent {
		t.Fatal("no read resumed as something else than its parent")
	}

	// The disk alone never starts a clock: StartRead hands the context back.
	bare := newFixture(t, &Config{}, buildArchive(t, 1, 1000, 7))
	bare.store.client = nil
	untimed := bare.store.PauseRead(bare.store.StartRead(context.Background()))
	if untimed.left >= 0 {
		t.Fatalf("a read on the disk alone paused with %s of budget", untimed.left)
	}
	resumed, done = bare.store.ResumeRead(untimed, parent)
	defer done()
	if _, timed := readDeadlineOf(resumed); timed {
		t.Fatal("a read with no clock resumed with a deadline")
	}
}
