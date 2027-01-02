package trust

import (
	"context"
	"encoding/binary"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func (f updateSwitchFixture) faultOperation() update.DiscardOperation {
	return update.DiscardOperation{ID: f.proofBinding.Operation, Generation: int(f.proofBinding.Generation)}
}

func faultConsent(t *testing.T, operation update.DiscardOperation) update.DiscardConsent {
	t.Helper()
	consent, decision := update.ConsentToDiscard(operation.ID, "discard-pending-update", operation)
	if decision != update.DiscardConsentGranted {
		t.Fatal("fixture could not obtain exact discard consent")
	}
	return consent
}

func (f updateSwitchFixture) fault(t *testing.T, s UpdateSession, before UpdateObservation) (UpdateSwitchResult, error) {
	t.Helper()
	operation := f.faultOperation()
	return s.FaultBound(before, f.source, f.target.Name, operation, f.proofBinding, faultConsent(t, operation))
}

func (f updateSwitchFixture) diskIntent(t *testing.T, binding string) HandoffJournal {
	t.Helper()
	staged, err := loadHandoff(f.root)
	managedTestOK(t, err)
	intent, err := HandoffUpdateIntent(staged, f.source, f.target.Name, binding)
	managedTestOK(t, err)
	updateProjectionPutJournal(t, f.root, intent)
	return intent
}

func expectedFaultJournal(prior HandoffJournal, target string) HandoffJournal {
	next := prior
	next.Generations = maps.Clone(prior.Generations)
	next.Revision++
	row := next.Generations[target]
	row.State = "faulted"
	next.Generations[target] = row
	return next
}

func faultWatchTargetOpens(t *testing.T, target string) func() int {
	t.Helper()
	var directories []string
	managedTestOK(t, filepath.WalkDir(target, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			directories = append(directories, path)
		}
		return err
	}))
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	managedTestOK(t, err)
	t.Cleanup(func() { managedTestOK(t, unix.Close(fd)) })
	for _, dir := range directories {
		_, err := unix.InotifyAddWatch(fd, dir, unix.IN_OPEN|unix.IN_ONLYDIR)
		managedTestOK(t, err)
	}

	return func() int {
		var events [4096]byte
		count := 0
		for {
			n, err := unix.Read(fd, events[:])
			if errors.Is(err, unix.EAGAIN) {
				return count
			}
			managedTestOK(t, err)
			for offset := 0; offset < n; {
				const eventSize = unix.SizeofInotifyEvent
				if n-offset < eventSize {
					t.Fatal("target watch returned a truncated event")
				}
				mask := binary.NativeEndian.Uint32(events[offset+4:])
				if mask&unix.IN_OPEN != 0 {
					count++
				}
				offset += eventSize + int(binary.NativeEndian.Uint32(events[offset+12:]))
			}
		}
	}
}

