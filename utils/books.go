package utils

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"gopds-api/internal/archivestore"
	"gopds-api/internal/converter"
	"gopds-api/internal/safeio"
	"gopds-api/logging"

	"github.com/google/uuid"
)

type BookProcessor struct {
	filename string
	path     string
	// read is the context of a request this book is read for, if there is one.
	read context.Context
	// wait is the context a wait for a place in the conversion gate follows,
	// if it is not to be the one the conversion runs under.
	wait context.Context
}

// ErrBookNotInArchive reports that the archive opened fine but holds no
// entry with the requested name. Typed so callers that distinguish "no such
// entry" from "archive unreadable" (the preview pipeline maps them to
// different answers) can match on it instead of on a message string.
var ErrBookNotInArchive = errors.New("book not found")

func NewBookProcessor(filename, path string) *BookProcessor {
	return &BookProcessor{
		filename: filename,
		path:     path,
	}
}

// WithReadContext makes reading the book out of its archive follow ctx, so that
// a request that ends, or a read that runs out of its budget, stops the read.
// Only the read: the rest of a conversion keeps the context it was given, or
// none. A conversion's read also ends with the conversion itself, and its
// budget does not run while the conversion waits for a place in the gate.
func (bp *BookProcessor) WithReadContext(ctx context.Context) *BookProcessor {
	bp.read = ctx
	return bp
}

// WithWaitContext makes waiting for a place in the conversion gate follow
// ctx, so a request that ends while it waits gives its place up at once.
//
// Only the wait. Once a place is taken the conversion keeps the context it
// was given, or none: a conversion is atomic — stopping one halfway frees its
// place no sooner, since the work done is lost with it — and a closed client
// pays only for the work done so far.
func (bp *BookProcessor) WithWaitContext(ctx context.Context) *BookProcessor {
	bp.wait = ctx
	return bp
}

func closeResource(rc io.Closer) {
	if err := rc.Close(); err != nil {
		logging.Errorf("failed to close resource: %v", err)
	}
}

func closeTmpFile(file *os.File) {
	if err := file.Close(); err != nil {
		logging.Errorf("failed to close tmp file: %v", err)
	}
}

// removeTmpFile deletes a temporary file, saying so when it cannot.
//
// A failure here leaks a file into the working directory rather than breaking
// the request, so it is not worth returning — but it is worth knowing about,
// because it accumulates.
func removeTmpFile(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		logging.Errorf("failed to delete tmp file %s: %v", path, err)
	}
}

// process finds the book inside its archive and hands back its bytes.
//
// It used to carry a second mode that wrote the entry to a temporary file and
// ran an external converter over it. Nothing reached it: the only caller is
// FB2, which asks for no conversion, while Epub and Mobi go through
// extractFB2 and convert in-process. Had anything reached it, the command it
// assembled began with the book's own filename — it would have tried to
// execute the book.
func (bp *BookProcessor) process() (io.ReadCloser, error) {
	entry, rc, err := bp.open(context.Background())
	if err != nil {
		return nil, err
	}
	defer closeResource(entry)
	// Closed here rather than deferred with the entry, so that the order is
	// plain: the stream ends before the archive under it does.
	content, err := bp.readWithoutConversion(rc)
	closeResource(rc)
	return content, err
}

// open finds the book in its archive and opens it. Close the stream, then the
// entry. A book the archive does not have is ErrBookNotInArchive.
func (bp *BookProcessor) open(ctx context.Context) (*archivestore.Entry, io.ReadCloser, error) {
	entry, err := bp.find(ctx)
	if err != nil {
		return nil, nil, err
	}
	rc, err := entry.Open()
	if err != nil {
		closeResource(entry)
		return nil, nil, err
	}
	return entry, rc, nil
}

// find locates the book through the archive store for a plain read — FB2,
// its zip — the file on disk when there is one, object storage otherwise.
// The store gets the context the processor was given for its reads when it
// has one, and the one it was asked with otherwise.
func (bp *BookProcessor) find(ctx context.Context) (*archivestore.Entry, error) {
	if bp.read != nil {
		ctx = bp.read
	}
	return bp.findIn(ctx)
}

