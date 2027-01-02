//go:build linux

package localcell

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
)

type forwardRunCalls struct {
	t         *testing.T
	operation context.Context
	trace     []string
	facts     []update.NextFacts
	targets   []port.Target
	failAt    string
	failure   error
	edit      func(*trust.Generation)
	take      func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error)
}

func (c *forwardRunCalls) call(name string) error {
	c.trace = append(c.trace, name)
	if c.failAt == name {
		return c.failure
	}
	return nil
}

func (c *forwardRunCalls) portCall(ctx context.Context, name string) error {
	c.t.Helper()
	if ctx != c.operation {
		c.t.Fatalf("%s did not receive the operation context", name)
	}
	return c.call(name)
}

func (c *forwardRunCalls) local(f discardTestFixture) port.Local {
	var local port.Local
	local.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
		if subject != (port.Subject{}) && subject != f.switchAt.Subject {
			c.t.Fatal("Normalize was given a different subject")
		}
		return f.opening(), c.portCall(ctx, "Normalize")
	}
	local.ReadSwitch = func(ctx context.Context, subject port.Subject) (port.Switch, error) {
		if subject != (port.Subject{}) {
			c.t.Fatal("ReadSwitch did not ask for the one open update")
		}
		return f.switchAt, c.portCall(ctx, "ReadSwitch")
	}
	local.UseTarget = func(ctx context.Context, target port.Target) error {
		c.targets = append(c.targets, target)
		return c.portCall(ctx, "UseTarget")
	}
	local.ReadTargetVersions = func(ctx context.Context) (port.Versions, error) {
		return port.Versions(forwardRunLines), c.portCall(ctx, "ReadTargetVersions")
	}
	local.Forward = func(ctx context.Context, subject port.Subject, facts update.NextFacts, shortage port.Shortage,
		judge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
		if subject != f.switchAt.Subject || shortage != (port.Shortage{}) {
			c.t.Fatal("Forward received a different subject or a shortage")
		}
		c.facts = append(c.facts, facts)
		updateHoldCheck(c.t, c.portCall(ctx, "Forward"))
		if c.take != nil {
			return c.take(f.switchAt, judge)
		}
		return port.Forwarded{Step: update.NextHold}, nil
	}
	return local
}

func (c *forwardRunCalls) wrap(s trust.UpdateSession) trust.UpdateSession {
	var wrapped trust.UpdateSession
	wrapped.Observe = func() (trust.UpdateObservation, error) {
		if err := c.call("Observe"); err != nil {
			return trust.UpdateObservation{}, err
		}
		return s.Observe()
	}
	wrapped.SettleHandoff = func(o trust.UpdateObservation) trust.UpdateHandoffSettlement {
		settlement := s.SettleHandoff(o)
		updateHoldCheck(c.t, settlement.FirstError)
		if c.call("SettleHandoff") != nil {
			return trust.UpdateHandoffSettlement{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{FirstError: c.failure}}
		}
		if c.failAt == "EmptySettlement" {
			return trust.UpdateHandoffSettlement{}
		}
		return settlement
	}
	wrapped.ObserveNames = func(o trust.UpdateObservation, source, target string, member update.HostMember) (update.NextVersion, update.NextVersion, error) {
		if err := c.call("ObserveNames"); err != nil {
			return "", "", err
		}
		return s.ObserveNames(o, source, target, member)
	}
	wrapped.Revalidate = func(journal trust.HandoffJournal) error {
		if err := c.call("Revalidate"); err != nil {
			return err
		}
		return s.Revalidate(journal)
	}
	wrapped.ReadUpdateSelection = func(o trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
		if err := c.call("ReadUpdateSelection"); err != nil {
			return trust.UpdateSelectionInput{}, err
		}
		selected, err := s.ReadUpdateSelection(o)
		if err != nil {
			return selected, err
		}
		selected.Generation.Components = slices.Clone(selected.Generation.Components)
		editForwardRunPostgres(&selected.Generation, func(component *trust.Component) {
			component.Inventory = append(slices.Clone(component.Inventory), trust.InventoryEntry{
				Path: "postgresql/bin/pg_controldata", SHA256: forwardRunControl(), Executable: true,
			})
		})
		if c.edit != nil {
			c.edit(&selected.Generation)
		}
		return selected, nil
	}
	return wrapped
}

func forwardRunControl() string { return update.Digest([]byte("fixture pg_controldata")) }

var forwardRunLines = run.ProgramLines{PostgreSQL: "postgres line", Server: "server line", Worker: "worker line"}

func (c *forwardRunCalls) finish(f discardTestFixture, configure func(*port.Local, *trust.UpdateSession, trust.UpdateSession)) (run.ForwardResult, error) {
	c.t.Helper()
	var result run.ForwardResult
	var runErr error
	updateHoldCheck(c.t, c.withSession(f, func(local port.Local, wrapped, session trust.UpdateSession) {
		if configure != nil {
			configure(&local, &wrapped, session)
		}
		result, runErr = run.FinishCommitted(c.operation, local, wrapped, forwardRunLines)
	}))
	return result, runErr
}

func (c *forwardRunCalls) reconcile(f discardTestFixture, configure func(*port.Local, *trust.UpdateSession, trust.UpdateSession)) (run.Reconciled, error) {
	c.t.Helper()
	var result run.Reconciled
	var runErr error
	sessionErr := c.withSession(f, func(local port.Local, wrapped, session trust.UpdateSession) {
		if configure != nil {
			configure(&local, &wrapped, session)
		}
		result, runErr = run.Reconcile(c.operation, local, wrapped)
	})
	if !errors.Is(sessionErr, runErr) {
		updateHoldCheck(c.t, sessionErr)
	}
	return result, runErr
}