func TestUpdateFaultIndependentAuthor(t *testing.T) {
	for _, targetState := range []string{"intact", "missing-folder", "damaged-member"} {
		t.Run(targetState, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			f.diskIntent(t, f.binding)
			dir := filepath.Join(f.root, "payload", f.target.Name)
			host := filepath.Join(dir, filepath.FromSlash(f.target.Host))
			switch targetState {
			case "missing-folder":
				managedTestOK(t, os.Rename(dir, dir+".aside"))
				defer func() { managedTestOK(t, os.Rename(dir+".aside", dir)) }()
			case "damaged-member":
				info := managedTestStat(t, host)
				managedTestOK(t, os.Chmod(host, 0700))
				managedTestWrite(t, host, strings.Repeat("x", int(info.Size())))
				managedTestOK(t, os.Chmod(host, info.Mode().Perm()))
			}

			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				if private.intentAfter != nil {
					t.Fatal("independent holder owns an activation intent")
				}
				want := expectedFaultJournal(before.Journal, f.target.Name)
				wantBytes, err := HandoffCanonical(want)
				managedTestOK(t, err)
				renames := 0
				private.switchProbe.rename = func(dir *os.Root, old, next string) error {
					renames++
					return dir.Rename(old, next)
				}
				var opens func() int
				if targetState == "intact" {
					opens = faultWatchTargetOpens(t, dir)
				}

				result, err := f.fault(t, s, before)
				managedTestOK(t, err)
				if opens != nil {
					if count := opens(); count != 0 {
						t.Fatalf("bound fault opened the target %d times", count)
					}
					file, err := os.Open(host)
					managedTestOK(t, err)
					managedTestOK(t, file.Close())
					if opens() == 0 {
						t.Fatal("target watch missed its positive control")
					}
				}
				requireSwitchOutcome(t, result, UpdateSwitchReplaced)
				pub := result.Publication
				if renames != 1 || !completeUpdateReplacement(pub.UpdatePublicationEvidence) ||
					pub.PublishedIdentity == before.handoffRecord.identity || pub.PublishedIdentity != result.After.handoffRecord.identity ||
					result.ReceiptIdentity != "" || result.After.Activated != f.source.Generation || result.After.Activating != "" {
					t.Fatal("bound fault did not prove exactly one replacement with the original source and no new receipt")
				}
				if !reflect.DeepEqual(result.Before, before) {
					t.Fatal("bound fault changed its prior observation")
				}
				assertSwitchImage(t, result.After.Journal, want)
				onDisk := f.ready(t, s, false)
				if onDisk.handoffRecord.bytes != wantBytes || !reflect.DeepEqual(onDisk, result.After) {
					t.Fatal("the independently constructed X is not the exact published file")
				}
				requireAuthorRetainedHandoff(t, private, onDisk.handoffRecord)
				authorRequireSettlement(t, s, result.After)
			}))
		})
	}
}

func TestUpdateFaultPreparationUsesNoSwitchAuthority(t *testing.T) {
	source, err := parser.ParseFile(token.NewFileSet(), "update_fault_linux.go", nil, 0)
	managedTestOK(t, err)
	var preparation *ast.FuncDecl
	for _, decl := range source.Decls {
		if method, ok := decl.(*ast.FuncDecl); ok && method.Name.Name == "faultBound" && method.Recv != nil {
			preparation = method
			break
		}
	}
	if preparation == nil {
		t.Fatal("bound fault preparation is missing")
	}
	for _, forbidden := range []string{
		"LoadGeneration", "RecheckGeneration", "HandoffSignedHost", "intentAfter", "switchActivation",
		"activationSwitchImage", "SwitchChecks", "selectionReceipt", "readHostIdentity", "DiscardPendingActivation",
	} {
		t.Run(forbidden, func(t *testing.T) {
			ast.Inspect(preparation.Body, func(node ast.Node) bool {
				if identifier, ok := node.(*ast.Ident); ok && identifier.Name == forbidden {
					t.Errorf("bound fault preparation references %s", forbidden)
				}
				return true
			})
		})
	}
}

func faultRequireRefusal(t *testing.T, result UpdateSwitchResult, readErr, wantErr error, outcome UpdateSwitchOutcome) {
	t.Helper()
	p := result.Publication
	if readErr != nil || p.FirstError != wantErr || p.Attempt != 0 || p.Stages != (UpdatePublicationStages{}) ||
		result.Outcome != outcome || result.ReceiptIdentity != "" {
		t.Fatalf("bound fault refused at the wrong boundary: outcome %d, attempt %d, stages %+v, first error %v, second error %v",
			result.Outcome, p.Attempt, p.Stages, p.FirstError, readErr)
	}
}

func TestUpdateFaultAfterWithdrawal(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	f.diskIntent(t, f.binding)
	pair := &updateWithdrawnPair{UpdateOperationPair: f.pair}
	f.pair = pair
	managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
		before := f.ready(t, s, false)
		authorRequireSettlement(t, s, before)
		pair.withdrawn = true
		result, err := f.fault(t, s, before)
		if err != nil {
			t.Fatalf("bound fault after a withdrawal returned a second error %v", err)
		}
		requireWithdrawnRefusal(t, s, before, result)
	}))
}