// findIn is find with the context for the store given outright, as a
// conversion gives one it has composed itself.
func (bp *BookProcessor) findIn(ctx context.Context) (*archivestore.Entry, error) {
	entry, err := archivestore.Default().Find(ctx, bp.path, bp.filename)
	if errors.Is(err, archivestore.ErrEntryNotFound) {
		return nil, ErrBookNotInArchive
	}
	return entry, err
}

func (bp *BookProcessor) readWithoutConversion(rc io.ReadCloser) (io.ReadCloser, error) {
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(rc); err != nil {
		// A store that went away is worth naming: the caller answers it
		// differently from a broken archive.
		if errors.Is(err, archivestore.ErrUnavailable) {
			return nil, err
		}
		return nil, errors.New("failed to read book")
	}
	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

// Epub generates an EPUB file from the FB2 book.
// Returns an io.ReadCloser containing the complete EPUB archive.
func (bp *BookProcessor) Epub() (io.ReadCloser, error) {
	return bp.EpubContext(context.Background())
}

// EpubContext is Epub as one admitted conversion. It takes a place in the
// site's conversion gate — or answers ErrConversionBusy and converts nothing
// — parses under the gate's limits, and must finish within the gate's
// deadline. ctx ending stops it too.
func (bp *BookProcessor) EpubContext(ctx context.Context) (io.ReadCloser, error) {
	epub, err := bp.convert(ctx, bp.epub)
	if err != nil {
		if !errors.Is(err, ErrConversionBusy) && !errors.Is(err, ErrConversionLeft) {
			logging.Errorf("Failed to generate EPUB for %s: %v", bp.filename, err)
		}
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(epub)), nil
}

// convert runs one conversion through the site's gate. Before the conversion
// queues for a place, the clock is stopped on the read's budget: the wait for
// a place is not the store's time, and a book must not be refused by a
// healthy bucket after a long queue. Inside the place the conversion is
// given that paused read, to start again on its own context.
func (bp *BookProcessor) convert(ctx context.Context, work conversion) ([]byte, error) {
	var read archivestore.PausedRead
	if bp.read != nil {
		read = archivestore.Default().PauseRead(bp.read)
	}
	return throughTheGate(bp.waitFor(ctx), ctx, func(ctx context.Context) ([]byte, error) {
		return work(ctx, read)
	})
}

// conversion is one conversion's work, in the place the gate gave it and with
// the read of its book as it was before the conversion queued.
type conversion func(ctx context.Context, read archivestore.PausedRead) ([]byte, error)

// epub is the EPUB conversion itself, in the place the gate gave it: the book
// is read out of its archive, parsed in one pass (metadata and body together,
// which is ~30-40% faster than parsing them separately) and packed. The
// parse looks at ctx as it goes; after it, and between the stages of packing
// (EPUBGenerator.Following), the conversion looks once more, so one whose
// time ran out stops at the next stage's door.
func (bp *BookProcessor) epub(ctx context.Context, read archivestore.PausedRead) ([]byte, error) {
	fb2Content, err := bp.extractFB2(ctx, read)
	if err != nil {
		return nil, fmt.Errorf("failed to extract FB2: %w", err)
	}
	doc, bookFile, _, err := converter.ParseFB2CompleteLimited(ctx, fb2Content, true, conversionParseLimits)
	if err != nil {
		return nil, fmt.Errorf("failed to parse FB2 content: %w", err)
	}
	if ended := ctx.Err(); ended != nil {
		return nil, fmt.Errorf("%w: the book was parsed after the conversion's time ran out", ended)
	}
	reader, err := converter.NewEPUBGenerator().Following(ctx).GenerateEPUB(doc, bookFile)
	if err != nil {
		return nil, fmt.Errorf("failed to generate EPUB: %w", err)
	}
	defer reader.Close()
	epub, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("failed to read the generated EPUB: %w", err)
	}
	return epub, nil
}

