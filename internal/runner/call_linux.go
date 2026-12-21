//go:build linux

package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/charterhq/charter/internal/runnerproto"
)

// StderrTail is how much of the end of stderr a model gets with a failed call.
const StderrTail = 4 << 10

// Config is what the runner knows about itself.
type Config struct {
	// Runtimes map a runtime name to the path of its interpreter.
	Runtimes map[string]string
	// Work holds the folder of a call (Work/call); Shm is /dev/shm, Mqueue /dev/mqueue. All are emptied
	// after a call, Work whole: a script owns it and may write beside its folder.
	Work, Shm, Mqueue string
	// WorkBytes is the size of the tmpfs of Work: the largest file a script may write.
	WorkBytes int64
	// Self is the runner binary, started again for the launch stage.
	Self string
	// Tick is how often the watchdog measures the processes of a call.
	Tick time.Duration
}

func (c *Config) defaults() {
	if c.Work == "" {
		c.Work = "/work"
	}
	if c.Shm == "" {
		c.Shm = "/dev/shm"
	}
	if c.Mqueue == "" {
		c.Mqueue = "/dev/mqueue"
	}
	if c.WorkBytes == 0 {
		c.WorkBytes = 64 << 20
	}
	if c.Self == "" {
		c.Self = "/proc/self/exe"
	}
	if c.Tick == 0 {
		c.Tick = 100 * time.Millisecond
	}
}

// callDir is the folder of the call; scripts and tmp are inside it.
func (c *Config) callDir() string { return filepath.Join(c.Work, "call") }

// Run runs the script of a start frame and returns its exit frame. A cancelled ctx kills the call.
// Run leaves processes and files behind; Clean removes them.
func (c *Config) Run(ctx context.Context, st runnerproto.Frame) runnerproto.Frame {
	return c.RunWith(ctx, st, nil)
}

// RunWith is Run with the relay of HTTP requests: a call whose function reads endpoints gets the socket
// CHARTER_HTTP_SOCK, its requests go to the core through relay.
func (c *Config) RunWith(ctx context.Context, st runnerproto.Frame, relay *Relay) runnerproto.Frame {
	c.defaults()
	began := time.Now()
	fail := func(msg string) runnerproto.Frame {
		return runnerproto.Frame{T: runnerproto.TExit, Code: -1, StderrTail: msg, DurationMS: time.Since(began).Milliseconds()}
	}
	interp, ok := c.Runtimes[st.Runtime]
	if !ok {
		return fail(fmt.Sprintf("runtime %q is not on this runner", st.Runtime))
	}
	if st.Limits == nil {
		return fail("no limits")
	}
	lim := *st.Limits
	scripts, tmp := filepath.Join(c.callDir(), "scripts"), filepath.Join(c.callDir(), "tmp")
	if fi, err := os.Lstat(c.callDir()); err == nil && !fi.IsDir() {
		// a link a script left in place of the folder would lay the next calls out elsewhere
		return fail("the folder of the call is not a folder")
	}
	if err := layOut(scripts, tmp, st.Files, st.Entry); err != nil {
		return fail(err.Error())
	}
	if err := writeInputs(tmp, st.Inputs); err != nil {
		return fail(err.Error())
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		return fail(err.Error())
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return fail(err.Error())
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return fail(err.Error())
	}
	env := scriptEnv(tmp, st.Env)
	if len(st.Endpoints) > 0 && relay != nil {
		sock := filepath.Join(c.callDir(), SockName)
		sctx, stopSock := context.WithCancel(ctx)
		closeSock, err := relay.Listen(sctx, sock)
		if err != nil {
			stopSock()
			return fail("the socket of the call: " + err.Error())
		}
		defer func() { stopSock(); closeSock() }()
		env = append(env, "CHARTER_HTTP_SOCK="+sock)
	}
	cpuSec := (lim.CPUMS + 999) / 1000
	cmd := &exec.Cmd{
		Path:   c.Self,
		Args:   append([]string{c.Self}, launchArgs(lim.MemoryBytes, cpuSec, c.WorkBytes, interp, filepath.Join(scripts, st.Entry), st.Argv)...),
		Env:    env,
		Dir:    tmp,
		Stdin:  inR,
		Stdout: outW,
		Stderr: errW,
	}
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW, errR, errW} {
			_ = f.Close()
		}
		return fail("start: " + err.Error())
	}
	_ = inR.Close()
	_ = outW.Close()
	_ = errW.Close()
	go func() {
		_, _ = inW.Write(st.Stdin)
		_ = inW.Close()
	}()

	var (
		mu       sync.Mutex
		reason   string
		finished bool
	)
	// stop records the first limit passed and kills the call; after the call is over it does nothing,
	// so a late timer never reaches the processes of the next one
	stop := func(why string) {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return
		}
		if reason == "" {
			reason = why
		}
		killCall(cmd.Process.Pid)
	}
	var stdout []byte
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		b, err := io.ReadAll(io.LimitReader(outR, lim.OutputBytes+1))
		if int64(len(b)) > lim.OutputBytes {
			stop(runnerproto.LimitOutput)
			_, _ = io.Copy(io.Discard, outR)
			return
		}
		if err == nil {
			stdout = b
		}
	}()
	tail := &tailBuf{max: StderrTail}
	go func() {
		defer wg.Done()
		_, _ = io.Copy(tail, errR)
	}()

	done := make(chan struct{})
	usage := &watch{}
	go usage.run(done, c.Tick, func(rss, cpuMS int64) string {
		switch {
		case lim.MemoryBytes > 0 && rss > lim.MemoryBytes:
			return runnerproto.LimitMemory
		case lim.CPUMS > 0 && cpuMS > lim.CPUMS:
			return runnerproto.LimitCPU
		}
		return ""
	}, stop)
	timer := time.AfterFunc(time.Duration(lim.TimeoutMS)*time.Millisecond, func() { stop(runnerproto.LimitTime) })
	go func() {
		select {
		case <-ctx.Done():
			stop(runnerproto.LimitCancelled)
		case <-done:
		}
	}()

	werr := cmd.Wait()
	timer.Stop()
	close(done)
	// the call ends with its first process: what it left running dies now, so the pipes close
	mu.Lock()
	killCall(cmd.Process.Pid)
	mu.Unlock()
	wg.Wait()
	_ = outR.Close()
	_ = errR.Close()

	ex := runnerproto.Frame{T: runnerproto.TExit, StderrTail: tail.String(), DurationMS: time.Since(began).Milliseconds()}
	mu.Lock()
	ex.Limit, finished = reason, true
	mu.Unlock()
	ex.CPUMS, ex.MaxRSS = usage.cpuMS, usage.maxRSS
	if su, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
		if ms := (su.Utime.Nano() + su.Stime.Nano()) / 1e6; ms > ex.CPUMS {
			ex.CPUMS = ms
		}
	}
	var ee *exec.ExitError
	switch {
	case werr == nil:
	case errors.As(werr, &ee):
		ws := ee.Sys().(syscall.WaitStatus)
		if ws.Signaled() {
			ex.Code, ex.Signal = -1, ws.Signal().String()
			if ex.Limit == "" {
				switch ws.Signal() {
				case syscall.SIGKILL: // nobody here killed it: the kernel did, out of memory
					ex.Limit = runnerproto.LimitMemory
				case syscall.SIGXCPU:
					ex.Limit = runnerproto.LimitCPU
				}
			}
		} else {
			ex.Code = ws.ExitStatus()
		}
	default:
		ex.Code = -1
		ex.StderrTail = werr.Error()
	}
	if ex.Limit == "" {
		ex.Stdout = stdout
	}
	return ex
}