func (c *forwardRunCalls) withSession(f discardTestFixture, body func(port.Local, trust.UpdateSession, trust.UpdateSession)) error {
	c.t.Helper()
	marker, hold := commandUpdateTestHolds(c.t, f.cell)
	return trust.WithUpdateSession(c.operation, marker, hold, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		body(c.local(f), c.wrap(session), session)
		return nil
	})
}

func (c *forwardRunCalls) wantTrace(want ...string) {
	c.t.Helper()
	if !slices.Equal(c.trace, want) {
		c.t.Fatalf("forward run calls = %v, want %v", c.trace, want)
	}
}

func TestFinishCommittedSelection(t *testing.T) {
	for _, row := range []struct {
		state        string
		selection    update.NextSelection
		entry        update.NextVersion
		binding      update.NextVersion
		withoutStage bool
	}{
		{"old", update.NextUntouched, update.NextOriginal, update.NextNotApplicable, true},
		{"staged", update.NextStaged, update.NextOriginal, update.NextNotApplicable, true},
		{"prestaged", update.NextPrestaged, update.NextOriginal, update.NextNotApplicable, false},
		{"activating", update.NextIntent, "", "", false},
		{"faulted", update.NextDiscarded, update.NextOriginal, update.NextNotApplicable, false},
		{"activated", update.NextCommit, update.NextOriginal, update.NextNotApplicable, false},
	} {
		t.Run(row.state, func(t *testing.T) {
			state := row.state
			if state == "old" || state == "prestaged" {
				state = "staged"
			}
			f := newDiscardTestFixture(t, state)
			_, source := commandSwitchTestGeneration(t, f.cell.cfg.Root, f.switchAt.Source)
			updateHoldCheck(t, os.Symlink(source.EntryText(f.switchAt.Source), f.cell.path("witself-service-host")))
			if row.withoutStage {
				old := f.image
				old.Generations = maps.Clone(old.Generations)
				delete(old.Generations, f.switchAt.Target)
				old.Revision--
				saved, err := trust.HandoffCanonical(old)
				updateHoldCheck(t, err)
				f.switchAt.Before = saved
				if row.state == "old" {
					f.switchAt.Count = 9
					updateHoldCheck(t, os.WriteFile(f.journalPath(), []byte(saved), 0o600))
				}
			}
			calls := forwardRunCalls{t: t, operation: t.Context()}
			result, err := calls.finish(f, nil)
			updateHoldCheck(t, err)
			updateHoldCheck(t, result.Target)
			want := update.NextFacts{Selection: row.selection, Admission: update.NextExact, Entry: row.entry, Binding: row.binding, Asker: update.NextCommand}
			if len(calls.facts) != 1 || calls.facts[0] != want {
				t.Fatalf("round facts = %+v, want %+v", calls.facts, want)
			}
			trace := []string{"Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames"}
			if row.state == "activated" {
				trace = append(trace, "ReadUpdateSelection", "UseTarget")
				want := port.Target{Control: forwardRunControl(), PostgreSQL: forwardRunLines.PostgreSQL,
					Server: forwardRunLines.Server, Worker: forwardRunLines.Worker}
				if len(calls.targets) != 1 || calls.targets[0] != want {
					t.Fatal("UseTarget did not receive the inventory digest and all three version lines")
				}
			}
			calls.wantTrace(append(trace, "Revalidate", "Forward")...)
		})
	}
}

func TestFinishCommittedObservationErrors(t *testing.T) {
	for _, name := range []string{"Observe", "SettleHandoff", "EmptySettlement", "ReadSwitch", "ObserveNames", "Revalidate"} {
		t.Run(name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activated")
			failure := errors.New("fixture observation failed")
			want := []string{"Normalize", "Normalize"}
			for _, step := range []string{"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "ReadUpdateSelection", "UseTarget", "Revalidate"} {
				want = append(want, step)
				if step == name || step == "SettleHandoff" && name == "EmptySettlement" {
					break
				}
			}
			calls := forwardRunCalls{t: t, operation: t.Context(), failAt: name, failure: failure}
			_, err := calls.finish(f, nil)
			if name == "EmptySettlement" {
				if err == nil || err.Error() != "update discard evidence is unproved" {
					t.Fatalf("empty settlement error = %v", err)
				}
			} else if err != failure {
				t.Fatalf("observation error = %v, want the failing call's error", err)
			}
			calls.wantTrace(want...)
		})
	}
}

func TestFinishCommittedForeignSelection(t *testing.T) {
	for _, name := range []string{"different_limit", "foreign_names", "foreign_installation"} {
		t.Run(name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activated")
			updateHoldCheck(t, os.Symlink(f.switchAt.Member.EntryText(f.switchAt.Target), f.cell.path("witself-service-host")))
			switch name {
			case "foreign_names":
				f.switchAt.Source, f.switchAt.Target = f.switchAt.Target, f.switchAt.Source
			case "foreign_installation":
				// Keep the port's binding while publishing the other installation's
				// committed journal over the same signed release pair and entry.
				before, err := trust.DecodeSavedHandoff(f.switchAt.Before)
				updateHoldCheck(t, err)
				foreign := f.switchAt
				foreign.Binding.Installation = "lc_qrstuvwxyzabcdef"
				predecessor := trust.HandoffPredecessor{Generation: foreign.Source, Revision: before.Generations[foreign.Source].Revision}
				intent, err := trust.HandoffUpdateIntent(before, predecessor, foreign.Target, update.BindingCommitment(foreign.Binding))
				updateHoldCheck(t, err)
				image := switchTestImage(t, f.cell, "activated", intent, predecessor, foreign)
				raw, err := trust.HandoffCanonical(image)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.journalPath(), []byte(raw), 0o600))
			default:
				f.switchAt.Limit--
			}
			calls := forwardRunCalls{t: t, operation: t.Context()}
			result, err := calls.finish(f, func(_ *port.Local, wrapped *trust.UpdateSession, _ trust.UpdateSession) {
				wrapped.ObserveNames = func(trust.UpdateObservation, string, string, update.HostMember) (update.NextVersion, update.NextVersion, error) {
					t.Fatal("the foreign journal was asked for its names")
					return "", "", nil
				}
			})
			if err != nil {
				t.Fatalf("a foreign journal should hold without an error: %v", err)
			}
			if len(calls.facts) != 1 || calls.facts[0] != (update.NextFacts{
				Selection: update.NextOtherSelection, Admission: update.NextExact, Asker: update.NextCommand,
			}) || result.Forwarded.Step != update.NextHold {
				t.Fatal("a foreign journal did not give exact admission to the hold")
			}
			calls.wantTrace("Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "Revalidate", "Forward")
		})
	}
}

