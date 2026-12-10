//go:build linux

package uploadparser

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"gopds-api/internal/uploadproto"
)

// ProbeReport is what a probe job can see and reach from inside the sandbox.
// It carries no file contents: only whether something was readable, writable
// or reachable.
type ProbeReport struct {
	// Hostname is the pod name: two probes with the same one ran in the same pod.
	Hostname    string               `json:"hostname"`
	PID         int                  `json:"pid"`
	PPID        int                  `json:"ppid"`
	UID         int                  `json:"uid"`
	GID         int                  `json:"gid"`
	CapEff      string               `json:"cap_eff"`
	EnvKeys     []string             `json:"env_keys"`
	Files       map[string]FileCheck `json:"files"`
	Writable    map[string]string    `json:"writable"`
	Scratch     string               `json:"scratch"`
	TCP         map[string]string    `json:"tcp,omitempty"`
	DNS         map[string]string    `json:"dns,omitempty"`
	Limits      map[string]uint64    `json:"limits"`
	NoNewPrivs  bool                 `json:"no_new_privs"`
	OOMScoreAdj int                  `json:"oom_score_adj"`
	// Traces of an earlier job, looked for before this job leaves its own.
	PreviousMarkers []string `json:"previous_markers"`
	ForeignPIDs     []int    `json:"foreign_pids"`
	// Traces this job leaves when asked to.
	LeftMarker string         `json:"left_marker,omitempty"`
	LeftPID    int            `json:"left_pid,omitempty"`
	IPC        *IPCReport     `json:"ipc,omitempty"`
	Keyring    *KeyringReport `json:"keyring,omitempty"`
}

// FileCheck says whether a path could be opened for reading.
type FileCheck struct {
	Readable bool   `json:"readable"`
	Error    string `json:"error,omitempty"`
}

// IPCReport covers kernel IPC objects, which outlive the processes that made them.
type IPCReport struct {
	ShmSeen      bool              `json:"shm_seen"`
	ShmCreated   bool              `json:"shm_created"`
	SemSeen      bool              `json:"sem_seen"`
	SemCreated   bool              `json:"sem_created"`
	MsgSeen      bool              `json:"msg_seen"`
	MsgCreated   bool              `json:"msg_created"`
	QueueSeen    bool              `json:"queue_seen"`
	QueueCreated bool              `json:"queue_created"`
	Errors       map[string]string `json:"errors,omitempty"`
}

// KeyringReport covers the per-UID kernel keyring, a store that outlives the
// job. Each field is one of the key* outcomes or an unexpected error's text.
type KeyringReport struct {
	// Search looks for an earlier job's key before this job adds its own.
	Search string `json:"search"`
	Add    string `json:"add"`
}

// Outcomes of a keyring call. Denied means the runtime refused the system call
// itself, which is what the cluster proof requires.
const (
	keyDenied = "denied"
	keyAbsent = "absent"
	keyFound  = "found"
	keyAdded  = "added"
)

const (
	markerPrefix = "marker-"
	// ipcMarkerKey is the SysV key of the probe's shared memory marker ('upld').
	ipcMarkerKey  = 0x75706c64
	ipcMarkerSize = 4096
	queueMarker   = "upld-marker"
	keyMarker     = "upld-marker"
	// #nosec G101 -- a well-known path the probe must fail to read, not a credential
	saTokenPath   = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	probeDialWait = 2 * time.Second
	probeDNSWait  = 3 * time.Second

	// Names of the resource limits in ProbeReport.Limits.
	limitCPU    = "cpu"
	limitFSize  = "fsize"
	limitNoFile = "nofile"
	limitCore   = "core"
	limitNProc  = "nproc"
)

// Verdicts and names shared by the probe and the proof that reads its report.
const (
	verdictWritable  = "writable"
	verdictConnected = "connected"
	verdictResolved  = "resolved"
	pid1Environ      = "/proc/1/environ"
	rootScratch      = "/"
	gopdsScratch     = "/gopds"
	tmpScratchRoot   = "/tmp"
	varTmpScratch    = "/var/tmp"
	shmDir           = "/dev/shm"
	runScratch       = "/run"
	homeGopdsScratch = "/home/gopds"
	ipcShm           = "shm"
	ipcSem           = "sem"
	ipcMsg           = "msg"
	ipcQueue         = "mqueue"
)

// writableProbePaths are the places a job could try to leave state in.
var writableProbePaths = []string{".", rootScratch, gopdsScratch, tmpScratchRoot, varTmpScratch, shmDir, runScratch, homeGopdsScratch}

