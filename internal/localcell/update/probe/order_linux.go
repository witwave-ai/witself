//go:build linux

package probe

import (
	"context"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/update"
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
	dial := DialInput{Directory: dir, Socket: c.Socket, Candidate: b.Candidate.Identity,
		Database: b.Candidate.Database, User: b.Candidate.Role, Password: c.Password, Marker: b.Candidate.Marker,
		PostmasterPID: c.PostmasterPID, PostmasterCreation: c.PostmasterCreation, PostmasterStart: c.PostmasterStart}
	closeOrder := func() { _ = link.Close(); _ = dir.Close() }
	if order.Migration != nil {
		if order.migrationRequest == nil {
			closeOrder()
			return nil
		}
		*order.migrationRequest = &MigrationRequest{run: func(execute migrationExecutor) int {
			defer closeOrder()
			return runMigration(order, link, dial, execute)
		}}
		return nil
	}
	return &Request{
		Deadline: order.Deadline, HoldDeadline: order.Hold, Binding: b, Process: b.Process,
		Channel: link.Channel(),
		Acquire: Dial(dial), close: closeOrder,
	}
}

func runMigration(order programOrder, link *ProgramLink, dial DialInput, execute migrationExecutor) int {
	ctx, cancel := context.WithDeadline(context.Background(), order.Deadline)
	defer cancel()
	migration := order.migrationOrder()
	grant, err := link.takeBoundGrant(ctx, &migration.Binding)
	if err != nil || execute == nil || !grant.Expires.Equal(order.Deadline) || !link.checkCurrent(ctx, order.Binding) {
		return 1
	}
	config, err := migrationConfig(ctx, dial, migration.Approval == update.MigrationNone)
	if err != nil {
		return 1
	}
	sent := false
	err = execute(ctx, config, migration, func(answer update.MigrationAnswer) error {
		if !link.checkCurrent(ctx, order.Binding) {
			sent = false
			return errProgramOrder
		}
		err := link.sendMigrationAnswer(ctx, migration, answer)
		sent = err == nil
		return err
	})
	if err != nil || !sent {
		return 1
	}
	return 0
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