func TestUpdateFaultRefusesInexactConsentOrBinding(t *testing.T) {
	for _, row := range []struct {
		name           string
		consentChange  func(*update.DiscardOperation)
		observedChange func(*update.DiscardOperation)
		bindingChange  func(*update.Binding)
		noConsent      bool
		keepCommitment bool
	}{
		{name: "no-consent", noConsent: true},
		{name: "consent-other-operation", consentChange: func(o *update.DiscardOperation) { o.ID += "-other" }},
		{name: "consent-other-generation", consentChange: func(o *update.DiscardOperation) { o.Generation++ }},
		{name: "observed-other-operation", observedChange: func(o *update.DiscardOperation) { o.ID += "-other" }},
		{name: "observed-other-generation", observedChange: func(o *update.DiscardOperation) { o.Generation++ }},
		{name: "binding-other-operation", bindingChange: func(b *update.Binding) { b.Operation += "-other" }},
		{name: "binding-other-generation", bindingChange: func(b *update.Binding) { b.Generation++ }},
		{name: "binding-high-generation-bits", bindingChange: func(b *update.Binding) { b.Generation += 1 << 32 }},
		{name: "binding-other-installation", bindingChange: func(b *update.Binding) { b.Installation += "-other" }},
		{name: "binding-health-revision", bindingChange: func(b *update.Binding) { b.HealthRevision++ }},
		{name: "binding-health-proof", bindingChange: func(b *update.Binding) { b.HealthProof = "invalid proof" }},
		{name: "binding-equal-health-members", bindingChange: func(b *update.Binding) { b.HealthLink = b.Intent }},
		{name: "binding-empty-intent", bindingChange: func(b *update.Binding) { b.Intent = "" }},
		{name: "binding-empty-health-link", bindingChange: func(b *update.Binding) { b.HealthLink = "" }},
		{name: "binding-empty-candidate", bindingChange: func(b *update.Binding) { b.CandidateData = "" }},
		{name: "binding-commitment", keepCommitment: true, bindingChange: func(b *update.Binding) { b.CandidateData += "-other" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			binding, observed, consented := f.proofBinding, f.faultOperation(), f.faultOperation()
			if row.bindingChange != nil {
				row.bindingChange(&binding)
			}
			if row.observedChange != nil {
				row.observedChange(&observed)
			}
			if row.consentChange != nil {
				row.consentChange(&consented)
			}
			var consent update.DiscardConsent
			if !row.noConsent {
				consent = faultConsent(t, consented)
			}
			commitment := update.BindingCommitment(binding)
			if row.keepCommitment {
				if commitment == f.binding {
					t.Fatal("trial binding did not change its commitment")
				}
				commitment = f.binding
			}
			intent := f.diskIntent(t, commitment)
			_, err := HandoffUpdateFault(intent, f.source, f.target.Name, commitment)
			managedTestOK(t, err)
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				writes := 0
				private.switchProbe.at = func(managedPublicationPoint) error { writes++; return nil }
				result, err := s.FaultBound(before, f.source, f.target.Name, observed, binding, consent)
				faultRequireRefusal(t, result, err, ReasonStateInvalid, UpdateSwitchNotReplaced)
				if writes != 0 || f.pair.PublicationAttempted() || private.handoffPublicationRefused ||
					f.ready(t, s, false).handoffRecord != before.handoffRecord {
					t.Fatal("inexact consent or binding reached the publisher or changed the settled intent")
				}
			}))
		})
	}
}

