//go:build linux

package runner

import (
	"encoding/binary"
	"testing"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

// data is seccomp_data as the BPF machine reads it: words in network order, the low half of an
// argument first.
func data(auditArch uint32, nr int, args ...uint64) []byte {
	b := make([]byte, 64)
	binary.BigEndian.PutUint32(b[0:], uint32(nr))
	binary.BigEndian.PutUint32(b[4:], auditArch)
	for i, a := range args {
		binary.BigEndian.PutUint32(b[16+8*i:], uint32(a))
		binary.BigEndian.PutUint32(b[20+8*i:], uint32(a>>32))
	}
	return b
}

// A script changes the priority of itself only; a call of another architecture (i386 on amd64,
// aarch32 on arm64) kills it before any rule: the library would send it to the default action, which
// allows.
func TestFilter(t *testing.T) {
	insts, err := program()
	if err != nil {
		t.Fatal(err)
	}
	vm, err := bpf.NewVM(insts)
	if err != nil {
		t.Fatal(err)
	}
	native, _ := arch.GetInfo("")
	run := func(b []byte) seccomp.Action {
		out, err := vm.Run(b)
		if err != nil {
			t.Fatal(err)
		}
		return seccomp.Action(out)
	}
	sock := native.SyscallNames["socket"]
	if got := run(data(uint32(native.ID), sock, unix.AF_UNIX)); got != seccomp.ActionAllow {
		t.Fatalf("native unix socket: %#x", got)
	}
	if got := run(data(uint32(native.ID), sock, unix.AF_INET)); got&0xffff0000 != seccomp.ActionErrno {
		t.Fatalf("native inet socket: %#x", got)
	}
	id := uint32(native.ID)
	nr := func(name string) int { return native.SyscallNames[name] }
	for _, c := range []struct {
		name  string
		call  []byte
		allow bool
	}{
		// a script changes the priority of its own process only: not of pid 1, not of every process of the user
		{"setpriority of itself", data(id, nr("setpriority"), unix.PRIO_PROCESS, 0, 19), true},
		{"setpriority of pid 1", data(id, nr("setpriority"), unix.PRIO_PROCESS, 1, 19), false},
		{"setpriority of the user", data(id, nr("setpriority"), unix.PRIO_USER, 0, 19), false},
		{"ioprio_set of itself", data(id, nr("ioprio_set"), ioprioWhoProcess, 0, 7), true},
		{"ioprio_set of the user", data(id, nr("ioprio_set"), 3, 0, 7), false},
		// signals: pid 1 and -1 by the low 32 bits, as the kernel reads a pid_t
		{"kill of a child", data(id, nr("kill"), 42, 15), true},
		{"kill of a group of its own", data(id, nr("kill"), 0xFFFFFFFFFFFFFF9C, 15), true},
		{"kill of pid 1", data(id, nr("kill"), 1, 15), false},
		{"kill of pid 1 with high bits", data(id, nr("kill"), 0x100000001, 15), false},
		{"kill of every process with high bits", data(id, nr("kill"), 0x1FFFFFFFF, 9), false},
		{"tgkill of pid 1 with high bits", data(id, nr("tgkill"), 0x100000001, 1, 15), false},
		// a signal the kernel sends on I/O to whoever the script names
		{"fcntl F_SETOWN", data(id, nr("fcntl"), 3, unix.F_SETOWN, 1), false},
		{"fcntl F_SETSIG", data(id, nr("fcntl"), 3, unix.F_SETSIG, 10), false},
		{"fcntl F_GETFL", data(id, nr("fcntl"), 3, unix.F_GETFL), true},
		{"ioctl FIOSETOWN", data(id, nr("ioctl"), 3, fioSetOwn, 0), false},
		{"vmsplice", data(id, nr("vmsplice")), false},
	} {
		if got := run(c.call); (got == seccomp.ActionAllow) != c.allow {
			t.Errorf("%s: %#x, allow %v", c.name, got, c.allow)
		}
	}
	checked := 0
	for _, foreign := range []string{"386", "arm"} {
		f, err := arch.GetInfo(foreign)
		if err != nil || f.ID == native.ID {
			continue
		}
		checked++
		for _, nr := range []int{0, 1, 37, 102, 281, 359} { // whatever the number: kill, socketcall, socket
			if got := run(data(uint32(f.ID), nr, unix.AF_INET)); got != seccomp.ActionKillProcess {
				t.Fatalf("%s call %d: %#x", foreign, nr, got)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no foreign architecture to check")
	}
}

func uint32ToAction(a seccomp.Action) seccomp.Action { return a & 0xffff0000 }
