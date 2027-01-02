package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var errTargetPrograms = errors.New("update target programs unavailable")

// MigrateTargetRequest carries the staging request and the admitted pair.
type MigrateTargetRequest struct {
	Stage StageTargetRequest
	Pair  update.Pair
}

// MigrateTargetResult keeps what was reached, also beside an error.
type MigrateTargetResult struct {
	Stage    StageTargetResult
	Programs port.Programs
	Versions port.Versions
}

// MigrateTarget stages the target, measures its programs, starts its private
// PostgreSQL on the copy and carries out the one migration up to event 12.
//
// It opens no session, settles nothing and starts no abort. After any error the
// caller reads the facts again, aborts and gives the word.
//
// Idle names, the trust advance, S, I and C of one update use one
// WithUpdateSession callback, and SettleHandoff precedes the first publication.
// The caller gives this same session to the later half of the run.
func MigrateTarget(work context.Context, session trust.UpdateSession, local port.Local, req MigrateTargetRequest) (MigrateTargetResult, error) {
	staged, err := StageCandidate(work, session, local, req.Stage)
	return afterStage(work, local, req.Pair, staged, err)
}

// afterStage goes on only without an error. finishStage has already judged the
// outcome and gives an error for every S that is not proved.
func afterStage(work context.Context, local port.Local, pair update.Pair, staged StageTargetResult, stageErr error) (MigrateTargetResult, error) {
	result := MigrateTargetResult{Stage: staged}
	if stageErr != nil {
		return result, stageErr
	}
	programs, control, err := targetPrograms(staged.Generation)
	if err != nil {
		return result, err
	}
	result.Programs = programs
	if err := work.Err(); err != nil {
		return result, err
	}
	versions, err := local.MeasureTarget(work, programs)
	if err != nil {
		return result, err
	}
	result.Versions = versions
	if err := work.Err(); err != nil {
		return result, err
	}
	// The first private start reads the copy's control file with the target's program.
	if err := local.UseTarget(work, port.Target{
		Control: control.Digest, PostgreSQL: versions.PostgreSQL, Server: versions.Server, Worker: versions.Worker,
	}); err != nil {
		return result, err
	}
	if err := work.Err(); err != nil {
		return result, err
	}
	if err := local.StartCandidate(work, programs.PostgreSQL); err != nil {
		return result, err
	}
	if err := work.Err(); err != nil {
		return result, err
	}
	return result, local.MigrateCandidate(work, pair, programs.Server)
}

// targetPrograms finds the target's programs in the signed inventory. Map in
// hostentry/mapping.go makes the same paths: payload, generation, role, entry.
// It cannot be called here, because hostentry imports package localcell.
func targetPrograms(generation trust.Generation) (programs port.Programs, control port.Program, err error) {
	for _, want := range [...]struct {
		role, name string
		program    *port.Program
	}{
		{"postgresql", "postgresql/bin/postgres", &programs.PostgreSQL},
		{"postgresql", "postgresql/bin/pg_controldata", &control},
		{"server", "server/witself-server", &programs.Server},
		{"worker", "worker/witself-worker", &programs.Worker},
	} {
		present := false
		for _, component := range generation.Components {
			if component.Component.Role != want.role {
				continue
			}
			if present || component.Directory != want.role {
				return port.Programs{}, port.Program{}, errTargetPrograms
			}
			present = true
			for _, entry := range component.Component.Inventory {
				if entry.Path != want.name {
					continue
				}
				if want.program.Path != "" || !entry.Executable {
					return port.Programs{}, port.Program{}, errTargetPrograms
				}
				want.program.Path = "payload/" + generation.Name + "/" + want.role + "/" + want.name
				want.program.Digest = entry.SHA256
			}
		}
		if want.program.Path == "" {
			return port.Programs{}, port.Program{}, errTargetPrograms
		}
	}
	return programs, control, nil
}
