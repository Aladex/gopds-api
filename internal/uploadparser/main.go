//go:build linux

package uploadparser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gopds-api/internal/uploadproto"
)

// Main runs `gopds upload-parser <command>`. It never loads the application's
// configuration: everything comes from flags.
func Main(args []string) int {
	if len(args) == 0 {
		args = []string{cmdServe}
	}
	switch args[0] {
	case cmdServe:
		return runServe(args[1:])
	case cmdJob:
		return runJob(args[1:])
	case cmdHealth:
		return runHealth(args[1:])
	case cmdLinger:
		// Used only by the probe: a process that tries to outlive its job.
		time.Sleep(lingerFor)
		return exitOK
	case cmdProbeClient:
		return runProbeClient(args[1:], os.Stdout)
	case cmdProof:
		return runProof(args[1:], os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "upload-parser: unknown command %q\n", args[0])
		return exitUsage
	}
}

const (
	lingerFor           = 10 * time.Minute
	serverHeaderTimeout = 10 * time.Second
	serverReadTimeout   = 2 * time.Minute
	serverWriteSlack    = time.Minute
	serverIdleTimeout   = time.Minute
	serverMaxHeader     = 16 * kib
	shutdownGrace       = 5 * time.Second
	healthTimeout       = 3 * time.Second
	defaultHealthAddr   = "127.0.0.1:8090"
	probeClientTimeout  = 4 * time.Minute
	probeClientMaxBody  = 512 * mib
	probeClientErrBody  = 512
	probeClientMaxProbe = 1 * mib
	probeClientMaxError = 1 * kib
	probeClientMaxMeta  = 64 * kib
	probeClientMaxRep   = 256 * kib
	probeClientMaxBook  = 256 * mib
)

func runServe(args []string) int {
	cfg := DefaultConfig()
	fs := flag.NewFlagSet(cmdServe, flag.ContinueOnError)
	fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "listen address")
	fs.StringVar(&cfg.ScratchDir, "scratch", cfg.ScratchDir, "scratch directory, wiped after every job")
	fs.DurationVar(&cfg.JobDeadline, "job-deadline", cfg.JobDeadline, "wall-clock limit of one job")
	fs.Int64Var(&cfg.MaxReplyBytes, "max-reply-bytes", cfg.MaxReplyBytes, "largest job reply")
	fs.Uint64Var(&cfg.ChildCPUSeconds, "child-cpu-seconds", cfg.ChildCPUSeconds, "RLIMIT_CPU of a job")
	fs.Uint64Var(&cfg.ChildMaxFileBytes, "child-max-file-bytes", cfg.ChildMaxFileBytes, "RLIMIT_FSIZE of a job")
	fs.Uint64Var(&cfg.ChildMaxProcs, "child-max-procs", cfg.ChildMaxProcs, "RLIMIT_NPROC of a job, 0 to leave it")
	fs.StringVar(&cfg.ChildMemLimit, "child-memlimit", cfg.ChildMemLimit, "GOMEMLIMIT of a job")
	fs.StringVar(&cfg.Kindlegen, "kindlegen", cfg.Kindlegen, "absolute kindlegen path, empty to disable MOBI")
	printAddr := fs.Bool("print-addr", false, "print the bound address on stdout")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if err := ensureAbsolute(cfg.ScratchDir); err != nil {
		log.Printf("upload-parser: scratch: %v", err)
		return exitUsage
	}
	if cfg.ChildCPUSeconds == 0 || cfg.ChildMaxFileBytes == 0 || cfg.JobDeadline <= 0 {
		log.Print("upload-parser: job limits must be positive")
		return exitUsage
	}
	d, err := NewDispatcher(&cfg)
	if err != nil {
		log.Printf("upload-parser: %v", err)
		return exitFailed
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", cfg.Addr)
	if err != nil {
		log.Printf("upload-parser: %v", err)
		return exitFailed
	}
	if *printAddr {
		fmt.Printf("listening on %s\n", ln.Addr())
	}
	srv := &http.Server{
		Handler:           d.Handler(),
		ReadHeaderTimeout: serverHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      cfg.JobDeadline + serverWriteSlack,
		IdleTimeout:       serverIdleTimeout,
		MaxHeaderBytes:    serverMaxHeader,
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Printf("upload-parser: serving on %s, scratch %s, deadline %s", ln.Addr(), cfg.ScratchDir, cfg.JobDeadline)
	select {
	case err := <-errc:
		log.Printf("upload-parser: %v", err)
		return exitFailed
	case <-stop:
		ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		_ = srv.Shutdown(ctx)
		return exitOK
	}
}

func runHealth(args []string) int {
	fs := flag.NewFlagSet(cmdHealth, flag.ContinueOnError)
	addr := fs.String("addr", defaultHealthAddr, "dispatcher address")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+*addr+"/healthz", http.NoBody)
	if err != nil {
		fmt.Fprintln(os.Stderr, "health:", err)
		return exitUsage
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "health:", err)
		return exitFailed
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "health: status", resp.StatusCode)
		return exitFailed
	}
	return exitOK
}

