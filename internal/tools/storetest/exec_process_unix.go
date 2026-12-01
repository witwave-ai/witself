//go:build !windows

package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
)

// testDelay follows cmd/go/internal/test/test.go:836–840 (testWaitDelay).
// cmd/go owns the external watchdog at :850–854 (testKillTimeout).
// With no timeout, use one minute for shutdown and converter waits only.
func testDelay(timeout time.Duration) time.Duration {
	if timeout == 0 {
		return time.Minute
	}
	return max(5*time.Second, timeout/10)
}

type processResult struct {
	status            int
	signal            syscall.Signal
	expired, ioFailed bool
}

type process struct {
	control             *runControl
	child               *os.Process
	done                <-chan processResult
	drain               <-chan struct{}
	output              []*processPipe
	deadlineDuringDrain bool
	mu                  sync.Mutex
	silence             time.Duration
	waiting             outputWait
}

type processPipe struct {
	reader, writer *os.File
	sink           io.Writer
	done           chan error
}

func (p *processPipe) copy(child *process) error {
	defer func() { _ = p.reader.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := p.reader.Read(buf)
		if n != 0 {
			child.writing(true)
			_, err := p.sink.Write(buf[:n])
			child.writing(false)
			if err != nil {
				return err
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
	}
}

// Match cmd/go's exit-based WaitDelay. Pause the clock during the union of
// downstream writes after exit, including writes that began before exit.
// Both descriptors of a split capture share the same clock.
type outputWait struct {
	exited, writingSince time.Time
	credited             time.Duration
	writers              int
}

func (w *outputWait) trackWrite(start bool, now time.Time) bool {
	if start {
		w.writers++
		if w.writers == 1 {
			w.writingSince = now
			return true
		}
		return false
	}
	w.writers--
	if w.writers != 0 {
		return false
	}
	if !w.exited.IsZero() {
		begin := w.writingSince
		if begin.Before(w.exited) {
			begin = w.exited
		}
		w.credited += now.Sub(begin)
	}
	return true
}

// refresh updates all descriptors at once while mu is held.
func (p *process) refresh() {
	if p.silence <= 0 || p.waiting.exited.IsZero() {
		return
	}
	var limit time.Time
	if p.waiting.writers == 0 {
		limit = p.waiting.exited.Add(p.silence + p.waiting.credited)
	}
	for _, out := range p.output {
		_ = out.reader.SetReadDeadline(limit)
	}
}

func (p *process) writing(start bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waiting.trackWrite(start, time.Now()) {
		p.refresh()
	}
}

// startProcess passes only descriptors to the child. The process wait and the
// output drains have independent clocks. A nil stderr sink combines streams.
func startProcess(cmd *exec.Cmd, control *runControl, stdout, stderr io.Writer, relaySignals bool, prepare ...func() error) (*process, error) {
	var pipes []*processPipe
	for _, sink := range []io.Writer{stdout, stderr} {
		if sink == nil {
			break
		}
		reader, writer, err := os.Pipe()
		if err != nil {
			for _, p := range pipes {
				_ = p.reader.Close()
				_ = p.writer.Close()
			}
			return nil, err
		}
		pipes = append(pipes, &processPipe{reader: reader, writer: writer, sink: sink, done: make(chan error, 1)})
	}
	cmd.Stdout, cmd.Stderr = pipes[0].writer, pipes[len(pipes)-1].writer

	started := make(chan error, 1)
	done := make(chan processResult, 1)
	child := &process{control: control, done: done, output: pipes}
	child.drain = control.workerDrain
	if !relaySignals {
		child.drain = control.conversion.Done()
	}
	go func() {
		// Linux sends the parent-death signal when this thread exits.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		protectWorker(cmd)
		control.mu.Lock()
		err := control.ctx.Err()
		if err == nil && len(prepare) != 0 && prepare[0] != nil {
			err = prepare[0]()
		}
		if err == nil {
			err = cmd.Start()
			if err == nil {
				control.active[cmd.Process] = relaySignals
			}
		}
		control.mu.Unlock()
		started <- err
		if err == nil {
			waitErr := cmd.Wait()
			child.mu.Lock()
			child.waiting.exited = time.Now()
			child.refresh()
			child.mu.Unlock()
			done <- processStatus(waitErr)
		}
	}()
	err := <-started
	for _, pipe := range pipes {
		_ = pipe.writer.Close()
		if err != nil {
			_ = pipe.reader.Close()
		} else {
			go func() { pipe.done <- pipe.copy(child) }()
		}
	}
	if err != nil {
		return nil, err
	}
	child.child = cmd.Process
	return child, nil
}

func processStatus(err error) processResult {
	if err == nil {
		return processResult{}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		status, _ := exit.Sys().(syscall.WaitStatus)
		if status.Signaled() {
			sig := status.Signal()
			return processResult{status: 128 + int(sig), signal: sig}
		}
		return processResult{status: exit.ExitCode()}
	}
	return processResult{ioFailed: true}
}

func (p *process) wait(deadline time.Time, silence time.Duration) processResult {
	defer p.control.remove(p.child)
	p.mu.Lock()
	p.silence = silence
	p.refresh()
	p.mu.Unlock()
	var timer <-chan time.Time
	if !deadline.IsZero() {
		t := time.NewTimer(time.Until(deadline))
		defer t.Stop()
		timer = t.C
	}
	var result processResult
	select {
	case result = <-p.done:
	case <-p.control.ctx.Done():
		result = <-p.done
	case <-timer:
		result = p.stop()
		result.expired = true
	}
	var drainTimer <-chan time.Time
	if p.deadlineDuringDrain && !result.expired {
		drainTimer = timer
	}
	for _, out := range p.output {
		if result.expired {
			_ = out.reader.Close()
		}
		var err error
		select {
		case err = <-out.done:
		case <-p.drain:
			_ = out.reader.Close()
			err = <-out.done
		case <-drainTimer:
			result.expired = true
			_ = out.reader.Close()
			err = <-out.done
		}
		result.ioFailed = result.ioFailed || err != nil
	}
	// The last drain and its deadline may both be ready in the select.
	if p.deadlineDuringDrain && !deadline.IsZero() && !time.Now().Before(deadline) {
		result.expired = true
	}
	return result
}

func (p *process) stop() processResult {
	_ = p.child.Signal(syscall.SIGQUIT)
	timer := time.NewTimer(p.control.delay / 2)
	defer timer.Stop()
	select {
	case result := <-p.done:
		return result
	case <-timer.C:
		_ = p.child.Kill()
		return <-p.done
	}
}
