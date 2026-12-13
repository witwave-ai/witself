package main

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"
)

const standaloneSpoolRefusalLine = "witself-server: WITSELF_LOCAL_SPOOL_DIR must be a private directory owned by the current user, distinct from the process temporary directory"

type standaloneRefusal uint8

const (
	standaloneNoRefusalLine standaloneRefusal = iota
	standaloneSpoolRefusal
	standaloneUnclassifiedRefusal
)

type standaloneRestartDiagnostic struct {
	refusal   standaloneRefusal
	closed    bool
	elapsed   time.Duration
	atClosure standaloneRestartExit
}

// The scanner owns refusal until it closes the publication channel. Extra
// diagnostic lines make a single refusal ambiguous, even if one line matches.
func (d *standaloneRestartDiagnostic) observeLine(line string) {
	if d.refusal == standaloneNoRefusalLine && line == standaloneSpoolRefusalLine {
		d.refusal = standaloneSpoolRefusal
		return
	}
	d.refusal = standaloneUnclassifiedRefusal
}

func (d *standaloneRestartDiagnostic) observeClosure(p *standaloneProcess, now time.Time) {
	d.closed = true
	d.elapsed = now.Sub(p.launched)
	select {
	case <-p.done:
		d.atClosure = standaloneRestartProcessExit(p.state)
	default:
	}
}

func (d *standaloneRestartDiagnostic) suffix(natural standaloneRestartExit) string {
	if !d.closed {
		return ""
	}
	observation := "child exit unobserved before cleanup"
	detail := ""
	switch {
	case d.atClosure.observed:
		observation = "child exit already observed at publication closure"
		detail = d.atClosure.detail()
	case natural.observed:
		observation = "child exit observed during natural wait"
		detail = natural.detail()
	}
	refusal := "no recognized typed refusal"
	if d.refusal == standaloneSpoolRefusal {
		refusal = "typed refusal: local_spool_invalid"
	}
	return fmt.Sprintf(" (elapsed %ds, %s%s, %s)", d.elapsed/time.Second, observation, detail, refusal)
}

type standaloneRestartExit struct {
	observed bool
	code     int
	signal   syscall.Signal
}

func standaloneRestartProcessExit(state *os.ProcessState) standaloneRestartExit {
	if state == nil {
		return standaloneRestartExit{observed: true, code: -1}
	}
	return standaloneRestartObservedExit(state.ExitCode(), state.Sys())
}

func standaloneRestartObservedExit(code int, state any) standaloneRestartExit {
	exit := standaloneRestartExit{observed: true, code: code}
	if wait, ok := state.(interface {
		Signaled() bool
		Signal() syscall.Signal
	}); ok && wait.Signaled() {
		exit.signal = wait.Signal()
	}
	return exit
}

func (e standaloneRestartExit) detail() string {
	switch {
	case e.code >= 0:
		return fmt.Sprintf(", exit status %d", e.code)
	case e.signal > 0:
		return fmt.Sprintf(", signal %d", e.signal)
	default:
		return ", exit status unavailable"
	}
}

type standaloneSyntheticWaitSignal struct{}

func (standaloneSyntheticWaitSignal) Signaled() bool         { return true }
func (standaloneSyntheticWaitSignal) Signal() syscall.Signal { return 15 }

func TestStandaloneRestartDiagnostic(t *testing.T) {
	const unobserved = " (elapsed 0s, child exit unobserved before cleanup, no recognized typed refusal)"
	const emitted = "witself-server: WITSELF_LOCAL_SPOOL_DIR must be a private directory owned by the current user, distinct from the process temporary directory"
	for _, row := range []struct {
		name         string
		atClosure    bool
		afterClosure bool
		natural      standaloneRestartExit
		afterWait    bool
		elapsed      time.Duration
		lines        []string
		want         string
	}{
		{name: "already_exited", atClosure: true,
			want: " (elapsed 0s, child exit already observed at publication closure, exit status unavailable, no recognized typed refusal)"},
		{name: "late_exit", afterClosure: true,
			want: " (elapsed 0s, child exit observed during natural wait, exit status unavailable, no recognized typed refusal)"},
		{name: "nonzero_status", natural: standaloneRestartObservedExit(17, nil),
			want: " (elapsed 0s, child exit observed during natural wait, exit status 17, no recognized typed refusal)"},
		{name: "cleanup_only", afterWait: true, want: unobserved},
		{name: "zero_status", natural: standaloneRestartObservedExit(0, nil),
			want: " (elapsed 0s, child exit observed during natural wait, exit status 0, no recognized typed refusal)"},
		{name: "signal", natural: standaloneRestartObservedExit(-1, standaloneSyntheticWaitSignal{}),
			want: " (elapsed 0s, child exit observed during natural wait, signal 15, no recognized typed refusal)"},
		{name: "elapsed_seconds", elapsed: 2900 * time.Millisecond,
			want: " (elapsed 2s, child exit unobserved before cleanup, no recognized typed refusal)"},
		{name: "recognized", lines: []string{emitted},
			want: " (elapsed 0s, child exit unobserved before cleanup, typed refusal: local_spool_invalid)"},
		{name: "unknown", lines: []string{"unclassified fixture detail"}, want: unobserved},
		{name: "misleading", lines: []string{emitted + " "}, want: unobserved},
		{name: "wrapped", lines: []string{"outer refusal: " + emitted}, want: unobserved},
		{name: "extra_text", lines: []string{emitted + ": fixture detail"}, want: unobserved},
		{name: "conflicting", lines: []string{emitted, "different fixture diagnostic"}, want: unobserved},
		{name: "ambiguous", lines: []string{"preceding fixture diagnostic", emitted}, want: unobserved},
		{name: "repeated", lines: []string{emitted, emitted}, want: unobserved},
	} {
		t.Run(row.name, func(t *testing.T) {
			launch := time.Unix(0, 0)
			publication := make(chan string)
			close(publication)
			p := &standaloneProcess{launched: launch, published: publication, done: make(chan struct{}), naturalExit: row.natural}
			var diagnostic standaloneRestartDiagnostic
			for _, line := range row.lines {
				diagnostic.observeLine(line)
			}
			if diagnostic.suffix(p.naturalExit) != "" {
				t.Fatal("diagnostic appeared without publication closure")
			}
			if row.atClosure || row.afterClosure {
				_, err := p.awaitStartup(context.Background(), func(ctx context.Context, lines <-chan string) error {
					if row.atClosure {
						close(p.done)
					}
					_, err := standalonePublication(ctx, lines)
					diagnostic.observeClosure(p, launch.Add(row.elapsed))
					if row.afterClosure {
						close(p.done)
					}
					return err
				})
				if err != errStandaloneNoPublication {
					t.Fatal("startup lost the publication-closure result")
				}
			} else {
				diagnostic.observeClosure(p, launch.Add(row.elapsed))
			}
			if row.afterWait {
				close(p.done)
			}
			if diagnostic.suffix(p.naturalExit) != row.want {
				t.Fatal("unexpected synthetic restart diagnostic")
			}
		})
	}
}
