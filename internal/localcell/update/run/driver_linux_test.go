package run

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const (
	driverOperation   = "update-fixture-operation"
	driverFirstName   = "first-file.tar.gz"
	driverSecondName  = "second-file.tar.gz"
	driverFirstBytes  = "bytes of the database archive"
	driverSecondBytes = "other bytes, of the server archive"
)

var (
	driverGoodCalls = []string{"open work", "settle", "quiesce work", "copy work", "migrate work", "commit work operation", "complete operation"}
	driverProved    = trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchReplaced, Publication: driverRecorded}
	driverRefused   = trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchNotReplaced, Publication: driverRecorded}
	driverUnproved  = trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchUnproved, Publication: driverRecorded}
	driverRecorded  = trust.UpdateSwitchPublicationEvidence{
		UpdatePublicationEvidence: trust.UpdatePublicationEvidence{Record: trust.UpdatePublicationHandoff},
	}
)

type driverWorkKey struct{}

// driverRecorder answers every step and writes each name with its contexts into calls.
type driverRecorder struct {
	t               *testing.T
	work, operation context.Context
	endWork         context.CancelFunc
	endAt, panicAt  string
	panicValue      any
	fail            map[string]error
	prepared        port.Prepared
	settled         trust.UpdateHandoffSettlement
	migrated        MigrateTargetResult
	committed       CommitTargetResult
	forwarded       ForwardResult
	reconciled      Reconciled
	request         ApplyRequest
	answer          admissionAnswer
	calls           []string
	observed        trust.UpdateObservation
	journal         trust.HandoffJournal
	demand          func(context.Context, uint64, bool) (uint64, uint64, error)
	migration       MigrateTargetRequest
	contents        map[string]string
	archives        []*os.File
	target          string
	programs        port.Programs
	lines           ProgramLines
}

func newDriverRecorder(t *testing.T) *driverRecorder {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{driverFirstName: driverFirstBytes, driverSecondName: driverSecondBytes} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	operation := context.WithValue(t.Context(), driverWorkKey{}, "operation")
	work, endWork := context.WithCancel(operation)
	t.Cleanup(endWork)
	return &driverRecorder{
		t: t, work: work, operation: operation, endWork: endWork, fail: map[string]error{},
		prepared: port.Prepared{UpdateID: driverOperation, Generation: 73},
		settled: trust.UpdateHandoffSettlement{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{
			Record: trust.UpdatePublicationHandoff, PriorPresent: true, Attempt: 19,
		}},
		migrated: MigrateTargetResult{
			Stage: StageTargetResult{Publication: driverProved},
			Programs: port.Programs{
				PostgreSQL: port.Program{Path: "database-program", Digest: "database-digest"},
				Server:     port.Program{Path: "server-program", Digest: "server-digest"},
				Worker:     port.Program{Path: "worker-program", Digest: "worker-digest"},
			},
			Versions: port.Versions{PostgreSQL: "database line", Server: "server line", Worker: "worker line"},
		},
		committed: CommitTargetResult{
			Intent: driverProved, Commit: driverProved, Direction: port.Direction{Forward: true}, Event17Complete: true,
		},
		forwarded: ForwardResult{
			Opening:    port.Opening{Operation: update.NextClosedForward, Closed: true},
			Settlement: port.Settlement{Step: update.NextDone, Closed: true},
		},
		reconciled: Reconciled{Selection: update.NextStaged, NamesMoved: true},
		request:    ApplyRequest{Directory: dir, Tag: "v8.9.10"},
		answer: admissionAnswer{
			kind: admissionMayStart,
			observation: trust.UpdateObservation{
				Root: "fixture-root", InstallationID: "fixture-installation", UID: 41, Activated: "fixture-source",
				Journal: trust.HandoffJournal{Version: 2, Revision: 53},
			},
			set: trust.SetBundle{
				Verifier: &trust.Verifier{},
				Set:      trust.VerifiedSet{Document: []byte("fixture document"), Envelope: []byte("fixture envelope")},
				Platform: trust.Platform{Components: []trust.Component{
					{Role: "postgresql", Version: "16.17", Archive: trust.Archive{Name: driverFirstName, Size: 3}},
					{Role: "server", Version: "4.5.6", Archive: trust.Archive{Name: driverSecondName, Size: 5}},
				}},
			},
			target: trust.Generation{Name: "fixture-target"},
			pair:   update.Pair{MigrationDigest: "fixture-migration"},
			room:   port.Room{WorkingBytes: 96, SettlementBytes: 160, BlockSize: 32, DueBlocks: 7, DueNames: 11, CopyNames: 5},
		},
	}
}

