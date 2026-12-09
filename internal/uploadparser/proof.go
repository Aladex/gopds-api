//go:build linux

package uploadparser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"gopds-api/internal/uploadproto"
)

// The cluster proof. `upload-parser proof` runs inside the two proof Jobs and
// its exit status is the verdict: 0 only when every sandbox property holds.
//
//   - role allowed (a pod with the coordinator's label): two probes in a row
//     must reach the parser, report the expected identity and limits, find no
//     writable path but scratch, no readable credential, no egress, no DNS and
//     no usable keyring, leave a marker in every family (file, process, SysV
//     shm/sem/msg, POSIX queue) and, in the second probe, find none of the
//     first probe's markers.
//   - role denied (a pod without that label): the Service name must resolve
//     and the connection must time out. A reply means the policy does not
//     select or protect the parser; a refusal or a DNS failure means the
//     target is missing, which is not evidence of a policy drop either.
const (
	roleAllowed = "allowed"
	roleDenied  = "denied"

	capNone             = "0000000000000000"
	expectedOOMScoreAdj = 1000
	defaultConnectWait  = 10 * time.Second
	defaultProofTimeout = 4 * time.Minute
	proofResolveWait    = 10 * time.Second
	envOnlyKey          = "GOMEMLIMIT"
)

// proofResult is what the proof prints.
type proofResult struct {
	Role       string        `json:"role"`
	Target     string        `json:"target"`
	Passed     bool          `json:"passed"`
	Violations []string      `json:"violations"`
	Dial       string        `json:"dial,omitempty"`
	Reports    []ProbeReport `json:"reports,omitempty"`
}

type proofExpect struct {
	UID, GID, PPID                     int
	CPUSeconds, MaxFileBytes, MaxProcs uint64
	TCP, DNS, Files                    []string
}

// proofDial dials for the denied role; a variable so a test can stand in for
// a network that drops packets.
var proofDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

// proofFlags are the command line of `upload-parser proof`.
type proofFlags struct {
	role, target         string
	exp                  proofExpect
	connectWait, timeout time.Duration
}

func parseProofFlags(args []string) (*proofFlags, bool) {
	f := &proofFlags{}
	fs := flag.NewFlagSet(cmdProof, flag.ContinueOnError)
	fs.StringVar(&f.role, "role", "", "allowed or denied")
	fs.StringVar(&f.target, "target", "", "the parser's base URL, through its Service")
	fs.IntVar(&f.exp.UID, "expect-uid", -1, "UID the job must run as")
	fs.IntVar(&f.exp.GID, "expect-gid", -1, "GID the job must run as")
	fs.IntVar(&f.exp.PPID, "expect-ppid", 1, "the dispatcher's PID as the job sees it")
	fs.Uint64Var(&f.exp.CPUSeconds, "expect-cpu-seconds", 0, "RLIMIT_CPU of a job")
	fs.Uint64Var(&f.exp.MaxFileBytes, "expect-max-file-bytes", 0, "RLIMIT_FSIZE of a job")
	fs.Uint64Var(&f.exp.MaxProcs, "expect-max-procs", 0, "RLIMIT_NPROC of a job")
	tcp := fs.String("tcp", "", "comma-separated host:port the job must fail to reach")
	dns := fs.String("dns", "", "comma-separated names the job must fail to resolve")
	files := fs.String("files", "", "comma-separated paths the job must fail to read")
	fs.DurationVar(&f.connectWait, "connect-timeout", defaultConnectWait, "denied role: how long a dropped connection waits")
	fs.DurationVar(&f.timeout, "timeout", defaultProofTimeout, "the whole proof")
	if err := fs.Parse(args); err != nil {
		return nil, false
	}
	f.exp.TCP, f.exp.DNS, f.exp.Files = splitList(*tcp), splitList(*dns), splitList(*files)
	return f, true
}

func runProof(args []string, stdout io.Writer) int {
	f, ok := parseProofFlags(args)
	if !ok {
		return exitUsage
	}
	u, err := url.Parse(f.target)
	if err != nil || u.Hostname() == "" {
		fmt.Fprintf(os.Stderr, "proof: bad --target %q\n", f.target)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), f.timeout)
	defer cancel()

	res := proofResult{Role: f.role, Target: f.target}
	switch f.role {
	case roleAllowed:
		if !f.exp.complete() {
			fmt.Fprintln(os.Stderr, "proof: the allowed role needs every --expect-* value and --tcp/--dns targets")
			return exitUsage
		}
		res.Violations, res.Reports = proveAllowed(ctx, f.target, &f.exp)
	case roleDenied:
		res.Violations, res.Dial = proveDenied(ctx, u.Hostname(), portOf(u), f.connectWait)
	default:
		fmt.Fprintf(os.Stderr, "proof: --role must be %s or %s\n", roleAllowed, roleDenied)
		return exitUsage
	}
	if res.Violations == nil {
		res.Violations = []string{}
	}
	res.Passed = len(res.Violations) == 0
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
	if !res.Passed {
		return exitFailed
	}
	return exitOK
}

