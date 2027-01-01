package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const errUpdateTargetVersions fixedCause = "update_target_versions_unreadable"

type updateVersionProgram struct{ path, digest string }

func (s updateStore) readUpdateTargetVersions(ctx context.Context) ([3]string, error) {
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil || log.pending == nil || log.pending.Operation != "update" || log.updateID == "" {
		return [3]string{}, errUpdateTargetVersions
	}
	prep, _, err := s.readUpdatePreparationSet(ctx, s.cell.path("journal", "updates", log.updateID))
	if err != nil {
		return [3]string{}, errUpdateTargetVersions
	}
	_, seen, err := s.readUpdateTicketProgress(ctx, prep)
	if err != nil {
		return [3]string{}, errUpdateTargetVersions
	}
	expected, _, ok := updateAttemptExpectations(seen, seen.progress.head.revision)
	if !ok || len(expected) != 4 {
		return [3]string{}, errUpdateTargetVersions
	}
	scope := updatePermitScope{prep.Initial.Scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data}
	permits, err := readUpdatePermits(ctx, s.scope.Root, scope)
	if err != nil {
		return [3]string{}, errUpdateTargetVersions
	}
	if _, ok := compareUpdateExitExpectations(permits, expected); !ok {
		return [3]string{}, errUpdateTargetVersions
	}
	var programs [3]updateVersionProgram
	for i, index := range [...]int{0, 2, 3} {
		intent := permits[expected[index].attempt].Intent
		programs[i] = updateVersionProgram{intent.Program, intent.ProgramDigest}
	}
	return s.measureTargetVersions(ctx, programs)
}

// The departure proof follows permits and surveys the operation directory.
// These runs need no permits: their working directory, executable and arguments
// stay outside the operation directory. The whole-cell census can see them,
// so Run waits for each child to exit, including on cancellation.
func (s updateStore) measureTargetVersions(ctx context.Context, programs [3]updateVersionProgram) ([3]string, error) {
	var files [3]*os.File
	for i, program := range programs {
		file, err := openUpdateCapacityEntry(s.hold.directories[0], program.path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY)
		if err != nil {
			return [3]string{}, errUpdateTargetVersions
		}
		defer func() { _ = file.Close() }()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return [3]string{}, errUpdateTargetVersions
		}
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err != nil || hex.EncodeToString(hash.Sum(nil)) != program.digest {
			return [3]string{}, errUpdateTargetVersions
		}
		files[i] = file
	}

	var versions [3]string
	for i, program := range programs {
		if !updateProcessHolds(ctx, s) {
			return [3]string{}, errUpdateTargetVersions
		}
		runCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
		output := make(updateVersionOutput, 0, updateVersionLimit+1)
		cmd, err := s.cell.command(runCtx, "/proc/self/fd/3", "--version")
		if err == nil {
			cmd.Args[0] = s.cell.path(program.path)
			cmd.ExtraFiles = []*os.File{files[i]}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Stdout = &output
			err = cmd.Run()
		}
		cancel()
		if err != nil || len(output) > updateVersionLimit {
			return [3]string{}, errUpdateTargetVersions
		}
		line := strings.TrimSpace(string(output))
		if line == "" || strings.ContainsAny(line, "\r\n\x00") || !utf8.ValidString(line) ||
			i == 0 && !postgresVersionPattern.MatchString(line) {
			return [3]string{}, errUpdateTargetVersions
		}
		versions[i] = line
	}
	if !updateProcessHolds(ctx, s) {
		return [3]string{}, errUpdateTargetVersions
	}
	return versions, nil
}

const updateVersionLimit = 1024

type updateVersionOutput []byte

// Keep draining after the cap so Run can wait for the program's real exit.
func (out *updateVersionOutput) Write(p []byte) (int, error) {
	n := min(len(p), updateVersionLimit+1-len(*out))
	*out = append(*out, p[:n]...)
	return len(p), nil
}