// Mobi generates a MOBI file from the FB2 book using the conversion chain:
// FB2 → EPUB → MOBI (using kindlegen)
// Returns an io.ReadCloser containing the MOBI file.
func (bp *BookProcessor) Mobi() (io.ReadCloser, error) {
	return bp.MobiContext(context.Background())
}

// MobiContext is Mobi as one admitted conversion: the EPUB and the kindlegen
// step share one place in the site's gate, so a slow kindlegen is what it
// is — a conversion the site is busy with. The gate's deadline ends
// kindlegen; ctx ending does too. With the gate full it answers
// ErrConversionBusy and converts nothing.
func (bp *BookProcessor) MobiContext(ctx context.Context) (io.ReadCloser, error) {
	mobi, err := bp.convert(ctx, bp.mobi)
	if err != nil {
		if !errors.Is(err, ErrConversionBusy) && !errors.Is(err, ErrConversionLeft) {
			logging.Errorf("Failed to convert %s to MOBI: %v", bp.filename, err)
		}
		return nil, err
	}
	logging.Infof("Successfully converted %s to MOBI via EPUB", bp.filename)
	return io.NopCloser(bytes.NewReader(mobi)), nil
}

// mobi is the MOBI conversion itself: the EPUB, then kindlegen over it.
func (bp *BookProcessor) mobi(ctx context.Context, read archivestore.PausedRead) ([]byte, error) {
	epub, err := bp.epub(ctx, read)
	if err != nil {
		return nil, fmt.Errorf("failed to generate EPUB: %w", err)
	}
	return MobiFromEPUB(ctx, epub, "", "", 0)
}

// waitFor is the context the wait for a place in the conversion gate follows:
// the one the processor was given for it (WithWaitContext), or else the one
// the conversion itself runs under.
func (bp *BookProcessor) waitFor(ctx context.Context) context.Context {
	if bp.wait != nil {
		return bp.wait
	}
	return ctx
}

// throughTheGate runs one conversion in the site's gate and hands back the
// file it made: nil unless the gate admitted the conversion and it succeeded.
// The wait for a place follows wait and the work follows ctx.
func throughTheGate(wait, ctx context.Context, convert func(context.Context) ([]byte, error)) ([]byte, error) {
	var out []byte
	err := DefaultConversionGate.DoWhile(wait, ctx, func(ctx context.Context) error {
		var err error
		out, err = convert(ctx)
		return err
	})
	return out, err
}

// scratchFileMode is how the two files a conversion writes for itself are
// opened: for this process alone.
const scratchFileMode = 0o600

const (
	kindlegenReasonBytes   = 64 * 1024
	kindlegenMaxErrorCodes = 8
)

// KindlegenError is a kindlegen failure reduced to its error codes and exit status.
type KindlegenError struct {
	Codes    string
	ExitCode int
	Err      error
}

func (e *KindlegenError) Error() string {
	if e.Codes != "" {
		return "kindlegen conversion failed: " + e.Codes + " exit=" + strconv.Itoa(e.ExitCode)
	}
	return "kindlegen conversion failed: exit=" + strconv.Itoa(e.ExitCode)
}

func (e *KindlegenError) Unwrap() error { return e.Err }

func kindlegenErrorCodes(readers ...io.Reader) string {
	seen := map[string]bool{}
	var codes []string
	for _, reader := range readers {
		scanner := bufio.NewScanner(io.LimitReader(reader, kindlegenReasonBytes))
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "Error(") {
				continue
			}
			start := strings.Index(line, "):E")
			if start < 0 {
				continue
			}
			code := line[start+2:]
			i := 1
			for i < len(code) && code[i] >= '0' && code[i] <= '9' {
				i++
			}
			if i == 1 || i > 7 {
				continue
			}
			code = code[:i]
			if seen[code] {
				continue
			}
			seen[code] = true
			codes = append(codes, code)
			if len(codes) == kindlegenMaxErrorCodes {
				return strings.Join(codes, ",")
			}
		}
	}
	return strings.Join(codes, ",")
}

