package localcell

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type privatePGOriginFixture struct {
	updateAttemptFixture
	ctx          context.Context
	installation *trust.InstallationHold
	pair         *UpdateHold
	process      updateProcessFixture
}

func newPrivatePGOriginFixture(t *testing.T, sameWitness bool) *privatePGOriginFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, installation, pair := newCommandUpdateTestFixture(t, "lc_originfixture1")
	operation, end := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(end)
	ctx := WithUpdateOperation(t.Context(), operation)
	s, err := newUpdateStore(ctx, c, pair)
	updateHoldCheck(t, err)
	s.installation = installation
	prepared := updateStorePreparationFixture(t, &s)
	if sameWitness {
		boot, err := serviceBootID()
		updateHoldCheck(t, err)
		pid := os.Getpid()
		birth, alive, err := processIdentity(pid)
		updateHoldCheck(t, err)
		witness, ok := update.PreparationWitnessFromLinuxLease(boot, birth, pid)
		if !alive || !ok {
			t.Fatal("fixture launcher cannot supply the preparation witness")
		}
		prepared.Witness, prepared.Barrier.Observer, prepared.Barrier.BootID = witness, witness, boot
	}
	updateHoldCheck(t, s.publishUpdatePreparation(ctx, prepared))
	prep := prepared.updatePreparation
	f := updateProgressFixture{
		updateStore: s,
		open:        journalUpdateTestOpen(prep.OperationID),
		dir:         c.path("journal", "updates", prep.OperationID),
		events:      updateTxnFixture(updateTxnEventLimit).progress.entries,
		preparation: prep,
		intent: updateRecord{
			OperationID: prep.OperationID, InstallationID: s.scope.InstallationID,
			MaintenanceGeneration: prep.Fence.Generation, Target: prep.Target,
			Channel: "unmanaged", LayoutVersion: LayoutVersion, PGMajor: 16, State: updatePrepared,
		},
	}
	key := updateTxnKey{installation: s.scope.InstallationID, operation: prep.OperationID, generation: prep.Initial.Counter}
	for i := range f.events {
		f.events[i].subject.key, f.events[i].subject.owner, f.events[i].proof = key, prep.updateTxnOwner(), ""
	}
	raw, err := json.Marshal(f.intent)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(c.updateIntentPath(prep.OperationID), raw, 0o600))
	repairSeed(t, c, f.open)

	process := updateProcessFixtureForPreparation(t, s, prep)
	intent := updatePermitFixtureIntent()
	intent.Scope = process.intent.Scope
	intent.Boot, intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	proc := newCensusFake()
	self := os.Getpid()
	if self != censusFakeSelf {
		delete(proc.processesByID, censusFakeSelf)
	}
	attemptProcessAdd(proc, self, process.intent.ParentIdentity, "/", "/usr/bin/witself")
	proc.namespace, proc.namespacePIDs = process.intent.Namespace, strconv.Itoa(self)
	return &privatePGOriginFixture{
		updateAttemptFixture: updateAttemptFixture{f, t, intent, filepath.Join(f.dir, "permits"), proc},
		ctx:                  ctx, installation: installation, pair: pair, process: process,
	}
}

func (f *privatePGOriginFixture) withHost(t *testing.T, run func()) error {
	t.Helper()
	return trust.WithUpdateSession(updateOperation(f.ctx), f.installation, f.pair, f.installation.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		s, err := newUpdateStore(f.ctx, f.cell, f.pair)
		updateHoldCheck(t, err)
		s.installation = f.installation
		f.updateStore, err = s.underUpdateColdSource(updateColdSource{
			cell: f.cell, hold: f.pair, installationID: s.scope.InstallationID, hostSession: session.HostSession,
		})
		updateHoldCheck(t, err)
		run()
		return nil
	})
}

func (f *privatePGOriginFixture) appendTo(t *testing.T, from, until int) {
	t.Helper()
	for _, event := range f.events[from:until] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
}

func (f *privatePGOriginFixture) acquireAgain(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.pair.Close())
	pair, err := f.cell.HoldUpdate(updateOperation(f.ctx))
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })
	f.pair = pair
}

