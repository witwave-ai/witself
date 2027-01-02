package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const updateUnfinished = "update_unfinished"

var (
	errLocation = errors.New("location_invalid")
	errIdentity = errors.New("localcell: installation identity differs")
)

func launch(stderr io.Writer, marked bool) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stops, end := notifyStops(cancel)
	defer end()
	// A broken stderr pipe must not interrupt shutdown or change the exit status.
	// Ignoring SIGPIPE would also affect child processes.
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)

	executable, err := os.Executable()
	if err != nil {
		return finish(ctx, stderr, false, errLocation)
	}
	root, generation, ok := hostentry.ExecutableLayout(executable)
	if !ok {
		return finish(ctx, stderr, false, errLocation)
	}
	start, err := hostentry.OpenRunning(ctx, root, generation, executable, marked)
	if err != nil {
		return finish(ctx, stderr, false, err)
	}
	defer func() { _ = start.Close() }()
	if start.Handover != "" {
		end()
		return finish(ctx, stderr, false, handOver(ctx, stops, start.Handover, syscall.Exec))
	}
	// A unit names the installation it was rendered for. A unit left behind
	// must not start a later installation at the same root.
	if id, ok := os.LookupEnv(localcell.ServiceInstallationEnvironment); ok && id != start.Admission.InstallationID {
		_, _ = fmt.Fprintln(stderr, errIdentity)
		return 6
	}
	cell, err := localcell.New(start.Config)
	if err != nil {
		return finish(ctx, stderr, false, err)
	}
	if err := start.RecoverUpdate(ctx, cell); err != nil {
		return finish(ctx, stderr, false, err)
	}
	admitted, err := cell.RunAdmitted(ctx, start.Guard, start.Admission, start.Entry, start.Pair, start.Predecessor)
	return finish(ctx, stderr, admitted, err)
}

func notifyStops(cancel context.CancelFunc) (<-chan os.Signal, func()) {
	stops := make(chan os.Signal, 1)
	quit := make(chan struct{})
	done := make(chan struct{})
	signal.Notify(stops, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		defer close(done)
		select {
		case <-stops:
			cancel()
		case <-quit:
		}
	}()
	return stops, sync.OnceFunc(func() {
		signal.Stop(stops)
		close(quit)
		<-done
	})
}

func finish(ctx context.Context, stderr io.Writer, admitted bool, err error) int {
	switch {
	case err == nil, !admitted && ctx.Err() != nil:
		return 0
	case admitted:
		localcell.WriteServiceHostFailure(stderr, err, "unknown")
		_, _ = fmt.Fprintln(stderr, "witself-service-host: service failed")
		return 8
	case errors.Is(err, lockfile.ErrBusy):
		_, _ = fmt.Fprintln(stderr, "witself-service-host: installation is busy")
		return 7
	default:
		word := refusalWord(err)
		_, _ = fmt.Fprintln(stderr, "witself-service-host: start refused:", word)
		switch word {
		case updateUnfinished:
			_, _ = fmt.Fprintln(stderr, "witself-service-host: run witself local status with the same root")
		case string(trust.ReasonEntryInvalid):
			_, _ = fmt.Fprintln(stderr, "witself-service-host: if removal was interrupted, finish it with witself local remove")
			_, _ = fmt.Fprintln(stderr, "witself-service-host: otherwise, run witself local repair with the same root while stopped")
		}
		return 6
	}
}

func refusalWord(err error) string {
	var reason trust.Reason
	switch {
	case errors.Is(err, localcell.ErrUpdateOpen):
		return updateUnfinished
	case errors.Is(err, errLocation):
		return "location_invalid"
	case errors.As(err, &reason):
		return string(reason)
	case errors.Is(err, lockfile.ErrAbsent):
		return "lock_absent"
	case errors.Is(err, lockfile.ErrUnsafe):
		return "lock_invalid"
	case errors.Is(err, os.ErrNotExist):
		return "service_unprepared"
	case errors.Is(err, localcell.ErrServiceOwnershipConflict):
		return "service_mismatch"
	default:
		return "service_invalid"
	}
}