// MobiFromEPUB converts a complete EPUB to MOBI with kindlegen: the second
// half of the FB2 → EPUB → MOBI chain, on its own for a caller that already
// holds the EPUB.
//
// workDir is where the two scratch files go, "" for the working directory, as
// the site has always used. kindlegen is the binary to run, "" for the first
// one findKindlegen finds. maxBytes caps the result: a larger MOBI fails with
// safeio.ErrTooLarge and is never buffered whole; 0 means safeio.MaxBookBytes.
//
// ctx ends kindlegen, which is what makes a conversion's deadline reach a
// kindlegen that hangs. kindlegen exits non-zero on warnings as well as on
// failure, so what decides is whether it wrote the file.
func MobiFromEPUB(ctx context.Context, epub []byte, workDir, kindlegen string, maxBytes int64) ([]byte, error) {
	if workDir == "" {
		workDir = "."
	}
	if maxBytes <= 0 {
		maxBytes = safeio.MaxBookBytes
	}
	if kindlegen == "" {
		if kindlegen = findKindlegen(); kindlegen == "" {
			return nil, errors.New("kindlegen binary not found")
		}
	}

	name := uuid.New().String()
	epubTmpFile := filepath.Join(workDir, name+".epub")
	mobiTmpFile := filepath.Join(workDir, name+".mobi")
	defer func() {
		removeTmpFile(epubTmpFile)
		removeTmpFile(mobiTmpFile)
	}()

	// #nosec G304 -- a scratch file named after a freshly generated UUID, in
	// workDir. Nothing outside chooses either the name or the directory.
	if err := os.WriteFile(epubTmpFile, epub, scratchFileMode); err != nil {
		return nil, fmt.Errorf("failed to create temp EPUB file: %w", err)
	}

	// kindlegen names its output relative to where it runs, so it runs in
	// workDir and is given the bare file names. A binary named relative to
	// the site's working directory is resolved before the directory changes.
	if workDir != "" && !filepath.IsAbs(kindlegen) {
		if abs, err := filepath.Abs(kindlegen); err == nil {
			kindlegen = abs
		}
	}
	// #nosec G204 -- the caller names the binary: the site passes what
	// findKindlegen found (a fixed list of locations or a PATH lookup), and
	// nothing from a request reaches it. The arguments are the two scratch
	// files just named.
	cmd := exec.CommandContext(ctx, kindlegen, name+".epub", "-o", name+".mobi")
	cmd.Dir = workDir
	stderr, err := os.CreateTemp(workDir, name+"-stderr")
	if err != nil {
		return nil, fmt.Errorf("failed to create kindlegen error file: %w", err)
	}
	stderrPath := stderr.Name()
	defer func() {
		_ = stderr.Close()
		_ = os.Remove(stderrPath)
	}()
	cmd.Stderr = stderr
	stdout, err := os.CreateTemp(workDir, name+"-stdout")
	if err != nil {
		return nil, fmt.Errorf("failed to create kindlegen output file: %w", err)
	}
	stdoutPath := stdout.Name()
	defer func() {
		_ = stdout.Close()
		_ = os.Remove(stdoutPath)
	}()
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("kindlegen stopped: %w", ctx.Err())
		}
		_, _ = stdout.Seek(0, io.SeekStart)
		_, _ = stderr.Seek(0, io.SeekStart)
		exitCode := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		failure := &KindlegenError{Codes: kindlegenErrorCodes(stdout, stderr), ExitCode: exitCode, Err: err}
		if _, statErr := os.Stat(mobiTmpFile); os.IsNotExist(statErr) {
			return nil, failure
		}
		// kindlegen returns exit code 1 on a conversion that succeeded with
		// warnings; the file is there, and good.
		logging.Infof("kindlegen completed with warnings")
	}

	mobi, err := readMOBI(mobiTmpFile, maxBytes)
	if err != nil {
		return nil, err
	}
	return mobi, nil
}

