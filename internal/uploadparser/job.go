//go:build linux

package uploadparser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"

	"golang.org/x/sys/unix"

	"gopds-api/internal/uploadproto"
)

const (
	childMaxOpenFiles = 64
	// childOOMScoreAdj makes a job the first thing the OOM killer takes.
	childOOMScoreAdj = "1000"
	jobOutputBuffer  = 1 * mib
)

// jobOp runs one operation. It either writes all of its reply sections and
// returns nil, or writes nothing and returns an error; the caller adds the end
// marker, or an error section and the end marker.
type jobOp func(ctx context.Context, h *uploadproto.RequestHeader, input []byte, out io.Writer) error

// jobOps are the operations a job accepts.
var jobOps = map[string]jobOp{
	uploadproto.OpProbe:   runProbe,
	uploadproto.OpProcess: runProcess,
	uploadproto.OpSend:    runSend,
}

// JobError carries an owner-visible error class out of a job.
type JobError struct{ Class string }

func (e *JobError) Error() string { return "job error: " + e.Class }

// runJob is the child process: it limits itself, reads one request from stdin
// and writes one reply to stdout.
func runJob(args []string) int {
	fs := flag.NewFlagSet(cmdJob, flag.ContinueOnError)
	cpuSeconds := fs.Uint64("cpu-seconds", 0, "RLIMIT_CPU")
	maxFile := fs.Uint64("max-file-bytes", 0, "RLIMIT_FSIZE")
	maxProcs := fs.Uint64("max-procs", 0, "RLIMIT_NPROC, 0 to leave it")
	maxHeader := fs.Int("max-header-bytes", defaultMaxHeaderBytes, "largest request header")
	maxInput := fs.Int64("max-input-bytes", defaultMaxInputBytes, "largest request input")
	fs.StringVar(&jobKindlegen, "kindlegen", "", "absolute kindlegen path")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *cpuSeconds == 0 || *maxFile == 0 {
		fmt.Fprintln(os.Stderr, "job: limits are required")
		return exitUsage
	}
	// no_new_privs is thread-local on Linux. Keep setup and all job work on
	// the thread that owns it instead of letting the Go scheduler move us.
	runtime.LockOSThread()
	if err := childSetup(*cpuSeconds, *maxFile, *maxProcs); err != nil {
		fmt.Fprintln(os.Stderr, "job:", err)
		return exitSetup
	}

	out := bufio.NewWriterSize(os.Stdout, jobOutputBuffer)
	h, input, err := uploadproto.ReadRequest(os.Stdin, *maxHeader, *maxInput)
	if err == nil {
		op, ok := jobOps[h.Op]
		if !ok {
			err = &JobError{Class: classBadRequest}
		} else {
			err = op(context.Background(), &h, input, out)
		}
	} else {
		err = &JobError{Class: classBadRequest}
	}
	if err != nil {
		if writeErr := writeErrorSection(out, err); writeErr != nil {
			return exitWrite
		}
	}
	if err := uploadproto.WriteSection(out, uploadproto.SectionEnd, nil); err != nil {
		return exitWrite
	}
	if err := out.Flush(); err != nil {
		return exitWrite
	}
	return exitOK
}

func writeErrorSection(w io.Writer, err error) error {
	class := classProcessingFailed
	var je *JobError
	if errors.As(err, &je) {
		class = je.Class
	}
	body, _ := json.Marshal(struct {
		Class string `json:"class"`
	}{class})
	return uploadproto.WriteSection(w, uploadproto.SectionError, body)
}

// childSetup is run by a job process on itself before it reads input.
func childSetup(cpuSeconds, maxFileBytes, maxProcs uint64) error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", err)
	}
	limits := []struct {
		res int
		val uint64
	}{
		{unix.RLIMIT_CPU, cpuSeconds},
		{unix.RLIMIT_FSIZE, maxFileBytes},
		{unix.RLIMIT_NOFILE, childMaxOpenFiles},
		{unix.RLIMIT_CORE, 0},
	}
	if maxProcs > 0 {
		limits = append(limits, struct {
			res int
			val uint64
		}{unix.RLIMIT_NPROC, maxProcs})
	}
	for _, l := range limits {
		if err := unix.Setrlimit(l.res, &unix.Rlimit{Cur: l.val, Max: l.val}); err != nil {
			return fmt.Errorf("setrlimit %d: %w", l.res, err)
		}
	}
	// Make the job the first thing the OOM killer takes, never the dispatcher.
	if err := os.WriteFile("/proc/self/oom_score_adj", []byte(childOOMScoreAdj), 0); err != nil {
		return fmt.Errorf("oom_score_adj: %w", err)
	}
	return nil
}
