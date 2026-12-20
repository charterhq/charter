//go:build linux

package runner

import (
	"fmt"
	"unsafe"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

// enosys answers a call with ENOSYS: glibc then falls back to an older call it can make.
var enosys = seccomp.Action(uint32(seccomp.ActionErrno) | uint32(unix.ENOSYS))

// denied are calls a script never makes: namespaces and mounts, tracing and the memory of other
// processes, System V IPC and POSIX queues (a channel between calls), io_uring (it opens sockets past
// the filter), keys of the kernel, bpf, userfaultfd and perf.
var denied = []string{
	"unshare", "setns", "mount", "umount2", "pivot_root", "chroot",
	"ptrace", "process_vm_readv", "process_vm_writev", "kcmp", "pidfd_open", "pidfd_getfd", "pidfd_send_signal",
	"tkill",
	"shmget", "shmat", "shmctl", "semget", "semop", "semctl", "msgget", "msgsnd", "msgrcv", "msgctl",
	"mq_open", "mq_unlink", "mq_timedsend", "mq_timedreceive", "mq_notify", "mq_getsetattr",
	"io_uring_setup", "io_uring_enter", "io_uring_register",
	"bpf", "keyctl", "add_key", "request_key", "userfaultfd", "perf_event_open",
	// surface of the kernel no script needs, where an architecture has the call
	"modify_ldt", "vmsplice", "process_madvise", "process_mrelease", "memfd_secret", "open_by_handle_at", "name_to_handle_at",
	"fsopen", "fsconfig", "fsmount", "fspick", "open_tree", "move_mount", "mount_setattr",
	"landlock_create_ruleset", "landlock_add_rule", "landlock_restrict_self", "kexec_load", "kexec_file_load",
}

func when(name string, arg uint32, op seccomp.Operation, v uint64) seccomp.NameWithConditions {
	return seccomp.NameWithConditions{Name: name, Conditions: seccomp.ArgumentConditions{{Argument: arg, Operation: op, Value: v}}}
}

// Policy is the filter of a script (contracts/sandbox.md): everything is allowed but the listed calls.
// A socket is only a unix one; a signal or a limit never reaches the runner (pid 1) or every process
// (pid -1); clone makes no namespace, clone3 answers ENOSYS (its flags are behind a pointer).
func Policy() seccomp.Policy {
	var conds []seccomp.NameWithConditions
	conds = append(conds,
		when("socket", 0, seccomp.NotEqual, unix.AF_UNIX),
		when("socketpair", 0, seccomp.NotEqual, unix.AF_UNIX),
	)
	for _, sc := range []string{"kill", "tgkill", "rt_sigqueueinfo", "rt_tgsigqueueinfo"} {
		conds = append(conds,
			when(sc, 0, seccomp.Equal, 1),
			when(sc, 0, seccomp.Equal, 0xFFFFFFFF),
			when(sc, 0, seccomp.Equal, 0xFFFFFFFFFFFFFFFF),
		)
	}
	for _, sc := range []string{"prlimit64", "sched_setaffinity", "sched_setscheduler", "sched_setparam", "sched_setattr"} {
		conds = append(conds, when(sc, 0, seccomp.NotEqual, 0))
	}
	// setpriority and ioprio_set take (which, who, …): a script sets only its own process – PRIO_USER
	// with who 0 is every process of the user, the runner too
	conds = append(conds,
		when("setpriority", 0, seccomp.NotEqual, unix.PRIO_PROCESS), when("setpriority", 1, seccomp.NotEqual, 0),
		when("ioprio_set", 0, seccomp.NotEqual, ioprioWhoProcess), when("ioprio_set", 1, seccomp.NotEqual, 0),
	)
	// a signal sent by the kernel on I/O of a file a script owns would reach whoever it names: the runner
	for _, cmd := range []uint64{unix.F_SETOWN, unix.F_SETOWN_EX, unix.F_SETSIG} {
		conds = append(conds, when("fcntl", 1, seccomp.Equal, cmd))
	}
	for _, cmd := range []uint64{fioSetOwn, unix.SIOCSPGRP} {
		conds = append(conds, when("ioctl", 1, seccomp.Equal, cmd))
	}
	ns := uint64(unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS | unix.CLONE_NEWIPC |
		unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET)
	conds = append(conds, when("clone", 0, seccomp.BitsSet, ns))
	return seccomp.Policy{
		DefaultAction: seccomp.ActionAllow,
		Syscalls: []seccomp.SyscallGroup{
			{Action: enosys, Names: []string{"clone3"}},
			{Action: seccomp.ActionErrno, Names: present(denied)},
			{Action: seccomp.ActionErrno, NamesWithCondtions: conds},
		},
	}
}

// ioprioWhoProcess is IOPRIO_WHO_PROCESS of ioprio_set; fioSetOwn is FIOSETOWN of ioctl.
const (
	ioprioWhoProcess = 1
	fioSetOwn        = 0x8901
)

// present are the calls of names the architecture has: the library refuses a name it does not know.
func present(names []string) []string {
	native, err := arch.GetInfo("")
	if err != nil {
		return names
	}
	var out []string
	for _, n := range names {
		if _, ok := native.SyscallNames[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

// signalGuard refuses a signal to the runner (pid 1) or to every process (-1) by the low 32 bits of the
// first argument, as the kernel reads a pid_t: the conditions of the library compare all 64 bits, so
// 0x100000001 would pass them.
func signalGuard(native *arch.Info) []bpf.Instruction {
	nr := func(name string) uint32 { return uint32(native.SyscallNames[name]) }
	return []bpf.Instruction{
		bpf.LoadAbsolute{Off: 0, Size: 4}, // seccomp_data.nr
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: nr("kill"), SkipTrue: 4},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: nr("tgkill"), SkipTrue: 3},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: nr("rt_sigqueueinfo"), SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: nr("rt_tgsigqueueinfo"), SkipTrue: 1},
		bpf.Jump{Skip: 5},
		bpf.LoadAbsolute{Off: 16, Size: 4}, // the low half of args[0] on a little-endian architecture
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 1, SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 0xFFFFFFFF, SkipTrue: 1},
		bpf.Jump{Skip: 1},
		bpf.RetConstant{Val: uint32(seccomp.ActionErrno) | uint32(unix.EPERM)},
	}
}