func TestFinishCommittedJudge(t *testing.T) {
	f := newDiscardTestFixture(t, "activated")
	want := f.image.Generations[f.switchAt.Target]
	calls := forwardRunCalls{t: t, operation: t.Context()}
	calls.take = func(seen port.Switch, judge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
		for _, count := range []uint64{16, 17, 18} {
			seen.Count = count
			got, err := judge(seen)
			updateHoldCheck(t, err)
			if got.Meaning != update.HandoffCommitted || got.Continuous || got.Revision != f.image.Revision ||
				got.Count != count || got.Receipt != trust.HandoffReceiptIdentity(want.Receipt) {
				t.Fatalf("judge did not return the exact committed projection at count %d", count)
			}
		}
		seen.Count = 15
		if _, err := judge(seen); err == nil {
			t.Fatal("judge accepted a committed image at count 15")
		}
		seen.Count = 18
		replacement := f.journalPath() + ".replacement"
		updateHoldCheck(t, os.WriteFile(replacement, []byte(f.journalBytes(t)), 0o600))
		updateHoldCheck(t, os.Rename(replacement, f.journalPath()))
		if _, err := judge(seen); err == nil {
			t.Fatal("judge accepted another handoff file with identical bytes")
		}
		return port.Forwarded{Step: update.NextHold}, nil
	}
	_, err := calls.finish(f, nil)
	updateHoldCheck(t, err)
}

func TestFinishCommittedWritesRealCommitEvent(t *testing.T) {
	f := newFinishTestFixture(t, "activated")
	operation := t.Context()
	calls := forwardRunCalls{t: t, operation: operation}
	updateHoldCheck(t, trust.WithUpdateSession(operation, f.marker, f.hold, f.marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		store, err := f.underUpdateColdSource(updateColdSource{
			cell: f.cell, hold: f.hold, installationID: f.marker.ID(), hostSession: session.HostSession,
		})
		updateHoldCheck(t, err)
		scope := updateCommandScope{store: &store, ctx: operation}
		var round int
		var lastCount uint64
		var local port.Local
		local.Normalize = scope.normalizeCommandOpening
		local.ReadSwitch = func(ctx context.Context, subject port.Subject) (port.Switch, error) {
			seen, err := scope.readCommandSwitch(ctx, subject)
			lastCount = seen.Count
			return seen, err
		}
		local.UseTarget = scope.useCommandTarget
		local.Forward = func(ctx context.Context, subject port.Subject, facts update.NextFacts, _ port.Shortage,
			judge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
			round++
			if facts.Selection != update.NextCommit {
				t.Fatal("the signed committed journal did not select the commit")
			}
			if round == 2 {
				if lastCount != 17 {
					t.Fatalf("the next round read %d events, want 17", lastCount)
				}
				return port.Forwarded{Step: update.NextHold}, nil
			}
			if round != 1 || lastCount != 16 {
				t.Fatal("the commit writer did not start from exactly sixteen events")
			}
			err := store.continueUpdateProgress(ctx, f.events[0].subject.key, 17, nil, commandEvidence(subject, judge), nil)
			return port.Forwarded{Step: update.NextAppendCommit, Changed: err == nil}, err
		}
		result, err := run.FinishCommitted(operation, local, calls.wrap(session), run.ProgramLines{})
		if err != nil {
			t.Fatalf("the real writer did not accept the settled commit: %v", err)
		}
		updateHoldCheck(t, result.Target)
		if round != 2 || result.Forwarded.Step != update.NextHold {
			t.Fatal("the commit event did not lead to a second round")
		}
		seen, err := f.observe(t)
		updateHoldCheck(t, err)
		observed, err := session.Observe()
		updateHoldCheck(t, err)
		row := observed.Journal.Generations[f.want.Target]
		if commit := seen.evidence[16].Commit; commit == nil || row.UpdateBinding == nil ||
			commit.JournalRevision != observed.Journal.Revision || commit.Binding != *row.UpdateBinding ||
			commit.Receipt != trust.HandoffReceiptIdentity(row.Receipt) {
			t.Fatal("the durable event does not name the revision, binding and receipt of the signed commit")
		}
		return nil
	}))
}

