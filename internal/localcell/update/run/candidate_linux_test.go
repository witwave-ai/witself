package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var (
	candidateSteps    = []string{"MeasureTarget", "UseTarget", "StartCandidate", "MigrateCandidate"}
	candidateReplaced = trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchReplaced}
	candidatePair     = update.Pair{MigrationDigest: "admitted-migration"}
	candidateVersions = port.Versions{PostgreSQL: "postgres line", Server: "server line", Worker: "worker line"}
	candidatePrograms = port.Programs{
		PostgreSQL: port.Program{Path: "payload/stable-2-0123456789abcdef/postgresql/postgresql/bin/postgres", Digest: "digest-postgres"},
		Server:     port.Program{Path: "payload/stable-2-0123456789abcdef/server/server/witself-server", Digest: "digest-server"},
		Worker:     port.Program{Path: "payload/stable-2-0123456789abcdef/worker/worker/witself-worker", Digest: "digest-worker"},
	}
	candidateControl = port.Program{
		Path: "payload/stable-2-0123456789abcdef/postgresql/postgresql/bin/pg_controldata", Digest: "digest-control",
	}
)

// candidateGeneration has the four roles and every entry, so that no row is
// stopped by the lookup of the programs.
func candidateGeneration() trust.Generation {
	component := func(role string, entries ...trust.InventoryEntry) trust.GenerationComponent {
		return trust.GenerationComponent{Directory: role, Component: trust.Component{Role: role, Inventory: entries}}
	}
	program := func(path, digest string) trust.InventoryEntry {
		return trust.InventoryEntry{Path: path, SHA256: digest, Executable: true}
	}
	return trust.Generation{Name: "stable-2-0123456789abcdef", Components: []trust.GenerationComponent{
		component("postgresql",
			program("postgresql/bin/initdb", "digest-initdb"),
			program("postgresql/bin/postgres", "digest-postgres"),
			program("postgresql/bin/pg_controldata", "digest-control")),
		component("server", program("server/witself-server", "digest-server")),
		component("service_host", program("service_host/witself-service-host", "digest-host")),
		component("worker", program("worker/witself-worker", "digest-worker")),
	}}
}

// candidateRecorder answers the four members and checks what reaches them.
type candidateRecorder struct {
	t             *testing.T
	work          context.Context
	endWork       context.CancelFunc
	failAt, endAt string
	fail          error
	calls         []string
}

func newCandidateRecorder(t *testing.T) *candidateRecorder {
	t.Helper()
	work, endWork := context.WithCancel(t.Context())
	t.Cleanup(endWork)
	return &candidateRecorder{t: t, work: work, endWork: endWork, fail: errors.New("member failed")}
}

func (r *candidateRecorder) record(ctx context.Context, name string, got, want any) error {
	r.calls = append(r.calls, name)
	if ctx != r.work {
		r.t.Errorf("%s did not receive WORK", name)
	}
	if !reflect.DeepEqual(got, want) {
		r.t.Errorf("%s received %+v, want %+v", name, got, want)
	}
	if name == r.endAt {
		r.endWork()
	}
	if name == r.failAt {
		return r.fail
	}
	return nil
}

func (r *candidateRecorder) local() port.Local {
	return port.Local{
		Recovery: port.Recovery{UseTarget: func(ctx context.Context, target port.Target) error {
			return r.record(ctx, "UseTarget", target, port.Target{
				Control: "digest-control", PostgreSQL: "postgres line", Server: "server line", Worker: "worker line",
			})
		}},
		MeasureTarget: func(ctx context.Context, programs port.Programs) (port.Versions, error) {
			return candidateVersions, r.record(ctx, "MeasureTarget", programs, candidatePrograms)
		},
		StartCandidate: func(ctx context.Context, program port.Program) error {
			return r.record(ctx, "StartCandidate", program, candidatePrograms.PostgreSQL)
		},
		MigrateCandidate: func(ctx context.Context, pair update.Pair, program port.Program) error {
			return r.record(ctx, "MigrateCandidate", []any{pair, program}, []any{candidatePair, candidatePrograms.Server})
		},
	}
}

// The one real call of the migration stands behind a staging without an error,
// whatever the answer beside the error says.
func TestAfterStageCounter(t *testing.T) {
	marked := errors.New("staging failed")
	for _, row := range []struct {
		name     string
		staged   StageTargetResult
		stageErr error
		want     []string
	}{
		{"replaced", StageTargetResult{Publication: candidateReplaced}, nil, candidateSteps},
		{"already_staged", StageTargetResult{AlreadyStaged: true}, nil, candidateSteps},
		{"error_beside_replaced", StageTargetResult{Publication: candidateReplaced}, marked, nil},
		{"error_beside_not_replaced", StageTargetResult{Publication: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchNotReplaced}}, marked, nil},
		{"error_beside_unproved", StageTargetResult{Publication: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchUnproved}}, marked, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.staged.Generation = candidateGeneration()
			recorder := newCandidateRecorder(t)
			got, err := afterStage(recorder.work, recorder.local(), candidatePair, row.staged, row.stageErr)
			if !slices.Equal(recorder.calls, row.want) {
				t.Errorf("members called = %v, want %v", recorder.calls, row.want)
			}
			if err != row.stageErr {
				t.Errorf("afterStage error = %v, want %v", err, row.stageErr)
			}
			want := MigrateTargetResult{Stage: row.staged}
			if row.stageErr == nil {
				want.Programs, want.Versions = candidatePrograms, candidateVersions
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("afterStage answered %+v, want %+v", got, want)
			}
		})
	}
}

