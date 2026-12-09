package converter

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"gopds-api/internal/parser"
)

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

// contextBook is a parsed book in which every stage of the generator has
// something to do: chapters, a note, and a picture.
func contextBook(t *testing.T) (*FB2Document, *parser.BookFile) {
	t.Helper()
	const fb2 = `<?xml version="1.0" encoding="utf-8"?><FictionBook>` +
		`<description><title-info><book-title>Book</book-title></title-info></description>` +
		`<body><section><title><p>One</p></title>` +
		`<p>Text.<a l:href="#n1" type="note">1</a></p><p><image l:href="#pic.png"/></p></section></body>` +
		`<body name="notes"><section id="n1"><title><p>1</p></title><p>Note.</p></section></body>` +
		`<binary id="pic.png" content-type="image/png">` +
		`iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==</binary>` +
		`</FictionBook>`
	doc, book, _, err := ParseFB2CompleteLimited(context.Background(), []byte(fb2), true, FB2ParseLimits{})
	if err != nil {
		t.Fatal(err)
	}
	return doc, book
}

// Following a context, the generator looks at it between its stages, and
// stops at the first look that finds it ended, saying which stage it stopped
// at: at the door, after the chapters are rendered and before they are
// compressed, and once the chapters are in the archive, before the pictures
// are compressed.
func TestGenerateEPUBStopsBetweenStagesWhenFollowingAContext(t *testing.T) {
	for _, c := range []struct {
		looks int
		stage string
	}{
		{1, "before anything was rendered"},
		{2, "after the chapters were rendered"},
		{3, "before the pictures were compressed"},
	} {
		doc, book := contextBook(t)
		ctx := &looksCtx{Context: context.Background(), endAt: c.looks}

		rc, err := NewEPUBGenerator().Following(ctx).GenerateEPUB(doc, book)

		if rc != nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), c.stage) {
			t.Fatalf("a context ended at look %d: reader %v, err %v; want the generation to stop %s",
				c.looks, rc, err, c.stage)
		}
	}
}

// A context that stays alive changes nothing: the archive is the one a
// generator with no context makes. What the site's downloads give out must not depend on
// whether the conversion was watching a clock.
func TestGenerateEPUBFollowingAContextMakesTheSameArchive(t *testing.T) {
	doc, book := contextBook(t)
	plain, err := NewEPUBGenerator().GenerateEPUB(doc, book)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	want, err := io.ReadAll(plain)
	if err != nil {
		t.Fatal(err)
	}

	doc, book = contextBook(t)
	live, cancel := context.WithCancel(context.Background())
	defer cancel()
	watched, err := NewEPUBGenerator().Following(live).GenerateEPUB(doc, book)
	if err != nil {
		t.Fatal(err)
	}
	defer watched.Close()
	got, err := io.ReadAll(watched)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, want) {
		t.Errorf("the archives differ: %d and %d bytes", len(got), len(want))
	}
}

// Following leaves the generator it is called on as it was: a context given
// for one conversion is not carried into the next document a reused
// generator is given.
func TestFollowingLeavesTheGeneratorAsItWas(t *testing.T) {
	generator := NewEPUBGenerator()
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	doc, book := contextBook(t)
	if _, err := generator.Following(ended).GenerateEPUB(doc, book); !errors.Is(err, context.Canceled) {
		t.Fatalf("a generator following an ended context: %v", err)
	}

	doc, book = contextBook(t)
	if rc, err := generator.GenerateEPUB(doc, book); err != nil {
		t.Fatalf("the generator itself now follows the ended context: %v", err)
	} else {
		_ = rc.Close()
	}
}