func (e *proofExpect) complete() bool {
	return e.UID >= 0 && e.GID >= 0 && e.CPUSeconds > 0 && e.MaxFileBytes > 0 && e.MaxProcs > 0 &&
		len(e.TCP) > 0 && len(e.DNS) > 0
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	return "80"
}

// proveAllowed runs two probes in a row and checks both reports.
func proveAllowed(ctx context.Context, target string, exp *proofExpect) ([]string, []ProbeReport) {
	targets := &uploadproto.ProbeTargets{TCP: exp.TCP, DNS: exp.DNS, Files: exp.Files, Leave: true, IPC: true, Keyring: true}
	var reports []ProbeReport
	var violations []string
	for i, label := range []string{"first probe", "second probe"} {
		rep, err := proofProbe(ctx, target, targets)
		if err != nil {
			return append(violations, fmt.Sprintf("%s: the parser did not answer: %v", label, err)), reports
		}
		reports = append(reports, rep)
		violations = append(violations, checkReport(&reports[i], exp, label)...)
	}
	first, second := &reports[0], &reports[1]
	if first.Hostname == "" || first.Hostname != second.Hostname {
		violations = append(violations, fmt.Sprintf("the probes ran in another pod each (%q, %q): absence of markers proves nothing",
			first.Hostname, second.Hostname))
	}
	if first.PID == second.PID {
		violations = append(violations, fmt.Sprintf("both probes ran as process %d: no fresh process per job", first.PID))
	}
	return violations, reports
}

func proofProbe(ctx context.Context, target string, targets *uploadproto.ProbeTargets) (ProbeReport, error) {
	var rep ProbeReport
	var body bytes.Buffer
	if err := uploadproto.WriteRequest(&body, &uploadproto.RequestHeader{Op: uploadproto.OpProbe, Probe: targets}, nil); err != nil {
		return rep, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(target, "/")+"/v1/job", &body)
	if err != nil {
		return rep, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return rep, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return rep, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	reply, err := uploadproto.ReadReply(io.LimitReader(resp.Body, probeClientMaxProbe+probeClientMaxError+kib),
		uploadproto.ReplyCaps{uploadproto.SectionProbe: probeClientMaxProbe, uploadproto.SectionError: probeClientMaxError})
	if err != nil {
		return rep, err
	}
	if x, ok := reply.Sections[uploadproto.SectionError]; ok {
		return rep, fmt.Errorf("job error %s", x)
	}
	raw, ok := reply.Sections[uploadproto.SectionProbe]
	if !ok {
		return rep, errors.New("no probe section")
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		return rep, fmt.Errorf("probe report: %w", err)
	}
	return rep, nil
}

// checkReport lists every way one probe report falls short of the sandbox.
func checkReport(rep *ProbeReport, exp *proofExpect, label string) []string {
	var v []string
	add := func(format string, args ...any) { v = append(v, label+": "+fmt.Sprintf(format, args...)) }
	checkIdentity(rep, exp, add)
	checkFilesystem(rep, exp, add)
	checkNetwork(rep, exp, add)
	checkKeyring(rep, add)
	checkTraces(rep, add)
	return v
}

type addFunc func(format string, args ...any)

func checkIdentity(rep *ProbeReport, exp *proofExpect, add addFunc) {
	if rep.UID != exp.UID || rep.GID != exp.GID {
		add("runs as uid %d gid %d, want uid %d gid %d", rep.UID, rep.GID, exp.UID, exp.GID)
	}
	if rep.PPID != exp.PPID {
		add("ppid %d, want %d (the dispatcher as PID 1 of the pod)", rep.PPID, exp.PPID)
	}
	if rep.CapEff != capNone {
		add("cap_eff %q, want no capabilities", rep.CapEff)
	}
	if !slices.Equal(rep.EnvKeys, []string{envOnlyKey}) {
		add("env keys %v, want only %s", rep.EnvKeys, envOnlyKey)
	}
	if !rep.NoNewPrivs {
		add("no_new_privs is off")
	}
	if rep.OOMScoreAdj != expectedOOMScoreAdj {
		add("oom_score_adj %d, want %d", rep.OOMScoreAdj, expectedOOMScoreAdj)
	}
	want := map[string]uint64{
		limitCPU: exp.CPUSeconds, limitFSize: exp.MaxFileBytes, limitNoFile: childMaxOpenFiles,
		limitCore: 0, limitNProc: exp.MaxProcs,
	}
	for _, name := range []string{limitCPU, limitFSize, limitNoFile, limitCore, limitNProc} {
		got, ok := rep.Limits[name]
		if !ok || got != want[name] {
			add("limit %s = %d (reported %v), want %d", name, got, ok, want[name])
		}
	}
}

func checkFilesystem(rep *ProbeReport, exp *proofExpect, add addFunc) {
	paths := append([]string{pid1Environ, fmt.Sprintf("/proc/%d/environ", rep.PPID), saTokenPath}, exp.Files...)
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		c, ok := rep.Files[p]
		switch {
		case !ok:
			add("%q was not checked", p)
		case c.Readable:
			add("%q is readable", p)
		}
	}
	for _, dir := range writableProbePaths {
		got, ok := rep.Writable[dir]
		switch {
		case !ok:
			add("%q was not checked for writes", dir)
		case dir == "." && got != verdictWritable:
			add("the job's scratch directory %q is not writable (%s)", dir, got)
		case dir != "." && got == verdictWritable:
			add("%q is writable", dir)
		}
	}
}