func (f *privatePGOriginFixture) launch(t *testing.T, role string, number int, attempt string) updateLaunchedProcess {
	t.Helper()
	process := f.process
	process.store, process.intent.Role, process.intent.Number, process.intent.Attempt = f.updateStore, role, number, attempt
	p, err := launchUpdateProcess(f.ctx, process.store, process.intent, process.args(), process.environment(), nil, nil)
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	attemptProcessAdd(f.proc, p.PID, p.Identity, f.dir, process.program())
	return p
}

func (f *privatePGOriginFixture) observe(t *testing.T, head int, live updateLaunchedProcess) (updateProgressObservation, updateAttemptFacts) {
	t.Helper()
	subject := f.events[0].subject
	settled, _, err := f.cell.settleUpdateProgress(f.ctx, f.pair, updateLogObserve(t, f.cell), subject, &f.updateStore)
	updateHoldCheck(t, err)
	if settled.progress.head.revision != uint64(head) {
		t.Fatal("fixture did not settle the required progress")
	}
	facts, err := f.readUpdateAttemptsWith(f.ctx, subject, settled, head >= 17, f.proc)
	updateHoldCheck(t, err)
	if facts.state != updateAttemptPostgresLive || facts.attempt != live.Attempt || facts.processes[live.Attempt] != updateExitStillThere ||
		facts.lastPG.Intent.Attempt != live.Attempt || facts.lastPG.Binding.PID != live.PID || facts.lastPG.Binding.Identity != live.Identity {
		t.Fatal("complete passive reading did not identify the fixture's only live private server")
	}
	return settled, facts
}

func assertPrivatePGOrigin(ctx context.Context, t *testing.T, s updateStore, subject updateTxnSubject, seen updateProgressObservation, facts updateAttemptFacts, retained *updateLaunchedProcess, want update.NextProof) {
	t.Helper()
	got, live := s.updatePrivatePGOrigin(ctx, subject, seen, facts, retained)
	if got != want {
		t.Fatalf("private PostgreSQL origin = %d, want %d", got, want)
	}
	if want == 0 && live != (updatePermitObservation{}) || want != 0 && live != facts.lastPG {
		t.Fatal("private PostgreSQL origin did not carry precisely the permitted live attempt")
	}
}

func TestUpdatePrivatePGOriginAcquisition(t *testing.T) {
	f := newPrivatePGOriginFixture(t, true)
	subject := f.events[0].subject
	var original updateLaunchedProcess
	var permit updatePermitObservation
	updateHoldCheck(t, f.withHost(t, func() {
		f.appendTo(t, 0, 11)
		original = f.launch(t, "postmaster", 1, updateAttemptFixtureExpected[0].attempt)
		seen, facts := f.observe(t, 11, original)
		permit = facts.lastPG
		assertUpdatePrivatePGStamp(t, f.updateStore, permit.PermissionDigest, "original permission")
		copied := f.updateStore
		assertPrivatePGOrigin(f.ctx, t, copied, subject, seen, facts, &original, update.NextExact)
	}))
	updateHoldCheck(t, f.withHost(t, func() {
		seen, facts := f.observe(t, 11, original)
		if facts.lastPG != permit {
			t.Fatal("second callback did not read the original permission")
		}
		assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &original, update.NextExact)
		for _, want := range updateAttemptFixtureExpected[1:] {
			f.write(f.record(want), updatePermitPermitted)
		}
		f.appendTo(t, 11, 17)
	}))

	f.acquireAgain(t)
	updateHoldCheck(t, f.withHost(t, func() {
		seen, facts := f.observe(t, 17, original)
		if facts.lastPG != permit || permit.Intent.ParentPID != os.Getpid() || permit.Intent.ParentIdentity != f.process.intent.ParentIdentity {
			t.Fatal("reacquisition changed the original launcher's PID, birth or permission")
		}
		launcherWitness, ok := update.PreparationWitnessFromLinuxLease(permit.Intent.Boot, permit.Intent.ParentIdentity, permit.Intent.ParentPID)
		if !ok || launcherWitness != f.preparation.Witness {
			t.Fatal("fixture did not preserve the original preparation witness through reacquisition")
		}
		assertUpdatePrivatePGStamp(t, f.updateStore, "", "reacquisition in the original launcher")
		assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, nil, update.NextAbsent)
		assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &original, update.NextAbsent)

		endUpdatePrivatePGFixture(t, original)
		delete(f.proc.processesByID, original.PID)
		recovery := f.launch(t, "recovery", 2, "attempt_eeeeeeeeeeeeeeee")
		seen, facts = f.observe(t, 17, recovery)
		if facts.processes[original.Attempt] != updateExitDeparted {
			t.Fatal("recovery fixture did not establish the original server's departure")
		}
		assertUpdatePrivatePGStamp(t, f.updateStore, facts.lastPG.PermissionDigest, "later holder's recovery permission")
		assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &recovery, update.NextExact)
	}))
}

