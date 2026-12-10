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
//     With --control-for it also runs the positive control: it checks the
//     parser's /healthz through the same Service URL every --control-every
//     for that long and records when each check passed and which parser
//     instance (pod and process) answered.
//   - role denied (a pod without that label): the Service name must resolve
//     and the connection must not get through. A reply means the policy does
//     not select or protect the parser; a DNS failure means the target is
//     missing. A timeout is a drop. A refusal is what kube-router's reject
//     and a dead parser both look like, so with --refused-is-policy it is
//     recorded, with when it was observed, and exits 3: only the verdict can
//     take it as the policy's.
//   - role verdict (run by hand over the two Jobs' logs): the one verdict of
//     the pair. It passes only when the allowed proof passed, the denied
//     observation shows no violation, both name the same target, and an
//     allowed control of that target succeeded within --control-window
//     before the denied observation and again within it after, every control
//     between those two succeeded, and all of them reached one parser
//     instance, the pod the probes ran in, not restarted.
const (
	roleAllowed = "allowed"
	roleDenied  = "denied"
	roleVerdict = "verdict"

	observedRefused = "refused"
	observedDropped = "dropped"

	parserInstanceHeader = "X-Parser-Instance"

	capNone             = "0000000000000000"
	expectedOOMScoreAdj = 1000
	defaultConnectWait  = 10 * time.Second
	defaultProofTimeout = 4 * time.Minute
	proofResolveWait    = 10 * time.Second
	envOnlyKey          = "GOMEMLIMIT"
	connectRetryEvery   = 500 * time.Millisecond

	defaultControlEvery  = 2 * time.Second
	defaultControlWindow = 30 * time.Second
	controlTimeout       = 5 * time.Second
	maxProofLogBytes     = 1 << 20
)

// proofResult is what the proof prints.
type proofResult struct {
	Role       string        `json:"role"`
	Target     string        `json:"target"`
	Passed     bool          `json:"passed"`
	Violations []string      `json:"violations"`
	Dial       string        `json:"dial,omitempty"`
	Reports    []ProbeReport `json:"reports,omitempty"`
	// Controls are the allowed side's positive-control checks.
	Controls []proofControl `json:"controls,omitempty"`
	// Observation is what the denied side's dials met (refused, dropped);
	// ObservedFrom and ObservedUntil bracket them.
	Observation     string     `json:"observation,omitempty"`
	ObservedFrom    *time.Time `json:"observed_from,omitempty"`
	ObservedUntil   *time.Time `json:"observed_until,omitempty"`
	AwaitingControl bool       `json:"awaiting_control,omitempty"`
}

// proofControl is one check of the positive control.
type proofControl struct {
	At       time.Time `json:"at"`
	OK       bool      `json:"ok"`
	Instance string    `json:"instance,omitempty"`
	Error    string    `json:"error,omitempty"`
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
	// connectRetry (allowed role) bounds how long a refused first connection
	// is retried; settle (denied role) is the wait before the one dial;
	// refusedIsPolicy (denied role) takes a refusal as the policy's verdict.
	// All three exist because kube-router rejects rather than drops, and
	// refuses a new pod until its policy covers it.
	connectRetry, settle time.Duration
	refusedIsPolicy      bool
	// controlFor and controlEvery (allowed role) run the positive control;
	// allowedLog, deniedLog and controlWindow are the verdict's inputs.
	controlFor, controlEvery, controlWindow time.Duration
	allowedLog, deniedLog                   string
}