func (r *driverRecorder) record(step string, contexts ...context.Context) error {
	for _, ctx := range contexts {
		switch ctx {
		case r.work:
			step += " work"
		case r.operation:
			step += " operation"
		default:
			step += " other"
		}
	}
	r.calls = append(r.calls, step)
	name, _, _ := strings.Cut(step, " ")
	if name == r.endAt {
		r.endWork()
	}
	if name == r.panicAt {
		panic(r.panicValue)
	}
	return r.fail[name]
}

func (r *driverRecorder) steps() driverSteps {
	return driverSteps{
		open: func(work context.Context, answer admissionAnswer) (port.Prepared, error) {
			if !reflect.DeepEqual(answer, r.answer) {
				r.t.Error("the opening did not receive the answer of the admission")
			}
			return r.prepared, r.record("open", work)
		},
		settle: func(observed trust.UpdateObservation) trust.UpdateHandoffSettlement {
			r.observed = observed
			settled := r.settled
			settled.FirstError = r.record("settle")
			return settled
		},
		quiesce: func(work context.Context, journal trust.HandoffJournal) error {
			r.journal = journal
			return r.record("quiesce", work)
		},
		copyCold: func(work context.Context, demand func(context.Context, uint64, bool) (uint64, uint64, error)) error {
			r.demand = demand
			return r.record("copy", work)
		},
		migrate: func(work context.Context, request MigrateTargetRequest) (MigrateTargetResult, error) {
			r.migration = request
			for _, file := range request.Stage.Stage.Archives {
				r.archives = append(r.archives, file)
			}
			if r.contents != nil {
				for role, file := range request.Stage.Stage.Archives {
					content, err := io.ReadAll(file)
					if err != nil {
						r.t.Errorf("cannot read the archive of %s: %v", role, err)
					}
					r.contents[role] = string(content)
				}
			}
			return r.migrated, r.record("migrate", work)
		},
		commit: func(work, operation context.Context, target string, programs port.Programs) (CommitTargetResult, error) {
			r.target, r.programs = target, programs
			return r.committed, r.record("commit", work, operation)
		},
		complete: func(operation context.Context, lines ProgramLines) (ForwardResult, error) {
			r.lines = lines
			return r.forwarded, r.record("complete", operation)
		},
		recovery: func(operation context.Context) (Reconciled, error) {
			if operation.Err() != nil {
				r.t.Errorf("recovery received an ended context: %v", operation.Err())
			}
			return r.reconciled, r.record("recovery", operation)
		},
	}
}

func (r *driverRecorder) drive() (ApplyResult, error) {
	return driveUpdate(r.work, r.operation, r.request, r.answer, r.steps())
}

// through gives the good run's calls up to step, and recovery behind them.
func (r *driverRecorder) through(step string, recovered bool) []string {
	r.t.Helper()
	last := slices.IndexFunc(driverGoodCalls, func(call string) bool { return call == step || strings.HasPrefix(call, step+" ") })
	if last < 0 {
		r.t.Fatalf("unknown step %s", step)
	}
	calls := slices.Clone(driverGoodCalls[:last+1])
	if recovered {
		calls = append(calls, "recovery operation")
	}
	return calls
}

func (r *driverRecorder) checkCalls(want []string) {
	r.t.Helper()
	if !slices.Equal(r.calls, want) {
		r.t.Errorf("calls = %q, want %q", r.calls, want)
	}
}