func TestUpdateFaultRefusesOtherJournalImages(t *testing.T) {
	for _, row := range []string{"O", "S", "C", "X", "ordinary-unbound-I", "absent-target", "wrong-source", "wrong-revision", "wrong-target"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			source, target := f.source, f.target.Name
			switch row {
			case "S":
				// The ordinary fixture already has the target staged.
			case "O":
				journal, err := loadHandoff(f.root)
				managedTestOK(t, err)
				delete(journal.Generations, target)
				updateProjectionPutJournal(t, f.root, journal)
			default:
				journal := f.diskIntent(t, f.binding)
				switch row {
				case "C":
					receipt, member, err := selectionReceipt(UpdateObservation{Root: f.root, Journal: journal}, target)
					managedTestOK(t, err)
					committed, err := HandoffUpdateCommit(journal, source, target, f.binding, f.root, receipt, member)
					managedTestOK(t, err)
					updateProjectionPutJournal(t, f.root, committed)
				case "X":
					updateProjectionPutJournal(t, f.root, expectedFaultJournal(journal, target))
				case "ordinary-unbound-I":
					ordinary := journal.Generations[target]
					ordinary.UpdateBinding = nil
					journal.Generations[target] = ordinary
					updateProjectionPutJournal(t, f.root, journal)
				case "absent-target":
					target = "stable-3-" + strings.Repeat("0", 16)
				case "wrong-source":
					source.Generation = updateReadRetired
				case "wrong-revision":
					source.Revision++
				case "wrong-target":
					target = updateReadRetired
					other := journal.Generations[target]
					other.UpdateBinding = &f.binding
					journal.Generations[target] = other
					updateProjectionPutJournal(t, f.root, journal)
				}
			}
			operation := f.faultOperation()
			consent := faultConsent(t, operation)
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				writes := 0
				private.switchProbe.at = func(managedPublicationPoint) error { writes++; return nil }
				result, err := s.FaultBound(before, source, target, operation, f.proofBinding, consent)
				faultRequireRefusal(t, result, err, ReasonHandoffTransition, UpdateSwitchNotReplaced)
				if writes != 0 || f.pair.PublicationAttempted() || !reflect.DeepEqual(result.Before, before) ||
					!reflect.DeepEqual(result.After, before) || f.ready(t, s, false).handoffRecord != before.handoffRecord {
					t.Fatal("wrong journal image reached publication or changed the readback")
				}
			}))
		})
	}
}

func TestUpdateFaultRequiresCurrentAuthorObservation(t *testing.T) {
	for _, row := range []struct {
		name    string
		settles bool
		outcome UpdateSwitchOutcome
	}{
		{"no-first-settlement", false, UpdateSwitchNotReplaced},
		{"exchanged-kept-image", true, UpdateSwitchUnproved},
		{"stale-expected-trust", true, UpdateSwitchUnproved},
		{"altered-expected-uid", true, UpdateSwitchUnproved},
		{"foreign-observation", true, UpdateSwitchUnproved},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			f.diskIntent(t, f.binding)
			var foreign UpdateObservation
			if row.name == "foreign-observation" {
				managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
					foreign = f.ready(t, s, false)
				}))
			}
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				if row.settles {
					authorRequireSettlement(t, s, before)
				}
				expected, current := before, before
				if row.name == "exchanged-kept-image" {
					restore := changeUpdateHostName(t, f.journal, true)
					defer restore()
					current = f.ready(t, s, false)
					expected = current
					if current.handoffRecord.identity == before.handoffRecord.identity ||
						current.handoffRecord.bytes != before.handoffRecord.bytes {
						t.Fatal("fixture did not exchange only the kept record identity")
					}
				}
				if row.name == "stale-expected-trust" {
					managedTestWrite(t, f.trust, before.trustRecord.bytes+"\n")
					current = f.ready(t, s, false)
					if current.handoffRecord != before.handoffRecord || current.trustRecord == before.trustRecord {
						t.Fatal("fixture did not make the expected trust stale while retaining the same handoff")
					}
				}
				if row.name == "altered-expected-uid" {
					expected.UID++
				}
				if row.name == "foreign-observation" {
					if foreign.handoffRecord != before.handoffRecord || foreign.trustRecord != before.trustRecord ||
						foreign.switchSeal.issuer == before.switchSeal.issuer {
						t.Fatal("fixture did not isolate the observation issuer")
					}
					expected.switchSeal = foreign.switchSeal
				}
				writes := 0
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point == managedPendingObserved {
						writes++
					}
					return nil
				}
				result, err := f.fault(t, s, expected)
				faultRequireRefusal(t, result, err, ReasonStateInvalid, row.outcome)
				if writes != 0 || f.pair.PublicationAttempted() || f.ready(t, s, false).handoffRecord != current.handoffRecord {
					t.Fatal("earlier authority refusal reached publication")
				}

				if row.outcome == UpdateSwitchNotReplaced {
					authorRequireSettlement(t, s, before)
					x, err := f.fault(t, s, before)
					managedTestOK(t, err)
					requireSwitchOutcome(t, x, UpdateSwitchReplaced)
					if writes != 1 {
						t.Fatal("corrected preparation did not publish once")
					}
				}
			}))
		})
	}
}