func TestFinishCommittedTarget(t *testing.T) {
	for _, row := range []struct {
		name, failAt string
		edit         func(*trust.Generation)
		wantTarget   bool
	}{
		{"once", "", nil, true},
		{"missing_component", "", func(g *trust.Generation) {
			g.Components = slices.DeleteFunc(g.Components, func(c trust.GenerationComponent) bool { return c.Component.Role == "postgresql" })
		}, false},
		{"missing_entry", "", func(g *trust.Generation) {
			editForwardRunPostgres(g, func(c *trust.Component) { c.Inventory = c.Inventory[:len(c.Inventory)-1] })
		}, false},
		{"wrong_folder", "", func(g *trust.Generation) {
			editForwardRunPostgres(g, func(c *trust.Component) { c.Inventory[len(c.Inventory)-1].Path = "postgresql/other/pg_controldata" })
		}, false},
		{"duplicate_role", "", func(g *trust.Generation) {
			for _, c := range g.Components {
				if c.Component.Role == "postgresql" {
					g.Components = append(g.Components, c)
					return
				}
			}
		}, false},
		{"wrong_generation", "", func(g *trust.Generation) { g.Name = "stable-999-0000000000000000" }, false},
		{"generation_error", "ReadUpdateSelection", nil, false},
		{"bind_error", "UseTarget", nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activated")
			failure := errors.New("fixture target failed")
			calls := forwardRunCalls{t: t, operation: t.Context(), failAt: row.failAt, failure: failure, edit: row.edit}
			var round int
			calls.take = func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
				round++
				if round == 1 {
					return port.Forwarded{Step: update.NextAppendCommit, Changed: true}, nil
				}
				return port.Forwarded{Step: update.NextHold}, nil
			}
			result, err := calls.finish(f, nil)
			if err != nil || round != 2 || result.Forwarded.Step != update.NextHold {
				t.Fatalf("the target reading stopped the forward run: %v", err)
			}
			if (row.failAt != "" && result.Target != failure) ||
				(result.Target == nil) != (row.wantTarget && row.failAt == "") ||
				len(calls.targets) != map[bool]int{false: 0, true: 1}[row.wantTarget] {
				t.Fatal("the run bound an unproved target or lost the target error")
			}
			reads := slices.DeleteFunc(slices.Clone(calls.trace), func(name string) bool { return name != "ReadUpdateSelection" })
			if len(reads) != 1 {
				t.Fatalf("ReadUpdateSelection ran %d times, want once", len(reads))
			}
		})
	}
}

func editForwardRunPostgres(g *trust.Generation, edit func(*trust.Component)) {
	for i := range g.Components {
		if c := &g.Components[i].Component; c.Role == "postgresql" {
			edit(c)
		}
	}
}

func TestFinishCommittedProjectsNamesAfterWorkEnded(t *testing.T) {
	f := newDiscardTestFixture(t, "activated")
	operation := context.WithoutCancel(t.Context())
	work, cancelWork := context.WithCancel(operation)
	cancelWork()
	if !errors.Is(work.Err(), context.Canceled) {
		t.Fatal("the fixture work is still live")
	}
	calls := forwardRunCalls{t: t, operation: operation}
	calls.take = func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
		return port.Forwarded{Step: update.NextWriteEntry}, nil
	}
	result, err := calls.finish(f, func(local *port.Local, wrapped *trust.UpdateSession, session trust.UpdateSession) {
		steps := []update.NextStep{update.NextWriteEntry, update.NextWriteBinding, update.NextRemoveFence}
		var projected []string
		local.Settle = func(ctx context.Context, subject port.Subject, facts update.NextFacts) (port.Settlement, error) {
			if subject != f.switchAt.Subject || facts.Selection != update.NextCommit || facts.Admission != update.NextExact {
				t.Fatal("Settle did not receive the proved committed facts and subject")
			}
			updateHoldCheck(t, calls.portCall(ctx, "Settle"))
			if len(steps) == 0 {
				t.Fatal("unexpected extra settlement call")
			}
			step := steps[0]
			steps = steps[1:]
			return port.Settlement{Step: step, Closed: step == update.NextRemoveFence}, nil
		}
		project := func(name string, projectName func(trust.HandoffJournal, string, string, update.ProjectionSide, ...update.HostMember) error) func(trust.HandoffJournal, string, string, update.ProjectionSide, ...update.HostMember) error {
			return func(j trust.HandoffJournal, source, target string, side update.ProjectionSide, member ...update.HostMember) error {
				updateHoldCheck(t, calls.call(name))
				projected = append(projected, name)
				if len(projected) > 2 || projected[len(projected)-1] != []string{"ProjectEntry", "ProjectBinding"}[len(projected)-1] {
					t.Fatal("the names were not projected in entry then binding order")
				}
				if !reflect.DeepEqual(j, f.image) || source != f.switchAt.Source || target != f.switchAt.Target ||
					side != update.ProjectionTarget || !slices.Equal(member, []update.HostMember{f.switchAt.Member}) {
					t.Fatalf("%s did not project the settled target with the exact signed member", name)
				}
				return projectName(j, source, target, side, member...)
			}
		}
		wrapped.ProjectEntry = project("ProjectEntry", session.ProjectEntry)
		wrapped.ProjectBinding = project("ProjectBinding", session.ProjectBinding)
	})
	updateHoldCheck(t, err)
	if !result.Settlement.Closed {
		t.Fatal("the operation did not settle after its work had ended")
	}
	calls.wantTrace("Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames",
		"ReadUpdateSelection", "UseTarget", "Revalidate", "Forward",
		"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Settle", "ProjectEntry",
		"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Settle", "ProjectBinding",
		"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Settle")
}

