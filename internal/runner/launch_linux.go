//go:build linux

package runner

import (
	"fmt"
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// LaunchArg is the first argument of the runner binary in its launch stage.
const LaunchArg = "launch"

// launchArgs are the arguments of the launch stage: limits, then the interpreter, the script and its
// argv. They hold no secret: /proc/<pid>/cmdline is readable by the script.
func launchArgs(memory, cpuSec, fsize int64, interpreter, script string, argv []string) []string {
	a := []string{LaunchArg, strconv.FormatInt(memory, 10), strconv.FormatInt(cpuSec, 10), strconv.FormatInt(fsize, 10), interpreter, script}
	return append(a, argv...)
}

// Launch is the launch stage: the runner binary started again by the runner for one script. It makes
// a new session, sets the limits of the process, raises its OOM score, installs the filter and becomes
// the interpreter. It returns only on a failure, which the caller reports and exits with.
func Launch(args []string) error {
	if len(args) < 5 {
		return fmt.Errorf("launch: want memory cpu fsize interpreter script [argv...]")
	}
	memory, err1 := strconv.ParseInt(args[0], 10, 64)
	cpuSec, err2 := strconv.ParseInt(args[1], 10, 64)
	fsize, err3 := strconv.ParseInt(args[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return fmt.Errorf("launch: bad limits %q", args[:3])
	}
	interpreter, script := args[3], args[4]
	if _, err := unix.Setsid(); err != nil {
		return fmt.Errorf("launch: setsid: %w", err)
	}
	if err := os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0); err != nil {
		return fmt.Errorf("launch: oom_score_adj: %w", err)
	}
	if err := loadFilter(); err != nil {
		return fmt.Errorf("launch: seccomp: %w", err)
	}
	// limits last, right before exec: the Go runtime of this stage still allocates, the address space
	// limit is for the interpreter. The hard CPU limit is a second later: the soft one sends SIGXCPU,
	// which the runner reports as the CPU limit; at the hard one the kernel sends SIGKILL.
	limits := []struct {
		res      int
		cur, max uint64
	}{
		{unix.RLIMIT_CPU, uint64(cpuSec), uint64(cpuSec + 1)},
		{unix.RLIMIT_FSIZE, uint64(fsize), uint64(fsize)},
		{unix.RLIMIT_NOFILE, 256, 256},
		{unix.RLIMIT_CORE, 0, 0},
		{unix.RLIMIT_AS, uint64(2 * memory), uint64(2 * memory)},
	}
	for _, l := range limits {
		if err := unix.Setrlimit(l.res, &unix.Rlimit{Cur: l.cur, Max: l.max}); err != nil {
			return fmt.Errorf("launch: rlimit %d: %w", l.res, err)
		}
	}
	argv := append([]string{interpreter, script}, args[5:]...)
	return syscall.Exec(interpreter, argv, os.Environ())
}