func TestUpdateFaultEscaped(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	f.diskIntent(t, f.binding)
	pair := f.pair
	checks := 0
	f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
		checks++
		return pair.RevalidatePair(ctx, root)
	}}
	var escaped UpdateSession
	var intent UpdateObservation
	managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
		escaped, intent = s, f.ready(t, s, false)
		authorRequireSettlement(t, s, intent)
	}))
	checks = 0
	prior := managedTestStat(t, f.journal)
	result, err := f.fault(t, escaped, intent)
	faultRequireRefusal(t, result, err, ReasonInstallationInvalid, UpdateSwitchUnproved)
	if checks != 0 || f.pair.PublicationAttempted() || !os.SameFile(prior, managedTestStat(t, f.journal)) ||
		switchNamedBytes(t, f.journal) != intent.handoffRecord.bytes {
		t.Fatal("escaped fault used the caller's retained holds or changed I")
	}
}

func TestUpdateFaultConcurrent(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	f.diskIntent(t, f.binding)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		before := f.ready(t, s, false)
		authorRequireSettlement(t, s, before)
		type answer struct {
			result UpdateSwitchResult
			err    error
		}
		entered, release := make(chan struct{}), make(chan struct{})
		first, other := make(chan answer, 1), make(chan answer, 1)
		private.switchProbe.at = func(point managedPublicationPoint) error {
			if point == managedRenameReady {
				close(entered)
				<-release
			}
			return nil
		}
		call := func(done chan<- answer) {
			result, err := f.fault(t, s, before)
			done <- answer{result, err}
		}
		go call(first)
		select {
		case <-entered:
		case got := <-first:
			t.Fatalf("first fault did not reach the rename boundary: %v", got.result.Publication.FirstError)
		}
		go call(other)
		select {
		case got := <-other:
			close(release)
			faultRequireRefusal(t, got.result, got.err, ReasonInstallationInvalid, UpdateSwitchUnproved)
		case <-time.After(2 * time.Second):
			close(release)
			t.Error("concurrent fault waited for the session lock")
		}
		got := <-first
		requireSwitchOutcome(t, got.result, UpdateSwitchNotReplaced)
		if got.err != nil || got.result.Publication.FirstError != ReasonInstallationInvalid ||
			got.result.Publication.Attempt == 0 || got.result.Publication.Stages.RenameTried ||
			got.result.After.handoffRecord != before.handoffRecord || !private.switchBlocked.Load() || f.pair.PublicationUnproved() {
			t.Fatal("concurrent fault left the first writer authorized to replace I")
		}
		authorRequireNoSettlement(t, s, got.result.After)
	}))
}

