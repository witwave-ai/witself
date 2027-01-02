package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	errUpdateMigration                fixedCause = "update_migration_attempt_unproved"
	updateMigrationProofLoginLifetime            = 10 * time.Minute
)

type updateMigrationInput struct {
	prep        updatePreparation
	plan        updatePlan
	subject     updateTxnSubject
	progress    updateProgressObservation
	pair        update.Pair
	start       updatePGStart
	postmaster  updateLaunchedProcess
	incarnation updatePGIncarnation
	server      updateHealthProgram
	password    string
	wait        time.Duration
}

// The caller owns the coordinator line and migrator pidfd on success.
type updateMigrationAttempt struct {
	answer               update.MigrationAnswer
	order                update.MigrationOrder
	postmaster, migrator updateLaunchedProcess
	line                 updateMigrationLine
}

type updateMigrationProofLogin struct {
	password string
	expires  time.Time
}

// runUpdateMigration completes event 12 only for this command's first attempt.
func (s updateStore) runUpdateMigration(ctx context.Context, input updateMigrationInput) (updateMigrationProofLogin, error) {
	if s.heldByStartingHost() {
		return updateMigrationProofLogin{}, errUpdateStartingHost
	}
	attempt, departed, err := s.proveUpdateMigrationDeparture(ctx, input)
	if err != nil {
		return updateMigrationProofLogin{}, err
	}
	if !s.updateEventHeld(ctx) {
		return updateMigrationProofLogin{}, errUpdateMigration
	}
	measured, reason := update.MeasureMigration(input.pair, attempt.order, attempt.answer, departed)
	if reason != "measured_as_approved" || len(measured) == 0 || !s.updateEventHeld(ctx) {
		return updateMigrationProofLogin{}, errUpdateMigration
	}
	loginCtx, cancelLogin := context.WithTimeout(ctx, s.cell.cfg.Timeout)
	expires := time.Now().UTC().Add(updateMigrationProofLoginLifetime).Truncate(time.Microsecond)
	password, err := s.createUpdateProofRole(loginCtx, input.start, attempt.postmaster, input.incarnation, expires)
	cancelLogin()
	if err != nil {
		return updateMigrationProofLogin{}, err
	}
	if !s.updateEventHeld(ctx) {
		return updateMigrationProofLogin{}, errUpdateMigration
	}
	kind, body, err := update.MigratedProgress(attempt.postmaster.Attempt, attempt.migrator.Attempt, measured)
	if err != nil {
		return updateMigrationProofLogin{}, errUpdateProgress
	}
	head := input.progress.progress.head
	if err := s.appendHeldUpdateEvent(ctx, input.subject, &head, updateMigrating, updateTxnCompleted, kind, body); err != nil {
		return updateMigrationProofLogin{}, err
	}
	return updateMigrationProofLogin{password: password, expires: expires}, nil
}

func (s updateStore) proveUpdateMigrationDeparture(ctx context.Context, input updateMigrationInput) (updateMigrationAttempt, update.MigrationProgress, error) {
	attempt, err := s.runUpdateMigrationAttempt(ctx, input)
	if err != nil {
		return updateMigrationAttempt{}, 0, err
	}
	defer attempt.line.closeUpdateMigrationLine()
	defer func() { _ = attempt.migrator.Handle.Close() }()
	exitCtx, cancelExit := context.WithTimeout(ctx, s.cell.cfg.Timeout)
	err = attempt.migrator.waitUpdateNaturalExit(exitCtx)
	cancelExit()
	if err != nil || !s.updateEventHeld(ctx) {
		return updateMigrationAttempt{}, 0, errUpdateMigration
	}
	operation := updateOperation(ctx)
	facts, err := s.readUpdateAttempts(operation, input.subject, input.progress, false)
	if err != nil || !s.updateEventHeld(ctx) {
		return updateMigrationAttempt{}, 0, errUpdateMigration
	}
	if !s.observeUpdateMigrationExit(operation, attempt.migrator.intent.Scope, attempt.postmaster, attempt.migrator, facts).migrationGone || !s.updateEventHeld(ctx) {
		return updateMigrationAttempt{}, 0, errUpdateMigration
	}
	sessionCtx, cancelSession := context.WithTimeout(ctx, s.cell.cfg.Timeout)
	defer cancelSession()
	if err := s.waitUpdateMigrationSessions(sessionCtx, input.start, attempt.postmaster, input.incarnation); err != nil || !s.updateEventHeld(sessionCtx) {
		return updateMigrationAttempt{}, 0, errUpdateMigration
	}
	return attempt, update.MigrationFirstAttemptDeparted, nil
}

