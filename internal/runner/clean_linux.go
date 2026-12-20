//go:build linux

package runner

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/charterhq/charter/internal/runnerproto"
)

// ErrDirty is a call that left something the runner could not remove: the runner stops, docker starts
// it again.
var ErrDirty = errors.New("the call left processes or files")

// Clean kills what a call left, reaps it and empties the work folder whole, /dev/shm and /dev/mqueue: a
// file beside the folder of the call would pass to the next call, a filled tmpfs would stop them all. It
// fails with ErrDirty when something stays.
func (c *Config) Clean() error {
	c.defaults()
	if os.Getpid() == 1 {
		_ = unix.Kill(-1, unix.SIGKILL)
	}
	reap(5 * time.Second)
	var errs []error
	for _, dir := range []string{c.Work, c.Shm, c.Mqueue} {
		if err := empty(dir); err != nil {
			errs = append(errs, err)
		}
	}
	if os.Getpid() == 1 {
		if left := len(pids()) - 1; left > 0 {
			errs = append(errs, fmt.Errorf("%d processes left", left))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %v", ErrDirty, errors.Join(errs...))
	}
	return nil
}

// reap waits for every child the runner has, adopted ones included, until none is left or the time is out.
func reap(within time.Duration) {
	end := time.Now().Add(within)
	for time.Now().Before(end) {
		var ws unix.WaitStatus
		pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
		if errors.Is(err, unix.ECHILD) {
			return
		}
		if pid <= 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// empty removes everything inside dir and checks that nothing stays. A script may have taken the
// rights from its own folders: they are given back first.
func empty(dir string) error {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				_ = os.Chmod(q, 0o700)
			}
			return nil
		})
		_ = os.RemoveAll(p)
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("%s is not empty: %s", dir, left[0].Name())
	}
	return nil
}

// CheckWritable fails when the runner can write anywhere but the allowed places: then a call could
// leave something for the next one where nobody cleans.
func CheckWritable(allowed ...string) error {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var bad []string
	rootRO := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 {
			continue
		}
		mp := unescapeMount(fields[4])
		if mp == "/" {
			// a writable root has world-writable folders (/tmp) that are no mount point of their own
			rootRO = slices.Contains(strings.Split(fields[5], ","), "ro")
		}
		if slices.Contains(allowed, mp) {
			continue
		}
		st, err := os.Stat(mp)
		if err != nil || !st.IsDir() {
			continue
		}
		if unix.Access(mp, unix.W_OK) == nil {
			bad = append(bad, mp)
		}
	}
	if !rootRO {
		bad = append(bad, "/ (the root is not read-only)")
	}
	if len(bad) > 0 {
		return fmt.Errorf("the runner can write to %s: run it with a read-only root and tmpfs only for %s", strings.Join(bad, ", "), strings.Join(allowed, ", "))
	}
	return sc.Err()
}

// unescapeMount decodes the octal escapes of /proc/self/mountinfo (a space is \040).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v byte
			ok := true
			for _, c := range s[i+1 : i+4] {
				if c < '0' || c > '7' {
					ok = false
					break
				}
				v = v*8 + byte(c-'0')
			}
			if ok {
				b.WriteByte(v)
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ProbeEgress tries a TCP connection to an address that is not the core: open means the network of the
// runner reaches past the core – the second layer is not there, the filter of the script still is.
func ProbeEgress(addr string) string {
	if addr == "" {
		return runnerproto.EgressUnknown
	}
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		_ = c.Close()
		return runnerproto.EgressOpen
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return runnerproto.EgressOpen
	}
	return runnerproto.EgressClosed
}