func TestTargetPrograms(t *testing.T) {
	programs, control, err := targetPrograms(candidateGeneration())
	if err != nil || programs != candidatePrograms || control != candidateControl {
		t.Fatalf("target programs = %+v, control %+v, error %v", programs, control, err)
	}
}

func TestAfterStageRefusesPrograms(t *testing.T) {
	const postgresql, server, worker = 0, 1, 3
	for _, row := range []struct {
		name   string
		change func(*trust.Generation)
	}{
		{"two_server_components", func(g *trust.Generation) {
			g.Components = append(g.Components, trust.GenerationComponent{Directory: "server", Component: trust.Component{Role: "server"}})
		}},
		{"other_folder", func(g *trust.Generation) { g.Components[server].Directory = "server-other" }},
		{"missing_worker_component", func(g *trust.Generation) { g.Components = g.Components[:worker] }},
		{"missing_worker_entry", func(g *trust.Generation) { g.Components[worker].Component.Inventory = nil }},
		{"repeated_entry", func(g *trust.Generation) {
			inventory := &g.Components[server].Component.Inventory
			*inventory = append(*inventory, (*inventory)[0])
		}},
		{"postgres_not_executable", func(g *trust.Generation) { g.Components[postgresql].Component.Inventory[1].Executable = false }},
	} {
		t.Run(row.name, func(t *testing.T) {
			generation := candidateGeneration()
			row.change(&generation)
			recorder := newCandidateRecorder(t)
			staged := StageTargetResult{Generation: generation, Publication: candidateReplaced}
			got, err := afterStage(recorder.work, recorder.local(), candidatePair, staged, nil)
			if err != errTargetPrograms || len(recorder.calls) != 0 {
				t.Errorf("afterStage error = %v after the members %v, want the refusal of the programs and no member", err, recorder.calls)
			}
			if got.Programs != (port.Programs{}) {
				t.Errorf("the refusal kept programs: %+v", got.Programs)
			}
		})
	}
}

func TestAfterStageFirstError(t *testing.T) {
	for i, name := range candidateSteps {
		t.Run(name, func(t *testing.T) {
			recorder := newCandidateRecorder(t)
			recorder.failAt = name
			staged := StageTargetResult{Generation: candidateGeneration(), Publication: candidateReplaced}
			_, err := afterStage(recorder.work, recorder.local(), candidatePair, staged, nil)
			if want := candidateSteps[:i+1]; err != recorder.fail || !slices.Equal(recorder.calls, want) {
				t.Errorf("error %v after the members %v, want the error of %s after %v", err, recorder.calls, name, want)
			}
		})
	}
}

func TestAfterStageWorkEnds(t *testing.T) {
	for _, row := range []struct {
		name  string
		endAt string
		calls int
		want  error
	}{
		{"before", "", 0, context.Canceled},
		{"in_measure_target", "MeasureTarget", 1, context.Canceled},
		{"in_use_target", "UseTarget", 2, context.Canceled},
		{"in_start_candidate", "StartCandidate", 3, context.Canceled},
		{"in_migrate_candidate", "MigrateCandidate", 4, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := newCandidateRecorder(t)
			recorder.endAt = row.endAt
			if row.endAt == "" {
				recorder.endWork()
			}
			staged := StageTargetResult{Generation: candidateGeneration(), Publication: candidateReplaced}
			_, err := afterStage(recorder.work, recorder.local(), candidatePair, staged, nil)
			if want := candidateSteps[:row.calls]; err != row.want || !slices.Equal(recorder.calls, want) {
				t.Errorf("error %v after the members %v, want %v after %v", err, recorder.calls, row.want, want)
			}
		})
	}
}

// The composed run stands in package localcell, which can hold a real session.
func TestMigrateTargetPassesStagingError(t *testing.T) {
	marked := errors.New("selection failed")
	recorder := newCandidateRecorder(t)
	request := MigrateTargetRequest{Stage: StageTargetRequest{First: trust.UpdateObservation{Root: "first-observation"}}, Pair: candidatePair}
	reads := 0
	session := trust.UpdateSession{ReadUpdateSelection: func(first trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
		reads++
		if !reflect.DeepEqual(first, request.Stage.First) {
			t.Error("the staging did not receive the request")
		}
		return trust.UpdateSelectionInput{}, marked
	}}
	got, err := MigrateTarget(recorder.work, session, recorder.local(), request)
	if err != marked || reads != 1 || len(recorder.calls) != 0 || !reflect.DeepEqual(got, MigrateTargetResult{}) {
		t.Fatalf("error %v after %d readings and the members %v, want the staging's error, one reading and no member", err, reads, recorder.calls)
	}
}
