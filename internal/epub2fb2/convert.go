package epub2fb2

// convert.go runs a whole conversion: package, documents, notes, structure,
// description, writing, the self-check and the coverage check.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/html"

	"gopds-api/internal/converter"
	"gopds-api/internal/parser"
)

// Options tune one conversion. A zero Limits means DefaultLimits, a nil
// Now means time.Now, a nil NewID means a random UUID.
type Options struct {
	Limits Limits
	// SourceName is the uploaded file's name, the title of last resort.
	SourceName string
	Now        func() time.Time
	NewID      func() string
}

// Result is a converted book and the report on it.
type Result struct {
	FB2    []byte
	Report Report
}

// dropNodeForTest, when set by a test, removes the main body's blocks it
// matches after the body is built, so the coverage check can be seen to
// catch lost text. It is nil in production.
var dropNodeForTest func(Node) bool

// corruptOutputForTest, when set by a test, changes the written FB2 before
// the self-check, so the check can be seen to refuse it. It is nil in
// production.
var corruptOutputForTest func([]byte) []byte

// Convert turns an EPUB into one FictionBook 2.0 document. The EPUB is
// read under opts.Limits; nothing in it is executed or fetched. The result
// passes the app's own FB2 parsers, and its report lists what was dropped,
// what was guessed, and any word of the text that did not reach the FB2.
// Every error wraps one of the package's typed errors or ctx's error.
//
//nolint:gocritic // opts is passed by value as the plan's interface fixes it
func Convert(ctx context.Context, r io.ReaderAt, size int64, opts Options) (*Result, error) {
	opts = withDefaults(&opts)
	if err := ctxDone(ctx); err != nil {
		return nil, err
	}
	pkg, err := openPackage(r, size, opts.Limits)
	if err != nil {
		return nil, err
	}
	rep := &reportBuilder{}
	if pkg.FixedLayout {
		rep.warn(WarnFixedLayout, "", "", "rendition:layout is pre-paginated")
	}
	for _, id := range pkg.SkippedItemrefs {
		rep.warn(WarnSkippedItemref, "", "", id)
	}
	spine, roots, source, err := readSpine(ctx, pkg, rep)
	if err != nil {
		return nil, err
	}
	book, err := buildBook(ctx, pkg, spine, roots, &opts, rep)
	if err != nil {
		return nil, err
	}
	fb2, err := writeChecked(ctx, book, opts.Limits.MaxOutputBytes)
	if err != nil {
		return nil, err
	}
	report, err := finalReport(fb2, source, book, rep)
	if err != nil {
		return nil, err
	}
	if err = ctxDone(ctx); err != nil {
		return nil, err
	}
	return &Result{FB2: fb2, Report: report}, nil
}

// readSpine parses the spine documents and reads their source words.
func readSpine(ctx context.Context, pkg *epubPackage, rep *reportBuilder) (
	spine []spineItem, roots map[string]*html.Node, source []string, err error) {
	if cerr := ctxDone(ctx); cerr != nil {
		return nil, nil, nil, cerr
	}
	spine, roots, err = parseSpine(ctx, pkg, rep)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, it := range spine {
		source = append(source, sourceTokens(roots[it.Path])...)
	}
	if len(source) == 0 {
		return nil, nil, nil, fmt.Errorf("%w: the spine documents hold no words", ErrNoText)
	}
	return spine, roots, source, nil
}

// writeChecked writes the book as FB2 within the byte limit and reads it
// back with the app's parsers.
func writeChecked(ctx context.Context, book *Book, maxBytes int64) ([]byte, error) {
	if err := ctxDone(ctx); err != nil {
		return nil, err
	}
	fb2, err := writeLimited(book, maxBytes)
	if err != nil {
		return nil, err
	}
	if corruptOutputForTest != nil {
		fb2 = corruptOutputForTest(fb2)
	}
	if err := selfCheck(ctx, fb2); err != nil {
		return nil, err
	}
	return fb2, nil
}