func TestUpdateFaultLosesLastPreRenameHold(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	f.diskIntent(t, f.binding)
	pair := f.pair
	lost := errors.New("last pre-rename hold refused")
	armed, checks, losses := false, 0, 0
	f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
		if armed {
			checks++
			if checks == 2 {
				losses++
				return lost
			}
		}
		return pair.RevalidatePair(ctx, root)
	}}
	err := f.run(t, func(s UpdateSession, private *updateSession) {
		before := f.ready(t, s, false)
		seal := requireAuthorHandoffSeal(t, s, before)
		renames := 0
		private.switchProbe.at = func(point managedPublicationPoint) error {
			if point == managedRenameReady {
				armed = true
			}
			return nil
		}
		private.switchProbe.rename = func(dir *os.Root, old, next string) error {
			renames++
			return dir.Rename(old, next)
		}
		result, readErr := f.fault(t, s, before)
		armed = false
		requireSwitchOutcome(t, result, UpdateSwitchUnproved)
		p := result.Publication
		if readErr != nil || p.FirstError != lost || p.Holds || p.Attempt == 0 || p.Stages.RenameTried ||
			losses != 1 || renames != 0 || private.failed != lost || !reflect.DeepEqual(result.After, before) {
			t.Fatal("the final pre-rename hold loss did not refuse the next effect and preserve the first error")
		}
		if !private.switchBlocked.Load() || private.settledHandoff != nil || !pair.PublicationUnproved() {
			t.Fatal("the lost publication hold preserved authority over I")
		}
		if _, ok := before.SettledHandoff(seal); ok {
			t.Fatal("the previous I seal survived loss of the publication hold")
		}
	})
	if err != lost {
		t.Fatalf("scope returned %v, want the original hold error", err)
	}
}

func TestUpdateFaultReadbackLostHold(t *testing.T) {
	for _, row := range []struct {
		name string
		at   int
	}{{"before", 2}, {"after", 3}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			f.diskIntent(t, f.binding)
			pair := f.pair
			writerErr, readErr := errors.New("writer interrupted at reopen"), errors.New("independent hold lost")
			armed, checks := false, 0
			f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
				if armed {
					checks++
					if checks == 1 && row.at == 2 {
						// An omitted entry check reaches malformed trust
						// before it can consume the designated refusal.
						managedTestWrite(t, f.trust, "{")
					}
					if checks == row.at {
						return readErr
					}
				}
				return pair.RevalidatePair(ctx, root)
			}}
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point == managedReopened {
						armed = true
						return writerErr
					}
					return nil
				}
				result, err := f.fault(t, s, before)
				armed = false
				if row.at == 2 {
					managedTestWrite(t, f.trust, before.trustRecord.bytes)
				}
				p := result.Publication
				if err != readErr || p.FirstError != writerErr || checks != row.at || !p.Holds ||
					!p.Stages.Reopened || result.After.Root != "" {
					t.Fatal("bound fault did not preserve independent writer and reading failures at the designated checks")
				}
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				if !private.switchBlocked.Load() || private.settledHandoff != nil || !pair.PublicationUnproved() {
					t.Fatal("the failed independent reading left authorship over X")
				}
				authorRequireNoSettlement(t, s, f.ready(t, s, false))
			}))
		})
	}
}

type faultPairWithoutUnproved struct{ UpdateOperationPair }

func (faultPairWithoutUnproved) PublicationUnproved() bool { return false }

