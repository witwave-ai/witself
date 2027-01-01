package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// Status reads the installation record and observes the cell without repair.
func Status(ctx context.Context, root string) (StatusResult, error) {
	return installationStatus(ctx, root, true)
}

func installationStatus(ctx context.Context, root string, observeHost bool) (StatusResult, error) {
	root, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return StatusResult{}, StatusRequestInvalid
	}
	record, err := trust.OpenRemoval(root)
	if errors.Is(err, os.ErrNotExist) {
		return StatusResult{}, StatusNotInstalled
	}
	if err != nil {
		return StatusResult{}, StatusUnreadable
	}
	id := record.ID()
	if record.Close() != nil {
		return StatusResult{}, StatusUnreadable
	}
	cell, err := localcell.New(localcell.Config{Root: root})
	if err != nil {
		return StatusResult{}, StatusUnreadable
	}
	var before, after localcell.ServiceHostObservation
	if observeHost {
		// Children can answer after the host dies. Public status brackets their
		// probes with lock-free observations, including while the cell is busy.
		before = cell.ObserveServiceHost(ctx)
	}
	s, err := cell.Status(ctx)
	if observeHost {
		after = cell.ObserveServiceHost(ctx)
	}
	if ctx.Err() != nil {
		return StatusResult{}, StatusCancelled
	}
	if err != nil || s.Manifest != nil && s.Manifest.InstallationID != id {
		return StatusResult{}, StatusUnreadable
	}
	ready := s.ServerReady && s.WorkerReady
	if observeHost {
		// Equal, verified observations mean no service was configured or one
		// host lived through the probes. New hosts can coexist briefly with
		// the previous children, and this snapshot can change after the read.
		ready = ready && before == after && after != (localcell.ServiceHostObservation{})
	}
	result := StatusResult{InstallationID: id, State: statusFault(cell, statusMark(root, statusState(s))), Ready: ready}
	if s.Manifest != nil {
		result.AccountID = s.Manifest.AccountID
		result.Endpoint = "http://127.0.0.1:" + strconv.Itoa(s.Manifest.Ports.ServerAPI)
	}
	return result, nil
}

// statusFault puts a fault before every state but the two that repair cannot
// change. Status without a readable service record keeps its answer.
func statusFault(cell *localcell.Cell, state string) string {
	if state == "busy" || state == "unfinished" {
		return state
	}
	if faulted, err := cell.ServiceFaulted(); err != nil || !faulted {
		return state
	}
	return "faulted"
}

func statusState(s localcell.Status) string {
	switch {
	case s.Locked:
		return "busy"
	case s.Manifest == nil || !s.Manifest.Installed || s.Manifest.RemovalRetained,
		s.Interrupted != nil && (s.Interrupted.Operation == "install" || s.Interrupted.Operation == "update"):
		return "unfinished"
	case s.Interrupted != nil:
		return "interrupted"
	}
	running, stopped := true, true
	for _, component := range []string{"postgres", "server", "worker"} {
		p := s.Processes[component]
		running = running && p.Alive && p.Matches
		stopped = stopped && !p.Alive
	}
	if running {
		return "running"
	}
	if stopped {
		if !s.PGDataPresent {
			// A removal that was cut off had already deleted the database.
			return "unfinished"
		}
		return "stopped"
	}
	return "partial"
}

// statusMark says unfinished for a stopped or interrupted cell without
// pg/PG_VERSION. A removal deletes that file before any other data, so from
// then on start and register refuse as well. Only a proven absence counts.
func statusMark(root, state string) string {
	if state != "stopped" && state != "interrupted" {
		return state
	}
	if _, err := os.Lstat(filepath.Join(root, "pg", "PG_VERSION")); errors.Is(err, os.ErrNotExist) {
		return "unfinished"
	}
	return state
}
