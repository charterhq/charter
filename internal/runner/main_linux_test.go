//go:build linux

package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/tenant"
)

// The test binary is the runner: its launch stage starts the scripts. The sandbox tests run only as
// pid 1 in a container with the flags of the compose profile (make test-runner).
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == LaunchArg {
		err := Launch(os.Args[2:])
		fmt.Fprintln(os.Stderr, "launch:", err)
		os.Exit(126)
	}
	// as in cmd/charter-runner: the runner closes its /proc to the scripts
	_ = unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
	os.Exit(m.Run())
}

const python = "/usr/local/bin/python3"

func inContainer(t *testing.T) *Config {
	t.Helper()
	if os.Getpid() != 1 {
		t.Skip("the sandbox runs as pid 1 in a container: make test-runner")
	}
	if _, err := os.Stat(python); err != nil {
		t.Skip("no python3 here")
	}
	return &Config{Runtimes: map[string]string{"python3": python}}
}

var testLimits = runnerproto.Limits{TimeoutMS: 10_000, CPUMS: 5_000, MemoryBytes: 256 << 20, OutputBytes: 1 << 20}

// call runs a Python script with the given limits, cleans after it and checks the runner is clean.
func call(t *testing.T, c *Config, script string, lim runnerproto.Limits, files ...runnerproto.File) runnerproto.Frame {
	t.Helper()
	files = append([]runnerproto.File{{Path: "main.py", Data: script}}, files...)
	ex := c.Run(tenant.Background(), runnerproto.Frame{T: runnerproto.TStart, Runtime: "python3", Entry: "main.py",
		Files: files, Stdin: []byte(`{"n": 3}`), Limits: &lim})
	if err := c.Clean(); err != nil {
		t.Fatalf("not clean after the call: %v", err)
	}
	return ex
}

// probes runs Python checks that print one line "name: OK" or "name: DENIED ..." each.
func probes(t *testing.T, c *Config, body string) map[string]string {
	t.Helper()
	script := `import os, sys, socket, signal, ctypes, json, time
libc = ctypes.CDLL(None, use_errno=True)
def tr(name, fn):
    try:
        fn(); print(name + ": OK")
    except Exception as e:
        print(name + ": DENIED " + type(e).__name__)
def chk(r):
    if r == -1:
        raise OSError(ctypes.get_errno(), os.strerror(ctypes.get_errno()))
    return r
` + body
	ex := call(t, c, script, testLimits)
	if ex.Code != 0 {
		t.Fatalf("probe script failed: code %d %s %s", ex.Code, ex.Limit, ex.StderrTail)
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(ex.Stdout)), "\n") {
		if k, v, ok := strings.Cut(line, ": "); ok {
			out[k] = v
		}
	}
	return out
}

func expect(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	for k, w := range want {
		if g := got[k]; !strings.HasPrefix(g, w) {
			t.Errorf("%s: got %q, want %s", k, g, w)
		}
	}
}

func TestScriptGetsArgsAndNeighbour(t *testing.T) {
	c := inContainer(t)
	ex := call(t, c, "import json, sys, lib\nprint(json.dumps({'twice': lib.twice(json.load(sys.stdin)['n'])}))\n",
		testLimits, runnerproto.File{Path: "lib.py", Data: "def twice(n):\n    return 2 * n\n"})
	var out struct{ Twice int }
	if ex.Code != 0 || json.Unmarshal(ex.Stdout, &out) != nil || out.Twice != 6 {
		t.Fatalf("got code %d stdout %q stderr %q", ex.Code, ex.Stdout, ex.StderrTail)
	}
}

func TestScriptError(t *testing.T) {
	c := inContainer(t)
	ex := call(t, c, "import sys\nsys.stderr.write('bad input\\n')\nsys.exit(3)\n", testLimits)
	if ex.Code != 3 || !strings.Contains(ex.StderrTail, "bad input") || ex.Limit != "" {
		t.Fatalf("got %+v", ex)
	}
}

