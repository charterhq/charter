//go:build linux

package runner

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// clockTicks is USER_HZ: /proc counts CPU time in these.
const clockTicks = 100

// watch measures the processes of a call: every process but the runner itself and pid 1.
type watch struct {
	cpuMS, maxRSS int64
}

// run samples until done; a limit check returns the name of a limit passed, and stop kills the call.
func (w *watch) run(done <-chan struct{}, tick time.Duration, check func(rss, cpuMS int64) string, stop func(string)) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			rss, cpu := sample()
			if cpu > w.cpuMS {
				w.cpuMS = cpu
			}
			if rss > w.maxRSS {
				w.maxRSS = rss
			}
			if why := check(rss, cpu); why != "" {
				stop(why)
				return
			}
		}
	}
}

// sample sums the resident memory and the CPU time (with reaped children) of the processes of a call.
func sample() (rss, cpuMS int64) {
	self := os.Getpid()
	page := int64(os.Getpagesize())
	for _, pid := range pids() {
		if pid == self || pid == 1 {
			continue
		}
		p := "/proc/" + strconv.Itoa(pid)
		if b, err := os.ReadFile(p + "/statm"); err == nil {
			if f := strings.Fields(string(b)); len(f) > 1 {
				n, _ := strconv.ParseInt(f[1], 10, 64)
				rss += n * page
			}
		}
		if b, err := os.ReadFile(p + "/stat"); err == nil {
			s := string(b)
			if i := strings.LastIndexByte(s, ')'); i > 0 {
				// after "pid (comm)": state is field 3, utime 14, stime 15, cutime 16, cstime 17
				f := strings.Fields(s[i+1:])
				if len(f) > 14 {
					var ticks int64
					for _, k := range []int{11, 12, 13, 14} {
						n, _ := strconv.ParseInt(f[k], 10, 64)
						ticks += n
					}
					cpuMS += ticks * 1000 / clockTicks
				}
			}
		}
	}
	return rss, cpuMS
}

// pids lists the processes the runner sees.
func pids() []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// killCall kills the processes of a call. The runner is pid 1 in its container: kill(-1) reaches every
// other process there, including ones that left the session of the script. Outside a container only
// the session of the script is killed – kill(-1) there would reach every process of the user.
func killCall(sid int) {
	if os.Getpid() == 1 {
		_ = unix.Kill(-1, unix.SIGKILL)
		return
	}
	_ = unix.Kill(-sid, unix.SIGKILL)
}