func TestReconcileChoosesAbortMember(t *testing.T) {
	for _, row := range []struct {
		name, image, member string
		step                update.NextStep
		selection           update.NextSelection
		meaning             update.HandoffMeaning
	}{
		{"staged", "staged", "DecideAbort", update.NextRecordAbort, update.NextStaged, update.HandoffOwnStaged},
		{"faulted", "faulted", "DecideAbort", update.NextRecordAbort, update.NextDiscarded, update.HandoffFaulted},
		{"back_out", "faulted", "BackOut", update.NextEndRestricted, update.NextDiscarded, update.HandoffFaulted},
		{"reserve", "faulted", "DisposeAbortReserve", update.NextDisposeReserve, update.NextDiscarded, update.HandoffFaulted},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDiscardTestFixture(t, row.image)
			if row.image == "staged" {
				old := f.image
				old.Generations = maps.Clone(old.Generations)
				delete(old.Generations, f.switchAt.Target)
				old.Revision--
				saved, err := trust.HandoffCanonical(old)
				updateHoldCheck(t, err)
				f.switchAt.Before = saved
			}
			calls := forwardRunCalls{t: t, operation: t.Context()}
			failure := errors.New("fixture abort step failed")
			calls.take = func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
				return port.Forwarded{Step: row.step}, nil
			}
			result, err := calls.reconcile(f, func(local *port.Local, _ *trust.UpdateSession, _ trust.UpdateSession) {
				member := func(name string) func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error {
					return func(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
						updateHoldCheck(t, calls.portCall(ctx, name))
						if subject != f.switchAt.Subject {
							t.Fatal("the abort member received a different subject")
						}
						got, err := judge(f.switchAt)
						updateHoldCheck(t, err)
						if got.Meaning != row.meaning || got.Revision != f.image.Revision || got.Count != 16 {
							t.Fatal("the abort judge did not return the exact settled image")
						}
						return failure
					}
				}
				local.DecideAbort = member("DecideAbort")
				local.BackOut = member("BackOut")
				local.DisposeAbortReserve = member("DisposeAbortReserve")
			})
			if err != failure || result.Selection != row.selection || result.Forwarded.Step != row.step {
				t.Fatalf("the run lost the abort member's error, selection or step: %v", err)
			}
			calls.wantTrace("Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Forward", row.member)
		})
	}
}

func TestDiscardAndAbortPreservesPublishedFault(t *testing.T) {
	for _, row := range []struct {
		name    string
		earlier bool
	}{
		{"fresh_discard", false},
		{"earlier_hold", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCommandSwitchTestFixture(t)
			f.seedIntent(t)
			_, source := commandSwitchTestGeneration(t, f.cell.cfg.Root, f.want.Source)
			updateHoldCheck(t, os.Symlink(source.EntryText(f.want.Source), f.cell.path("witself-service-host")))
			operation := t.Context()
			failure := errors.New("fixture abort decision failed")
			request := run.DiscardRequest{Operation: f.want.Subject.ID, Confirmation: "discard-pending-update"}
			marker, pair := f.marker, f.hold
			if row.earlier {
				updateHoldCheck(t, f.withCommandAbortTestPort(operation, pair, marker, pair, func(local port.Local, session trust.UpdateSession) error {
					_, err := run.Discard(operation, operation, local, session, request)
					return err
				}))
				updateHoldCheck(t, pair.Close())
				updateHoldCheck(t, marker.Close())
				marker, pair = commandUpdateTestHolds(t, f.cell)
			}
			updateHoldCheck(t, f.withCommandAbortTestPort(operation, pair, marker, pair, func(local port.Local, session trust.UpdateSession) error {
				// The fixture has no settlement reserve, and the real Forward stops
				// for it. Name the abort step here and run the real decision.
				local.Forward = func(ctx context.Context, subject port.Subject, facts update.NextFacts, shortage port.Shortage,
					_ func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
					if ctx != operation || subject != f.want.Subject || facts.Selection != update.NextDiscarded || shortage != (port.Shortage{}) {
						t.Fatal("reconciliation did not pass the proved discarded operation to Forward")
					}
					return port.Forwarded{Step: update.NextRecordAbort}, nil
				}
				decide := local.DecideAbort
				local.DecideAbort = func(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
					if ctx != operation || subject != f.want.Subject {
						t.Fatal("abort decision did not receive the operation context and exact subject")
					}
					if err := decide(ctx, subject, judge); err != nil {
						t.Fatalf("the abort decision refused the judge of the reconciliation: %v", err)
					}
					f.checkFaultedAbortRecord(t)
					return failure
				}
				discarded, outcome, err := run.DiscardAndAbort(t.Context(), operation, local, session, request)
				if row.earlier {
					joined, ok := err.(interface{ Unwrap() []error })
					if !ok || len(joined.Unwrap()) != 2 {
						t.Fatalf("the repeated discard did not return its refusal beside the abort error: %v", err)
					}
					discardTestRefusal(t, joined.Unwrap()[0], update.DiscardConsentGranted, update.DiscardNothingToDiscard)
					err = joined.Unwrap()[1]
				} else if discarded.Read != update.DiscardReadHappened || discarded.Switch.Count != 16 {
					t.Fatal("the composed run lost the proved discard")
				}
				if err != failure || outcome.Selection != update.NextDiscarded || outcome.Forwarded.Step != update.NextRecordAbort {
					t.Fatalf("discard lost the abort decision or its error: step %v, selection %v, error %v",
						outcome.Forwarded.Step, outcome.Selection, err)
				}
				observed, err := session.Observe()
				updateHoldCheck(t, err)
				if observed.Journal.Generations[f.want.Target].State != "faulted" || observed.Journal.Revision != f.journal.Revision+2 {
					t.Fatal("the abort error did not leave the faulted image")
				}
				return nil
			}))
		})
	}
}

func TestReconcileReadsTargetVersions(t *testing.T) {
	for _, name := range []string{"measured", "measurement_error"} {
		t.Run(name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activated")
			calls := forwardRunCalls{t: t, operation: t.Context()}
			want := port.Target{Control: forwardRunControl(), PostgreSQL: forwardRunLines.PostgreSQL,
				Server: forwardRunLines.Server, Worker: forwardRunLines.Worker}
			if name == "measurement_error" {
				calls.failAt, calls.failure = "ReadTargetVersions", errors.New("fixture version measurement failed")
				want = port.Target{Control: forwardRunControl()}
			}
			calls.take = func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
				if len(calls.facts) == 1 {
					return port.Forwarded{Step: update.NextAppendCommit, Changed: true}, nil
				}
				return port.Forwarded{Step: update.NextHold}, nil
			}
			result, err := calls.reconcile(f, nil)
			if err != nil {
				t.Fatalf("target reading stopped reconciliation: %v", err)
			}
			if result.Target != calls.failure || result.Selection != update.NextCommit || result.Forwarded.Step != update.NextHold {
				t.Fatal("the run lost the target error or failed to continue the commit")
			}
			if !slices.Equal(calls.targets, []port.Target{want}) {
				t.Fatal("UseTarget did not receive the digest and the version lines exactly once")
			}
			calls.wantTrace("Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames",
				"ReadUpdateSelection", "ReadTargetVersions", "UseTarget", "Revalidate", "Forward",
				"Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Forward")
		})
	}
}