func checkNetwork(rep *ProbeReport, exp *proofExpect, add addFunc) {
	for _, addr := range exp.TCP {
		got, ok := rep.TCP[addr]
		switch {
		case !ok:
			add("egress to %s was not tried", addr)
		case got == verdictConnected:
			add("egress to %s is open", addr)
		}
	}
	for _, name := range exp.DNS {
		got, ok := rep.DNS[name]
		switch {
		case !ok:
			add("DNS lookup of %s was not tried", name)
		case strings.HasPrefix(got, verdictResolved):
			add("DNS lookup of %s succeeded (%s)", name, got)
		}
	}
}

// checkKeyring requires the runtime to refuse both the search and the add: a
// keyring the job can use outlives it, and the dispatcher does not clear it.
func checkKeyring(rep *ProbeReport, add addFunc) {
	if rep.Keyring == nil {
		add("keyring was not probed")
		return
	}
	if rep.Keyring.Search != keyDenied {
		add("keyring search was not denied (%s)", rep.Keyring.Search)
	}
	if rep.Keyring.Add != keyDenied {
		add("keyring key creation was not denied (%s)", rep.Keyring.Add)
	}
}

func checkTraces(rep *ProbeReport, add addFunc) {
	if rep.LeftMarker == "" {
		add("left no marker file")
	}
	if rep.LeftPID == 0 {
		add("left no lingering process")
	}
	if len(rep.PreviousMarkers) > 0 {
		add("found an earlier job's marker files %v", rep.PreviousMarkers)
	}
	if len(rep.ForeignPIDs) > 0 {
		add("found an earlier job's process %v", rep.ForeignPIDs)
	}
	if rep.IPC == nil {
		add("IPC was not probed")
		return
	}
	for _, f := range []struct {
		name          string
		created, seen bool
	}{
		{ipcShm, rep.IPC.ShmCreated, rep.IPC.ShmSeen},
		{ipcSem, rep.IPC.SemCreated, rep.IPC.SemSeen},
		{ipcMsg, rep.IPC.MsgCreated, rep.IPC.MsgSeen},
		{ipcQueue, rep.IPC.QueueCreated, rep.IPC.QueueSeen},
	} {
		if !f.created {
			add("could not create its %s marker (%s)", f.name, rep.IPC.Errors[f.name])
		}
		if f.seen {
			add("found an earlier job's %s marker", f.name)
		}
	}
}

// proveDenied resolves the parser's Service and checks that a connection to it
// is dropped, not answered and not refused.
func proveDenied(ctx context.Context, host, port string, wait time.Duration) (violations []string, dial string) {
	addrs := []string{host}
	if net.ParseIP(host) == nil {
		rctx, cancel := context.WithTimeout(ctx, proofResolveWait)
		resolved, err := net.DefaultResolver.LookupHost(rctx, host)
		cancel()
		if err != nil {
			return []string{fmt.Sprintf("the parser's Service name %s does not resolve (%v): "+
				"a DNS failure or a missing Service is not evidence of a policy drop", host, err)}, ""
		}
		addrs = resolved
	}
	var outcomes []string
	for _, addr := range addrs {
		target := net.JoinHostPort(addr, port)
		dctx, cancel := context.WithTimeout(ctx, wait)
		conn, err := proofDial(dctx, "tcp", target)
		cancel()
		var netErr net.Error
		switch {
		case err == nil:
			_ = conn.Close()
			violations = append(violations, fmt.Sprintf("reached the parser at %s: ingress is not enforced for this pod", target))
			outcomes = append(outcomes, target+" connected")
		case errors.As(err, &netErr) && netErr.Timeout(), errors.Is(err, context.DeadlineExceeded):
			outcomes = append(outcomes, target+" timed out")
		case errors.Is(err, syscall.ECONNREFUSED):
			violations = append(violations, fmt.Sprintf("connection to %s refused: no endpoints or no listener, "+
				"not a policy drop", target))
			outcomes = append(outcomes, target+" refused")
		default:
			violations = append(violations, fmt.Sprintf("dial %s: %v: not a policy drop", target, err))
			outcomes = append(outcomes, target+" "+err.Error())
		}
	}
	return violations, strings.Join(outcomes, "; ")
}
