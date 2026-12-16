//go:build linux

package runner

import (
	seccomp "github.com/elastic/go-seccomp-bpf"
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
	for _, sc := range []string{"prlimit64", "setpriority", "sched_setaffinity", "sched_setscheduler", "sched_setparam", "sched_setattr"} {
		conds = append(conds, when(sc, 0, seccomp.NotEqual, 0))
	}
	ns := uint64(unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS | unix.CLONE_NEWIPC |
		unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET)
	conds = append(conds, when("clone", 0, seccomp.BitsSet, ns))
	return seccomp.Policy{
		DefaultAction: seccomp.ActionAllow,
		Syscalls: []seccomp.SyscallGroup{
			{Action: enosys, Names: []string{"clone3"}},
			{Action: seccomp.ActionErrno, Names: denied},
			{Action: seccomp.ActionErrno, NamesWithCondtions: conds},
		},
	}
}

// loadFilter sets no_new_privs and installs the filter on every thread of the process.
func loadFilter() error {
	return seccomp.LoadFilter(seccomp.Filter{NoNewPrivs: true, Flag: seccomp.FilterFlagTSync, Policy: Policy()})
}