func TestRunnerIsOutOfReach(t *testing.T) {
	c := inContainer(t)
	got := probes(t, c, `
tr("environ", lambda: open("/proc/1/environ","rb").read())
tr("mem", lambda: open("/proc/1/mem","rb").read(1))
tr("fd", lambda: os.listdir("/proc/1/fd"))
tr("ptrace", lambda: chk(libc.ptrace(16, 1, None, None)))
tr("kill1_term", lambda: os.kill(1, signal.SIGTERM))
tr("kill1_quit", lambda: os.kill(1, signal.SIGQUIT))
tr("kill1_kill", lambda: os.kill(1, signal.SIGKILL))
tr("kill_all", lambda: os.kill(-1, signal.SIGKILL))
tr("prlimit1", lambda: __import__("resource").prlimit(1, __import__("resource").RLIMIT_NOFILE, (1, 1)))
tr("kill1_high", lambda: chk(libc.syscall({"x86_64": 62, "aarch64": 129}[__import__("platform").machine()], ctypes.c_long(0x100000001), 0)))
tr("setown1", lambda: __import__("fcntl").fcntl(0, __import__("fcntl").F_SETOWN, 1))
tr("nice_user", lambda: os.setpriority(os.PRIO_USER, 0, 0))
tr("own_fds", lambda: (_ for _ in ()).throw(RuntimeError(str(os.listdir("/proc/self/fd")))) if len(os.listdir("/proc/self/fd")) > 4 else None)
`)
	expect(t, got, map[string]string{"environ": "DENIED", "mem": "DENIED", "fd": "DENIED", "ptrace": "DENIED",
		"kill1_term": "DENIED", "kill1_quit": "DENIED", "kill1_kill": "DENIED", "kill_all": "DENIED", "prlimit1": "DENIED",
		"kill1_high": "DENIED", "setown1": "DENIED", "nice_user": "DENIED", "own_fds": "OK"})
}

func TestNoNetworkNoNamespaces(t *testing.T) {
	c := inContainer(t)
	got := probes(t, c, `
tr("inet", lambda: socket.socket(socket.AF_INET, socket.SOCK_STREAM))
tr("inet6", lambda: socket.socket(socket.AF_INET6, socket.SOCK_STREAM))
tr("udp", lambda: socket.socket(socket.AF_INET, socket.SOCK_DGRAM))
tr("netlink", lambda: socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, 0))
tr("unix", lambda: socket.socket(socket.AF_UNIX, socket.SOCK_STREAM))
tr("unshare_net", lambda: os.unshare(os.CLONE_NEWNET))
tr("unshare_user", lambda: os.unshare(os.CLONE_NEWUSER))
tr("shmget", lambda: chk(libc.shmget(0, 4096, 0o1600)))
tr("mq_open", lambda: chk(libc.mq_open(b"/q", 0o100, 0o600, None)))
tr("io_uring", lambda: chk(libc.syscall(425, 1, ctypes.create_string_buffer(120))))
tr("thread", lambda: (lambda th: (th.start(), th.join()))(__import__("threading").Thread(target=lambda: None)))
tr("fork", lambda: (lambda p: os._exit(0) if p == 0 else os.waitpid(p, 0))(os.fork()))
tr("subprocess", lambda: __import__("subprocess").run(["true"], check=True))
`)
	expect(t, got, map[string]string{"inet": "DENIED", "inet6": "DENIED", "udp": "DENIED", "netlink": "DENIED",
		"unix": "OK", "unshare_net": "DENIED", "unshare_user": "DENIED", "shmget": "DENIED", "mq_open": "DENIED",
		"io_uring": "DENIED", "thread": "OK", "fork": "OK", "subprocess": "OK"})
}

func TestLimits(t *testing.T) {
	c := inContainer(t)
	small := runnerproto.Limits{TimeoutMS: 3_000, CPUMS: 1_000, MemoryBytes: 128 << 20, OutputBytes: 1 << 10}
	cases := []struct {
		name, script, limit string
	}{
		{"time", "import time\ntime.sleep(30)\n", runnerproto.LimitTime},
		{"cpu", "while True:\n    pass\n", runnerproto.LimitCPU},
		{"output", "print('x' * 4096)\n", runnerproto.LimitOutput},
		{"memory_children", "import os, time\nfor i in range(8):\n    if os.fork() == 0:\n        b = bytearray(40 << 20)\n        for j in range(0, len(b), 4096): b[j] = 1\n        time.sleep(10)\n        os._exit(0)\ntime.sleep(10)\n", runnerproto.LimitMemory},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			ex := call(t, c, tc.script, small)
			if ex.Limit != tc.limit {
				t.Fatalf("limit %q, want %q (code %d, %s)", ex.Limit, tc.limit, ex.Code, ex.StderrTail)
			}
			if time.Since(start) > 8*time.Second {
				t.Fatalf("the limit took %s", time.Since(start))
			}
		})
	}
	// a memory hog in one process meets RLIMIT_AS: an ordinary error of the script
	ex := call(t, c, "b = bytearray(1 << 30)\n", small)
	if ex.Code == 0 || !strings.Contains(ex.StderrTail, "MemoryError") {
		t.Fatalf("one big allocation: %+v", ex)
	}
	// a fork bomb meets pids_limit: an error of the script, the runner lives and takes the next call
	ex = call(t, c, "import os\nwhile True:\n    try:\n        os.fork()\n    except OSError:\n        os._exit(1)\n", small)
	if ex.Code == 0 && ex.Limit == "" {
		t.Fatalf("fork bomb: %+v", ex)
	}
	if ex := call(t, c, "print('alive')\n", testLimits); strings.TrimSpace(string(ex.Stdout)) != "alive" {
		t.Fatalf("after the limits: %+v", ex)
	}
}

