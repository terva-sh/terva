package tools

import (
	"fmt"
	"io/fs"
	"os"
)

// notRegularError refuses a path that is not a regular file, or returns nil.
//
// 🚨 An open of a named pipe blocks in the kernel until a peer opens the
// other end, and no context reaches that syscall. A pipe that nobody serves
// wedges the tool call, and with it the whole turn. A swarm sub-agent sat in
// that open for a day and a half on a stale FIFO in a scratch directory. Its
// task could not end, and the swarm recap waits for every task in a batch.
// A socket or a device can stall the same way, so this refuses every
// non-regular type rather than pipes alone.
//
// info comes from os.Stat, which follows a symlink, so a link to a regular
// file passes. A directory is the caller's to report first, with its own
// message.
func notRegularError(shown string, info fs.FileInfo) error {
	if info.Mode().IsRegular() {
		return nil
	}
	return fmt.Errorf("%s is not a regular file (type %s). It is a pipe, a socket, or a device, and an open of it can wait forever. This tool works on regular files only", shown, fileKind(info.Mode()))
}

// refuseNotRegular stats path and refuses it when it exists and is not a
// regular file. A path that does not exist passes, so a caller that creates
// files keeps its own not-found handling.
func refuseNotRegular(path, shown string) error {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", shown)
	}
	return notRegularError(shown, info)
}

func fileKind(m fs.FileMode) string {
	switch {
	case m&fs.ModeNamedPipe != 0:
		return "named pipe"
	case m&fs.ModeSocket != 0:
		return "socket"
	case m&fs.ModeCharDevice != 0:
		return "character device"
	case m&fs.ModeDevice != 0:
		return "device"
	case m&fs.ModeIrregular != 0:
		return "irregular"
	}
	return m.Type().String()
}