// program is the filter as the kernel takes it. The library sends a call of another architecture to
// the default action, and ours allows: on amd64 a script would make i386 calls (int 0x80) past every
// rule, on arm64 aarch32 ones. A call of any architecture but the native one kills the script first.
func program() ([]bpf.Instruction, error) {
	native, err := arch.GetInfo("")
	if err != nil {
		return nil, err
	}
	p := Policy()
	insts, err := p.Assemble()
	if err != nil {
		return nil, err
	}
	guard := []bpf.Instruction{
		bpf.LoadAbsolute{Off: 4, Size: 4}, // seccomp_data.arch
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: uint32(native.ID), SkipTrue: 1},
		bpf.RetConstant{Val: uint32(seccomp.ActionKillProcess)},
	}
	guard = append(guard, signalGuard(native)...)
	return append(guard, insts...), nil
}

// loadFilter sets no_new_privs and installs the filter on every thread of the process.
func loadFilter() error {
	insts, err := program()
	if err != nil {
		return err
	}
	raw, err := bpf.Assemble(insts)
	if err != nil {
		return err
	}
	filter := make([]unix.SockFilter, len(raw))
	for i, in := range raw {
		filter[i] = unix.SockFilter{Code: in.Op, Jt: in.Jt, Jf: in.Jf, K: in.K}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	r, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog)))
	if e != 0 {
		return e
	}
	if r != 0 {
		return fmt.Errorf("thread %d takes no filter", r)
	}
	return nil
}