func (r *driverRecorder) checkResult(got ApplyResult, operation string, reconciled Reconciled) {
	r.t.Helper()
	if want := (ApplyResult{Kind: ApplyMayStart, Operation: operation, Reconciled: reconciled}); got != want {
		r.t.Errorf("result = %+v, want %+v", got, want)
	}
}

// checkNoneOpen asks the process, because a run can end before anything gets the files.
func (r *driverRecorder) checkNoneOpen() {
	r.t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		r.t.Fatal(err)
	}
	for _, entry := range entries {
		if target, _ := os.Readlink("/proc/self/fd/" + entry.Name()); strings.HasPrefix(target, r.request.Directory+"/") {
			r.t.Errorf("%s is still open", filepath.Base(target))
		}
	}
}

func TestDriveUpdateOrder(t *testing.T) {
	r := newDriverRecorder(t)
	got, err := r.drive()
	if err != nil {
		t.Fatalf("the good run failed: %v", err)
	}
	r.checkCalls([]string{"open work", "settle", "quiesce work", "copy work", "migrate work", "commit work operation", "complete operation"})
	r.checkResult(got, "update-fixture-operation", Reconciled{ForwardResult: r.forwarded})
}

func TestDriveUpdateValues(t *testing.T) {
	r := newDriverRecorder(t)
	r.contents = map[string]string{}
	if _, err := r.drive(); err != nil {
		t.Fatalf("the good run failed: %v", err)
	}
	observation := trust.UpdateObservation{
		Root: "fixture-root", InstallationID: "fixture-installation", UID: 41, Activated: "fixture-source",
		Journal: trust.HandoffJournal{Version: 2, Revision: 53},
	}
	contents := map[string]string{"postgresql": "bytes of the database archive", "server": "other bytes, of the server archive"}
	if !reflect.DeepEqual(r.contents, contents) {
		t.Errorf("archives by role = %q, want %q", r.contents, contents)
	}
	stage := r.migration.Stage.Stage
	if stage.Verifier != r.answer.set.Verifier {
		t.Error("staging received another verifier")
	}
	stage.Archives, stage.Verifier = nil, nil
	for _, row := range []struct {
		name      string
		got, want any
	}{
		{"settled observation", r.observed, observation},
		{"quiesced journal", r.journal, trust.HandoffJournal{Version: 2, Revision: 53}},
		{"stage", stage, trust.UpdateStageRequest{
			Operation: "update-fixture-operation", Maintenance: 73,
			Set: trust.VerifiedSet{Document: []byte("fixture document"), Envelope: []byte("fixture envelope")},
			Components: []trust.Component{
				{Role: "postgresql", Version: "16.17", Archive: trust.Archive{Name: "first-file.tar.gz", Size: 3}},
				{Role: "server", Version: "4.5.6", Archive: trust.Archive{Name: "second-file.tar.gz", Size: 5}},
			},
			Budget: 2 << 30,
		}},
		{"first observation", r.migration.Stage.First, observation},
		{"settlement", r.migration.Stage.Settled, trust.UpdateHandoffSettlement{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{
			Record: trust.UpdatePublicationHandoff, PriorPresent: true, Attempt: 19,
		}}},
		{"anchor", r.migration.Stage.Anchor, trust.HandoffAnchor{}},
		{"pair", r.migration.Pair, update.Pair{MigrationDigest: "fixture-migration"}},
		{"target", r.target, "fixture-target"},
		{"programs", r.programs, port.Programs{
			PostgreSQL: port.Program{Path: "database-program", Digest: "database-digest"},
			Server:     port.Program{Path: "server-program", Digest: "server-digest"},
			Worker:     port.Program{Path: "worker-program", Digest: "worker-digest"},
		}},
		{"lines", r.lines, ProgramLines{PostgreSQL: "database line", Server: "server line", Worker: "worker line"}},
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s = %+v, want %+v", row.name, row.got, row.want)
		}
	}
	for _, row := range []struct {
		beforeAllocation bool
		blocks, names    uint64
	}{{true, 7, 16}, {false, 7, 11}} {
		blocks, names, err := r.demand(r.work, 4096, row.beforeAllocation)
		if blocks != row.blocks || names != row.names || err != nil {
			t.Errorf("demand with allocation ahead %t = %d blocks, %d names, %v, want %d and %d", row.beforeAllocation, blocks, names, err, row.blocks, row.names)
		}
	}
}