// layOut writes the folder of a script: files read-only under scripts, an empty tmp. A path must be
// clean and relative, the entry must be one of the files.
func layOut(scripts, tmp string, files []runnerproto.File, entry string) error {
	if err := os.MkdirAll(scripts, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	found := false
	var dirs []string
	for _, f := range files {
		if !cleanRel(f.Path) {
			return fmt.Errorf("bad path of a script file: %q", f.Path)
		}
		if f.Path == entry {
			found = true
		}
		p := filepath.Join(scripts, filepath.FromSlash(f.Path))
		if d := filepath.Dir(p); d != scripts {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return err
			}
			dirs = append(dirs, d)
		}
		if err := os.WriteFile(p, []byte(f.Data), 0o444); err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("the script %q is not among its files", entry)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Chmod(dirs[i], 0o555)
	}
	return os.Chmod(scripts, 0o555)
}

// writeInputs writes the files of the call into tmp/inputs, each checked by its size and hash: a script
// counts on exactly what the run read or does not run.
func writeInputs(tmp string, inputs []runnerproto.Input) error {
	if len(inputs) == 0 {
		return nil
	}
	dir := filepath.Join(tmp, "inputs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, in := range inputs {
		if !cleanRel(in.Name) || strings.Contains(in.Name, "/") {
			return fmt.Errorf("bad name of an input: %q", in.Name)
		}
		sum := sha256.Sum256(in.Data)
		if int64(len(in.Data)) != in.Bytes || hex.EncodeToString(sum[:]) != in.SHA256 {
			return fmt.Errorf("input %s does not match its size and hash", in.Name)
		}
		if err := os.WriteFile(filepath.Join(dir, in.Name), in.Data, 0o444); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0o555)
}

// cleanRel says whether p is a clean relative path inside its folder.
func cleanRel(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || path.Clean(p) != p {
		return false
	}
	for _, s := range strings.Split(p, "/") {
		if s == ".." || s == "." {
			return false
		}
	}
	return true
}

// scriptEnv is the whole environment of a script: nothing of the runner's own.
func scriptEnv(tmp string, decl map[string]string) []string {
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + tmp, "TMPDIR=" + tmp, "LANG=C.UTF-8"}
	for k, v := range decl {
		if strings.HasPrefix(k, "CHARTER_") || strings.ContainsAny(k, "=\x00") {
			continue
		}
		env = append(env, k+"="+v)
	}
	return env
}

// tailBuf keeps the last max bytes written to it.
type tailBuf struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.b), "?")
}
