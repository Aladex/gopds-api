package utils

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gopds-api/internal/converter"
	"gopds-api/logging"
)

// ErrConversionBusy reports a conversion that was not admitted: every place
// in the gate was taken, or the caller waited for one as long as the gate
// allows. Nothing was converted. It is not a failure of the book — the
// callers answer it as "the server is busy, try again later": 503 with
// Retry-After over HTTP, their own retryable code over the socket and in the
// bots.
var ErrConversionBusy = errors.New("conversion: busy")

// ErrConversionLeft reports a conversion that was not run because its caller
// went away while it waited for a place, or had already gone away when it
// asked. The error it is wrapped with is the caller's own context's. Nobody
// is left to be told, so the callers log nothing and answer nothing.
var ErrConversionLeft = errors.New("conversion: the caller left")

// conversionMaxWait caps how long a caller may wait for a place, whatever the
// deadline. The deadline is minutes, for the work; a caller held that long is
// told the server is busy instead.
const conversionMaxWait = 30 * time.Second

// ConversionRetryAfter is what a client refused by the gate is told to wait,
// in seconds: as long as the gate let it queue, so that coming back then is
// no worse than having waited.
const ConversionRetryAfter = int(conversionMaxWait / time.Second)

// What one conversion's parse may see, in nodes and in binaries.
const (
	conversionMaxNodes    = 1_000_000
	conversionMaxBinaries = 20_000
)

// What the site spends on EPUB and MOBI conversions at once.
//
// Two run at a time and eight more may wait. A conversion holds several
// times its book in memory and a core for as long as it lasts, and the site
// has everything else to do as well; every waiting place is a reader already
// holding a connection. Past ten, the eleventh is refused at once.
//
// The deadline is the wall-clock bound of one admitted conversion, from
// reading the book to the finished EPUB or MOBI, kindlegen included. It comes
// from the largest books of the local samples, measured on a development
// machine: the largest real book, 74.6 MiB of scanned pages, took 62 s; the
// same book grown to the catalog's largest size, 138 MiB, took 97 s, and
// 152 s with the machine loaded. This is six times the first and four times
// the last, which leaves room for a slower machine under load. No real book
// measured needs a sixth of it; the artificial book built to sit at the node
// limit, a million nodes, needs a quarter.
const (
	conversionRunning  = 2
	conversionWaiting  = 8
	conversionDeadline = 10 * time.Minute
)

// ConversionLongest is the longest the gate can keep a caller that is
// admitted: waiting for a place, then the work up to its deadline. A caller
// with a clock of its own needs a longer one than this, or it gives up on a
// conversion the site would have finished.
const ConversionLongest = conversionMaxWait + conversionDeadline

// DefaultConversionGate is the one gate every EPUB and MOBI conversion of the
// site goes through: downloads, the socket's conversions, OPDS, Kindle and
// the Telegram bots. Tests replace it to meet a gate that is full.
var DefaultConversionGate = NewConversionGate(conversionRunning, conversionWaiting, conversionDeadline)

// conversionParseLimits bound what one conversion's parse may do: the element
// nodes and the <binary> elements of a book.
//
// They are ceilings far above every book measured, not a guess at a typical
// one: no book of the catalog may be refused by them. The 3 698 books of the
// local samples have at most 82 159 nodes and 1 950 binaries; these are more
// than ten times that, and twenty and thirty-seven times their 99.9th
// percentile. A book built to sit at the node ceiling costs its EPUB three
// seconds and 820 MiB, at the binary ceiling half a second and 70 MiB — no
// more than the largest real book costs — so admitting such a book cannot
// make the gate's worst case worse. What the limits refuse is not a book but
// a file with tags in the millions; the deadline and the two places bound the
// rest.
var conversionParseLimits = converter.FB2ParseLimits{
	MaxNodes:    conversionMaxNodes,
	MaxBinaries: conversionMaxBinaries,
}

// ConversionGate admits conversions: at most running at once, at most waiting
// for a place, each finished within the deadline.
//
// A conversion holds a memory of several times its book, for seconds. Without
// the gate every request for an EPUB or a MOBI was one more of those at the
// same time, and what a burst of them cost the site was decided by whoever
// asked. With it the cost is bounded by running, and the surplus is told to
// come back.
type ConversionGate struct {
	// deadline bounds one admitted conversion.
	deadline time.Duration
	// slots holds one place per conversion that may run at once.
	slots chan struct{}
	// queue holds one place per conversion waiting for a slot.
	queue chan struct{}
}