func TestDriveUpdateArchiveMissing(t *testing.T) {
	r := newDriverRecorder(t)
	if err := os.Remove(filepath.Join(r.request.Directory, driverSecondName)); err != nil {
		t.Fatal(err)
	}
	got, err := r.drive()
	r.checkNoneOpen()
	r.checkCalls(nil)
	r.checkResult(got, "", Reconciled{})
	var refusal *update.Refusal
	if !errors.As(err, &refusal) || refusal.Token != update.ResultRefused || refusal.Reason != update.ReasonSetNotAccepted || !errors.Is(refusal.Cause, fs.ErrNotExist) {
		t.Errorf("missing archive gave %v, want refused, set_not_accepted and its cause", err)
	}
}

func TestDriveUpdateArchivePipe(t *testing.T) {
	r := newDriverRecorder(t)
	name := filepath.Join(r.request.Directory, driverSecondName)
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(name, 0o600); err != nil {
		t.Fatal(err)
	}
	marked := errors.New("the archive is no regular file")
	r.fail["migrate"] = marked
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err = r.drive()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		writer, openErr := os.OpenFile(name, os.O_WRONLY|unix.O_NONBLOCK, 0)
		if openErr == nil {
			defer func() { _ = writer.Close() }()
			<-done
		}
		t.Fatal("the driver waited at a pipe in the place of an archive")
	}
	if err != marked {
		t.Errorf("driver error = %v, want %v", err, marked)
	}
	r.checkCalls(r.through("migrate", true))
}

func TestDriveUpdateArchivesClosed(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*driverRecorder)
	}{
		{"good", func(*driverRecorder) {}},
		{"error", func(r *driverRecorder) { r.fail["migrate"] = errors.New("staging failed") }},
		{"panic", func(r *driverRecorder) { r.panicAt, r.panicValue = "migrate", "fixture panic" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newDriverRecorder(t)
			row.change(r)
			func() {
				defer func() { _ = recover() }()
				_, _ = r.drive()
			}()
			if len(r.archives) != 2 {
				t.Fatalf("staging received %d archives, want 2", len(r.archives))
			}
			for _, file := range r.archives {
				if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
					t.Errorf("%s is not closed: %v", filepath.Base(file.Name()), err)
				}
			}
		})
	}
}

// Only the opening can say that no update is open. Every later step stands beside one.
func TestDriveUpdateRefusal(t *testing.T) {
	refused := &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonStopped}
	unfinished := &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	for _, row := range []struct {
		name, step, prepared, operation string
		err                             error
		recovered                       bool
	}{
		{name: "refused", step: "open", prepared: driverOperation, err: refused},
		{name: "unfinished", step: "open", prepared: driverOperation, operation: driverOperation, err: unfinished, recovered: true},
		{name: "unfinished_without_id", step: "open", err: unfinished, recovered: true},
		{name: "plain_error", step: "open", prepared: driverOperation, operation: driverOperation, err: errors.New("opening failed"), recovered: true},
		{name: "refused_behind_opening", step: "quiesce", prepared: driverOperation, operation: driverOperation, err: refused, recovered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newDriverRecorder(t)
			r.prepared.UpdateID = row.prepared
			r.fail[row.step] = row.err
			got, err := r.drive()
			if err != row.err {
				t.Errorf("driver error = %v, want %v", err, row.err)
			}
			r.checkCalls(r.through(row.step, row.recovered))
			var reconciled Reconciled
			if row.recovered {
				reconciled = r.reconciled
			}
			r.checkResult(got, row.operation, reconciled)
		})
	}
}