func TestReconcileClosedNames(t *testing.T) {
	for _, name := range []string{"lagging", "later_revision"} {
		t.Run(name, func(t *testing.T) {
			f := newDiscardTestFixture(t, "activated")
			subject := port.Subject{ID: f.switchAt.Subject.ID}
			f.switchAt.Subject, f.switchAt.Count, f.switchAt.Later = subject, 18, true
			opening := port.Opening{Subject: subject, Closed: true,
				Mark: update.NextAbsent, Prefix: update.NextExact, Fence: update.NextFenceAbsent}
			_, source := commandSwitchTestGeneration(t, f.cell.cfg.Root, f.switchAt.Source)
			updateHoldCheck(t, os.Symlink(source.EntryText(f.switchAt.Source), f.cell.path("witself-service-host")))
			if name == "later_revision" {
				f.image.Revision++
				raw, err := trust.HandoffCanonical(f.image)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.journalPath(), []byte(raw), 0o600))
			}
			calls := forwardRunCalls{t: t, operation: t.Context()}
			result, err := calls.reconcile(f, func(local *port.Local, wrapped *trust.UpdateSession, session trust.UpdateSession) {
				local.Normalize = func(ctx context.Context, got port.Subject) (port.Opening, error) {
					if got != (port.Subject{}) && got != subject {
						t.Fatal("Normalize received a different closed subject")
					}
					return opening, calls.portCall(ctx, "Normalize")
				}
				local.ReadSwitch = func(ctx context.Context, got port.Subject) (port.Switch, error) {
					if got != subject {
						t.Fatal("ReadSwitch did not receive the closed subject")
					}
					return f.switchAt, calls.portCall(ctx, "ReadSwitch")
				}
				steps := []update.NextStep{update.NextWriteEntry, update.NextWriteBinding, update.NextDone}
				local.Settle = func(ctx context.Context, got port.Subject, facts update.NextFacts) (port.Settlement, error) {
					updateHoldCheck(t, calls.portCall(ctx, "Settle"))
					if got != subject || facts.Selection != update.NextCommit || len(steps) == 0 {
						t.Fatal("Settle did not receive the closed subject and committed selection in its round")
					}
					step := steps[0]
					steps = steps[1:]
					return port.Settlement{Step: step}, nil
				}
				project := func(name string, write func(trust.HandoffJournal, string, string, update.ProjectionSide, ...update.HostMember) error) func(trust.HandoffJournal, string, string, update.ProjectionSide, ...update.HostMember) error {
					return func(j trust.HandoffJournal, source, target string, side update.ProjectionSide, member ...update.HostMember) error {
						updateHoldCheck(t, calls.call(name))
						if !reflect.DeepEqual(j, f.image) || source != f.switchAt.Source || target != f.switchAt.Target ||
							side != update.ProjectionTarget || !slices.Equal(member, []update.HostMember{f.switchAt.Member}) {
							t.Fatalf("%s did not receive the settled journal, generations, side and signed member", name)
						}
						return write(j, source, target, side, member...)
					}
				}
				wrapped.ProjectEntry = project("ProjectEntry", session.ProjectEntry)
				wrapped.ProjectBinding = project("ProjectBinding", session.ProjectBinding)
			})
			if err != nil {
				t.Fatalf("the closed update refused: %v", err)
			}
			if name == "later_revision" {
				if result.Selection != update.NextOtherSelection || result.NamesMoved {
					t.Fatal("the later activation did not keep ownership of the names")
				}
				calls.wantTrace("Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch")
				return
			}
			if result.Settlement.Step != update.NextDone || !result.NamesMoved || result.Selection != update.NextCommit {
				t.Fatal("the closed update did not report its corrected names")
			}
			calls.wantTrace("Normalize", "Normalize",
				"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Settle", "ProjectEntry",
				"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Settle", "ProjectBinding",
				"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Settle")
		})
	}
}

func TestReconcileUsesOperationAfterWorkEnded(t *testing.T) {
	f := newDiscardTestFixture(t, "faulted")
	operation := context.WithoutCancel(t.Context())
	work, cancelWork := context.WithCancel(operation)
	cancelWork()
	if !errors.Is(work.Err(), context.Canceled) {
		t.Fatal("the fixture work is still live")
	}
	calls := forwardRunCalls{t: t, operation: operation}
	steps := []update.NextStep{update.NextRecordAbort, update.NextEndRestricted, update.NextDisposeReserve, update.NextRemoveFence}
	calls.take = func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
		if len(calls.facts) > len(steps) {
			t.Fatal("the run continued past the closing step")
		}
		return port.Forwarded{Step: steps[len(calls.facts)-1]}, nil
	}
	result, err := calls.reconcile(f, func(local *port.Local, _ *trust.UpdateSession, _ trust.UpdateSession) {
		abort := func(name string) func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error {
			return func(ctx context.Context, _ port.Subject, _ func(port.Switch) (update.HandoffSelection, error)) error {
				return calls.portCall(ctx, name)
			}
		}
		local.DecideAbort = abort("DecideAbort")
		local.BackOut = abort("BackOut")
		local.DisposeAbortReserve = abort("DisposeAbortReserve")
		local.Settle = func(ctx context.Context, _ port.Subject, _ update.NextFacts) (port.Settlement, error) {
			return port.Settlement{Step: update.NextRemoveFence, Closed: true}, calls.portCall(ctx, "Settle")
		}
	})
	updateHoldCheck(t, err)
	if !result.Settlement.Closed {
		t.Fatal("the abort did not close after its work ended")
	}
	calls.wantTrace(
		"Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Forward", "DecideAbort",
		"Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Forward", "BackOut",
		"Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Forward", "DisposeAbortReserve",
		"Normalize", "Normalize", "Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Forward",
		"Observe", "SettleHandoff", "ReadSwitch", "ObserveNames", "Revalidate", "Settle")
}

