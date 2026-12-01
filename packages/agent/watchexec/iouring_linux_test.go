package watchexec

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ioUringTry calls io_uring_setup and prints its result for the test that
// started this binary.
func ioUringTry() {
	var params [120]byte
	fd, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, uintptr(unsafe.Pointer(&params[0])), 0)
	if errno != 0 {
		fmt.Printf("io_uring_setup: %v\n", error(errno))
		return
	}
	_ = unix.Close(int(fd))
	fmt.Println("io_uring_setup: allowed")
}