// readMOBI reads the file kindlegen wrote, under the caller's limit.
func readMOBI(path string, maxBytes int64) ([]byte, error) {
	// #nosec G304 -- the file kindlegen was just told to write, named after
	// the same generated UUID.
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open MOBI file: %w", err)
	}
	defer closeTmpFile(file)
	return safeio.ReadAll(file, maxBytes)
}

func (bp *BookProcessor) FB2() (io.ReadCloser, error) {
	return bp.process()
}

// FB2Limited is the FB2 book for a caller with a size limit. The entry is
// read through the limit, so an oversized book costs at most about limit
// bytes of memory and fails with safeio.ErrTooLarge.
func (bp *BookProcessor) FB2Limited(limit int64) ([]byte, error) {
	entry, rc, err := bp.open(context.Background())
	if err != nil {
		return nil, err
	}
	defer closeResource(entry)
	defer closeResource(rc)
	return safeio.ReadAll(rc, limit)
}

// ZipLimited is Zip for a caller with a size limit on the archive it gets:
// the archive is written into a buffer that refuses to grow past limit, and
// fails with safeio.ErrTooLarge.
func (bp *BookProcessor) ZipLimited(df string, limit int64) ([]byte, error) {
	entry, rc, err := bp.open(context.Background())
	if err != nil {
		return nil, err
	}
	defer closeResource(entry)
	defer closeResource(rc)
	out := &cappedBuffer{limit: limit}
	w := zip.NewWriter(out)
	zf, err := w.Create(df + ".fb2")
	if err != nil {
		return nil, err
	}
	if _, err := safeio.Copy(zf, rc, safeio.MaxBookBytes); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.buf.Bytes(), nil
}

// cappedBuffer is a buffer that fails a write which would take it past limit.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int64
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if int64(c.buf.Len())+int64(len(p)) > c.limit {
		return 0, fmt.Errorf("%w of %d bytes", safeio.ErrTooLarge, c.limit)
	}
	return c.buf.Write(p)
}

func (bp *BookProcessor) Zip(df string) (io.ReadCloser, error) {
	entry, rc, err := bp.open(context.Background())
	if errors.Is(err, ErrBookNotInArchive) {
		return nil, errors.New("book is not found")
	}
	if err != nil {
		return nil, err
	}
	defer closeResource(entry)
	defer closeResource(rc)

	buf := new(bytes.Buffer)
	w := zip.NewWriter(buf)
	zf, err := w.Create(df + ".fb2")
	if err != nil {
		return nil, err
	}
	if _, err := safeio.Copy(zf, rc, safeio.MaxBookBytes); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

// extractFB2 reads the book out of its archive. The store is given the
// conversion's context with the read resumed on it: a read with the budget it
// had left before the conversion queued, ending when the conversion ends or
// when the one that asked for the read went away.
func (bp *BookProcessor) extractFB2(ctx context.Context, read archivestore.PausedRead) ([]byte, error) {
	readCtx, done := archivestore.Default().ResumeRead(read, ctx)
	defer done()
	entry, err := bp.findIn(readCtx)
	if err != nil {
		return nil, err
	}
	defer closeResource(entry)
	if !strings.HasSuffix(strings.ToLower(entry.Name()), ".fb2") {
		return nil, fmt.Errorf("file is not fb2: %s", entry.Name())
	}
	rc, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer closeResource(rc)
	return safeio.ReadAll(rc, safeio.MaxBookBytes)
}

// findKindlegen searches for kindlegen binary in common locations.
// Returns the path to kindlegen or empty string if not found.
func findKindlegen() string {
	// Common locations to check (in order of priority)
	locations := []string{
		"kindlegen/kindlegen",      // Relative to project root
		"./kindlegen/kindlegen",    // Explicit relative path
		"../kindlegen/kindlegen",   // One level up (for tests)
		"/usr/local/bin/kindlegen", // System-wide install
		"/usr/bin/kindlegen",       // System-wide install
	}

	for _, path := range locations {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}

	// Try finding in PATH
	if path, err := exec.LookPath("kindlegen"); err == nil {
		return path
	}

	return ""
}