func TestUpdateFaultDoesNotAuthorizeCommit(t *testing.T) {
	for _, row := range []string{"control", "proved-untouched", "rename-left-I", "rename-left-X"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			run := authorPublicationFixture{root: f.root, marker: f.marker, pair: f.pair}
			var surviving updateObservedRecord
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				staged := f.ready(t, s, false)
				authorRequireSettlement(t, s, staged)
				intent := f.apply(s, false, staged, nil)
				requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
				before := intent.After
				seal := requireAuthorHandoffSeal(t, s, before)

				faultErr := errors.New("fault refused before rename")
				switch row {
				case "proved-untouched":
					authorProbeRenameReady(private, func() error { return faultErr })
				case "rename-left-I", "rename-left-X":
					faultErr = ReasonStateIO
					private.switchProbe.rename = func(dir *os.Root, old, next string) error {
						if row == "rename-left-X" {
							managedTestOK(t, dir.Rename(old, next))
						}
						return unix.EIO
					}
				}
				if row != "control" {
					result, err := f.fault(t, s, before)
					managedTestOK(t, err)
					known := row == "proved-untouched"
					want := UpdateSwitchUnproved
					if known {
						want = UpdateSwitchNotReplaced
					}
					requireSwitchOutcome(t, result, want)
					if !f.pair.PublicationAttempted() || result.Publication.FirstError != faultErr ||
						result.Publication.Attempt == 0 || result.Publication.Stages.RenameTried == known {
						t.Fatal("fault fixture did not cut at the designated publication boundary")
					}
					if private.switchBlocked.Load() == known {
						t.Fatal("fault did not independently set the session block")
					}
					if (private.settledHandoff != nil) != known {
						t.Fatal("fault did not independently retain or erase its kept image")
					}
					if f.pair.PublicationUnproved() == known {
						t.Fatal("fault did not independently mark the pair")
					}
					if _, ok := before.SettledHandoff(seal); ok != known {
						t.Fatal("the original I seal has the wrong authority after X")
					}
					surviving = result.After.handoffRecord
					if row == "rename-left-X" {
						assertSwitchImage(t, result.After.Journal, expectedFaultJournal(before.Journal, f.target.Name))
					} else if surviving != before.handoffRecord {
						t.Fatal("the refusal did not leave exactly the author's own I")
					}
				}

				current := f.ready(t, s, false)
				if row != "rename-left-X" && (private.intentAfter == nil || *private.intentAfter != *current.switchSeal ||
					private.switchTried[update.SwitchCommit-update.SwitchIntent]) {
					t.Fatal("the fixture did not preserve the original author's valid, unused C proof")
				}
				firstRound, lastRound, writes := 0, 0, 0
				private.switchProbe = managedPublicationProbe{at: func(point managedPublicationPoint) error {
					if point == managedPendingObserved {
						writes++
					}
					return nil
				}}
				commit := f.applyChecks(s, true, current, func() error { firstRound++; return nil }, func() error { lastRound++; return nil })
				if row == "control" {
					requireSwitchOutcome(t, commit, UpdateSwitchReplaced)
					if firstRound != 1 || lastRound != 1 || writes != 1 {
						t.Fatal("the valid C control did not reach both live checks and publish")
					}
					return
				}

				if commit.Publication.Attempt != 0 || firstRound != 0 || lastRound != 0 || writes != 0 ||
					f.ready(t, s, false).handoffRecord != surviving {
					t.Fatal("failed X let the original author try C")
				}
				if row == "rename-left-I" {
					pair := private.pair
					private.pair = faultPairWithoutUnproved{pair}
					sessionOnly := f.applyChecks(s, true, current, func() error { firstRound++; return nil }, func() error { lastRound++; return nil })
					private.pair = pair
					if sessionOnly.Publication.Attempt != 0 || firstRound != 0 || lastRound != 0 || writes != 0 {
						t.Fatal("the session block alone let the original author try C")
					}
				}
				if row != "proved-untouched" {
					authorRequireNoSettlement(t, s, current)
				}
			}))
			if row == "control" || row == "proved-untouched" {
				return
			}

			managedTestOK(t, run.run(t, func(s UpdateSession, private *updateSession) {
				current := f.ready(t, s, false)
				if current.handoffRecord != surviving {
					t.Fatal("another callback on the spent pair did not observe the surviving file")
				}
				authorRequireNoRetry(t, private, current, false)
				authorRequireNoSettlement(t, s, current)
			}))
			run = run.reacquire(t)
			managedTestOK(t, run.run(t, func(s UpdateSession, private *updateSession) {
				current := f.ready(t, s, false)
				if current.handoffRecord != surviving {
					t.Fatal("the new holder did not independently observe the surviving file")
				}
				authorRequireSettlement(t, s, current)
				state := current.Journal.Generations[f.target.Name].State
				if (row == "rename-left-I" && state != "activating") || (row == "rename-left-X" && state != "faulted") {
					t.Fatal("the definitive observation collapsed I and X into one answer")
				}
				writes := 0
				private.switchProbe.at = func(managedPublicationPoint) error { writes++; return nil }
				againI, againC := f.apply(s, false, current, nil), f.apply(s, true, current, nil)
				if againI.Publication.Attempt != 0 || againC.Publication.Attempt != 0 || writes != 0 ||
					f.ready(t, s, false).handoffRecord != surviving {
					t.Fatal("settling the surviving image gave the new holder authority to retry I or C")
				}
			}))
		})
	}
}