func parseProofFlags(args []string) (*proofFlags, bool) {
	f := &proofFlags{}
	fs := flag.NewFlagSet(cmdProof, flag.ContinueOnError)
	fs.StringVar(&f.role, "role", "", "allowed, denied or verdict")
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
	fs.DurationVar(&f.connectRetry, "connect-retry", 0, "allowed role: retry a refused first connection for this long")
	fs.DurationVar(&f.settle, "settle", 0, "denied role: wait this long before dialing")
	fs.BoolVar(&f.refusedIsPolicy, "refused-is-policy", false,
		"denied role: record a refused connection for the verdict instead of failing on it")
	fs.DurationVar(&f.controlFor, "control-for", 0, "allowed role: run the positive control this long")
	fs.DurationVar(&f.controlEvery, "control-every", defaultControlEvery, "allowed role: the positive control's interval")
	fs.DurationVar(&f.controlWindow, "control-window", defaultControlWindow,
		"verdict role: how close a control must be before and after the denied observation")
	fs.StringVar(&f.allowedLog, "allowed", "", "verdict role: the allowed Job's log")
	fs.StringVar(&f.deniedLog, "denied", "", "verdict role: the denied Job's log")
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
	if f.role == roleVerdict {
		if f.allowedLog == "" || f.deniedLog == "" || f.controlWindow <= 0 {
			fmt.Fprintln(os.Stderr, "proof: the verdict needs --allowed, --denied and a positive --control-window")
			return exitUsage
		}
		verdict := proveVerdict(f)
		return printProof(stdout, &verdict, exitFailed)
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
		controls := startControls(ctx, f.target, f.controlFor, f.controlEvery)
		res.Violations, res.Reports = proveAllowed(ctx, f.target, &f.exp, f.connectRetry)
		res.Controls = controls()
		if f.controlFor > 0 && !anyControlPassed(res.Controls) {
			res.Violations = append(res.Violations, "the positive control never reached the parser")
		}
	case roleDenied:
		obs := proveDenied(ctx, u.Hostname(), portOf(u), f)
		res.Violations, res.Dial, res.Observation = obs.violations, obs.dial, obs.observation
		res.ObservedFrom, res.ObservedUntil = obs.from, obs.until
		if len(res.Violations) == 0 && obs.observation == observedRefused {
			res.AwaitingControl = true
			return printProof(stdout, &res, exitAwaitingControl)
		}
	default:
		fmt.Fprintf(os.Stderr, "proof: --role must be %s, %s or %s\n", roleAllowed, roleDenied, roleVerdict)
		return exitUsage
	}
	return printProof(stdout, &res, exitFailed)
}

// printProof prints res and returns its exit status: 0 when it passed,
// otherwise failed. A refusal awaiting its control never passes.
func printProof(stdout io.Writer, res *proofResult, failed int) int {
	if res.Violations == nil {
		res.Violations = []string{}
	}
	res.Passed = len(res.Violations) == 0 && !res.AwaitingControl
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
	if !res.Passed {
		return failed
	}
	return exitOK
}

// startControls runs the positive control in the background, from now for
// controlFor; the function it returns waits for it and gives its checks.
func startControls(ctx context.Context, target string, controlFor, every time.Duration) func() []proofControl {
	if controlFor <= 0 || every <= 0 {
		return func() []proofControl { return nil }
	}
	done := make(chan []proofControl, 1)
	go func() {
		var checks []proofControl
		for until := time.Now().Add(controlFor); time.Now().Before(until); {
			checks = append(checks, controlCheck(ctx, target))
			if !sleepCtx(ctx, min(every, time.Until(until))) {
				break
			}
		}
		done <- checks
	}()
	return func() []proofControl { return <-done }
}

// controlCheck asks the parser's /healthz through target: it passes on 200
// with the parser's instance named.
func controlCheck(ctx context.Context, target string) proofControl {
	c := proofControl{At: time.Now()}
	cctx, cancel := context.WithTimeout(ctx, controlTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, strings.TrimRight(target, "/")+"/healthz", http.NoBody)
	if err != nil {
		c.Error = err.Error()
		return c
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.Error = err.Error()
		return c
	}
	_ = resp.Body.Close()
	c.Instance = resp.Header.Get(parserInstanceHeader)
	switch {
	case resp.StatusCode != http.StatusOK:
		c.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	case c.Instance == "":
		c.Error = "no parser instance in the reply"
	default:
		c.OK = true
	}
	return c
}

