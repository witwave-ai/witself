package localcell

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"os"
	"reflect"
	"slices"

	"golang.org/x/sys/unix"
)

type updateAttemptState uint8

const (
	updateAttemptUnproved updateAttemptState = iota
	updateAttemptNeverLaunched
	updateAttemptRestrictedLive
	updateAttemptPostgresLive
	updateAttemptDeparted
)

type updateAttemptFacts struct {
	expected                   []updateExitExpectation
	attempts                   map[string]updatePermitObservation
	processes                  map[string]updateExitState
	postgres                   []updatePermitObservation
	lastPG                     updatePermitObservation
	ordinaryLeft, recoveryLeft int
	restricted, full           censusResult
	state                      updateAttemptState
	attempt                    string
	failure                    updateExitState
}

// The serialized caller supplies the operation context, settled progress and selected direction.
func (s updateStore) readUpdateAttempts(ctx context.Context, subject updateTxnSubject, progress updateProgressObservation, committed bool) (updateAttemptFacts, error) {
	return s.readUpdateAttemptsWith(ctx, subject, progress, committed, processCensusProc{})
}
func (s updateStore) readUpdateAttemptsWith(ctx context.Context, subject updateTxnSubject, progress updateProgressObservation, committed bool, proc processCensusReader) (facts updateAttemptFacts, err error) {
	if ctx.Err() != nil || s.cold == nil || !updateProcessHolds(ctx, s) {
		return updateAttemptFacts{}, errUpdateStoreScope
	}
	scanned, ok := updateTxnScan(subject, progress.progress)
	if !ok || progress.preparation == nil {
		return updateAttemptFacts{}, errUpdateProgress
	}
	expected, attempt, ok := updateAttemptExpectations(progress, scanned.head.revision)
	if !ok {
		return updateAttemptFacts{attempt: attempt}, errUpdateProgress
	}
	err = s.withUpdateOperation(ctx, subject.key, func(parent *os.File, prep updatePreparation) error {
		dir := s.cell.path("journal", "updates", prep.OperationID)
		info, err := parent.Stat()
		if err != nil || !reflect.DeepEqual(prep, *progress.preparation) ||
			!s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) {
			return errUpdateStoreRecord
		}
		scope := updatePermitScope{prep.Initial.Scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data}
		permits, err := readUpdatePermits(ctx, s.scope.Root, scope)
		if err != nil {
			return err
		}
		if failure, ok := compareUpdateExitExpectations(permits, expected); !ok {
			facts.attempt, facts.failure = failure.attempt, failure.state
			return errUpdateStoreRecord
		}
		facts = updateAttemptFacts{expected: expected, attempts: permits, ordinaryLeft: updatePermitLimit, recoveryLeft: updateRecoveryPermitLimit}
		for _, attempt := range slices.Sorted(maps.Keys(permits)) {
			p := permits[attempt]
			switch {
			case !validUpdatePermitAttempt(attempt):
				return errUpdateStoreRecord
			case p.State == updatePermitInvalid:
				facts.attempt = attempt
				return errUpdateStoreRecord
			case p.State == updatePermitNone:
				continue
			case scanned.head.revision < 11, scanned.head.revision < 13 && updateExitOrder(p.Intent.Role) == 1,
				p.Intent.Role == updatePGPermitRole(true) && (!committed || scanned.head.revision < 17):
				facts.attempt = attempt
				return errUpdateProgress
			case p.Intent.Role == updatePGPermitRole(true):
				facts.recoveryLeft--
			default:
				facts.ordinaryLeft--
			}
			if p.State == updatePermitPermitted && isUpdatePGPermitRole(p.Intent.Role) {
				facts.postgres = append(facts.postgres, p)
			}
		}
		slices.SortFunc(facts.postgres, func(a, b updatePermitObservation) int { return cmp.Compare(a.Intent.Number, b.Intent.Number) })
		if len(facts.postgres) != 0 {
			facts.lastPG = facts.postgres[len(facts.postgres)-1]
		}
		survey := s.cell.processSurvey(proc)
		survey.root = dir
		if err := s.observeUpdateAttempts(ctx, survey, &facts); err != nil {
			return err
		}
		if ctx.Err() != nil || !s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) ||
			!updateProcessHolds(ctx, s) || ctx.Err() != nil {
			return errUpdateStoreScope
		}
		return nil
	})
	if err != nil {
		return updateAttemptFacts{attempt: facts.attempt, failure: facts.failure}, err
	}
	return facts, nil
}

func (s updateStore) checkUpdateAttemptPreparation(ctx context.Context, dir string, info os.FileInfo, prep updatePreparation, subject updateTxnSubject) bool {
	current, plan, err := s.readUpdatePreparationSet(ctx, dir)
	fence, fenceErr := readUpdateStoreBytes(ctx, s.cell.path("journal", "maintenance.json"))
	return err == nil && reflect.DeepEqual(current, prep) &&
		updateTxnSameSubject(updateTxnSubject{plan.IntentID, subject.key, current.updateTxnOwner()}, subject) &&
		fenceErr == nil && bytes.Equal(fence, updateMaintenanceBytes(prep.Fence)) && sameUpdateReapDir(dir, info)
}

