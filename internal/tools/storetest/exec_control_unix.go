//go:build !windows

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

type signalCause struct{ signal os.Signal }

func (e signalCause) Error() string { return "interrupted" }

type runControl struct {
	ctx, output, conversion context.Context
	workerDrain             chan struct{}
	cancel                  context.CancelCauseFunc
	abandon, endConversion  context.CancelFunc
	delay                   time.Duration
	mu                      sync.Mutex
	active                  map[*os.Process]bool // true if the child receives relayed signals
	timer, converterTimer   *time.Timer
}

func interruptionContext(delay time.Duration) (*runControl, func() os.Signal) {
	signals := make(chan os.Signal, 32)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	ctx, cancel := context.WithCancelCause(context.Background())
	output, abandon := context.WithCancel(context.Background())
	conversion, endConversion := context.WithCancel(context.Background())
	control := &runControl{
		ctx: ctx, output: output, conversion: conversion, workerDrain: make(chan struct{}),
		cancel: cancel, abandon: abandon, endConversion: endConversion,
		delay: delay, active: make(map[*os.Process]bool),
	}
	stop := make(chan struct{})
	stopped := make(chan struct{})
	var first os.Signal
	go func() {
		defer close(stopped)
		for {
			select {
			case sig := <-signals:
				if first == nil {
					first = sig
				}
				control.interrupt(sig.(syscall.Signal), signalCause{sig})
			case <-stop:
				return
			}
		}
	}()
	return control, sync.OnceValue(func() os.Signal {
		// Join the receiver, then stop notification and restore inherited
		// dispositions before reading any signal received before the cutoff.
		close(stop)
		<-stopped
		signal.Stop(signals)
		sig := finalSignal(first, signals)
		if first == nil && sig != nil {
			control.interrupt(sig.(syscall.Signal), signalCause{sig})
		}
		return sig
	})
}

func finalSignal(first os.Signal, signals <-chan os.Signal) os.Signal {
	if first != nil {
		return first
	}
	select {
	case sig := <-signals:
		return sig
	default:
		return nil
	}
}

func (c *runControl) stopTimer() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.converterTimer.Stop()
	}
}

func (c *runControl) interrupt(sig syscall.Signal, cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() == nil {
		c.cancel(cause)
		c.timer = time.AfterFunc(c.delay/2, func() {
			c.kill(true)
			close(c.workerDrain)
		})
		// Give the converter time to finish at EOF after forced worker shutdown.
		// Reserve the last quarter of the delay for reaping and cleanup.
		c.converterTimer = time.AfterFunc(3*c.delay/4, func() {
			c.kill(false)
			c.endConversion()
			c.abandon()
		})
	}
	for child, relay := range c.active {
		if relay {
			_ = child.Signal(sig)
		}
	}
}

func (c *runControl) kill(relaySignals bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for child, relay := range c.active {
		if relay == relaySignals {
			_ = child.Kill()
		}
	}
}

func (c *runControl) remove(child *os.Process) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.active, child)
}

type consumerOutput struct {
	file    *os.File
	control *runControl
}

func newConsumerOutput(file *os.File, control *runControl) (*consumerOutput, error) {
	// Go terminates on EPIPE from standard output or error themselves.
	// A duplicate preserves the stream and gives us the write error instead.
	fd, err := syscall.Dup(int(file.Fd()))
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(fd)
	return &consumerOutput{file: os.NewFile(uintptr(fd), file.Name()), control: control}, nil
}

func (w *consumerOutput) Write(data []byte) (int, error) {
	if w.control.output.Err() != nil {
		return 0, w.control.output.Err()
	}
	// The inherited descriptor may block in the kernel. Its write must be
	// abandonable even when closing a descriptor cannot interrupt a write.
	data = bytes.Clone(data)
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := w.file.Write(data)
		done <- result{n, err}
	}()
	select {
	case written := <-done:
		if errors.Is(written.err, syscall.EPIPE) {
			w.control.interrupt(syscall.SIGTERM, syscall.EPIPE)
			w.control.abandon()
		}
		return written.n, written.err
	case <-w.control.output.Done():
		return 0, w.control.output.Err()
	}
}
