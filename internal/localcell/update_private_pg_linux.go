package localcell

import (
	"context"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// updatePrivatePGOrigin reads acquisition authorship without opening a SQL
// session or granting departure authority. The caller serializes the operation
// and supplies its settled progress and complete passive attempt observation.
func (s updateStore) updatePrivatePGOrigin(ctx context.Context, subject updateTxnSubject, progress updateProgressObservation,
	facts updateAttemptFacts, retained *updateLaunchedProcess) (update.NextProof, updatePermitObservation) {
	var none updatePermitObservation
	if ctx.Err() != nil {
		return 0, none
	}
	ctx = updateOperation(ctx)
	if s.cold == nil || s.cold.cell != s.cell || s.cold.hold != s.hold || s.cold.installationID != s.scope.InstallationID ||
		!updateProcessHolds(ctx, s) {
		return 0, none
	}
	scanned, ok := updateTxnScan(subject, progress.progress)
	if !ok || progress.preparation == nil || facts.state != updateAttemptPostgresLive ||
		facts.restricted.Answer != censusEmpty || facts.full.Answer != censusFound ||
		len(facts.postgres) == 0 || len(facts.attempts) != len(facts.processes) {
		return 0, none
	}
	expected, _, ok := updateAttemptExpectations(progress, scanned.head.revision)
	last := facts.lastPG
	attempt := last.Intent.Attempt
	if !ok || !slices.Equal(expected, facts.expected) || attempt != facts.attempt ||
		last != facts.postgres[len(facts.postgres)-1] || facts.processes[attempt] != updateExitStillThere ||
		scanned.head.revision < 11 || last.Intent.Role == updatePGPermitRole(true) && scanned.head.revision < 17 {
		return 0, none
	}
	count := 0
	for name, permit := range facts.attempts {
		process, read := facts.processes[name]
		if !read || permit.State == updatePermitInvalid {
			return 0, none
		}
		if permit.State != updatePermitPermitted {
			if process != updateExitNeverAuthorized {
				return 0, none
			}
			continue
		}
		if !isUpdatePGPermitRole(permit.Intent.Role) {
			if process != updateExitDeparted {
				return 0, none
			}
			continue
		}
		count++
		if name != attempt && process != updateExitDeparted {
			return 0, none
		}
	}
	if count != len(facts.postgres) {
		return 0, none
	}
	number := 0
	for _, permit := range facts.postgres {
		if permit.State != updatePermitPermitted || !isUpdatePGPermitRole(permit.Intent.Role) ||
			permit.Intent.Number <= number || facts.attempts[permit.Intent.Attempt] != permit {
			return 0, none
		}
		number = permit.Intent.Number
	}

	var stamp string
	err := s.withUpdateOperation(ctx, subject.key, func(parent *os.File, prep updatePreparation) error {
		dir := s.cell.path("journal", "updates", prep.OperationID)
		info, err := parent.Stat()
		scope := updatePermitScope{prep.Initial.Scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data}
		if err != nil || !reflect.DeepEqual(prep, *progress.preparation) ||
			!s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) {
			return errUpdateStoreScope
		}
		// Reauthenticate the passive reading, including the last start's
		// intent, binding and permission, without deriving a different order.
		current, err := readUpdatePermits(ctx, s.scope.Root, scope)
		if err != nil || !maps.Equal(current, facts.attempts) {
			return errUpdateStoreRecord
		}
		if _, ok := compareUpdateExitExpectations(current, expected); !ok {
			return errUpdateStoreRecord
		}
		if birth, alive, err := processIdentity(last.Binding.PID); err != nil || !alive || birth != last.Binding.Identity {
			return errUpdateProcess
		}
		if facts.full.PID == last.Binding.PID {
			if facts.full.Identity != last.Binding.Identity {
				return errUpdateProcess
			}
		} else {
			// The full census can encounter a PostgreSQL child before its parent.
			survey := s.cell.processSurvey(processCensusProc{})
			survey.root = dir
			survey.updatePostgres = map[int]updatePermitObservation{last.Binding.PID: last}
			seen, parent, err := survey.look(ctx, facts.full.PID)
			if err != nil || seen.Answer != censusFound || seen.Identity != facts.full.Identity || !survey.isUpdatePostgres(seen, parent) {
				return errUpdateProcess
			}
		}
		s.hold.mu.Lock()
		stamp = s.hold.privatePGPermission
		s.hold.mu.Unlock()
		if stamp == last.PermissionDigest {
			if retained == nil || retained.Handle == nil || retained.Attempt != attempt ||
				retained.PID != last.Binding.PID || retained.Identity != last.Binding.Identity {
				return errUpdateProcess
			}
			control, err := retained.Handle.SyscallConn()
			if err != nil {
				return errUpdateProcess
			}
			var matches bool
			if control.Control(func(fd uintptr) {
				info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(fd), 10))
				matches = err == nil && strings.Contains(string(info), "\nPid:\t"+strconv.Itoa(last.Binding.PID)+"\n")
			}) != nil || !matches {
				return errUpdateProcess
			}
		}
		if !s.checkUpdateAttemptPreparation(ctx, dir, info, prep, subject) || !updateProcessHolds(ctx, s) {
			return errUpdateStoreScope
		}
		return nil
	})
	if err != nil {
		return 0, none
	}
	switch {
	case stamp == "":
		return update.NextAbsent, last
	case stamp != last.PermissionDigest:
		return update.NextOther, last
	default:
		return update.NextExact, last
	}
}

func (s updateStore) updatePrivatePGLaunchedHere(ctx context.Context, subject updateTxnSubject, progress updateProgressObservation,
	facts updateAttemptFacts, retained *updateLaunchedProcess) bool {
	origin, _ := s.updatePrivatePGOrigin(ctx, subject, progress, facts, retained)
	return origin == update.NextExact
}