func (s updateStore) appendHeldUpdateEvent(ctx context.Context, subject updateTxnSubject, head *updateTxnLink,
	state updateState, eventKind updateTxnEventKind, proofKind string, body []byte) error {
	identity, err := id.New("event")
	if err != nil {
		return errUpdateProgress
	}
	event := updateTxnEvent{version: updateTxnVersion, subject: subject, previous: *head,
		link: updateTxnLink{id: identity, revision: head.revision + 1}, state: state, kind: eventKind}
	if proofKind == "" {
		proofKind = update.ProgressEvidenceKind(int(event.link.revision))
	}
	lineState := "started"
	if eventKind == updateTxnCompleted {
		lineState = "done"
	}
	line, err := json.Marshal(updateJournalEntry{Operation: "update", Step: string(state), State: lineState, At: time.Now().UTC()})
	if err != nil || !s.updateEventHeld(ctx) {
		return errUpdateProgress
	}
	if err := s.appendUpdateProgress(ctx, event, string(line)+"\n", proofKind, body, updateFenceAcknowledgment{}); err != nil {
		return err
	}
	*head = event.link
	return nil
}

func (s updateStore) checkHeldUpdateProgress(ctx context.Context, prep updatePreparation, plan updatePlan,
	subject updateTxnSubject, seen updateProgressObservation, number uint64, start updatePGStart, original updateLaunchedProcess) (updateAttemptFacts, error) {
	if err := s.checkHeldUpdatePrefix(ctx, prep, plan, subject, seen, number); err != nil {
		return updateAttemptFacts{}, err
	}
	operation := updateOperation(ctx)
	facts, err := s.readUpdateAttempts(operation, subject, seen, false)
	if err != nil {
		return updateAttemptFacts{}, err
	}
	origin, permit := s.updatePrivatePGOrigin(operation, subject, seen, facts, &original)
	intent := permit.Intent
	if origin != update.NextExact || permit.State != updatePermitPermitted || intent.Role != updatePGPermitRole(false) ||
		intent != original.intent || intent.Scope != start.intent.Scope || intent.Attempt != start.intent.Attempt ||
		intent.Boot != start.intent.Boot || intent.Program != start.intent.Program || intent.ProgramDigest != start.intent.ProgramDigest ||
		start.inventory.system != prep.SourceSystem || !updateProcessHolds(ctx, s) {
		return updateAttemptFacts{}, errUpdateMigration
	}
	return facts, nil
}

func (s updateStore) checkHeldUpdatePrefix(ctx context.Context, prep updatePreparation, plan updatePlan,
	subject updateTxnSubject, seen updateProgressObservation, number uint64) error {
	if !s.updateEventHeld(ctx) || s.hold.starting || prep.Initial.Scope != s.scope ||
		s.issued != prep.Initial.Counter || s.operation != prep.OperationID ||
		!updateTxnSameSubject(subject, updateTxnSubject{plan.IntentID, updateTxnKey{s.scope.InstallationID, prep.OperationID, prep.Initial.Counter}, prep.updateTxnOwner()}) {
		return errUpdateStoreScope
	}
	scan, ok := updateTxnScan(subject, seen.progress)
	if !ok || scan.head.revision != number || !reflect.DeepEqual(seen.preparation, &prep) ||
		seen.replay != (updateProgressReplay{}) || seen.proposed != (updateTxnEvent{}) || seen.suffix != (updateLogSuffix{}) {
		return errUpdateProgress
	}
	return s.withUpdateOperation(ctx, subject.key, func(parent *os.File, stored updatePreparation) error {
		dir := s.cell.path("journal", "updates", prep.OperationID)
		currentPlan, log, err := s.readUpdateEventStart(ctx, parent, dir, prep, number)
		if err != nil || !reflect.DeepEqual(stored, prep) || !reflect.DeepEqual(currentPlan, plan) ||
			log.tornTail || uint64(len(log.lines)) != number {
			return errUpdateProgress
		}
		for _, name := range [...]string{".pending-terminal.json", ".pending-" + updateAbortName} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				return errUpdateProgress
			}
		}
		current, err := s.cell.observeUpdateProgress(ctx, log, subject)
		if err != nil || current.progress.head != scan.head || current.progress.entries != seen.progress.entries ||
			current.replay != (updateProgressReplay{}) || current.proposed != (updateTxnEvent{}) ||
			!reflect.DeepEqual(current.evidence, seen.evidence) || !s.updateEventHeld(ctx) {
			return errUpdateProgress
		}
		return nil
	})
}

func (input updateMigrationInput) checkUpdateMigrationPair() bool {
	p, prep, pair := input.plan, input.prep, input.pair
	_, reason := update.AdmitPair([]update.Pair{pair}, update.Observed{
		Source: update.Set(p.Source), Target: update.Set(prep.Target), Platform: p.Platform, InstalledSchemas: p.SchemaFrom,
		SourcePostgreSQL: p.SourcePostgreSQL, TargetPostgreSQL: p.TargetPostgreSQL,
		LayoutVersion: prep.Owner.LayoutVersion, PrincipalLayoutVersion: prep.Owner.PrincipalLayoutVersion, RunningRelease: "dev",
	})
	return reason == update.ReasonAllowed && pair.TargetSchemas == p.SchemaTo && pair.MigrationDigest == p.Migration.Digest &&
		p.Migration.None == (pair.MigrationDigest == "")
}