// finalReport measures the coverage and completes the report. The words
// written are read back from the FB2 itself; those the converter made up
// are taken out, so they prove no source word kept.
func finalReport(fb2 []byte, source []string, book *Book, rep *reportBuilder) (Report, error) {
	written, err := writtenTokens(fb2)
	if err != nil {
		return Report{}, fmt.Errorf("%w: reading the words back: %w", ErrSelfCheck, err)
	}
	kept := subtractTokens(source, rep.droppedTokens)
	cov := measureCoverage(kept, len(source)-len(kept), subtractTokens(written, rep.generatedTokens))
	if cov.MissingWords > 0 {
		rep.warn(WarnTextMissing, "", "", fmt.Sprintf("%d words: %s", cov.MissingWords, strings.Join(cov.MissingSample, ", ")))
	}
	report := rep.report()
	report.Coverage = cov
	report.Counts = countBook(book)
	return report, nil
}

// ctxDone is ctx's error, wrapped, once ctx is done. Convert asks at each
// phase boundary and before it returns a result: the parsers poll the
// context only now and then, and a small book may never reach a poll.
func ctxDone(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("epub2fb2: %w", err)
	}
	return nil
}

// withDefaults returns opts with every unset field set to its default.
func withDefaults(opts *Options) Options {
	o := *opts
	o.Limits = o.Limits.withDefaults()
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.NewID == nil {
		o.NewID = uuid.NewString
	}
	return o
}

// parseSpine parses the spine's XHTML documents. A spine item of another
// media type is skipped and reported.
func parseSpine(ctx context.Context, pkg *epubPackage, rep *reportBuilder) ([]spineItem, map[string]*html.Node, error) {
	roots := map[string]*html.Node{}
	spine := make([]spineItem, 0, len(pkg.Spine))
	for _, it := range pkg.Spine {
		if err := ctx.Err(); err != nil {
			return nil, nil, fmt.Errorf("epub2fb2: %w", err)
		}
		if !isXHTML(it) {
			rep.warn(WarnSkippedItemref, it.Path, "", "not an XHTML document: "+it.MediaType)
			continue
		}
		data, err := pkg.readDoc(it.Path)
		if err != nil {
			return nil, nil, err
		}
		root, err := parseDocument(it.Path, data, pkg.lim)
		if err != nil {
			return nil, nil, err
		}
		roots[it.Path] = root
		spine = append(spine, it)
	}
	return spine, roots, nil
}

// mediaXHTML is the media type of an XHTML content document.
const mediaXHTML = "application/xhtml+xml"

// isXHTML reports whether a spine item is a document the reader reads: one
// declared XHTML or HTML, or one with no media type and an HTML extension.
func isXHTML(it spineItem) bool {
	mediaType, _, _ := strings.Cut(it.MediaType, ";")
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case mediaXHTML, "text/html":
		return true
	case "":
		switch strings.ToLower(path.Ext(it.Path)) {
		case ".xhtml", ".html", ".htm":
			return true
		}
	}
	return false
}

