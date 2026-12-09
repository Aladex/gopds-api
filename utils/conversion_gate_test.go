package utils

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/internal/archivestore"
	"gopds-api/internal/converter"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/safeio"
)

// settles is how long a test waits for a goroutine it expects to be done.
const settles = 5 * time.Second

// awaitTrue polls until what is true.
func awaitTrue(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(settles)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// awaitGate waits until the gate holds running conversions and waiting ones.
func awaitGate(t *testing.T, g *ConversionGate, running, waiting int) {
	t.Helper()
	awaitTrue(t, fmt.Sprintf("%d running and %d waiting", running, waiting), func() bool {
		return g.Running() == running && g.Waiting() == waiting
	})
}

// hold takes one place of the gate until the returned function is called,
// however many times that is.
func hold(t *testing.T, g *ConversionGate) func() {
	t.Helper()
	release := make(chan struct{})
	entered := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = g.Do(context.Background(), func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	var once sync.Once
	return func() {
		once.Do(func() {
			close(release)
			<-done
		})
	}
}

// Ten conversions at once: two run, eight wait, and the eleventh is refused
// on the spot. This is the whole point of the gate — what a conversion may
// cost the site is bounded by what may run at once, not by what is asked for.
func TestGateRunsAtMostTwo(t *testing.T) {
	g := NewConversionGate(2, 8, time.Minute)

	var running, peak atomic.Int32
	release := make(chan struct{})
	var done sync.WaitGroup
	for range 10 {
		done.Add(1)
		go func() {
			defer done.Done()
			_ = g.Do(context.Background(), func(context.Context) error {
				now := running.Add(1)
				defer running.Add(-1)
				for {
					highest := peak.Load()
					if now <= highest || peak.CompareAndSwap(highest, now) {
						break
					}
				}
				<-release
				return nil
			})
		}()
	}
	awaitGate(t, g, 2, 8)

	started := time.Now()
	err := g.Do(context.Background(), func(context.Context) error { return errors.New("the eleventh conversion ran") })
	if !errors.Is(err, ErrConversionBusy) {
		t.Fatalf("the eleventh conversion: %v, want ErrConversionBusy", err)
	}
	if waited := time.Since(started); waited > settles/5 {
		t.Errorf("the refusal took %s: it was not on the spot", waited)
	}

	close(release)
	done.Wait()
	if got := peak.Load(); got != 2 {
		t.Errorf("%d conversions ran at once, want at most 2", got)
	}
	if g.Running() != 0 || g.Waiting() != 0 {
		t.Errorf("%d running and %d waiting are left behind", g.Running(), g.Waiting())
	}
}

// A conversion gets the gate's deadline, whoever called it: the download
// handlers have no context of their own to bound it with. The ctx handed to
// the work is the one that ends.
func TestGateDeadlineCancelsWork(t *testing.T) {
	g := NewConversionGate(1, 1, 100*time.Millisecond)

	err := g.Do(context.Background(), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}

	// The place is free again: the next conversion is not kept waiting.
	ran := false
	if err := g.Do(context.Background(), func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("the conversion after the deadline: ran = %v, err = %v", ran, err)
	}
}

// Work that outlives the deadline and fails for a reason of its own — a parse
// stopped mid-file reads as a syntax error — is still reported as the gate's
// deadline, which is what the caller can act on.
func TestGateDeadlineOutranksTheWorkOwnError(t *testing.T) {
	g := NewConversionGate(1, 0, 20*time.Millisecond)

	err := g.Do(context.Background(), func(context.Context) error {
		time.Sleep(60 * time.Millisecond)
		return errors.New("unexpected end of XML document")
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want an error that is the deadline", err)
	}
	if !strings.Contains(err.Error(), "unexpected end of XML document") {
		t.Errorf("the work's own reason is lost: %v", err)
	}
}

// A waiter whose caller goes away leaves the queue at once and gives its
// waiting place back: a book nobody is waiting for any more is not converted.
func TestGateWaiterLeavesOnCancel(t *testing.T) {
	g := NewConversionGate(1, 1, time.Minute)
	defer hold(t, g)()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	left := make(chan error, 1)
	go func() {
		left <- g.Do(ctx, func(context.Context) error { return errors.New("a canceled waiter converted") })
	}()
	awaitGate(t, g, 1, 1)

	cancel()
	select {
	case err := <-left:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled waiter: %v, want context.Canceled", err)
		}
	case <-time.After(settles):
		t.Fatal("the canceled waiter is still in the queue")
	}
	awaitGate(t, g, 1, 0)

	// Its place went with it: another conversion can queue behind the one
	// running.
	queued := make(chan error, 1)
	go func() { queued <- g.Do(context.Background(), func(context.Context) error { return nil }) }()
	awaitGate(t, g, 1, 1)
	select {
	case err := <-queued:
		t.Fatalf("the queued conversion ended while the gate was still held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

// A caller that has already gone away is answered before anything runs.
func TestGateRunsNothingForACallerThatLeft(t *testing.T) {
	g := NewConversionGate(1, 1, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ran := false
	err := g.Do(ctx, func(context.Context) error { ran = true; return nil })
	if !errors.Is(err, context.Canceled) || ran {
		t.Fatalf("ran = %v, err = %v, want nothing run and context.Canceled", ran, err)
	}
}

// The step between taking a place and running is the one a select cannot
// make atomic: a caller whose ctx ended at the same moment gets nothing run,
// and gives the place straight back. This is that step on its own, with the
// place taken the way Do takes it.
func TestGateRunRefusesAnEndedContext(t *testing.T) {
	g := NewConversionGate(1, 0, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g.slots <- struct{}{}

	ran := false
	err := g.run(ctx, context.Background(), func(context.Context) error { ran = true; return nil })
	if ran || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrConversionLeft) {
		t.Fatalf("ran = %v, err = %v, want nothing run and ErrConversionLeft", ran, err)
	}
	if g.Running() != 0 {
		t.Errorf("%d places are still held", g.Running())
	}
}

// Nobody waits forever for a place: a waiter held longer than the gate allows
// is refused like one that found no place, and leaves the queue.
func TestGateRefusesAWaiterHeldTooLong(t *testing.T) {
	g := NewConversionGate(1, 1, 80*time.Millisecond)

	release := make(chan struct{})
	held := make(chan struct{})
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_ = g.Do(context.Background(), func(context.Context) error {
			close(held)
			<-release // work the deadline has not stopped yet
			return nil
		})
	}()
	<-held

	refused := make(chan error, 1)
	go func() {
		refused <- g.Do(context.Background(), func(context.Context) error { return errors.New("it converted") })
	}()
	select {
	case err := <-refused:
		if !errors.Is(err, ErrConversionBusy) {
			t.Fatalf("a waiter held past the wait: %v, want ErrConversionBusy", err)
		}
	case <-time.After(settles):
		t.Fatal("the waiter was never answered")
	}
	awaitGate(t, g, 1, 0)

	close(release)
	<-holderDone
	awaitGate(t, g, 0, 0)
}

// The wait is capped well under the deadline: a deadline of minutes is for
// the work, and a caller held that long is told the server is busy instead.
func TestGateWaitsLessThanItsDeadline(t *testing.T) {
	g := NewConversionGate(1, 1, time.Hour)
	if got := g.waitLimit(); got != conversionMaxWait {
		t.Errorf("wait limit = %s, want the cap of %s", got, conversionMaxWait)
	}
	short := NewConversionGate(1, 1, time.Second)
	if got := short.waitLimit(); got != time.Second {
		t.Errorf("wait limit = %s, want the deadline of 1s", got)
	}
}

// zippedBook is a processor for fb2, written as the only entry of an archive.
func zippedBook(t *testing.T, fb2 string) *BookProcessor {
	t.Helper()
	path := filepath.Join(t.TempDir(), "book.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	w, err := z.Create("book.fb2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, fb2); err != nil {
		t.Fatal(err)
	}
	for _, c := range []io.Closer{z, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return NewBookProcessor("book.fb2", path)
}

// fb2Skeleton is a book with the element nodes every book has around its
// paragraphs and binaries: FictionBook, description, title-info, book-title,
// lang, body and section.
const fb2Skeleton = `<?xml version="1.0" encoding="utf-8"?>
<FictionBook xmlns="http://www.gribuser.ru/xml/fictionbook/2.0">
  <description><title-info><book-title>Book</book-title><lang>ru</lang></title-info></description>
  <body><section>%s</section></body>
  %s
</FictionBook>`

// fb2Of is fb2Skeleton with paragraphs in its body and binaries after it.
func fb2Of(paragraphs, binaries int) string {
	var text, images strings.Builder
	for range paragraphs {
		text.WriteString("<p>Line.</p>")
	}
	for i := range binaries {
		fmt.Fprintf(&images, `<binary id="b%d" content-type="image/png">AA==</binary>`, i)
	}
	return fmt.Sprintf(fb2Skeleton, text.String(), images.String())
}

// smallLimits puts the gate's parse limits within reach of a tiny book for
// one test, and puts the real ones back after it. The wiring is what these
// tests are about; the real numbers are measured, and pinned below.
func smallLimits(t *testing.T) converter.FB2ParseLimits {
	t.Helper()
	previous := conversionParseLimits
	conversionParseLimits = converter.FB2ParseLimits{MaxNodes: 300, MaxBinaries: 100}
	t.Cleanup(func() { conversionParseLimits = previous })
	return conversionParseLimits
}

// The EPUB conversion is the limited parser's, under the gate's limits. One
// element over the node limit and the book is refused where it stands.
func TestEpubUsesLimitedParse(t *testing.T) {
	limits := smallLimits(t)
	bp := zippedBook(t, fb2Of(limits.MaxNodes, 0))

	_, err := bp.EpubContext(context.Background())
	if !errors.Is(err, converter.ErrFB2NodeLimit) {
		t.Fatalf("err = %v, want ErrFB2NodeLimit", err)
	}
}

// The binary limit is the limited parser's too.
func TestEpubUsesTheBinaryLimit(t *testing.T) {
	limits := smallLimits(t)
	bp := zippedBook(t, fb2Of(1, limits.MaxBinaries+1))

	_, err := bp.EpubContext(context.Background())
	if !errors.Is(err, converter.ErrFB2BinaryLimit) {
		t.Fatalf("err = %v, want ErrFB2BinaryLimit", err)
	}
}

// A book exactly at both limits still converts: the limits are ceilings, and
// a book under them must not notice they exist. Every binary counts as a
// node, so the paragraphs make the difference up to the node limit.
func TestEpubKeepsABookAtTheLimits(t *testing.T) {
	limits := smallLimits(t)
	paragraphs := limits.MaxNodes - 7 - limits.MaxBinaries
	bp := zippedBook(t, fb2Of(paragraphs, limits.MaxBinaries))

	rc, err := bp.EpubContext(context.Background())
	if err != nil {
		t.Fatalf("a book at both limits: %v", err)
	}
	defer rc.Close()
	epub, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zip.NewReader(bytes.NewReader(epub), int64(len(epub))); err != nil {
		t.Fatalf("the EPUB is not a zip: %v", err)
	}
}

// One node over, and the same book is refused.
func TestEpubRefusesABookOneNodeOverTheLimit(t *testing.T) {
	limits := smallLimits(t)
	bp := zippedBook(t, fb2Of(limits.MaxNodes-6, limits.MaxBinaries))

	if _, err := bp.EpubContext(context.Background()); !errors.Is(err, converter.ErrFB2NodeLimit) {
		t.Fatalf("err = %v, want ErrFB2NodeLimit", err)
	}
}

// The production numbers are the measured ones, written out here so that a
// change to them is a decision made in two places. The reasoning is beside
// the constants in conversion_gate.go.
func TestConversionLimitsAreTheMeasuredOnes(t *testing.T) {
	if want := (converter.FB2ParseLimits{MaxNodes: 1_000_000, MaxBinaries: 20_000}); conversionParseLimits != want {
		t.Errorf("parse limits = %+v, want %+v", conversionParseLimits, want)
	}
	if conversionRunning != 2 || conversionWaiting != 8 || conversionDeadline != 10*time.Minute {
		t.Errorf("gate = %d running, %d waiting, %s deadline; want 2, 8 and 10m0s",
			conversionRunning, conversionWaiting, conversionDeadline)
	}
	if conversionMaxWait != 30*time.Second || ConversionRetryAfter != 30 {
		t.Errorf("a caller may wait %s and is told to retry after %ds, want 30s and 30",
			conversionMaxWait, ConversionRetryAfter)
	}
}

// Every conversion goes through the one gate: with it full, the EPUB and the
// MOBI conversions are both refused on the spot, and convert nothing.
func TestConversionsShareTheDefaultGate(t *testing.T) {
	g := NewConversionGate(1, 0, time.Minute)
	previous := DefaultConversionGate
	DefaultConversionGate = g
	t.Cleanup(func() { DefaultConversionGate = previous })

	bp := zippedBook(t, storageFB2)
	release := hold(t, g)
	defer release()

	for name, convert := range map[string]func(*BookProcessor) error{
		"epub": func(bp *BookProcessor) error { _, err := bp.Epub(); return err },
		"mobi": func(bp *BookProcessor) error { _, err := bp.Mobi(); return err },
	} {
		if err := convert(bp); !errors.Is(err, ErrConversionBusy) {
			t.Errorf("%s with the gate full: %v, want ErrConversionBusy", name, err)
		}
	}
}

// fakeKindlegen is a kindlegen stand-in that does whatever its script says,
// with no real conversion: the tests of the MOBI step's bounds need a program
// they can make hang, fail or overproduce at will.
func fakeKindlegen(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kindlegen")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// kindlegen hangs: the deadline ends it. Without the deadline a stuck
// kindlegen would hold its place in the gate forever.
func TestMobiFromEPUBStopsKindlegenAtTheDeadline(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	started := time.Now()
	_, err := MobiFromEPUB(ctx, tinyEPUB(t), dir, fakeKindlegen(t, "sleep 30"), 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	if took := time.Since(started); took > settles/2 {
		t.Errorf("kindlegen ran for %s after the deadline", took)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(left) != 0 {
		t.Errorf("the EPUB kindlegen read is still in %s: %v", dir, left)
	}
}

// kindlegen fails and writes nothing: that is a failure, not a deadline.
func TestMobiFromEPUBReportsKindlegenFailure(t *testing.T) {
	_, err := MobiFromEPUB(context.Background(), tinyEPUB(t), t.TempDir(), fakeKindlegen(t, "exit 1"), 0)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want kindlegen's failure", err)
	}
}

// kindlegen writes the file but exits non-zero: it does so on warnings, and
// the file is good. The MOBI is returned all the same.
func TestMobiFromEPUBKeepsTheFileKindlegenWarnedAbout(t *testing.T) {
	kg := fakeKindlegen(t, `printf 'BOOKMOBI' > "$3"; echo "Warning: something" >&2; exit 1`)
	mobi, err := MobiFromEPUB(context.Background(), tinyEPUB(t), t.TempDir(), kg, 0)
	if err != nil || string(mobi) != "BOOKMOBI" {
		t.Fatalf("mobi = %q, err = %v, want the file kindlegen wrote", mobi, err)
	}
}

// A MOBI over the caller's limit is refused as too large and never buffered
// whole: Telegram's upload limit is read into the conversion this way.
func TestMobiFromEPUBRefusesAFileOverTheLimit(t *testing.T) {
	kg := fakeKindlegen(t, `head -c 4096 /dev/zero > "$3"`)
	_, err := MobiFromEPUB(context.Background(), tinyEPUB(t), t.TempDir(), kg, 1024)
	if !errors.Is(err, safeio.ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	left, _ := filepath.Glob(filepath.Join(t.TempDir(), "*"))
	if len(left) != 0 {
		t.Errorf("a temporary file is left behind: %v", left)
	}
}

// The real kindlegen, when the checkout has it: the chain produces a MOBI.
func TestMobiFromEPUBWithKindlegen(t *testing.T) {
	path := filepath.Join("..", "kindlegen", "kindlegen")
	if _, err := os.Stat(path); err != nil {
		t.Skip("kindlegen not found")
	}
	mobi, err := MobiFromEPUB(context.Background(), tinyEPUB(t), t.TempDir(), path, 0)
	if err != nil {
		t.Fatalf("MOBI conversion failed: %v", err)
	}
	if len(mobi) < 78 {
		t.Fatalf("MOBI is %d bytes, too few to be one", len(mobi))
	}
}

// tinyEPUB is a small book already converted to EPUB: what the MOBI step
// starts from.
func tinyEPUB(t *testing.T) []byte {
	t.Helper()
	doc, book, _, err := converter.ParseFB2CompleteLimited(context.Background(), []byte(storageFB2), true, converter.FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := converter.NewEPUBGenerator().GenerateEPUB(doc, book)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	epub, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return epub
}

// The wait for a place can follow another context than the work. A download
// whose client went away must leave the queue at once, with nothing run and
// its waiting place free for the next reader.
func TestGateWaitFollowsItsOwnContext(t *testing.T) {
	g := NewConversionGate(1, 1, time.Minute)
	release := hold(t, g)
	defer release()

	waitCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ran atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- g.DoWhile(waitCtx, context.Background(), func(context.Context) error {
			ran.Store(true)
			return nil
		})
	}()
	awaitGate(t, g, 1, 1)

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrConversionLeft) || !errors.Is(err, context.Canceled) {
			t.Fatalf("the waiter: %v, want ErrConversionLeft wrapping context.Canceled", err)
		}
	case <-time.After(settles):
		t.Fatal("the waiter is still in the queue after its caller went away")
	}
	awaitGate(t, g, 1, 0)

	release()
	awaitGate(t, g, 0, 0)
	if ran.Load() {
		t.Error("a conversion ran for a caller that had gone away")
	}
}

// A caller that has already gone away is not served, even with a place free.
func TestGateRunsNothingForAGoneWaiter(t *testing.T) {
	g := NewConversionGate(1, 1, time.Minute)
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()

	ran := false
	err := g.DoWhile(waitCtx, context.Background(), func(context.Context) error { ran = true; return nil })
	if ran || !errors.Is(err, ErrConversionLeft) {
		t.Fatalf("ran = %v, err = %v, want nothing run and ErrConversionLeft", ran, err)
	}
	if g.Running() != 0 {
		t.Errorf("%d places are still held", g.Running())
	}
}

// Once a place is taken the work runs to its end whatever becomes of the
// caller: it sees the context it was given, not the waiter's.
func TestGateWorkOutlivesTheWaiter(t *testing.T) {
	g := NewConversionGate(1, 0, time.Minute)

	waitCtx, cancel := context.WithCancel(context.Background())
	started, look := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- g.DoWhile(waitCtx, context.Background(), func(ctx context.Context) error {
			close(started)
			<-look
			return ctx.Err()
		})
	}()
	<-started

	cancel()
	close(look)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the work ended with %v once its waiter went away; it must run on", err)
		}
	case <-time.After(settles):
		t.Fatal("the work did not end")
	}
	awaitGate(t, g, 0, 0)
}

// A processor can be told to follow one context while it waits for a place
// and the one it is given while it converts: what the download handlers need.
func TestConversionWaitFollowsTheWaitContext(t *testing.T) {
	g := NewConversionGate(1, 0, time.Minute)
	previous := DefaultConversionGate
	DefaultConversionGate = g
	t.Cleanup(func() { DefaultConversionGate = previous })

	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	bp := zippedBook(t, storageFB2).WithWaitContext(waitCtx)

	if _, err := bp.Epub(); !errors.Is(err, ErrConversionLeft) {
		t.Fatalf("err = %v, want ErrConversionLeft", err)
	}
	awaitGate(t, g, 0, 0)

	// The same processor converts for a caller that is still there.
	bp = zippedBook(t, storageFB2).WithWaitContext(context.Background())
	rc, err := bp.Epub()
	if err != nil {
		t.Fatalf("a present caller: %v", err)
	}
	_ = rc.Close()
}

// Work that outlives the deadline is reported as the deadline, whatever the
// work itself says. A conversion that ran past its time and then succeeded
// is not a success: the caller was promised an answer within the deadline,
// and the place was held all the while.
func TestGateReportsWorkThatOutlivedTheDeadline(t *testing.T) {
	g := NewConversionGate(1, 0, 5*time.Millisecond)

	err := g.Do(context.Background(), func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline: the work succeeded after its time ran out", err)
	}
	awaitGate(t, g, 0, 0)
}

// A panic and an error both give the running place back, and the gate serves
// the next caller. (The reviewer's probe, which passed.)
func TestGateRefundsThePlaceOnPanicAndError(t *testing.T) {
	g := NewConversionGate(1, 0, time.Second)

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not escape the gate")
			}
		}()
		_ = g.Do(context.Background(), func(context.Context) error { panic("probe") })
	}()
	if g.Running() != 0 || g.Waiting() != 0 {
		t.Fatal("a panic kept its place")
	}

	expected := errors.New("the work failed")
	if err := g.Do(context.Background(), func(context.Context) error { return expected }); !errors.Is(err, expected) {
		t.Fatalf("err = %v, want the work's own", err)
	}
	if g.Running() != 0 || g.Waiting() != 0 {
		t.Fatal("an error kept its place")
	}
	if err := g.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("the conversion after them: %v", err)
	}
}