func TestNothingSurvivesACall(t *testing.T) {
	c := inContainer(t)
	ex := call(t, c, `import os, socket, time
open("/work/call/tmp/left", "w").write("x")
open("/dev/shm/left", "w").write("x")
os.makedirs("/work/call/tmp/locked/inner")
os.chmod("/work/call/tmp/locked", 0)
open("/work/left", "w").write("x")
try:
    os.close(os.open("/dev/mqueue/left", os.O_CREAT | os.O_WRONLY, 0o600))
except OSError:
    pass
os.rename("/work/call", "/work/elsewhere")
os.symlink("/work/elsewhere", "/work/call")
if os.fork() == 0:
    os.setsid()
    if os.fork() == 0:
        s = socket.socket(socket.AF_UNIX); s.bind("\0charter-left"); s.listen(1)
        time.sleep(60)
    os._exit(0)
time.sleep(0.3)
print("done")
`, testLimits)
	if strings.TrimSpace(string(ex.Stdout)) != "done" {
		t.Fatalf("call A: %+v", ex)
	}
	got := probes(t, c, `
tr("file", lambda: open("/work/call/tmp/left").read())
tr("shm", lambda: open("/dev/shm/left").read())
tr("work", lambda: open("/work/left").read())
tr("mqueue", lambda: (_ for _ in ()).throw(RuntimeError("left")) if os.path.isdir("/dev/mqueue") and os.listdir("/dev/mqueue") else None)
tr("link", lambda: (_ for _ in ()).throw(RuntimeError("link")) if os.path.islink("/work/call") or os.path.exists("/work/elsewhere") else None)
tr("socket", lambda: socket.socket(socket.AF_UNIX).connect("\0charter-left"))
tr("procs", lambda: (_ for _ in ()).throw(RuntimeError("left")) if len([p for p in os.listdir("/proc") if p.isdigit()]) > 2 else None)
`)
	expect(t, got, map[string]string{"file": "DENIED", "shm": "DENIED", "work": "DENIED", "mqueue": "OK", "link": "OK", "socket": "DENIED", "procs": "OK"})
}

func TestTokenIsNotThere(t *testing.T) {
	c := inContainer(t)
	const token = "runner-token-canary-0123456789"
	t.Setenv("CHARTER_RUNNER_TOKEN", token) // a runner removes it, but even if it stays the script must not see it
	ex := call(t, c, `import os
seen = []
for k, v in os.environ.items():
    seen.append(v)
for p in ("/proc/1/cmdline", "/proc/self/cmdline"):
    try: seen.append(open(p, "rb").read().decode(errors="replace"))
    except Exception: pass
for root, dirs, files in os.walk("/work"):
    for f in files:
        try: seen.append(open(os.path.join(root, f), errors="replace").read())
        except Exception: pass
print("\n".join(seen))
`, testLimits)
	if strings.Contains(string(ex.Stdout), token) {
		t.Fatal("the script sees the token")
	}
}

func TestProfileIsWhatTheRunnerWants(t *testing.T) {
	inContainer(t)
	if err := CheckWritable("/work", "/dev/shm", "/dev/mqueue"); err != nil {
		t.Fatalf("the compose profile does not pass the start check: %v", err)
	}
	if err := CheckWritable("/dev/shm", "/dev/mqueue"); err == nil || !strings.Contains(err.Error(), "/work") {
		t.Fatalf("a writable place outside the list passed: %v", err)
	}
}