func TestDriveUpdateStepErrors(t *testing.T) {
	for _, step := range []string{"settle", "quiesce", "copy", "migrate", "commit"} {
		t.Run(step, func(t *testing.T) {
			r := newDriverRecorder(t)
			marked := errors.New("step failed")
			r.fail[step] = marked
			if step == "commit" {
				r.committed = CommitTargetResult{Direction: port.Direction{GiveUp: true}}
			}
			got, err := r.drive()
			if err != marked {
				t.Errorf("driver error = %v, want %v", err, marked)
			}
			r.checkCalls(r.through(step, true))
			r.checkResult(got, driverOperation, r.reconciled)
		})
	}
}

// The steps answer well, so only the driver's own question can stop the run.
func TestDriveUpdateWorkEnds(t *testing.T) {
	for _, step := range []string{"open", "settle", "quiesce", "copy", "migrate"} {
		t.Run(step, func(t *testing.T) {
			r := newDriverRecorder(t)
			r.endAt = step
			got, err := r.drive()
			if err != context.Canceled {
				t.Errorf("driver error = %v, want the error of WORK", err)
			}
			r.checkCalls(r.through(step, true))
			r.checkResult(got, driverOperation, r.reconciled)
		})
	}
	t.Run("commit", func(t *testing.T) {
		r := newDriverRecorder(t)
		r.endAt = "commit"
		got, err := r.drive()
		if err != nil {
			t.Errorf("driver error = %v after the commit", err)
		}
		r.checkCalls(driverGoodCalls)
		r.checkResult(got, driverOperation, Reconciled{ForwardResult: r.forwarded})
	})
}

func TestDriveUpdateUnproved(t *testing.T) {
	staged := func(publication trust.UpdateSwitchResult) func(*driverRecorder) {
		return func(r *driverRecorder) { r.migrated.Stage.Publication = publication }
	}
	switched := func(intent, commit trust.UpdateSwitchResult) func(*driverRecorder) {
		return func(r *driverRecorder) { r.committed = CommitTargetResult{Intent: intent, Commit: commit} }
	}
	for _, row := range []struct {
		name, step string
		change     func(*driverRecorder)
		recovered  bool
	}{
		{"stage", "migrate", staged(driverUnproved), false},
		{"intent", "commit", switched(driverUnproved, trust.UpdateSwitchResult{}), false},
		{"commit", "commit", switched(driverProved, driverUnproved), false},
		{"stage_not_tried", "migrate", staged(trust.UpdateSwitchResult{}), true},
		{"intent_not_tried", "commit", switched(trust.UpdateSwitchResult{}, trust.UpdateSwitchResult{}), true},
		{"commit_not_tried", "commit", switched(driverProved, trust.UpdateSwitchResult{}), true},
		{"stage_not_replaced", "migrate", staged(driverRefused), true},
		{"intent_not_replaced", "commit", switched(driverRefused, trust.UpdateSwitchResult{}), true},
		{"commit_not_replaced", "commit", switched(driverProved, driverRefused), true},
		{"stage_proved", "migrate", staged(driverProved), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newDriverRecorder(t)
			marked := errors.New("publication step failed")
			r.fail[row.step] = marked
			row.change(r)
			got, err := r.drive()
			if err != marked {
				t.Errorf("driver error = %v, want %v", err, marked)
			}
			r.checkCalls(r.through(row.step, row.recovered))
			var reconciled Reconciled
			if row.recovered {
				reconciled = r.reconciled
			}
			r.checkResult(got, driverOperation, reconciled)
		})
	}
}