// looksCtx is a context that is fine until its Err is asked for the nth time,
// and ended from then on: a test's way of telling one stage's look at the
// context apart from the looks before it.
type looksCtx struct {
	context.Context
	looks int
	endAt int
}

func (l *looksCtx) Err() error {
	l.looks++
	if l.looks < l.endAt {
		return nil
	}
	return context.Canceled
}

// The conversion looks at its context between its stages, not only inside the
// parse: once the book is parsed, before anything is rendered, a conversion
// whose time has run out stops there. The gate here has no deadline of its
// own, so the work sees the test's context as it is.
func TestConversionStopsAfterParsingWhenItsTimeRanOut(t *testing.T) {
	previous := DefaultConversionGate
	DefaultConversionGate = NewConversionGate(1, 0, 0)
	t.Cleanup(func() { DefaultConversionGate = previous })

	ctx := &looksCtx{Context: context.Background(), endAt: 1}
	bp := zippedBook(t, storageFB2).WithWaitContext(context.Background())

	_, err := bp.EpubContext(ctx)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "parsed") {
		t.Fatalf("err = %v, want the conversion to stop once the book was parsed", err)
	}
}

// slowRemoteProcessor is remoteProcessor over a bucket that answers every
// request a second after it is asked, with a client that waits for it.
func slowRemoteProcessor(t *testing.T) (*BookProcessor, *s3test.Server) {
	t.Helper()
	bp, server := remoteProcessor(t, storageBook)
	server.SetDelay(time.Second)
	store, err := archivestore.New(&archivestore.Config{
		Root: bp.path[:len(bp.path)-len(storageArchive)], Client: server.Client(5*time.Second, -1),
		Prefix: "archives/", CacheDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	previous := archivestore.Default()
	archivestore.SetDefault(store)
	t.Cleanup(func() { archivestore.SetDefault(previous) })
	return bp, server
}

// The book's read follows the conversion's context as well as the one that
// asked for the read: when the conversion ends in the middle of the read, the
// read stops with it, instead of going on for the rest of the store's budget
// with the place held.
func TestConversionReadEndsWithTheConversion(t *testing.T) {
	bp, server := slowRemoteProcessor(t)
	previous := DefaultConversionGate
	DefaultConversionGate = NewConversionGate(1, 0, 0)
	t.Cleanup(func() { DefaultConversionGate = previous })

	read := archivestore.Default().StartRead(context.Background())
	work, cancel := context.WithCancel(context.Background())
	defer cancel()
	bp = bp.WithReadContext(read).WithWaitContext(context.Background())

	done := make(chan error, 1)
	go func() {
		_, err := bp.EpubContext(work)
		done <- err
	}()
	// The bucket has answered the check's HEAD and the directory's range,
	// and is now on the book's — a second each, and the book's is the request
	// in progress.
	awaitTrue(t, "the conversion to be reading the book", func() bool {
		return server.Requests() >= 2 && server.Active() == 1
	})
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, archivestore.ErrUnavailable) {
			t.Fatalf("err = %v, want the read to have been stopped with the conversion", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the read went on after the conversion ended: it did not follow the conversion's context")
	}
	awaitGate(t, DefaultConversionGate, 0, 0)
}