// probeClientResult is what probe-client prints: the HTTP outcome and every
// reply section, binary ones as size and hash only.
type probeClientResult struct {
	Target   string                     `json:"target"`
	Status   int                        `json:"status,omitempty"`
	Error    string                     `json:"error,omitempty"`
	Body     string                     `json:"body,omitempty"`
	Sections map[string]json.RawMessage `json:"sections,omitempty"`
}

// runProbeClient sends one request to a dispatcher and prints the outcome as
// JSON. Exit codes: 0 reply received, 1 non-200 answer, 2 no answer at all.
func runProbeClient(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet(cmdProbeClient, flag.ContinueOnError)
	target := fs.String("target", "http://upload-parser:8090", "dispatcher base URL")
	op := fs.String("op", uploadproto.OpProbe, "probe, process or send")
	kind := fs.String("kind", "", "upload kind for process")
	file := fs.String("file", "", "input file for process")
	tcp := fs.String("tcp", "", "comma-separated host:port to dial from the job")
	dns := fs.String("dns", "", "comma-separated names to resolve from the job")
	files := fs.String("files", "", "comma-separated paths to try to read from the job")
	genres := fs.String("genres", "", "comma-separated genre codes for process or send")
	leave := fs.Bool("leave", false, "leave a marker file and a lingering process")
	ipc := fs.Bool("ipc", false, "look for and leave IPC markers")
	keyring := fs.Bool("keyring", false, "look for and leave a keyring marker")
	timeout := fs.Duration("timeout", probeClientTimeout, "request timeout")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	h := uploadproto.RequestHeader{Op: *op, Kind: *kind}
	if *op == uploadproto.OpProcess || *op == uploadproto.OpSend {
		h.Genres = splitList(*genres)
	}
	if *op == uploadproto.OpProbe {
		h.Probe = &uploadproto.ProbeTargets{
			TCP: splitList(*tcp), DNS: splitList(*dns), Files: splitList(*files),
			Leave: *leave, IPC: *ipc, Keyring: *keyring,
		}
	}
	var input []byte
	if *file != "" {
		var err error
		if input, err = os.ReadFile(*file); err != nil {
			fmt.Fprintln(os.Stderr, "probe-client:", err)
			return exitUsage
		}
	}
	var req bytes.Buffer
	if err := uploadproto.WriteRequest(&req, &h, input); err != nil {
		fmt.Fprintln(os.Stderr, "probe-client:", err)
		return exitUsage
	}
	res := probeClientResult{Target: *target}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	code := probeClientDo(ctx, *target, &req, &res)
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
	return code
}

func probeClientDo(ctx context.Context, target string, body io.Reader, res *probeClientResult) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(target, "/")+"/v1/job", body)
	if err != nil {
		res.Error = err.Error()
		return exitUsage
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		res.Error = err.Error()
		return exitUsage
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode
	raw, err := io.ReadAll(io.LimitReader(resp.Body, probeClientMaxBody))
	if err != nil {
		res.Error = err.Error()
		return exitUsage
	}
	if resp.StatusCode != http.StatusOK {
		res.Body = string(raw[:min(len(raw), probeClientErrBody)])
		return exitFailed
	}
	reply, err := uploadproto.ReadReply(bytes.NewReader(raw), uploadproto.ReplyCaps{
		uploadproto.SectionProbe: probeClientMaxProbe, uploadproto.SectionError: probeClientMaxError,
		uploadproto.SectionMeta: probeClientMaxMeta, uploadproto.SectionReport: probeClientMaxRep,
		uploadproto.SectionFB2: probeClientMaxBook, uploadproto.SectionEPUB: probeClientMaxBook, uploadproto.SectionMOBI: probeClientMaxBook,
	})
	if err != nil {
		res.Error = err.Error()
		return exitFailed
	}
	res.Sections = map[string]json.RawMessage{}
	for tag, data := range reply.Sections {
		switch tag {
		case uploadproto.SectionProbe, uploadproto.SectionError, uploadproto.SectionMeta, uploadproto.SectionReport:
			if json.Valid(data) {
				res.Sections[string(tag)] = data
				continue
			}
		}
		sum := sha256.Sum256(data)
		res.Sections[string(tag)], _ = json.Marshal(map[string]any{"bytes": len(data), "sha256": hex.EncodeToString(sum[:])})
	}
	return exitOK
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