func updateAttemptExpectations(progress updateProgressObservation, head uint64) ([]updateExitExpectation, string, bool) {
	if head < 12 {
		return nil, "", true
	}
	evidence := progress.evidence
	if evidence == nil || evidence[11].Migration == nil || head >= 14 && evidence[13].Programs == nil {
		return nil, "", false
	}
	m := evidence[11].Migration
	expected := []updateExitExpectation{{m.Postmaster, updatePGPermitRole(false), updatePermitPermitted}, {m.Migrator, "migrator", updatePermitPermitted}}
	if head >= 14 {
		p := evidence[13].Programs
		expected = append(expected, updateExitExpectation{p.Server, "server", updatePermitPermitted}, updateExitExpectation{p.Worker, "worker", updatePermitPermitted})
	}
	for i, want := range expected {
		if validUpdatePermitAttempt(want.attempt) && slices.ContainsFunc(expected[:i], func(prior updateExitExpectation) bool { return prior.attempt == want.attempt && prior != want }) {
			return nil, want.attempt, false
		}
	}
	return expected, "", true
}

func (s updateStore) observeUpdateAttempts(ctx context.Context, survey *processSurvey, facts *updateAttemptFacts) error {
	boot, err := serviceBootID()
	namespace, blind := survey.updateNamespace()
	if err != nil || !validUpdateBarrierBoot(boot) || blind != "" {
		return errUpdateProcess
	}
	restricted := *survey
	restricted.updatePostgres = make(map[int]updatePermitObservation)
	facts.processes = make(map[string]updateExitState, len(facts.attempts))
	attempts := slices.Sorted(maps.Keys(facts.attempts))
	order := make(map[string]int, len(attempts))
	for _, attempt := range attempts {
		p := facts.attempts[attempt]
		if p.State != updatePermitNone && p.Intent.Boot == boot && p.Intent.Namespace != namespace {
			facts.attempt = attempt
			return errUpdateProcess
		}
		order[attempt] = updateExitOrder(p.Intent.Role)
		if order[attempt] == 3 && (p.State == updatePermitIntentOnly || s.updateExitInertHelper(p, boot)) {
			order[attempt] = 2
		}
	}
	slices.SortStableFunc(attempts, func(a, b string) int {
		return cmp.Or(cmp.Compare(order[a], order[b]), cmp.Compare(facts.attempts[a].State, facts.attempts[b].State))
	})
	for _, attempt := range attempts {
		p := facts.attempts[attempt]
		state := updateExitDeparted
		if p.Intent.Boot == boot {
			pid, birth := p.Binding.PID, p.Binding.Identity
			if p.State == updatePermitIntentOnly {
				pid, birth = p.Intent.ParentPID, p.Intent.ParentIdentity
			}
			var fd int
			state, fd = openUpdateExitProcess(p.Intent.Boot, boot, pid, birth, survey.proc.identity)
			if fd >= 0 {
				_ = unix.Close(fd)
			}
		}
		facts.processes[attempt] = state
		if order[attempt] == 3 && p.State == updatePermitPermitted && state == updateExitStillThere {
			restricted.updatePostgres[p.Binding.PID] = p
		}
	}
	if facts.restricted, err = restricted.runUpdatePass(ctx); err != nil {
		return err
	}
	if facts.full, err = survey.runUpdatePass(ctx); err != nil {
		return err
	}
	pgOnly := facts.full.Answer == censusEmpty
	if facts.full.Answer == censusFound {
		seen, parent, err := restricted.look(ctx, facts.full.PID)
		pgOnly = err == nil && seen.Answer == censusFound && seen.Identity == facts.full.Identity && restricted.isUpdatePostgres(seen, parent)
	}
	facts.state = updateAttemptNeverLaunched
	for _, attempt := range attempts {
		p := facts.attempts[attempt]
		census := facts.restricted.Answer
		if order[attempt] == 3 {
			census = facts.full.Answer
		}
		answer := classifyUpdateExit(p.State, facts.processes[attempt], census)
		facts.processes[attempt] = answer
		if facts.attempt != "" || p.State == updatePermitNone {
			continue
		}
		switch {
		case answer == updateExitDeparted:
			facts.state = updateAttemptDeparted
		case answer == updateExitStillThere && order[attempt] != 3:
			facts.state, facts.attempt = updateAttemptRestrictedLive, attempt
		case answer == updateExitStillThere && p.State == updatePermitPermitted && facts.restricted.Answer == censusEmpty && pgOnly:
			facts.state, facts.attempt = updateAttemptPostgresLive, attempt
		case answer != updateExitNeverAuthorized:
			facts.state, facts.attempt = updateAttemptUnproved, attempt
		}
	}
	if facts.attempt == "" && (facts.restricted.Answer != censusEmpty || facts.full.Answer != censusEmpty) {
		facts.state = updateAttemptUnproved
	}
	return nil
}