func TestUpdatePrivatePGOriginRetainedLaunch(t *testing.T) {
	f := newPrivatePGOriginFixture(t, false)
	subject := f.events[0].subject
	updateHoldCheck(t, f.withHost(t, func() {
		f.appendTo(t, 0, 11)
		original := f.launch(t, "postmaster", 1, updateAttemptFixtureExpected[0].attempt)
		seen, facts := f.observe(t, 11, original)
		otherFD, err := unix.PidfdOpen(os.Getpid(), 0)
		updateHoldCheck(t, err)
		otherHandle := os.NewFile(uintptr(otherFD), "fixture coordinator pidfd")
		t.Cleanup(func() { updateHoldCheck(t, otherHandle.Close()) })
		closedFD, err := unix.Dup(int(original.Handle.Fd()))
		updateHoldCheck(t, err)
		closedHandle := os.NewFile(uintptr(closedFD), "closed copy of fixture pidfd")
		updateHoldCheck(t, closedHandle.Close())
		for _, row := range []struct {
			name   string
			stamp  string
			change func(*updateLaunchedProcess)
			noArg  bool
			want   update.NextProof
		}{
			{name: "owned", stamp: facts.lastPG.PermissionDigest, want: update.NextExact},
			{name: "missing_retained", stamp: facts.lastPG.PermissionDigest, noArg: true},
			{name: "retained_attempt", stamp: facts.lastPG.PermissionDigest, change: func(p *updateLaunchedProcess) { p.Attempt = "attempt_zzzzzzzzzzzzzzzz" }},
			{name: "retained_PID", stamp: facts.lastPG.PermissionDigest, change: func(p *updateLaunchedProcess) { p.PID++ }},
			{name: "retained_birth", stamp: facts.lastPG.PermissionDigest, change: func(p *updateLaunchedProcess) { p.Identity += "0" }},
			{name: "retained_handle", stamp: facts.lastPG.PermissionDigest, change: func(p *updateLaunchedProcess) { p.Handle = nil }},
			{name: "closed_handle", stamp: facts.lastPG.PermissionDigest, change: func(p *updateLaunchedProcess) { p.Handle = closedHandle }},
			{name: "foreign_handle", stamp: facts.lastPG.PermissionDigest, change: func(p *updateLaunchedProcess) { p.Handle = otherHandle }},
			{name: "empty_with_retained", want: update.NextAbsent},
			{name: "empty_without_retained", noArg: true, want: update.NextAbsent},
			{name: "different_with_retained", stamp: facts.lastPG.Intent.ProgramDigest, want: update.NextOther},
			{name: "different_without_retained", stamp: facts.lastPG.Intent.ProgramDigest, noArg: true, want: update.NextOther},
		} {
			t.Run(row.name, func(t *testing.T) {
				f.pair.mu.Lock()
				f.pair.privatePGPermission = row.stamp
				f.pair.mu.Unlock()
				p := original
				retained := &p
				if row.noArg {
					retained = nil
				}
				if row.change != nil {
					row.change(retained)
				}
				assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, retained, row.want)
			})
		}
	}))
}

