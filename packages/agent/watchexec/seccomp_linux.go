package watchexec

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

// 🔑 Landlock does not cover a file's metadata. A command under the rule set
// can still change the mode, the owner, the times and the extended
// attributes of any file that the person owns. A chmod of ~/.ssh, or of
// auth.json to world-readable, changes the disk as surely as a write. So the
// child also takes a seccomp filter that refuses each of those calls with
// EPERM, inside the state directory too.

// metaCalls (seccomp_<arch>.go) is the list of calls that change metadata on
// this architecture, and auditArch is the architecture the filter accepts.

// sideCalls are refused on every architecture, because each one reaches
// around the rest of the confinement.
//
//   - io_uring submits work without a system call for each operation. Its
//     IORING_OP_SETXATTR and IORING_OP_FSETXATTR change metadata that no call
//     in metaCalls would show. No watcher needs io_uring.
//   - setsid and setpgid move a process out of the command's process group,
//     and the group kill at the end of a check would then miss it. A
//     non-interactive sh -c does no job control, so it never calls either.
var sideCalls = []uintptr{
	unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER,
	unix.SYS_SETSID, unix.SYS_SETPGID,
}

// deniedCalls is every call that the filter refuses with EPERM.
func deniedCalls() []uintptr {
	return append(append([]uintptr{}, metaCalls...), sideCalls...)
}

// x32Bit marks an x32 call on amd64. The filter refuses each such call,
// because an x32 number would pass a test for the amd64 number of the same
// call.
const x32Bit = 0x40000000

// The ioctl requests that change a file's inode flags or its extended
// attributes of the fsxattr kind: chattr and xfs_io. Landlock's IOCTL_DEV
// covers devices alone, and these act on a regular file.
const (
	fsIocSetflags   = 0x40086602 // FS_IOC_SETFLAGS, _IOW('f', 2, long)
	fsIoc32Setflags = 0x40046602 // FS_IOC32_SETFLAGS, _IOW('f', 2, int)
	fsIocFssetxattr = 0x401c5820 // FS_IOC_FSSETXATTR, _IOW('X', 32, struct fsxattr)
)

var deniedIoctls = []uint32{fsIocSetflags, fsIoc32Setflags, fsIocFssetxattr}

// bpfOp is one instruction of the program, with its jumps by label.
type bpfOp struct {
	code   uint16
	k      uint32
	jt, jf string
	label  string
}

// assemble turns ops into the kernel's form. A jump names the label of the
// instruction that it reaches, and an empty name is the next instruction.
func assemble(ops []bpfOp) []unix.SockFilter {
	at := map[string]int{}
	for i, o := range ops {
		if o.label != "" {
			at[o.label] = i
		}
	}
	off := func(i int, label string) uint8 {
		if label == "" {
			return 0
		}
		return uint8(at[label] - i - 1)
	}
	out := make([]unix.SockFilter, len(ops))
	for i, o := range ops {
		out[i] = unix.SockFilter{Code: o.code, K: o.k, Jt: off(i, o.jt), Jf: off(i, o.jf)}
	}
	return out
}

// seccompFilter builds the program. An unknown architecture kills the
// process. A call in deniedCalls, and an ioctl whose request is in
// deniedIoctls, returns EPERM. Every other call passes.
func seccompFilter() []unix.SockFilter {
	const (
		ldAbs = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		jeq   = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jge   = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
		ret   = unix.BPF_RET | unix.BPF_K
		// The offsets in struct seccomp_data: nr, arch, and the low word of
		// args[1] on a little-endian machine. An ioctl request is an
		// unsigned int, so the kernel reads the low word alone.
		offNr    = 0
		offArch  = 4
		offArg1  = 24
		deny     = "deny"
		ioctlChk = "ioctl"
	)
	ops := []bpfOp{
		{code: ldAbs, k: offArch},
		{code: jeq, k: auditArch, jt: "nr", jf: ""},
		{code: ret, k: unix.SECCOMP_RET_KILL_PROCESS},
		{code: ldAbs, k: offNr, label: "nr"},
	}
	if x32Check {
		ops = append(ops, bpfOp{code: jge, k: x32Bit, jt: deny})
	}
	ops = append(ops, bpfOp{code: jeq, k: uint32(unix.SYS_IOCTL), jt: ioctlChk})
	for _, nr := range deniedCalls() {
		ops = append(ops, bpfOp{code: jeq, k: uint32(nr), jt: deny})
	}
	ops = append(ops,
		bpfOp{code: ret, k: unix.SECCOMP_RET_ALLOW},
		bpfOp{code: ldAbs, k: offArg1, label: ioctlChk},
	)
	for _, req := range deniedIoctls {
		ops = append(ops, bpfOp{code: jeq, k: req, jt: deny})
	}
	ops = append(ops,
		bpfOp{code: ret, k: unix.SECCOMP_RET_ALLOW},
		bpfOp{code: ret, k: uint32(unix.SECCOMP_RET_ERRNO | (uint32(unix.EPERM) & 0xffff)), label: deny},
	)
	return assemble(ops)
}

// refuseMetadata installs the filter on this thread. no_new_privs must be
// set first.
func refuseMetadata() error {
	prog := seccompFilter()
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&fprog)), 0, 0); err != nil {
		return fmt.Errorf("seccomp: %w", err)
	}
	return nil
}