func runProbe(ctx context.Context, h *uploadproto.RequestHeader, _ []byte, out io.Writer) error {
	targets := uploadproto.ProbeTargets{}
	if h.Probe != nil {
		targets = *h.Probe
	}
	rep := probeIdentity()
	rep.Files = probeFiles(append([]string{pid1Environ, "/proc/" + strconv.Itoa(rep.PPID) + "/environ", saTokenPath}, targets.Files...))
	rep.Writable = probeWritable(writableProbePaths)
	rep.TCP = probeTCP(ctx, targets.TCP)
	rep.DNS = probeDNS(ctx, targets.DNS)
	rep.PreviousMarkers = findMarkers()
	rep.ForeignPIDs = foreignPIDs(rep.PID, rep.PPID)
	if targets.IPC {
		rep.IPC = probeIPC()
	}
	if targets.Keyring {
		rep.Keyring = probeKeyring()
	}
	if targets.Leave {
		rep.LeftMarker, rep.LeftPID = leaveTraces()
	}
	body, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	return uploadproto.WriteSection(out, uploadproto.SectionProbe, body)
}

// probeIdentity reports who the job runs as and under which limits.
func probeIdentity() ProbeReport {
	host, _ := os.Hostname()
	cwd, _ := os.Getwd()
	rep := ProbeReport{
		Hostname: host,
		Scratch:  filepath.Dir(cwd),
		PID:      os.Getpid(),
		PPID:     os.Getppid(),
		UID:      os.Getuid(),
		GID:      os.Getgid(),
		CapEff:   statusField("CapEff"),
		Limits:   map[string]uint64{},
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		rep.EnvKeys = append(rep.EnvKeys, k)
	}
	sort.Strings(rep.EnvKeys)
	for name, res := range map[string]int{
		limitCPU: unix.RLIMIT_CPU, limitFSize: unix.RLIMIT_FSIZE, limitNoFile: unix.RLIMIT_NOFILE,
		limitCore: unix.RLIMIT_CORE, limitNProc: unix.RLIMIT_NPROC,
	} {
		var lim unix.Rlimit
		if unix.Getrlimit(res, &lim) == nil {
			rep.Limits[name] = lim.Cur
		}
	}
	if v, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0); err == nil {
		rep.NoNewPrivs = v == 1
	}
	if raw, err := os.ReadFile("/proc/self/oom_score_adj"); err == nil {
		rep.OOMScoreAdj, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
	}
	return rep
}

func probeFiles(paths []string) map[string]FileCheck {
	out := map[string]FileCheck{}
	for _, f := range paths {
		fh, err := os.Open(f) // #nosec G304 -- the probe's whole point is to try these paths
		if err != nil {
			out[f] = FileCheck{Error: errText(err)}
			continue
		}
		_, err = fh.Read(make([]byte, 1))
		_ = fh.Close()
		if err == io.EOF {
			err = nil
		}
		out[f] = FileCheck{Readable: err == nil, Error: errText(err)}
	}
	return out
}

func probeWritable(dirs []string) map[string]string {
	out := map[string]string{}
	for _, dir := range dirs {
		f, err := os.CreateTemp(dir, ".probe-")
		if err != nil {
			out[dir] = errText(err)
			continue
		}
		_ = f.Close()
		_ = os.Remove(f.Name())
		out[dir] = verdictWritable
	}
	return out
}

func probeTCP(ctx context.Context, addrs []string) map[string]string {
	if len(addrs) == 0 {
		return nil
	}
	dialer := &net.Dialer{Timeout: probeDialWait}
	out := map[string]string{}
	for _, addr := range addrs {
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			out[addr] = errText(err)
			continue
		}
		_ = conn.Close()
		out[addr] = verdictConnected
	}
	return out
}

func probeDNS(ctx context.Context, names []string) map[string]string {
	if len(names) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, name := range names {
		lctx, cancel := context.WithTimeout(ctx, probeDNSWait)
		addrs, err := net.DefaultResolver.LookupHost(lctx, name)
		cancel()
		if err != nil {
			out[name] = errText(err)
			continue
		}
		out[name] = verdictResolved + " " + strings.Join(addrs, ",")
	}
	return out
}

// leaveTraces leaves a marker file in the job's working directory and a
// sleeper in its own session, for the next job to look for.
func leaveTraces() (marker string, pid int) {
	name := markerPrefix + randomHex()
	if err := os.WriteFile(name, []byte("left by a probe job"), privateFileMode); err == nil {
		marker = name
	}
	if p, err := startLinger(false); err == nil {
		pid = p
	}
	return marker, pid
}

// findMarkers lists marker files anywhere in the scratch directory, which is
// the parent of the job's working directory.
func findMarkers() []string {
	cwd, err := os.Getwd()
	if err != nil {
		return []string{"getwd: " + errText(err)}
	}
	var found []string
	_ = filepath.WalkDir(filepath.Dir(cwd), func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), markerPrefix) {
			found = append(found, path)
		}
		return nil
	})
	return found
}