func TestUpdatePrivatePGOriginScopeAndEvidence(t *testing.T) {
	f := newPrivatePGOriginFixture(t, false)
	subject := f.events[0].subject
	updateHoldCheck(t, f.withHost(t, func() {
		f.appendTo(t, 0, 11)
		original := f.launch(t, "postmaster", 1, updateAttemptFixtureExpected[0].attempt)
		seen, facts := f.observe(t, 11, original)
		assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &original, update.NextExact)
		for _, row := range []struct {
			name   string
			change func(*updatePermitObservation)
		}{
			{"installation", func(p *updatePermitObservation) { p.Intent.Scope.Installation += "_other" }},
			{"operation", func(p *updatePermitObservation) { p.Intent.Scope.Operation = "update_zzzzzzzzzzzzzzzz" }},
			{"spent_generation", func(p *updatePermitObservation) { p.Intent.Scope.Generation++ }},
			{"candidate", func(p *updatePermitObservation) { p.Intent.Scope.Candidate = "candidate_other" }},
			{"permission", func(p *updatePermitObservation) { p.PermissionDigest = strings.Repeat("e", 64) }},
			{"permission_phase", func(p *updatePermitObservation) { p.State = updatePermitBound }},
		} {
			t.Run(row.name, func(t *testing.T) {
				damaged := facts
				damaged.attempts, damaged.postgres = maps.Clone(facts.attempts), slices.Clone(facts.postgres)
				row.change(&damaged.lastPG)
				damaged.attempts[original.Attempt], damaged.postgres[0] = damaged.lastPG, damaged.lastPG
				assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, damaged, &original, 0)
			})
		}
		for _, row := range []struct {
			name   string
			change func(*updateAttemptFacts)
		}{
			{"unknown_process", func(v *updateAttemptFacts) { v.processes[original.Attempt] = updateExitUnknown }},
			{"wrong_live_attempt", func(v *updateAttemptFacts) { v.attempt = "attempt_zzzzzzzzzzzzzzzz" }},
			{"wrong_last_permission", func(v *updateAttemptFacts) { v.lastPG.PermissionDigest = v.lastPG.Intent.ProgramDigest }},
			{"wrong_live_identity", func(v *updateAttemptFacts) { v.full.Identity += "0" }},
			{"foreign_live_process", func(v *updateAttemptFacts) { v.full.PID = os.Getpid() }},
			{"unseen_attempt", func(v *updateAttemptFacts) { delete(v.attempts, original.Attempt) }},
			{"unobserved_census", func(v *updateAttemptFacts) { v.full.Answer = censusUnknown }},
		} {
			t.Run(row.name, func(t *testing.T) {
				damaged := facts
				damaged.attempts, damaged.processes = maps.Clone(facts.attempts), maps.Clone(facts.processes)
				row.change(&damaged)
				assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, damaged, &original, 0)
			})
		}
		t.Run("changed_fence_time", func(t *testing.T) {
			path := f.cell.path("journal", "maintenance.json")
			fence := f.preparation.Fence
			fence.Since = fence.Since.Add(time.Second)
			updateHoldCheck(t, os.WriteFile(path, updateMaintenanceBytes(fence), 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(path, updateMaintenanceBytes(f.preparation.Fence), 0o600)) })
			assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &original, 0)
		})
		t.Run("missing_permission_record", func(t *testing.T) {
			path := filepath.Join(f.permits, original.Attempt, "permission.json")
			updateHoldCheck(t, os.Rename(path, path+".removed"))
			t.Cleanup(func() { updateHoldCheck(t, os.Rename(path+".removed", path)) })
			assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &original, 0)
		})
		t.Run("process_exited_after_reading", func(t *testing.T) {
			endUpdatePrivatePGFixture(t, original)
			assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &original, 0)
			// Without an owned stamp or retained pidfd, only the live
			// process recheck can identify this stale survivor reading.
			f.pair.mu.Lock()
			f.pair.privatePGPermission = ""
			f.pair.mu.Unlock()
			assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, nil, 0)
		})
	}))
}

