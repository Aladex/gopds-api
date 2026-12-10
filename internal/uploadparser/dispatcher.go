//go:build linux

// Package uploadparser is the sandboxed side of user uploads: a dispatcher that
// accepts one job at a time over HTTP and runs it in a fresh child process with
// no environment, no inherited descriptors and tight resource limits, then
// kills everything the job started and wipes its scratch space before the next
// job may run. It never reads the application's configuration or credentials.
package uploadparser

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Config holds the dispatcher's settings. They come from command-line flags
// only.
type Config struct {
	Addr            string
	ScratchDir      string
	JobDeadline     time.Duration
	MaxHeaderBytes  int
	MaxInputBytes   int64
	MaxRequestBytes int64
	MaxReplyBytes   int64
	// Per-job resource limits, applied by the child to itself before it reads
	// any input.
	ChildCPUSeconds   uint64
	ChildMaxFileBytes uint64
	// ChildMaxProcs sets RLIMIT_NPROC when non-zero. The kernel counts it per
	// UID across the whole node, so it is only meaningful when the parser runs
	// under a UID nothing else on the node uses.
	ChildMaxProcs uint64
	// ChildMemLimit is passed to the child as GOMEMLIMIT.
	ChildMemLimit string
	// Kindlegen is the absolute path resolved once when the dispatcher starts.
	Kindlegen string
}

const (
	kib = 1 << 10
	mib = 1 << 20

	defaultAddr              = ":8090"
	defaultScratchDir        = "/scratch"
	defaultJobDeadline       = 3 * time.Minute
	defaultMaxHeaderBytes    = 64 * kib
	defaultMaxInputBytes     = 64 * mib
	frameOverheadBytes       = 4 + 8 // the header and input length prefixes
	defaultMaxReplyBytes     = 256 * mib
	defaultChildCPUSeconds   = 150
	defaultChildMaxFileBytes = 256 * mib
	defaultChildMemLimit     = "1GiB"
	defaultKindlegen         = "/gopds/kindlegen/kindlegen"

	// waitDelay bounds how long Wait keeps the reply pipe open after the child
	// exited or was killed while a stray descendant still holds it.
	waitDelay = 2 * time.Second

	cmdServe       = "serve"
	cmdJob         = "job"
	cmdHealth      = "health"
	cmdLinger      = "linger"
	cmdProbeClient = "probe-client"
	cmdProof       = "proof"

	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
	// exitAwaitingControl: the denied side recorded a refusal, which only the
	// aggregate proof (role verdict) can take as the policy's reject.
	exitAwaitingControl = 3

	instanceNonceBytes = 8
	exitSetup          = 3
	exitWrite          = 4

	classBadRequest       = "bad_request"
	classProcessingFailed = "processing_failed"

	kindlegenReasonMissing       = "does not exist"
	kindlegenReasonDirectory     = "is a directory"
	kindlegenReasonNotExecutable = "is not executable"
	kindlegenLogPrefix           = "upload-parser: kindlegen failed: "

	privateFileMode = 0o600
	privateDirMode  = 0o700
)

// DefaultConfig returns the production defaults.
func DefaultConfig() Config {
	return Config{
		Addr:              defaultAddr,
		ScratchDir:        defaultScratchDir,
		JobDeadline:       defaultJobDeadline,
		MaxHeaderBytes:    defaultMaxHeaderBytes,
		MaxInputBytes:     defaultMaxInputBytes,
		MaxRequestBytes:   defaultMaxHeaderBytes + defaultMaxInputBytes + frameOverheadBytes,
		MaxReplyBytes:     defaultMaxReplyBytes,
		ChildCPUSeconds:   defaultChildCPUSeconds,
		ChildMaxFileBytes: defaultChildMaxFileBytes,
		ChildMemLimit:     defaultChildMemLimit,
		Kindlegen:         defaultKindlegen,
	}
}

// checkedKindlegen returns an executable regular file unchanged. Every other
// path disables MOBI for this dispatcher without preventing it from starting.
func checkedKindlegen(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	reason := ""
	switch {
	case errors.Is(err, os.ErrNotExist):
		reason = kindlegenReasonMissing
	case err != nil:
		reason = "cannot be inspected: " + err.Error()
	case info.IsDir():
		reason = kindlegenReasonDirectory
	case !info.Mode().IsRegular():
		reason = "is not a regular file"
	case info.Mode().Perm()&0o111 == 0:
		reason = kindlegenReasonNotExecutable
	}
	if reason == "" {
		return path
	}
	log.Printf("upload-parser: kindlegen %s: %s; MOBI disabled", path, reason)
	return ""
}

// Dispatcher runs jobs one at a time.
type Dispatcher struct {
	cfg     Config
	self    int
	ownIPC  bool
	slot    chan struct{}
	healthy atomic.Bool
	// instance names this parser: the pod (its hostname) and this process.
	// /healthz reports it so the cluster proof can tell the parser it checked
	// from a restarted or another one.
	instance string
	// wipe resets the scratch directory after every job; a field so a test
	// can make it fail.
	wipe func(dir string) error
	mu   sync.Mutex
}