func TestDriveUpdateCommitEnds(t *testing.T) {
	marked := errors.New("switch round failed")
	forward, hold, giveUp := port.Direction{Forward: true}, port.Direction{Hold: true}, port.Direction{GiveUp: true}
	for _, row := range []struct {
		name      string
		direction port.Direction
		complete  bool
		shortage  port.Shortage
		err, want error
		recovered bool
	}{
		{name: "forward", direction: forward, complete: true},
		{name: "forward_event_missing", direction: forward, shortage: port.Shortage{Bytes: 17, Inodes: 3}},
		{name: "forward_error", direction: forward, err: marked, want: marked, recovered: true},
		{name: "hold_error", direction: hold, err: marked, want: marked, recovered: true},
		{name: "give_up_error", direction: giveUp, err: marked, want: marked, recovered: true},
		{name: "give_up", direction: giveUp, want: errDriverDirection, recovered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newDriverRecorder(t)
			r.committed.Direction, r.committed.Event17Complete, r.committed.Shortage = row.direction, row.complete, row.shortage
			r.fail["commit"] = row.err
			got, err := r.drive()
			if err != row.want {
				t.Errorf("driver error = %v, want %v", err, row.want)
			}
			if row.recovered {
				r.checkCalls(r.through("commit", true))
				r.checkResult(got, driverOperation, r.reconciled)
				return
			}
			r.checkCalls(driverGoodCalls)
			r.checkResult(got, driverOperation, Reconciled{ForwardResult: r.forwarded})
		})
	}
}

func TestDriveUpdateLastErrors(t *testing.T) {
	t.Run("complete", func(t *testing.T) {
		r := newDriverRecorder(t)
		marked := errors.New("forward step failed")
		r.fail["complete"] = marked
		got, err := r.drive()
		if err != marked {
			t.Errorf("driver error = %v, want %v", err, marked)
		}
		r.checkCalls(driverGoodCalls)
		r.checkResult(got, driverOperation, Reconciled{ForwardResult: r.forwarded})
	})
	t.Run("recovery", func(t *testing.T) {
		r := newDriverRecorder(t)
		first := &update.Refusal{Token: update.ResultNotUpdated, Reason: update.ReasonStepFailed}
		second := &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable}
		r.fail["quiesce"], r.fail["recovery"] = first, second
		got, err := r.drive()
		if !errors.Is(err, first) || !errors.Is(err, second) {
			t.Errorf("driver error = %v, want both errors", err)
		}
		var refusal *update.Refusal
		if !errors.As(err, &refusal) || refusal != first {
			t.Errorf("first refusal = %v, want that of the step", refusal)
		}
		r.checkCalls(r.through("quiesce", true))
		r.checkResult(got, driverOperation, r.reconciled)
	})
}

func TestDriveUpdatePanic(t *testing.T) {
	for _, step := range []string{"open", "settle", "quiesce", "copy", "migrate", "commit"} {
		t.Run(step, func(t *testing.T) {
			r := newDriverRecorder(t)
			value := &struct{ name string }{"fixture panic"}
			r.panicAt, r.panicValue = step, value
			var seen any
			func() {
				defer func() { seen = recover() }()
				_, _ = r.drive()
			}()
			if seen != value {
				t.Errorf("the driver let out %v, want the value of the panic", seen)
			}
			r.checkCalls(r.through(step, false))
			r.checkNoneOpen()
		})
	}
}

