package install

import (
	"context"
	"errors"
	"os"
	"strconv"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// Status reads the installation record and observes the cell without repair.
func Status(ctx context.Context, root string) (StatusResult, error) {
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
	s, err := cell.Status(ctx)
	if ctx.Err() != nil {
		return StatusResult{}, StatusCancelled
	}
	if err != nil || s.Manifest != nil && s.Manifest.InstallationID != id {
		return StatusResult{}, StatusUnreadable
	}
	result := StatusResult{InstallationID: id, State: statusState(s), Ready: s.ServerReady && s.WorkerReady}
	if s.Manifest != nil {
		result.AccountID = s.Manifest.AccountID
		result.Endpoint = "http://127.0.0.1:" + strconv.Itoa(s.Manifest.Ports.ServerAPI)
	}
	return result, nil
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