// NewDispatcher hardens the current process, wipes the scratch directory (an
// emptyDir outlives a container restart) and, when the dispatcher is PID 1 of
// its own namespaces, removes any IPC object left behind.
func NewDispatcher(cfg *Config) (*Dispatcher, error) {
	if cfg.Kindlegen != "" {
		absolute, err := filepath.Abs(cfg.Kindlegen)
		if err != nil {
			return nil, fmt.Errorf("resolving kindlegen: %w", err)
		}
		cfg.Kindlegen = absolute
	}
	cfg.Kindlegen = checkedKindlegen(cfg.Kindlegen)
	if err := hardenSelf(); err != nil {
		return nil, err
	}
	instance, err := newInstance()
	if err != nil {
		return nil, err
	}
	d := &Dispatcher{
		cfg:      *cfg,
		self:     os.Getpid(),
		ownIPC:   os.Getpid() == 1,
		slot:     make(chan struct{}, 1),
		wipe:     resetScratch,
		instance: instance,
	}
	if _, err := sweepForeignProcesses(d.self); err != nil {
		return nil, fmt.Errorf("initial process sweep: %w", err)
	}
	if err := d.wipe(cfg.ScratchDir); err != nil {
		return nil, fmt.Errorf("initial scratch wipe: %w", err)
	}
	if d.ownIPC {
		if err := sweepIPC(); err != nil {
			return nil, fmt.Errorf("initial IPC sweep: %w", err)
		}
	}
	d.healthy.Store(true)
	return d, nil
}

// newInstance is <hostname>/<random>: a new process, so a restarted
// container or another pod, gets another one.
func newInstance() (string, error) {
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("reading the hostname: %w", err)
	}
	nonce := make([]byte, instanceNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("drawing the parser instance: %w", err)
	}
	return host + "/" + hex.EncodeToString(nonce), nil
}

// Healthy reports whether the dispatcher still accepts jobs. It turns false for
// good after any cleanup failure: only a container restart brings it back.
func (d *Dispatcher) Healthy() bool { return d.healthy.Load() }