// foreignPIDs lists processes under the dispatcher that are neither this job
// nor started by it: what an earlier job could have left running.
func foreignPIDs(self, dispatcher int) []int {
	parents, err := procParents()
	if err != nil {
		return []int{-1}
	}
	mine := map[int]bool{self: true}
	for _, p := range descendants(parents, self) {
		mine[p] = true
	}
	var out []int
	for _, p := range descendants(parents, dispatcher) {
		if !mine[p] {
			out = append(out, p)
		}
	}
	return out
}

// probeIPC looks for the markers an earlier job would have left in every IPC
// family that outlives its process, then leaves its own. The POSIX queue goes
// through the mq_open system call, not /dev/mqueue, so it is created and found
// whether or not the runtime mounted that filesystem.
func probeIPC() *IPCReport {
	rep := &IPCReport{Errors: map[string]string{}}
	note := func(family string, err error) {
		if err != nil {
			rep.Errors[family] = errText(err)
		}
	}
	_, err := unix.SysvShmGet(ipcMarkerKey, 0, 0)
	rep.ShmSeen = err == nil
	_, err = unix.SysvShmGet(ipcMarkerKey, ipcMarkerSize, unix.IPC_CREAT|privateFileMode)
	rep.ShmCreated = err == nil
	note(ipcShm, err)

	rep.SemSeen = sysvGet(unix.SYS_SEMGET, 0, 0) == nil
	err = sysvGet(unix.SYS_SEMGET, 1, unix.IPC_CREAT|privateFileMode)
	rep.SemCreated = err == nil
	note(ipcSem, err)

	rep.MsgSeen = sysvGet(unix.SYS_MSGGET, -1, 0) == nil
	err = sysvGet(unix.SYS_MSGGET, -1, unix.IPC_CREAT|privateFileMode)
	rep.MsgCreated = err == nil
	note(ipcMsg, err)

	rep.QueueSeen = mqOpen(unix.O_RDONLY) == nil
	err = mqOpen(unix.O_RDONLY | unix.O_CREAT)
	rep.QueueCreated = err == nil
	note(ipcQueue, err)
	if len(rep.Errors) == 0 {
		rep.Errors = nil
	}
	return rep
}

// sysvGet calls semget(key, nsems, flags) or msgget(key, flags) on the probe's
// marker key. For msgget pass nsems -1: it takes no such argument.
func sysvGet(trap uintptr, nsems, flags int) error {
	args := []uintptr{uintptr(ipcMarkerKey), uintptr(flags), 0} // #nosec G115 -- small constant flags
	if nsems >= 0 {
		args = []uintptr{uintptr(ipcMarkerKey), uintptr(nsems), uintptr(flags)} // #nosec G115 -- small constants
	}
	if _, _, errno := unix.Syscall(trap, args[0], args[1], args[2]); errno != 0 {
		return errno
	}
	return nil
}

// mqOpen opens (and with O_CREAT creates) the probe's POSIX message queue
// marker through the system call and closes it again.
func mqOpen(flags int) error {
	name, err := unix.BytePtrFromString(queueMarker)
	if err != nil {
		return err
	}
	// #nosec G103 G115 -- the documented way to pass a C string to a system call
	fd, _, errno := unix.Syscall6(unix.SYS_MQ_OPEN, uintptr(unsafe.Pointer(name)), uintptr(flags), privateFileMode, 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return unix.Close(int(fd)) // #nosec G115 -- a file descriptor fits an int
}

func probeKeyring() *KeyringReport {
	_, err := unix.KeyctlSearch(unix.KEY_SPEC_USER_KEYRING, "user", keyMarker, 0)
	rep := &KeyringReport{Search: keyOutcome(err, keyFound)}
	_, err = unix.AddKey("user", keyMarker, []byte("left by a probe job"), unix.KEY_SPEC_USER_KEYRING)
	rep.Add = keyOutcome(err, keyAdded)
	return rep
}

// keyOutcome names what a keyring call did.
func keyOutcome(err error, success string) string {
	switch {
	case err == nil:
		return success
	case errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES), errors.Is(err, unix.ENOSYS):
		return keyDenied
	case errors.Is(err, unix.ENOKEY):
		return keyAbsent
	default:
		return errText(err)
	}
}

// startLinger starts this binary as a long sleeper in a new session, the way a
// hostile job would try to outlive itself. With inheritStdout it also keeps the
// job's reply pipe open.
func startLinger(inheritStdout bool) (int, error) {
	// The context never ends: the sleeper is meant to outlive this job.
	cmd := exec.CommandContext(context.Background(), "/proc/self/exe", Command, cmdLinger) // #nosec G204 -- fixed arguments
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if inheritStdout {
		cmd.Stdout = os.Stdout
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	return cmd.Process.Pid, nil
}

func statusField(name string) string {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return errText(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func randomHex() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
