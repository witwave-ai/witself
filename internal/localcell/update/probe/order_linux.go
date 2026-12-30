//go:build linux

package probe

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func readProgramOrder(order programOrder) *Request {
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PG") {
			return nil
		}
	}
	// Claim the inherited descriptor before opening the directory can reuse it.
	const endpoint = 3
	if _, err := unix.FcntlInt(endpoint, unix.F_GETFD, 0); err != nil {
		return nil
	}
	link, err := OpenProgramLink(os.NewFile(endpoint, "proof endpoint"), order.Binding)
	if err != nil {
		return nil
	}
	c := order.Connection
	dir := openProgramDirectory(c)
	if dir == nil {
		_ = link.Close()
		return nil
	}
	b := order.Binding
	return &Request{
		Deadline: order.Deadline, HoldDeadline: order.Hold, Binding: b, Process: b.Process,
		Channel: link.Channel(),
		Acquire: Dial(DialInput{Directory: dir, Socket: c.Socket, Candidate: b.Candidate.Identity,
			Database: b.Candidate.Database, User: b.Candidate.Role, Password: c.Password, Marker: b.Candidate.Marker,
			PostmasterPID: c.PostmasterPID, PostmasterCreation: c.PostmasterCreation, PostmasterStart: c.PostmasterStart}),
		close: func() {
			_ = link.Close()
			_ = dir.Close()
		},
	}
}

func openProgramDirectory(c ProgramConnection) *os.File {
	const flags = unix.O_PATH | unix.O_NOFOLLOW | unix.O_DIRECTORY | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil
	}
	for name := range strings.SplitSeq(c.Directory[1:], "/") {
		next, err := unix.Openat(fd, name, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil
		}
		fd = next
	}
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || uint64(stat.Dev) != c.Device || stat.Ino != c.Inode {
		_ = unix.Close(fd)
		return nil
	}
	return os.NewFile(uintptr(fd), "proof socket directory")
}