// The writing store is serialized by the caller. Copies share the hold's one turn.
func (s updateStore) runUpdateMigrationAttempt(ctx context.Context, input updateMigrationInput) (_ updateMigrationAttempt, err error) {
	if s.heldByStartingHost() {
		return updateMigrationAttempt{}, errUpdateStartingHost
	}
	if err := ctx.Err(); err != nil {
		return updateMigrationAttempt{}, err
	}
	operation := updateOperation(ctx)
	facts, err := s.checkHeldUpdateProgress(operation, input.prep, input.plan, input.subject, input.progress, 11, input.start, input.postmaster)
	if err != nil {
		return updateMigrationAttempt{}, err
	}
	for _, attempt := range facts.attempts {
		if attempt.Intent.Role == updateMigratorPermitRole && attempt.State != updatePermitNone {
			return updateMigrationAttempt{}, errUpdateMigration
		}
	}
	original, start, inc := input.postmaster, input.start, input.incarnation
	intent := facts.lastPG.Intent
	if !slices.Contains(start.roles, updatePGMigrator) ||
		!input.checkUpdateMigrationPair() || !updateProcessHolds(ctx, s) || !s.hold.takeUpdateMigrationTurn() {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	w := s.cell.cfg.Timeout
	if w <= 0 || input.wait <= 0 || input.wait > time.Duration(math.MaxInt64)-w ||
		input.password == "" || input.password == start.password ||
		!validUpdatePermitPath(input.server.path) || !update.ValidDigest(input.server.digest) {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	endpoint := filepath.Join(s.scope.Root, intent.Endpoint)
	directory, err := openUpdatePGDir(int(s.hold.directories[0].Fd()), intent.Endpoint)
	if err != nil {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	defer func() { _ = directory.Close() }()
	if !updateSQLLive(original, inc, directory, endpoint) || !s.checkUpdateMigrationStart(ctx, start, original, inc, directory, endpoint) {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	attempt, err := id.New("attempt")
	if err != nil {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	intent = updatePermitIntent{Scope: intent.Scope, Boot: intent.Boot, Attempt: attempt, Role: updateMigratorPermitRole,
		Program: input.server.path, ProgramDigest: input.server.digest, Endpoint: intent.Endpoint}
	approval := input.plan.Migration.Digest
	if input.plan.Migration.None {
		approval = update.MigrationNone
	}
	rangeOrder := update.MigrationRange{From: input.plan.SchemaFrom, To: input.plan.SchemaTo, Approval: approval}
	bound, cancelBound := context.WithTimeout(ctx, w+input.wait)
	defer cancelBound()
	deadline, _ := bound.Deadline()
	exchange, err := buildUpdateMigrationOrder(intent, s.scope.Root, input.plan.Account, input.password, inc, directory, rangeOrder, deadline, deadline.Add(w))
	if err != nil {
		return updateMigrationAttempt{}, err
	}
	launch, cancelLaunch := context.WithTimeout(bound, w)
	migrator, err := launchUpdateProcess(launch, s, intent, exchange.argv, exchange.environment, &exchange.proof, nil)
	cancelLaunch()
	defer func() {
		if err != nil {
			exchange.closeUpdateMigrationLine()
			_ = migrator.Handle.Close()
		}
	}()
	if err != nil {
		return updateMigrationAttempt{}, err
	}
	answerCtx, cancelAnswer := context.WithTimeout(bound, input.wait)
	defer cancelAnswer()
	delivery, cancelDelivery := context.WithTimeout(answerCtx, 5*time.Second)
	defer cancelDelivery()
	if !s.updateEventHeld(operation) || !updateSQLLive(original, inc, directory, endpoint) || !updateProcessHolds(delivery, s) {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	if err := migrator.sendUpdateMigrationGrant(delivery, exchange.line, exchange.grant, exchange.order); err != nil {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	cancelDelivery()
	answer, err := exchange.receiveUpdateMigrationAnswer(answerCtx)
	if err != nil || !s.updateEventHeld(operation) || !updateProcessHolds(ctx, s) {
		return updateMigrationAttempt{}, errUpdateMigration
	}
	return updateMigrationAttempt{answer: answer, order: exchange.order, postmaster: original,
		migrator: migrator, line: exchange.updateMigrationLine}, nil
}

func (s updateStore) checkUpdateMigrationStart(ctx context.Context, start updatePGStart, p updateLaunchedProcess, inc updatePGIncarnation,
	directory *os.File, endpoint string) bool {
	read, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
	defer cancel()
	config, err := updatePGClientConfig(start.password)
	if err != nil || !updateProcessHolds(read, s) {
		return false
	}
	socket, measured, err := connectUpdatePG(read, directory, config, p, filepath.Dir(endpoint), start.inventory.system, false)
	return err == nil && socket == inc.Socket && measured == inc.Started && updateSQLLive(p, inc, directory, endpoint) && read.Err() == nil
}
