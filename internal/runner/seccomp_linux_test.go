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

// A call of another architecture (i386 on amd64, aarch32 on arm64) kills the script before any rule:
// the library would send it to the default action, which allows.
func TestFilterForeignArch(t *testing.T) {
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
