//go:build !windows

// This program gives cmd/go a wrapper whose child's output reader can stall,
// stop reading altogether, or leave after the first line.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func main() { os.Exit(run()) }

func run() int {
	mode := os.Getenv("STORE_FIXTURE_PROXY_MODE")
	coord := os.Getenv("STORE_FIXTURE_COORD")
	if len(os.Args) < 2 {
		return 3
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return 3
	}
	defer reader.Close()
	defer writer.Close()
	var padding int64
	if mode == "blocked" || mode == "pause" {
		padding, err = fillPipe(writer)
		if err != nil {
			return 3
		}
	}
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Stdout, cmd.Stderr = writer, writer
	if err := cmd.Start(); err != nil {
		return 3
	}
	_ = writer.Close()
	var interrupted time.Time
	switch mode {
	case "slow":
		err = slowRead(reader, filepath.Join(coord, "proxy-copy"))
	case "pause":
		err = pauseRead(reader, coord, padding)
	case "replay":
		interrupted, err = interruptReplay(reader, coord, cmd.Process)
	case "close":
		var first []byte
		first, err = readFirstLine(bufio.NewReaderSize(reader, firstLineLimit))
		_ = reader.Close()
		if err == nil {
			err = os.WriteFile(filepath.Join(coord, "first-line"), first, 0600)
		}
	}
	if err != nil {
		_ = reader.Close()
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return 3
	}
	if !interrupted.IsZero() {
		elapsed := time.Since(interrupted).String()
		if os.WriteFile(filepath.Join(coord, "replay-interruption"), []byte(elapsed), 0600) != nil {
			return 3
		}
	}
	status := 0
	if waitErr != nil {
		var exit *exec.ExitError
		if !errors.As(waitErr, &exit) {
			return 3
		}
		status = exit.ExitCode()
	}
	if os.WriteFile(filepath.Join(coord, "proxy-status"), []byte(strconv.Itoa(status)), 0600) != nil || status < 0 {
		return 3
	}
	return status
}

const firstLineLimit = 1024

func readFirstLine(reader *bufio.Reader) ([]byte, error) {
	part, err := reader.ReadSlice('\n')
	first := bytes.Clone(part)
	for errors.Is(err, bufio.ErrBufferFull) {
		_, err = reader.ReadSlice('\n')
	}
	return first, err
}

func pauseRead(reader *os.File, coord string, padding int64) error {
	delay, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_PROXY_DELAY"))
	if err != nil {
		return err
	}
	deadline := time.Now().Add(8 * delay)
	for {
		started, err := os.Stat(filepath.Join(coord, "pause-start"))
		if err == nil {
			time.Sleep(time.Until(started.ModTime().Add(8 * delay / 5)))
			break
		}
		if !os.IsNotExist(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(delay / 500)
	}
	if _, err := io.CopyN(io.Discard, reader, padding); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(coord, "proxy-resumed"), nil, 0600); err != nil {
		return err
	}
	_, err = io.Copy(os.Stdout, reader)
	return err
}

func interruptReplay(reader *os.File, coord string, runner *os.Process) (time.Time, error) {
	buffered := bufio.NewReaderSize(reader, firstLineLimit)
	first, err := readFirstLine(buffered)
	if err != nil || string(first) != "fixture replay has begun\n" {
		return time.Time{}, errors.New("missing replay marker")
	}
	evidence, err := os.ReadFile(filepath.Join(coord, "ready"))
	if err != nil {
		return time.Time{}, err
	}
	var worker, parent int
	if _, err := fmt.Sscan(string(evidence), &worker, &parent); err != nil || parent != runner.Pid || worker <= 1 ||
		syscall.Kill(worker, 0) != syscall.ESRCH {
		return time.Time{}, errors.New("worker was not reaped before replay")
	}
	started := time.Now()
	if err := runner.Signal(syscall.SIGTERM); err != nil {
		return time.Time{}, err
	}
	_, err = io.Copy(os.Stdout, buffered)
	return started, err
}

func slowRead(reader *os.File, path string) error {
	delay, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_PROXY_DELAY"))
	if err != nil {
		return err
	}
	copyFile, err := os.Create(path)
	if err != nil {
		return err
	}
	defer copyFile.Close()
	out := io.MultiWriter(copyFile, os.Stdout)
	var buffer [1024]byte
	read := 0
	paused := false
	for {
		n, err := io.ReadFull(reader, buffer[:])
		if n > 0 {
			if _, writeErr := out.Write(buffer[:n]); writeErr != nil {
				return writeErr
			}
			read += n
			if read >= 72*len(buffer) && !paused {
				paused = true
				time.Sleep(delay + delay/8)
			}
			time.Sleep(delay / 512)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func fillPipe(writer *os.File) (int64, error) {
	fd := int(writer.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		return 0, err
	}
	var data [4096]byte
	var size int64
	for {
		n, err := syscall.Write(fd, data[:])
		if err == syscall.EAGAIN {
			return size, syscall.SetNonblock(fd, false)
		}
		if err != nil && err != syscall.EINTR {
			return 0, err
		}
		if n > 0 {
			size += int64(n)
		}
	}
}