func anyControlPassed(checks []proofControl) bool {
	return slices.ContainsFunc(checks, func(c proofControl) bool { return c.OK })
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

// proveAllowed runs two probes in a row and checks both reports. A refused
// first connection is retried for up to connectRetry: a refusal means no
// request reached the parser, so a retry cannot run a job twice.
func proveAllowed(ctx context.Context, target string, exp *proofExpect, connectRetry time.Duration) ([]string, []ProbeReport) {
	targets := &uploadproto.ProbeTargets{TCP: exp.TCP, DNS: exp.DNS, Files: exp.Files, Leave: true, IPC: true, Keyring: true}
	var reports []ProbeReport
	var violations []string
	for i, label := range []string{"first probe", "second probe"} {
		rep, err := proofProbe(ctx, target, targets)
		for retryUntil := time.Now().Add(connectRetry); i == 0 && errors.Is(err, syscall.ECONNREFUSED) && time.Now().Before(retryUntil); {
			if !sleepCtx(ctx, min(connectRetryEvery, time.Until(retryUntil))) {
				break
			}
			rep, err = proofProbe(ctx, target, targets)
		}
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
	if rep.Scratch != tmpScratchRoot && slices.Contains(writableProbePaths, rep.Scratch) {
		add("scratch root %q is not allowed", rep.Scratch)
	}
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
		case (dir == "." || dir == rep.Scratch) && got != verdictWritable:
			add("the job's scratch directory %q is not writable (%s)", dir, got)
		case dir != "." && dir != rep.Scratch && got == verdictWritable:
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

// sleepCtx waits d or until ctx ends; it reports whether the full wait passed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// deniedObservation is what the denied side saw, and when.
type deniedObservation struct {
	violations        []string
	dial, observation string
	from, until       *time.Time
}

// proveDenied resolves the parser's Service and dials it: a reply or an
// unresolvable name fails; a timeout is a drop; a refusal fails unless
// f.refusedIsPolicy, when it is recorded for the verdict. The dials are
// bracketed by the instants the verdict holds the controls against.
func proveDenied(ctx context.Context, host, port string, f *proofFlags) deniedObservation {
	if !sleepCtx(ctx, f.settle) {
		return deniedObservation{violations: []string{"the proof ran out of time while settling"}}
	}
	from := time.Now()
	obs := deniedObservation{from: &from}
	addrs := []string{host}
	if net.ParseIP(host) == nil {
		rctx, cancel := context.WithTimeout(ctx, proofResolveWait)
		resolved, err := net.DefaultResolver.LookupHost(rctx, host)
		cancel()
		if err != nil {
			obs.violations = []string{fmt.Sprintf("the parser's Service name %s does not resolve (%v): "+
				"a DNS failure or a missing Service is not evidence of a policy drop", host, err)}
			return obs
		}
		addrs = resolved
	}
	var outcomes []string
	refused := false
	for _, addr := range addrs {
		d := dialDenied(ctx, net.JoinHostPort(addr, port), f)
		if d.violation != "" {
			obs.violations = append(obs.violations, d.violation)
		}
		outcomes = append(outcomes, d.outcome)
		refused = refused || d.refused
	}
	until := time.Now()
	obs.until = &until
	obs.dial = strings.Join(outcomes, "; ")
	if len(obs.violations) == 0 {
		obs.observation = observedDropped
		if refused {
			obs.observation = observedRefused
		}
	}
	return obs
}

// deniedDial is one dial of the denied side: what it met, and the violation
// it is, if any.
type deniedDial struct {
	violation, outcome string
	refused            bool
}

// dialDenied dials target once: a timeout is a drop; a refusal is recorded
// for the verdict when f.refusedIsPolicy, otherwise it fails like a reply or
// any other error.
func dialDenied(ctx context.Context, target string, f *proofFlags) deniedDial {
	dctx, cancel := context.WithTimeout(ctx, f.connectWait)
	conn, err := proofDial(dctx, "tcp", target)
	cancel()
	var netErr net.Error
	switch {
	case err == nil:
		_ = conn.Close()
		return deniedDial{violation: fmt.Sprintf("reached the parser at %s: ingress is not enforced for this pod", target),
			outcome: target + " connected"}
	case errors.As(err, &netErr) && netErr.Timeout(), errors.Is(err, context.DeadlineExceeded):
		return deniedDial{outcome: target + " timed out"}
	case errors.Is(err, syscall.ECONNREFUSED) && f.refusedIsPolicy:
		return deniedDial{outcome: target + " refused (the policy's reject only if the verdict finds a live control)",
			refused: true}
	case errors.Is(err, syscall.ECONNREFUSED):
		return deniedDial{violation: fmt.Sprintf("connection to %s refused: no endpoints or no listener, "+
			"not a policy drop", target), outcome: target + " refused"}
	default:
		return deniedDial{violation: fmt.Sprintf("dial %s: %v: not a policy drop", target, err),
			outcome: target + " " + err.Error()}
	}
}

// proveVerdict is the pair's one verdict, over the two Jobs' logs.
func proveVerdict(f *proofFlags) proofResult {
	res := proofResult{Role: roleVerdict}
	allowed, aErr := readProofLog(f.allowedLog)
	denied, dErr := readProofLog(f.deniedLog)
	if err := errors.Join(aErr, dErr); err != nil {
		res.Violations = []string{err.Error()}
		return res
	}
	res.Target = denied.Target
	add := func(format string, args ...any) {
		res.Violations = append(res.Violations, fmt.Sprintf(format, args...))
	}
	if allowed.Role != roleAllowed || denied.Role != roleDenied {
		add("the logs' roles are %q and %q, want %s and %s", allowed.Role, denied.Role, roleAllowed, roleDenied)
		return res
	}
	if !allowed.Passed {
		add("the allowed proof did not pass: %v", allowed.Violations)
	}
	if len(denied.Violations) > 0 || (denied.Observation != observedRefused && denied.Observation != observedDropped) {
		add("the denied proof did not hold (%q): %v", denied.Observation, denied.Violations)
	}
	if allowed.Target != denied.Target {
		add("the allowed proof checked target %q, the denied one %q", allowed.Target, denied.Target)
	}
	if denied.ObservedFrom == nil || denied.ObservedUntil == nil {
		add("the denied proof has no observation window")
		return res
	}
	res.Violations = append(res.Violations, checkBracket(&allowed, *denied.ObservedFrom, *denied.ObservedUntil, f.controlWindow)...)
	return res
}

func readProofLog(path string) (proofResult, error) {
	var res proofResult
	file, err := os.Open(path) // #nosec G304 -- a log path the operator passes
	if err != nil {
		return res, fmt.Errorf("reading %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	if err := json.NewDecoder(io.LimitReader(file, maxProofLogBytes)).Decode(&res); err != nil {
		return res, fmt.Errorf("%s is not a proof result: %w", path, err)
	}
	return res, nil
}

// checkBracket holds the allowed side's controls against the denied
// observation [from, until]: a passed control no more than window before it
// and one no more than window after it, nothing failed in between, one
// parser instance throughout, in the pod the probes ran in.
func checkBracket(allowed *proofResult, from, until time.Time, window time.Duration) []string {
	var v []string
	before, after := bracketControls(allowed.Controls, from, until)
	if before < 0 || from.Sub(allowed.Controls[before].At) > window {
		v = append(v, fmt.Sprintf("no successful control before the denied observation within %v", window))
	}
	if after < 0 || allowed.Controls[after].At.Sub(until) > window {
		v = append(v, fmt.Sprintf("no successful control after the denied observation within %v", window))
	}
	if len(v) > 0 {
		return v
	}
	instance := allowed.Controls[before].Instance
	v = checkBetween(allowed.Controls[before:after+1], instance)
	host, _, _ := strings.Cut(instance, "/")
	probed := ""
	if len(allowed.Reports) > 0 {
		probed = allowed.Reports[0].Hostname
	}
	if probed == "" || probed != host {
		v = append(v, fmt.Sprintf("the controls reached %q, the probes ran in %q", host, probed))
	}
	return v
}

// bracketControls is the last passed control at or before from and the
// first at or after until, or -1.
func bracketControls(controls []proofControl, from, until time.Time) (before, after int) {
	before, after = -1, -1
	for i, c := range controls {
		if c.OK && !c.At.After(from) {
			before = i
		}
		if c.OK && !c.At.Before(until) && after < 0 {
			after = i
		}
	}
	return before, after
}

// checkBetween requires every control of the bracket to have passed against
// one parser instance.
func checkBetween(controls []proofControl, instance string) []string {
	var v []string
	for _, c := range controls {
		switch {
		case !c.OK:
			v = append(v, fmt.Sprintf("the control at %s failed (%s), between the controls around the denied observation",
				c.At.Format(time.RFC3339Nano), c.Error))
		case c.Instance != instance:
			v = append(v, fmt.Sprintf("the parser instance changed from %q to %q around the denied observation: "+
				"restarted or another pod", instance, c.Instance))
		}
	}
	return v
}