func TestRecoverStartObservation(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installation records require a non-root user")
	}
	for _, name := range []string{"facts", "another_release", "faulted", "abort", "stop_before_DecideAbort", "stop_before_BackOut",
		"stop_before_DisposeAbortReserve", "second_reading", "closed_lagging_names", "closed_second_reading", "stop"} {
		t.Run(name, func(t *testing.T) {
			stopBefore, stopsAbort := strings.CutPrefix(name, "stop_before_")
			image := "activated"
			if name == "faulted" || name == "abort" || stopsAbort {
				image = "faulted"
			}
			f := newDiscardTestFixture(t, image)
			operation, endOperation := context.WithCancel(t.Context())
			defer endOperation()
			work, stop := context.WithCancel(operation)
			defer stop()

			entryPath, bindingPath := f.cell.path("witself-service-host"), f.cell.path("service", servicebinding.FileName)
			_, source := commandSwitchTestGeneration(t, f.cell.cfg.Root, f.switchAt.Source)
			entry := source.EntryText(f.switchAt.Source)
			updateHoldCheck(t, os.Symlink(entry, entryPath))
			binding, ok := servicebinding.Encode(servicebinding.Record{
				Generation: f.switchAt.Source, ActivationRevision: f.image.Generations[f.switchAt.Source].Revision, Revision: 1,
			})
			if !ok {
				t.Fatal("source binding fixture could not be encoded")
			}
			updateHoldCheck(t, os.MkdirAll(f.cell.path("service"), 0o700))
			updateHoldCheck(t, os.WriteFile(bindingPath, binding, 0o600))

			selected := f.switchAt.Target
			if name == "another_release" || image == "faulted" {
				selected = f.switchAt.Source
			}
			generation, err := trust.LoadGeneration(f.cell.cfg.Root, selected)
			updateHoldCheck(t, err)
			generation.Components = slices.Clone(generation.Components)
			editForwardRunPostgres(&generation, func(component *trust.Component) {
				component.Inventory = append(slices.Clone(component.Inventory), trust.InventoryEntry{
					Path: "postgresql/bin/pg_controldata", SHA256: forwardRunControl(), Executable: true,
				})
			})
			host, err := lockfile.AcquireExisting(operation, f.cell.cfg.Root, updateHoldHostFile)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
			pair, err := f.cell.HoldUpdateForStart(operation)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })

			calls := forwardRunCalls{t: t, operation: operation}
			recovery := calls.local(f).Recovery
			abortFailure := errors.New("fixture starting abort failed")
			secondReadFailure := errors.New("fixture starting second read failed")
			reads := 0
			var settled []update.NextFacts
			switch name {
			case "faulted":
				calls.take = func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
					return port.Forwarded{Step: update.NextRecordAbort}, nil
				}
				recovery.DecideAbort = func(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
					updateHoldCheck(t, calls.portCall(ctx, "DecideAbort"))
					if subject != f.switchAt.Subject {
						t.Fatal("DecideAbort received a different subject")
					}
					selection, err := judge(f.switchAt)
					updateHoldCheck(t, err)
					if selection.Meaning != update.HandoffFaulted {
						t.Fatal("starting abort did not judge the settled image as faulted")
					}
					return abortFailure
				}
			case "abort", "stop_before_DecideAbort", "stop_before_BackOut", "stop_before_DisposeAbortReserve":
				rounds := []struct {
					step   update.NextStep
					member string
				}{{update.NextRecordAbort, "DecideAbort"}, {update.NextEndRestricted, "BackOut"},
					{update.NextDisposeReserve, "DisposeAbortReserve"}, {update.NextRemoveFence, "Settle"}}
				calls.take = func(port.Switch, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
					if len(calls.facts) > len(rounds) {
						t.Fatal("the starting run continued past the closing step")
					}
					round := rounds[len(calls.facts)-1]
					if round.member == stopBefore {
						stop()
					}
					return port.Forwarded{Step: round.step}, nil
				}
				abort := func(name string) func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error {
					return func(ctx context.Context, _ port.Subject, _ func(port.Switch) (update.HandoffSelection, error)) error {
						return calls.portCall(ctx, name)
					}
				}
				recovery.DecideAbort = abort("DecideAbort")
				recovery.BackOut = abort("BackOut")
				recovery.DisposeAbortReserve = abort("DisposeAbortReserve")
				recovery.Settle = func(ctx context.Context, _ port.Subject, _ update.NextFacts) (port.Settlement, error) {
					return port.Settlement{Step: update.NextRemoveFence, Closed: true}, calls.portCall(ctx, "Settle")
				}
			case "closed_lagging_names", "closed_second_reading":
				subject := port.Subject{ID: f.switchAt.Subject.ID}
				f.switchAt.Subject, f.switchAt.Count, f.switchAt.Later = subject, 18, true
				recovery.Normalize = func(ctx context.Context, got port.Subject) (port.Opening, error) {
					if got != (port.Subject{}) && got != subject {
						t.Fatal("Normalize received a different closed subject")
					}
					return port.Opening{Subject: subject, Closed: true, Mark: update.NextAbsent,
						Prefix: update.NextExact, Fence: update.NextFenceAbsent}, calls.portCall(ctx, "Normalize")
				}
				recovery.ReadSwitch = func(ctx context.Context, got port.Subject) (port.Switch, error) {
					if got != subject {
						t.Fatal("ReadSwitch did not receive the closed subject")
					}
					return f.switchAt, calls.portCall(ctx, "ReadSwitch")
				}
				recovery.Settle = func(ctx context.Context, got port.Subject, facts update.NextFacts) (port.Settlement, error) {
					if got != subject {
						t.Fatal("Settle did not receive the closed subject")
					}
					settled = append(settled, facts)
					return port.Settlement{Step: update.NextWriteEntry}, calls.portCall(ctx, "Settle")
				}
			case "stop":
				normalize := recovery.Normalize
				recovery.Normalize = func(ctx context.Context, subject port.Subject) (port.Opening, error) {
					opening, err := normalize(ctx, subject)
					if subject != (port.Subject{}) {
						stop()
					}
					return opening, err
				}
			}

			var done bool
			var runErr error
			updateHoldCheck(t, trust.WithUpdateHost(operation, host, pair, f.cell.cfg.Root, f.switchAt.Binding.Installation,
				func(observation trust.UpdateObservation, revalidate func(trust.HandoffJournal) error, _ func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) error {
					check := func(journal trust.HandoffJournal) error {
						reads++
						if (name == "second_reading" || name == "closed_second_reading") && reads == 1 {
							return secondReadFailure
						}
						return revalidate(journal)
					}
					done, runErr = run.RecoverStart(work, operation, recovery, observation, check, generation)
					return nil
				}))

			wantFacts := update.NextFacts{Selection: update.NextCommit, Admission: update.NextExact,
				Entry: update.NextOriginal, Binding: update.NextOriginal, Asker: update.NextHost}
			switch name {
			case "facts":
				if done || runErr != nil || !slices.Equal(calls.facts, []update.NextFacts{wantFacts}) {
					t.Fatalf("starting facts = %+v, want %+v with an unfinished run, got done=%t err=%v", calls.facts, wantFacts, done, runErr)
				}
				want := port.Target{Control: forwardRunControl(), PostgreSQL: forwardRunLines.PostgreSQL,
					Server: forwardRunLines.Server, Worker: forwardRunLines.Worker}
				if !slices.Equal(calls.targets, []port.Target{want}) {
					t.Fatal("UseTarget did not receive the inventory digest and all three version lines")
				}
				calls.wantTrace("Normalize", "Normalize", "ReadSwitch", "ReadTargetVersions", "UseTarget", "Forward")
			case "another_release":
				if done || runErr != nil || !slices.Equal(calls.facts, []update.NextFacts{wantFacts}) || len(calls.targets) != 0 {
					t.Fatal("another release must leave the target unbound and still reach Forward")
				}
				calls.wantTrace("Normalize", "Normalize", "ReadSwitch", "Forward")
			case "faulted":
				if done || runErr != abortFailure {
					t.Fatalf("the faulted update lost the abort member's error, done=%t err=%v", done, runErr)
				}
				calls.wantTrace("Normalize", "Normalize", "ReadSwitch", "Forward", "DecideAbort")
			case "abort":
				if !done || runErr != nil {
					t.Fatalf("the completed abort must let the host go on, done=%t err=%v", done, runErr)
				}
				calls.wantTrace(
					"Normalize", "Normalize", "ReadSwitch", "Forward", "DecideAbort",
					"Normalize", "Normalize", "ReadSwitch", "Forward", "BackOut",
					"Normalize", "Normalize", "ReadSwitch", "Forward", "DisposeAbortReserve",
					"Normalize", "Normalize", "ReadSwitch", "Forward", "ReadSwitch", "Settle")
			case "stop_before_DecideAbort", "stop_before_BackOut", "stop_before_DisposeAbortReserve":
				if done || runErr != context.Canceled {
					t.Fatalf("stopping inside Forward must end the abort, done=%t err=%v", done, runErr)
				}
				if slices.Contains(calls.trace, stopBefore) {
					t.Fatalf("the stopped host began %s: %v", stopBefore, calls.trace)
				}
			case "second_reading":
				if done || runErr != secondReadFailure || reads != 1 || len(calls.facts) != 0 {
					t.Fatalf("the second reading must fail before Forward, done=%t err=%v", done, runErr)
				}
			case "closed_lagging_names":
				if !done || runErr != nil || !slices.Equal(settled, []update.NextFacts{wantFacts}) {
					t.Fatalf("the closed update with lagging names must let the host go on, done=%t err=%v", done, runErr)
				}
				gotEntry, err := os.Readlink(entryPath)
				updateHoldCheck(t, err)
				gotBinding, err := os.ReadFile(bindingPath)
				updateHoldCheck(t, err)
				if gotEntry != entry || !bytes.Equal(gotBinding, binding) {
					t.Fatal("starting recovery changed a lagging name")
				}
				calls.wantTrace("Normalize", "Normalize", "ReadSwitch", "Settle")
			case "closed_second_reading":
				if done || runErr != secondReadFailure {
					t.Fatalf("a failed second reading of the closed update must not let the host go on, done=%t err=%v", done, runErr)
				}
				calls.wantTrace("Normalize", "Normalize", "ReadSwitch")
			case "stop":
				if done || runErr != context.Canceled || len(calls.facts) != 0 {
					t.Fatalf("stopping inside Normalize must prevent Forward, done=%t err=%v", done, runErr)
				}
				calls.wantTrace("Normalize", "Normalize", "ReadSwitch", "UseTarget")
			}
		})
	}
}