func TestUpdatePrivatePGOriginNumberedHistory(t *testing.T) {
	f := newPrivatePGOriginFixture(t, false)
	subject := f.events[0].subject
	updateHoldCheck(t, f.withHost(t, func() {
		f.appendTo(t, 0, 11)
		original := f.launch(t, "postmaster", 1, updateAttemptFixtureExpected[0].attempt)
		for _, want := range updateAttemptFixtureExpected[1:] {
			f.write(f.record(want), updatePermitPermitted)
		}
		f.appendTo(t, 11, 17)

		// Construct the adverse history that a proper recovery startup refuses:
		// a new permission while the original private process is still present.
		recovery := f.launch(t, "recovery", 2, "attempt_zzzzzzzzzzzzzzzz")
		seen, _, err := f.cell.settleUpdateProgress(f.ctx, f.pair, updateLogObserve(t, f.cell), subject, &f.updateStore)
		updateHoldCheck(t, err)
		facts, err := f.readUpdateAttemptsWith(f.ctx, subject, seen, true, f.proc)
		updateHoldCheck(t, err)
		if facts.processes[original.Attempt] != updateExitStillThere || facts.processes[recovery.Attempt] != updateExitStillThere ||
			facts.lastPG.Intent.Attempt != recovery.Attempt {
			t.Fatal("fixture did not read both permitted private servers")
		}
		t.Run("two_live_servers", func(t *testing.T) {
			// Exercise the origin's own ambiguity check even if the passive
			// census happened to report one of the two. Supply the expected
			// last server in the top-level answer and retain both process states.
			both := facts
			both.state, both.attempt = updateAttemptPostgresLive, recovery.Attempt
			both.full.PID, both.full.Identity = recovery.PID, recovery.Identity
			assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, both, &recovery, 0)
		})
		t.Run("higher_unpermitted_intent", func(t *testing.T) {
			endUpdatePrivatePGFixture(t, original)
			delete(f.proc.processesByID, original.PID)
			later := f.intent
			later.Role, later.Number, later.Attempt = "recovery", 3, "attempt_2222222222222222"
			f.write(later, updatePermitIntentOnly)
			seen, facts := f.observe(t, 17, recovery)
			if facts.processes[later.Attempt] != updateExitNeverAuthorized || facts.attempts[later.Attempt].State != updatePermitIntentOnly {
				t.Fatal("fixture failed to prove that the later intent never issued permission")
			}
			assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &recovery, update.NextExact)
			for _, row := range []struct {
				name    string
				attempt string
			}{
				{"non_pg_process_unknown", updateAttemptFixtureExpected[1].attempt},
				{"unpermitted_process_unknown", later.Attempt},
			} {
				t.Run(row.name, func(t *testing.T) {
					damaged := facts
					damaged.processes = maps.Clone(facts.processes)
					damaged.processes[row.attempt] = updateExitUnknown
					assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, damaged, &recovery, 0)
				})
			}
		})
	}))

	t.Run("survivor_is_not_last_permission", func(t *testing.T) {
		f := newPrivatePGOriginFixture(t, false)
		subject := f.events[0].subject
		updateHoldCheck(t, f.withHost(t, func() {
			f.appendTo(t, 0, 11)
			original := f.launch(t, "postmaster", 1, updateAttemptFixtureExpected[0].attempt)
			for _, want := range updateAttemptFixtureExpected[1:] {
				f.write(f.record(want), updatePermitPermitted)
			}
			f.appendTo(t, 11, 17)
			last := f.intent
			last.Role, last.Number, last.Attempt = "recovery", 2, "attempt_2222222222222222"
			f.write(last, updatePermitPermitted)
			seen := f.settle()
			facts, err := f.readUpdateAttemptsWith(f.ctx, subject, seen, true, f.proc)
			updateHoldCheck(t, err)
			if facts.state != updateAttemptPostgresLive || facts.attempt != original.Attempt || facts.lastPG.Intent != last ||
				facts.processes[last.Attempt] != updateExitDeparted {
				t.Fatal("last permission fixture did not leave only the earlier server alive")
			}
			assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &original, 0)
		}))
	})
}

