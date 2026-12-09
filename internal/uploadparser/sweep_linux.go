//go:build linux

package uploadparser

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// hardenSelf prepares the dispatcher process before it starts any job.
//
// PR_SET_DUMPABLE=0 makes /proc/<dispatcher>/{environ,mem,maps,fd} owned by
// root, so a job running as the same UID cannot read them. The child-subreaper
// flag makes every orphaned job descendant, a double-forked or setsid one
// included, re-parent to the dispatcher, which lets the sweep find it.
func hardenSelf() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_DUMPABLE: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_CHILD_SUBREAPER: %w", err)
	}
	return nil
}

// procParents maps every visible PID to its parent PID.
func procParents() (map[int]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	parents := make(map[int]int, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/stat") // #nosec G304 -- /proc/<pid>/stat of a numeric pid
		if err != nil {
			continue // exited while we looked
		}
		ppid, ok := parseStatPPID(string(raw))
		if ok {
			parents[pid] = ppid
		}
	}
	return parents, nil
}

// parseStatPPID reads the parent PID from /proc/<pid>/stat. The command name in
// parentheses may contain spaces and ')', so parsing starts after the last ')'.
func parseStatPPID(stat string) (int, bool) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, false
	}
	// After the command name: state, then the parent PID.
	const ppidField = 1
	fields := strings.Fields(stat[i+1:])
	if len(fields) <= ppidField {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[ppidField])
	return ppid, err == nil
}

// descendants returns every process below root, given a parent map.
func descendants(parents map[int]int, root int) []int {
	children := map[int][]int{}
	for pid, ppid := range parents {
		children[ppid] = append(children[ppid], pid)
	}
	var out []int
	queue := []int{root}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, c := range children[p] {
			if c == root {
				continue
			}
			out = append(out, c)
			queue = append(queue, c)
		}
	}
	return out
}

// killDescendants sends SIGKILL to every current descendant of self without
// reaping any of them, so it is safe to call while exec.Cmd still owns the
// wait for its child. It lets a timed-out job's stray processes release the
// reply pipe at once; sweepForeignProcesses does the full job afterwards.
func killDescendants(self int) {
	parents, err := procParents()
	if err != nil {
		return
	}
	for _, pid := range descendants(parents, self) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// sweepForeignProcesses kills every descendant of the dispatcher and reaps the
// ones that end up as its children. In the pod the dispatcher is PID 1, so its
// descendants are every process a job could have started anywhere in the
// container's PID namespace; only processes entered from outside (kubelet exec
// probes) are not below it, and a job cannot create those. It returns how many
// processes it killed, and an error when some still exist after the last round.
func sweepForeignProcesses(self int) (int, error) {
	killed := 0
	for round := 0; round < 100; round++ {
		parents, err := procParents()
		if err != nil {
			return killed, err
		}
		found := descendants(parents, self)
		if len(found) == 0 {
			return killed, nil
		}
		for _, pid := range found {
			if err := syscall.Kill(pid, syscall.SIGKILL); err == nil {
				killed++
			}
		}
		for _, pid := range found {
			if parents[pid] != self {
				continue
			}
			var ws syscall.WaitStatus
			// Our own children: reap them, or they stay as zombies under us.
			_, _ = syscall.Wait4(pid, &ws, 0, nil)
		}
		// Grandchildren re-parent to us only once their parent is gone.
		time.Sleep(time.Duration(round+1) * time.Millisecond)
	}
	parents, err := procParents()
	if err != nil {
		return killed, err
	}
	if left := descendants(parents, self); len(left) > 0 {
		return killed, fmt.Errorf("processes survive the sweep: %v", left)
	}
	return killed, nil
}

// resetScratch removes everything under dir and checks that it is empty.
// Directories a job made unreadable or read-only are opened up first; the
// dispatcher runs as the same UID, so it owns them. Symlinks are removed, never
// followed.
func resetScratch(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("scratch %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.Type()&fs.ModeSymlink == 0 && e.IsDir() {
			openUp(path)
		}
		if rmErr := os.RemoveAll(path); rmErr != nil {
			return rmErr
		}
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(left) != 0 {
		return fmt.Errorf("scratch %s still holds %d entries", dir, len(left))
	}
	return nil
}

// openUp gives the owner full access to dir and every directory below it, so
// RemoveAll can list and unlink their entries. Errors are left for RemoveAll
// and the emptiness check to report.
func openUp(dir string) {
	_ = os.Chmod(dir, privateDirMode) // #nosec G302 -- a scratch directory about to be removed
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink == 0 && e.IsDir() {
			openUp(filepath.Join(dir, e.Name()))
		}
	}
}

// mqueueDir is where the container runtime mounts the POSIX message queue
// filesystem of the container's IPC namespace.
const mqueueDir = "/dev/mqueue"

// sweepIPC removes every System V IPC object and POSIX message queue in the
// IPC namespace. Kernel IPC objects outlive the process that made them, so
// without this a job could hand data to the next one. It must only run where
// the namespace is the parser's own (the dispatcher is PID 1 of its pod).
func sweepIPC() error {
	var errs []error
	for _, kind := range []struct {
		file string
		rm   func(id int) error
	}{
		{"/proc/sysvipc/shm", func(id int) error { _, err := unix.SysvShmCtl(id, unix.IPC_RMID, nil); return err }},
		{"/proc/sysvipc/msg", func(id int) error { return ipcRemove(unix.SYS_MSGCTL, id) }},
		{"/proc/sysvipc/sem", func(id int) error { return ipcRemove(unix.SYS_SEMCTL, id) }},
	} {
		ids, err := sysvIDs(kind.file)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, id := range ids {
			if err := kind.rm(id); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.EIDRM) {
				errs = append(errs, fmt.Errorf("%s id %d: %w", kind.file, id, err))
			}
		}
		if left, err := sysvIDs(kind.file); err == nil && len(left) > 0 {
			errs = append(errs, fmt.Errorf("%s still lists %v", kind.file, left))
		}
	}
	if entries, err := os.ReadDir(mqueueDir); err == nil {
		for _, e := range entries {
			if rmErr := os.Remove(filepath.Join(mqueueDir, e.Name())); rmErr != nil {
				errs = append(errs, rmErr)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ipcRemove issues IPC_RMID for a message queue or semaphore set; x/sys/unix
// only wraps the shared memory variant.
func ipcRemove(trap uintptr, id int) error {
	// semctl takes (id, semnum, cmd), msgctl takes (id, cmd, buf).
	a2, a3 := uintptr(unix.IPC_RMID), uintptr(0)
	if trap == unix.SYS_SEMCTL {
		a2, a3 = 0, uintptr(unix.IPC_RMID)
	}
	if _, _, errno := unix.Syscall(trap, uintptr(id), a2, a3); errno != 0 { // #nosec G115 -- ids come from /proc and fit an int
		return errno
	}
	return nil
}

// sysvIDs lists the object ids (second column) of a /proc/sysvipc table.
func sysvIDs(file string) ([]int, error) {
	raw, err := os.ReadFile(file) // #nosec G304 -- fixed /proc paths
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	// The first line is the column header; the id is the second column.
	const idField = 1
	var ids []int
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) <= idField {
			continue
		}
		id, err := strconv.Atoi(fields[idField])
		if err != nil {
			return nil, fmt.Errorf("%s: bad id %q", file, fields[idField])
		}
		ids = append(ids, id)
	}
	return ids, nil
}