// Each step must reach the joined function that bears it, with the port, the
// session and the context it was given.
func TestSessionSteps(t *testing.T) {
	marked := errors.New("member reached")
	operation := context.WithValue(t.Context(), driverWorkKey{}, "operation")
	work, endWork := context.WithCancel(operation)
	defer endWork()
	var calls []string
	member := func(name string, want context.Context, err error) func(context.Context) error {
		return func(ctx context.Context) error {
			calls = append(calls, name)
			if ctx != want {
				t.Errorf("%s received another context", name)
			}
			return err
		}
	}
	local := port.Local{
		Begin: member("Begin", work, nil), StartCopy: member("StartCopy", work, marked),
		Quiesce: member("Quiesce", work, errors.New("the revalidation did not stop the step")),
	}
	local.Normalize = func(ctx context.Context, _ port.Subject) (port.Opening, error) {
		return port.Opening{}, member("Normalize", operation, marked)(ctx)
	}
	session := trust.UpdateSession{
		SettleHandoff: func(observed trust.UpdateObservation) trust.UpdateHandoffSettlement {
			calls = append(calls, "SettleHandoff "+observed.Root)
			return trust.UpdateHandoffSettlement{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{FirstError: marked}}
		},
		Revalidate: func(journal trust.HandoffJournal) error {
			calls = append(calls, "Revalidate")
			if journal.Revision != 53 {
				t.Errorf("revalidation received revision %d, want 53", journal.Revision)
			}
			return marked
		},
		ReadUpdateSelection: func(observed trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
			calls = append(calls, "ReadUpdateSelection "+observed.Root)
			return trust.UpdateSelectionInput{}, marked
		},
		Observe: func() (trust.UpdateObservation, error) {
			calls = append(calls, "Observe")
			return trust.UpdateObservation{}, marked
		},
	}
	steps := sessionSteps(local, session)
	observation := trust.UpdateObservation{Root: "fixture-root"}
	for _, row := range []struct {
		name string
		call func() error
		want []string
	}{
		{"settle", func() error { return steps.settle(observation).FirstError }, []string{"SettleHandoff fixture-root"}},
		{"quiesce", func() error { return steps.quiesce(work, trust.HandoffJournal{Revision: 53}) }, []string{"Begin", "Revalidate"}},
		{"copy", func() error { return steps.copyCold(work, nil) }, []string{"StartCopy"}},
		{"migrate", func() error {
			_, err := steps.migrate(work, MigrateTargetRequest{Stage: StageTargetRequest{First: observation}})
			return err
		}, []string{"ReadUpdateSelection fixture-root"}},
		{"commit", func() error { _, err := steps.commit(work, operation, "", port.Programs{}); return err }, []string{"Observe"}},
		{"complete", func() error { _, err := steps.complete(operation, ProgramLines{}); return err }, []string{"Normalize"}},
		{"recovery", func() error { _, err := steps.recovery(operation); return err }, []string{"Normalize"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls = nil
			if err := row.call(); !errors.Is(err, marked) {
				t.Errorf("step error = %v, want that of its member", err)
			}
			if !slices.Equal(calls, row.want) {
				t.Errorf("members called = %q, want %q", calls, row.want)
			}
		})
	}
	t.Run("open", func(t *testing.T) {
		calls = nil
		_, err := steps.open(work, admissionAnswer{kind: admissionUpdateOpen})
		var refusal *update.Refusal
		if !errors.As(err, &refusal) || refusal.Token != update.ResultUnfinished || refusal.Reason != update.ReasonStateUnclear || len(calls) != 0 {
			t.Errorf("opening behind another admission gave %v and called %q", err, calls)
		}
	})
}

// Three steps above end before they use a context, and commit needs a signed
// generation to get so far. Nor does a row above see every other value. So the
// source answers: every function of sessionSteps hands on all it takes, in order.
func TestSessionStepsContexts(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "driver_linux.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]string{}
	ast.Inspect(file, func(node ast.Node) bool {
		step, ok := node.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		literal, ok := step.Value.(*ast.FuncLit)
		if !ok {
			return true
		}
		var taken, given []string
		for _, field := range literal.Type.Params.List {
			for _, name := range field.Names {
				taken = append(taken, name.Name)
			}
		}
		if result, ok := literal.Body.List[0].(*ast.ReturnStmt); ok {
			if call, ok := result.Results[0].(*ast.CallExpr); ok {
				for _, arg := range call.Args {
					if name, ok := arg.(*ast.Ident); ok {
						given = append(given, name.Name)
					}
				}
			}
		}
		got[step.Key.(*ast.Ident).Name] = [2]string{strings.Join(taken, " "), strings.Join(given, " ")}
		return false
	})
	want := map[string][2]string{
		"open":     {"work answer", "work local answer"},
		"quiesce":  {"work journal", "work local journal"},
		"copyCold": {"work demand", "work local demand"},
		"migrate":  {"work request", "work session local request"},
		"commit":   {"work operation target programs", "work operation session local target programs"},
		"complete": {"operation lines", "operation local session lines"},
		"recovery": {"operation", "operation local session"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("values taken and handed on = %q, want %q", got, want)
	}
}