func TestUpdatePrivatePGOriginHolds(t *testing.T) {
	t.Run("entry_check_precedes_evidence", func(t *testing.T) {
		f := newPrivatePGOriginFixture(t, false)
		updateHoldCheck(t, f.withHost(t, func() {
			s := f.updateStore
			checks := 0
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				checks++
				return f.installation.RevalidateInstallation(ctx, root)
			})
			assertPrivatePGOrigin(f.ctx, t, s, f.events[0].subject, updateProgressObservation{}, updateAttemptFacts{}, nil, 0)
			if checks != 1 {
				t.Fatal("origin rejected the evidence before asking the entry holds")
			}
		}))
	})
	for _, row := range []struct {
		name string
		path string
	}{
		{"installation", updateHoldMarker},
		{"operation_pair", updateHoldRunFile},
		{"host", updateHoldHostFile},
	} {
		for _, cut := range []string{"entry", "final"} {
			t.Run(cut+"/"+row.name, func(t *testing.T) {
				f := newPrivatePGOriginFixture(t, false)
				subject := f.events[0].subject
				var lost bool
				err := f.withHost(t, func() {
					f.appendTo(t, 0, 11)
					p := f.launch(t, "postmaster", 1, updateAttemptFixtureExpected[0].attempt)
					seen, facts := f.observe(t, 11, p)
					assertUpdatePrivatePGStamp(t, f.updateStore, facts.lastPG.PermissionDigest, "before losing the held operation")
					lose := func() {
						lost = true
						path := f.cell.path(row.path)
						updateHoldCheck(t, os.Rename(path, path+".lost"))
					}
					if cut == "entry" {
						lose()
					}
					checks := 0
					f.updateStore.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
						if ctx != updateOperation(f.ctx) {
							t.Fatal("origin asked the holds with a detached context")
						}
						checks++
						// The entry and operation-directory admission questions
						// precede the authenticated permit reading. The final
						// question follows the process and stamp observations.
						if cut == "final" && checks == 3 {
							lose()
						}
						return f.installation.RevalidateInstallation(ctx, root)
					})
					assertPrivatePGOrigin(f.ctx, t, f.updateStore, subject, seen, facts, &p, 0)
					if !lost || cut == "entry" && checks != 1 || cut == "final" && checks != 3 {
						t.Fatal("origin did not encounter the lost hold at the requested check")
					}
				})
				if err == nil {
					t.Fatal("closed trust callback reported a live installation, pair and host after exclusion was lost")
				}
			})
		}
	}
}

func TestUpdatePrivatePGOriginConcurrentStamp(t *testing.T) {
	f := newPrivatePGOriginFixture(t, false)
	subject := f.events[0].subject
	updateHoldCheck(t, f.withHost(t, func() {
		f.appendTo(t, 0, 11)
		p := f.launch(t, "postmaster", 1, updateAttemptFixtureExpected[0].attempt)
		seen, facts := f.observe(t, 11, p)
		readStore, writeStore := f.updateStore, f.updateStore
		other := facts.lastPG.Intent.ProgramDigest
		started, stop, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			close(started)
			for {
				select {
				case <-stop:
					return
				default:
					writeStore.hold.mu.Lock()
					writeStore.hold.privatePGPermission = other
					writeStore.hold.mu.Unlock()
					writeStore.hold.mu.Lock()
					writeStore.hold.privatePGPermission = facts.lastPG.PermissionDigest
					writeStore.hold.mu.Unlock()
				}
			}
		}()
		defer func() {
			close(stop)
			<-done
		}()
		<-started
		for range 12 {
			got, attempt := readStore.updatePrivatePGOrigin(f.ctx, subject, seen, facts, &p)
			if (got != update.NextExact && got != update.NextOther) || attempt != facts.lastPG {
				t.Fatal("copied store read a torn stamp during concurrent access")
			}
		}
	}))
}