// Handler serves POST /v1/job and GET /healthz.
func (d *Dispatcher) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/job", d.serveJob)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(parserInstanceHeader, d.instance)
		if !d.Healthy() {
			http.Error(w, "unhealthy", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
	return mux
}

func (d *Dispatcher) serveJob(w http.ResponseWriter, r *http.Request) {
	if !d.Healthy() {
		http.Error(w, "unhealthy", http.StatusServiceUnavailable)
		return
	}
	if r.ContentLength > d.cfg.MaxRequestBytes {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	select {
	case d.slot <- struct{}{}:
	default:
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	defer func() { <-d.slot }()
	// A wipe failure seen by an earlier job may have landed while we waited.
	if !d.Healthy() {
		http.Error(w, "unhealthy", http.StatusServiceUnavailable)
		return
	}

	// The job deadline starts now and covers reading the request too: a client
	// that never finishes its body gets the same answer as a job that never
	// finishes, and no job process is started for a request we do not have.
	deadline := time.Now().Add(d.cfg.JobDeadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	input, ok := d.readRequest(w, r, deadline)
	if !ok {
		return
	}

	reply, runErr := d.runChild(ctx, input)
	if cleanErr := d.cleanup(); cleanErr != nil {
		d.healthy.Store(false)
		log.Printf("upload-parser: cleanup failed, refusing further jobs: %v", cleanErr)
		http.Error(w, "cleanup failed", http.StatusInternalServerError)
		return
	}
	switch {
	case errors.Is(runErr, errDeadline):
		http.Error(w, "job deadline exceeded", http.StatusGatewayTimeout)
	case runErr != nil:
		log.Printf("upload-parser: job failed: %v", runErr)
		http.Error(w, "job failed", http.StatusBadGateway)
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(reply)))
		_, _ = w.Write(reply)
	}
}

// readRequest reads the whole request body by the deadline. On failure it has
// answered the client and returns false.
func (d *Dispatcher) readRequest(w http.ResponseWriter, r *http.Request, deadline time.Time) ([]byte, bool) {
	if err := http.NewResponseController(w).SetReadDeadline(deadline); err != nil {
		http.Error(w, "cannot bound the request read", http.StatusInternalServerError)
		return nil, false
	}
	input, err := io.ReadAll(http.MaxBytesReader(w, r.Body, d.cfg.MaxRequestBytes))
	if err == nil {
		return input, true
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, os.ErrDeadlineExceeded):
		http.Error(w, "job deadline exceeded", http.StatusGatewayTimeout)
	default:
		http.Error(w, "bad request body", http.StatusBadRequest)
	}
	return nil, false
}

var (
	errDeadline     = errors.New("job deadline exceeded")
	errReplyTooLong = errors.New("job reply over its cap")
)

// cappedBuffer keeps at most limit bytes and calls overflow once when the
// child tries to write more.
type cappedBuffer struct {
	buf      []byte
	limit    int64
	over     bool
	overflow func()
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if int64(len(c.buf))+int64(len(p)) > c.limit {
		if !c.over {
			c.over = true
			c.overflow()
		}
		return 0, errReplyTooLong
	}
	c.buf = append(c.buf, p...)
	return len(p), nil
}

// childArgs is the command line of one job process.
func (d *Dispatcher) childArgs() []string {
	return []string{
		Command, cmdJob,
		"--cpu-seconds", strconv.FormatUint(d.cfg.ChildCPUSeconds, 10),
		"--max-file-bytes", strconv.FormatUint(d.cfg.ChildMaxFileBytes, 10),
		"--max-procs", strconv.FormatUint(d.cfg.ChildMaxProcs, 10),
		"--max-header-bytes", strconv.Itoa(d.cfg.MaxHeaderBytes),
		"--max-input-bytes", strconv.FormatInt(d.cfg.MaxInputBytes, 10),
		"--kindlegen", d.cfg.Kindlegen,
	}
}

// runChild starts a fresh job process in a new working directory, feeds it the
// request and collects its reply. ctx carries the job deadline.
func (d *Dispatcher) runChild(ctx context.Context, input []byte) ([]byte, error) {
	jobDir, err := os.MkdirTemp(d.cfg.ScratchDir, "job-")
	if err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, "/proc/self/exe", d.childArgs()...) // #nosec G204 -- re-executes this binary with fixed arguments
	cmd.Dir = jobDir
	// Non-nil and explicit: nothing of the dispatcher's environment reaches a job.
	cmd.Env = []string{"GOMEMLIMIT=" + d.cfg.ChildMemLimit}
	cmd.Stdin = bytes.NewReader(input)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	killGroup := func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	// On the deadline and on an oversized reply, kill the group and everything
	// that left it, so no stray process keeps the reply pipe open.
	killAll := func() { killGroup(); killDescendants(d.self) }
	cmd.Cancel = func() error { killAll(); return nil }
	cmd.WaitDelay = waitDelay
	out := &cappedBuffer{limit: d.cfg.MaxReplyBytes, overflow: killAll}
	cmd.Stdout = out
	stderr := &discardCounter{}
	cmd.Stderr = stderr

	runErr := cmd.Run()
	// The job's process group may still hold members that ignored nothing but
	// were never waited for; the sweep below catches the rest.
	killGroup()
	switch {
	case out.over:
		return nil, errReplyTooLong
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, errDeadline
	case runErr != nil:
		return nil, fmt.Errorf("job process: %w (stderr %d bytes)", runErr, stderr.n)
	}
	return out.buf, nil
}

// cleanup kills every process the job left, wipes the scratch directory and,
// in the parser's own IPC namespace, removes IPC objects.
func (d *Dispatcher) cleanup() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var errs []error
	if n, err := sweepForeignProcesses(d.self); err != nil {
		errs = append(errs, err)
	} else if n > 0 {
		log.Printf("upload-parser: killed %d processes left by a job", n)
	}
	if err := d.wipe(d.cfg.ScratchDir); err != nil {
		errs = append(errs, err)
	}
	if d.ownIPC {
		if err := sweepIPC(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

var kindlegenLogLine = regexp.MustCompile(`^upload-parser: kindlegen failed: (?:E[0-9]{1,6}(?:,E[0-9]{1,6}){0,7} )?exit=-?[0-9]{1,3}$`)

// discardCounter drops a job's stderr but counts it. Only the first exact
// kindlegen diagnostic is forwarded; everything else stays suppressed.
type discardCounter struct {
	n               int64
	pending         []byte
	discarding      bool
	kindlegenLogged bool
}

func (c *discardCounter) Write(p []byte) (int, error) {
	written := len(p)
	c.n += int64(written)
	if c.discarding {
		newline := bytes.IndexByte(p, '\n')
		if newline < 0 {
			return written, nil
		}
		p = p[newline+1:]
		c.discarding = false
	}
	c.pending = append(c.pending, p...)
	for {
		line, _, found := bytes.Cut(c.pending, []byte("\n"))
		if !found {
			break
		}
		if !c.kindlegenLogged && kindlegenLogLine.Match(line) {
			log.Print(string(line))
			c.kindlegenLogged = true
		}
		c.pending = c.pending[len(line)+1:]
	}
	if len(c.pending) > 4*kib {
		c.pending = nil
		c.discarding = true
	}
	return written, nil
}

// ensureAbsolute is a guard for paths handed in by flags.
func ensureAbsolute(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%q is not an absolute path", path)
	}
	return nil
}