// buildBook reads the documents and builds the book: the notes first, so
// the reader knows them, then the main body, the notes body, the cover and
// the description.
func buildBook(ctx context.Context, pkg *epubPackage, spine []spineItem, roots map[string]*html.Node,
	opts *Options, rep *reportBuilder) (*Book, error) {
	notes := collectNotes(roots, spine, pkg.Landmarks, pkg.entry)
	rc := &readContext{
		Lim: pkg.lim, Notes: notes, Images: newImageStore(pkg.ReadFile, rep), Rep: rep,
		CoverPath: pkg.CoverImagePath, Entry: pkg.entry,
	}
	docs := make([]docFlow, 0, len(spine))
	for _, it := range spine {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("epub2fb2: %w", err)
		}
		if notes.IsNotesDocument(it.Path) {
			continue
		}
		f, err := readTree(it.Path, roots[it.Path], rc)
		if err != nil {
			return nil, err
		}
		f.Linear = it.Linear
		docs = append(docs, f)
	}
	body := buildBodyFor(docs, pkg.TOC, pkg.Landmarks, rc.CoverPath, titleWords(&pkg.Meta), rep)
	if dropNodeForTest != nil {
		body.Sections = dropNodes(body.Sections, dropNodeForTest)
	}
	book := &Book{Body: body.Sections}
	book.NotesTitle, book.Notes = notes.Sections(rc)
	coverID := ""
	if body.CoverPath != "" {
		coverID, _ = rc.Images.SetCover(body.CoverPath)
	}
	if err := rc.Images.Err(); err != nil {
		return nil, err
	}
	desc, err := buildDescription(descInput{
		Meta: pkg.Meta, CoverID: coverID, SourceName: opts.SourceName, FirstHeading: body.FirstHeading,
		BodyText: bookText(book), Now: opts.Now(), NewID: opts.NewID,
	}, rep)
	if err != nil {
		return nil, err
	}
	book.Description = desc
	book.Binaries = rc.Images.Binaries()
	Shape(book)
	if len(book.Body) == 0 {
		return nil, fmt.Errorf("%w: nothing is left for the main body", ErrNoText)
	}
	return book, nil
}

// titleWords are the words of the book's titles and its creators' names,
// which a title page holds.
func titleWords(m *opfMeta) map[string]bool {
	texts := append([]string{}, m.Titles...)
	for _, c := range m.Creators {
		texts = append(texts, c.Name, c.FileAs)
	}
	return wordSet(texts...)
}

// dropNodes removes the blocks drop matches, at every depth.
func dropNodes(ss []*Section, drop func(Node) bool) []*Section {
	for _, s := range ss {
		kept := s.Items[:0]
		for _, n := range s.Items {
			if sub, ok := n.(*Section); ok {
				dropNodes([]*Section{sub}, drop)
			}
			if !drop(n) {
				kept = append(kept, n)
			}
		}
		s.Items = kept
	}
	return ss
}

// limitWriter fails a write that would take the output past n bytes.
type limitWriter struct {
	buf bytes.Buffer
	n   int64
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if int64(w.buf.Len()+len(p)) > w.n {
		return 0, fmt.Errorf("%w: the FB2 exceeds %d bytes", ErrTooLarge, w.n)
	}
	return w.buf.Write(p)
}

// writeLimited writes the book, refusing output larger than maxBytes.
func writeLimited(b *Book, maxBytes int64) ([]byte, error) {
	w := &limitWriter{n: maxBytes}
	if err := Write(w, b); err != nil {
		return nil, err
	}
	return w.buf.Bytes(), nil
}

// selfCheck reads the written FB2 back with the site's own complete parse,
// unlimited, and its scanner's metadata parser: an error or a reported
// issue fails the conversion.
func selfCheck(ctx context.Context, fb2 []byte) error {
	_, meta, _, err := converter.ParseFB2CompleteLimited(ctx, fb2, true, converter.FB2ParseLimits{})
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("epub2fb2: %w", cerr)
		}
		return fmt.Errorf("%w: ParseFB2CompleteLimited: %w", ErrSelfCheck, err)
	}
	if len(meta.Issues) > 0 {
		return fmt.Errorf("%w: ParseFB2CompleteLimited: %s", ErrSelfCheck, strings.Join(meta.Issues, "; "))
	}
	scan, err := parser.NewFB2Parser(true).Parse(bytes.NewReader(fb2))
	if err != nil {
		return fmt.Errorf("%w: FB2Parser: %w", ErrSelfCheck, err)
	}
	if len(scan.Issues) > 0 {
		return fmt.Errorf("%w: FB2Parser: %s", ErrSelfCheck, strings.Join(scan.Issues, "; "))
	}
	return nil
}