// NewConversionGate makes a gate running running conversions at once, with
// waiting places for those that arrive meanwhile. A non-positive deadline
// leaves conversions unbounded in time, and running is at least one.
func NewConversionGate(running, waiting int, deadline time.Duration) *ConversionGate {
	running = max(running, 1)
	waiting = max(waiting, 0)
	return &ConversionGate{
		deadline: deadline,
		slots:    make(chan struct{}, running),
		queue:    make(chan struct{}, waiting),
	}
}

// Running is how many conversions hold a place and are running.
func (g *ConversionGate) Running() int { return len(g.slots) }

// Waiting is how many conversions wait for a place.
func (g *ConversionGate) Waiting() int { return len(g.queue) }

// Do runs fn as one conversion, once it has a place, and returns what it
// returned.
//
// A caller whose ctx ends while it waits gives up its waiting place and gets
// an error that is ErrConversionLeft and ctx.Err(). A caller that finds
// every place taken, or waits longer than the gate allows, gets
// ErrConversionBusy at once, with nothing run. Once admitted, fn runs with a
// ctx that ends at the gate's deadline or the caller's, whichever is first;
// a conversion that outlives that time is reported as ended by it, whether
// it failed for a reason of its own — which is kept in the error — or
// succeeded.
func (g *ConversionGate) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	return g.DoWhile(ctx, ctx, fn)
}

// DoWhile is Do with the wait and the work following different contexts.
//
// waitCtx ends the wait: a caller that has gone away while it waits for a
// place gives its waiting place up at once and gets ErrConversionLeft, with
// nothing run — and one that has already gone away when it asks is not
// served at all. ctx ends the work, once started: fn sees a ctx derived from
// ctx, and waitCtx has no further hold on it.
//
// A caller whose work must finish whatever becomes of the one that asked for
// it — a download, whose client may close — passes the asker's context as
// waitCtx and a context that outlives it as ctx. That way a client that left
// costs the site nothing, and one that stays gets an atomic conversion.
func (g *ConversionGate) DoWhile(waitCtx, ctx context.Context, fn func(ctx context.Context) error) error {
	if err := waitCtx.Err(); err != nil {
		return g.left(err)
	}
	select {
	case g.slots <- struct{}{}:
		return g.run(waitCtx, ctx, fn)
	default:
	}

	select {
	case g.queue <- struct{}{}:
	default:
		return g.refuse()
	}
	wait, cancel := context.WithTimeout(waitCtx, g.waitLimit())
	admitted := false
	select {
	case g.slots <- struct{}{}:
		admitted = true
	case <-wait.Done():
	}
	cancel()
	<-g.queue
	if !admitted {
		if err := waitCtx.Err(); err != nil {
			return g.left(err)
		}
		return g.refuse()
	}
	return g.run(waitCtx, ctx, fn)
}

// left reports a caller that went away with the error of its own context.
func (*ConversionGate) left(err error) error {
	return fmt.Errorf("%w: %w", ErrConversionLeft, err)
}

// run runs one admitted conversion and gives its place back, however it ends.
// The caller is looked at once more at the door: the step between taking a
// place and starting the work is the one a select cannot make atomic, and a
// caller that went away in it gets nothing run and gives the place straight
// back. From then on only ctx and the deadline have a hold on the work — and
// they have the last word on it too: the context is looked at again once
// the work has returned.
func (g *ConversionGate) run(waitCtx, ctx context.Context, fn func(ctx context.Context) error) error {
	defer func() { <-g.slots }()
	if err := waitCtx.Err(); err != nil {
		return g.left(err)
	}
	if g.deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.deadline)
		defer cancel()
	}
	err := fn(ctx)
	if ctx.Err() == nil {
		return err
	}
	// The time ran out, or the caller's context ended, while the work was
	// running. Whatever the work then says, that is what the caller is told:
	// a success that arrives after the deadline is not one, and a failure of
	// the work's own is reported together with its cause.
	switch {
	case err == nil:
		return fmt.Errorf("%w: the conversion finished after its time ran out", ctx.Err())
	case errors.Is(err, ctx.Err()):
		return err
	default:
		return errors.Join(err, ctx.Err())
	}
}

// waitLimit is how long a caller may wait for a place.
func (g *ConversionGate) waitLimit() time.Duration {
	if g.deadline <= 0 || g.deadline > conversionMaxWait {
		return conversionMaxWait
	}
	return g.deadline
}

// refuse answers a caller the gate has no place for, and says so in the log:
// these are the lines to count to see the gate at work.
func (g *ConversionGate) refuse() error {
	logging.Warnf("Conversion not admitted: the gate is full (%d running, %d waiting)", g.Running(), g.Waiting())
	return ErrConversionBusy
}
