//go:build linux || darwin

package trust

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runWriterPeer(t *testing.T, root, action, cut string) {
	t.Helper()
	ready := func() {
		if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
			t.Fatal("peer signal failed")
		}
	}
	pause := func() {
		ready()
		var b [1]byte
		if _, err := io.ReadFull(os.Stdin, b[:]); err != nil {
			t.Fatal("peer interrupted")
		}
	}
	if action == "host" {
		defer holdTestLock(t, filepath.Join(root, ".service-host.lock"))()
		pause()
		return
	}
	err := withWriterSession(t.Context(), root, func(s *writerSession) error {
		switch action {
		case "session":
			pause()
			return nil
		case "replace":
			stop := make(chan struct{})
			go func() {
				_, _ = io.Copy(io.Discard, os.Stdin)
				close(stop)
			}()
			journal, err := loadHandoff(root)
			if err != nil {
				return err
			}
			state := sessionState{t.Context(), s}
			receipt := channelTestReceipt(root, "shell")
			for {
				select {
				case <-stop:
					return nil
				default:
				}
				if err := saveHandoff(t.Context(), s, &journal); err != nil {
					return err
				}
				if err := state.Update(func(*StateSnapshot) error { return nil }); err != nil {
					return err
				}
				if err := writeChannelReceipt(t.Context(), s, receipt); err != nil {
					return err
				}
				if receipt.Revision == 1 {
					ready()
				}
				receipt.Revision++
			}
		}
		f := payloadInput(t)
		f.root = root
		snapshot, err := f.state.Load()
		requireInstallationPublishFixture(t, err)
		op := writerOperation{f, stagePlatformReady(t, f, snapshot), action}
		pos := 0
		s.observe = func(step string) {
			if fmt.Sprintf("%02d-%s", pos, step) == cut {
				pause()
			}
			pos++
		}
		if action == "journal" {
			j, err := loadHandoff(root)
			if err != nil {
				return err
			}
			return saveHandoff(t.Context(), s, &j)
		}
		if action == "switch" {
			journal, err := loadHandoff(root)
			if err != nil {
				return err
			}
			for name, row := range journal.Generations {
				if row.State == "staged" {
					_, _, err := activate(t.Context(), s, name, f.clock)
					return err
				}
			}
			t.Fatal("switch peer did not find the staged generation")
		}
		return op.run(t.Context(), t, s)
	})
	requireInstallationPublishFixture(t, err)
}

// The pipe pins the child at an actual operation boundary until the parent
// either releases it or witnesses a signal exit. No sleeps select a cut.
func startWriterPeer(t *testing.T, root, action, cut string) func(bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	executable, err := os.Executable()
	requireInstallationPublishFixture(t, err)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestInstallationWriterProcesses$", "--", root, action, cut)
	home := t.TempDir()
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
	input, err := cmd.StdinPipe()
	requireInstallationPublishFixture(t, err)
	output, err := cmd.StdoutPipe()
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, cmd.Start())
	joined := false
	t.Cleanup(func() {
		if !joined {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatal("peer did not reach requested writer step")
	}
	return func(kill bool) {
		t.Helper()
		if kill {
			requireInstallationPublishFixture(t, cmd.Process.Kill())
		} else if action == "replace" {
			requireInstallationPublishFixture(t, input.Close())
		} else {
			_, err := input.Write([]byte{1})
			requireInstallationPublishFixture(t, err)
		}
		err := cmd.Wait()
		joined = true
		if ctx.Err() != nil {
			t.Fatal("peer deadline exceeded")
		}
		if !kill {
			requireInstallationPublishFixture(t, err)
			return
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatal("writer did not die by SIGKILL")
		}
	}
}

func TestInstallationWriterProcesses(t *testing.T) {
	if len(os.Args) == 6 && os.Args[2] == "--" {
		runWriterPeer(t, os.Args[3], os.Args[4], os.Args[5])
		return
	}
	f := payloadInput(t)
	for _, action := range []string{"session", "host"} {
		t.Run(action, func(t *testing.T) {
			root := installedRoot(t)
			before := installationSnapshot(t, root)
			finish := startWriterPeer(t, root, action, "")
			requireWritersRefused(t.Context(), t, f, root, root, ReasonInstallationBusy)
			finish(true)
			requireWriterRoundTrip(t, root)
			requireUnchangedInstallation(t, root, before)
		})
	}
	t.Run("during-replacement", func(t *testing.T) {
		root, g, _ := payloadFixture(t)
		finish := startWriterPeer(t, root, "replace", "")
		// The receipt advances only after both other records are replaced.
		revision := func() uint64 {
			b, err := os.ReadFile(filepath.Join(root, "channel", "receipt.json"))
			var r ChannelReceipt
			if err != nil || json.Unmarshal(b, &r) != nil || r.Revision == 0 {
				t.Fatal("peer left an incomplete receipt")
			}
			return r.Revision
		}
		initial := revision()
		deadline := time.Now().Add(time.Minute)
		for {
			if _, err := InspectHandoff(t.Context(), root); err != ReasonInstallationBusy {
				t.Fatalf("writer replacing records returned %s", reasonOf(err))
			}
			if revision() > initial {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("peer made no progress replacing records")
			}
		}
		initial = revision()
		for reads := 1; ; reads++ {
			if got, err := ReadInstallationTrust(root); err != nil || !reflect.DeepEqual(got, g.Trust) {
				t.Fatalf("trust read during replacement lost committed state (%s)", reasonOf(err))
			}
			if reads >= 32 && revision() > initial {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("peer made no progress during trust reads")
			}
		}
		finish(false)
		requireWriterRoundTrip(t, root)
	})
	t.Run("stage-and-receipt", func(t *testing.T) {
		root := installedRoot(t)
		finish := startWriterPeer(t, root, "receipt", "01-rename receipt.json")
		before := installationSnapshot(t, root)
		if _, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, root); err != ReasonInstallationBusy {
			t.Fatal("stage ran during receipt commit")
		}
		requireUnchangedInstallation(t, root, before)
		finish(false)
		if r, err := ReadChannelReceipt(root); err != nil || r.Revision != 1 {
			t.Fatal("winning writer did not publish")
		}
		if _, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, root); err != ReasonOwnershipOverlap {
			t.Fatal("next stage missed winning declaration")
		}
		if got, err := ReadInstallationTrust(root); err != nil || !reflect.DeepEqual(got, emptyState()) {
			t.Fatal("refused staging advanced authority")
		}
	})
}

func TestInstallationWriterKill(t *testing.T) {
	t.Run("switch-projections", checkInterruptedSwitchProjections)
	t.Run("activate-again", func(t *testing.T) {
		op := newWriterOperation(t, "activate")
		root, name := op.input.root, op.generation.Name
		finish := startWriterPeer(t, root, "activate", "05-published handoff.json")
		finish(true)
		j, err := loadHandoff(root)
		if err != nil || j.Generations[name].State != "activating" {
			t.Fatal("kill missed durable activation intent")
		}
		payload, receipt, err := Activate(t.Context(), root, name, op.input.clock)
		if err != nil || payload.Generation != name || receipt.Generation != name {
			t.Fatalf("activation did not recover its own intent (%s)", reasonOf(err))
		}
		j, err = loadHandoff(root)
		if err != nil || j.Generations[name].State != "activated" || !reflect.DeepEqual(j.Generations[name].Receipt, &receipt) {
			t.Fatal("repeated activation did not commit its receipt")
		}
	})
	for _, action := range []string{"stage", "activate", "reconcile", "discard", "retire", "receipt", "republish"} {
		steps := expectedWriterSteps(action)
		for i, step := range steps {
			record := strings.HasPrefix(step, "rename ") || strings.HasPrefix(step, "published ")
			extracting := action == "stage" && (step == "chmod component postgresql" || step == "temporary handoff.json")
			removing := action == "retire" && step == "remove generation"
			// Before it the entry is right and nothing of the record has begun.
			binding := action == "republish" && step == "temporary binding.json"
			if !record && !extracting && !removing && !binding {
				continue
			}
			cut := fmt.Sprintf("%02d-%s", i, step)
			t.Run(action+"/"+cut, func(t *testing.T) {
				op := newWriterOperation(t, action)
				root := op.input.root
				old, err := loadHandoff(root)
				requireInstallationPublishFixture(t, err)
				trust, err := ReadInstallationTrust(root)
				requireInstallationPublishFixture(t, err)
				stop := startWriterPeer(t, root, action, cut)
				before := installationSnapshot(t, root)
				stop(true)
				requireWriterRoundTrip(t, root)
				requireUnchangedInstallation(t, root, before)
				committed := steps[:i+1]
				if action == "stage" && slices.Contains(committed, "published trust-state.json") {
					trust = op.generation.Trust
				}
				state, err := ReadInstallationTrust(root)
				if err != nil || !reflect.DeepEqual(state, trust) {
					t.Fatal("interruption tore or advanced trust state")
				}
				checkInterruptedJournal(t, op, old, committed)
				if action == "receipt" {
					receipt, err := ReadChannelReceipt(root)
					want := ChannelReceipt{Channel: "unmanaged"}
					if strings.HasPrefix(step, "published ") {
						want = channelTestReceipt(root, "shell")
					}
					if err != nil || !reflect.DeepEqual(receipt, want) {
						t.Fatal("interrupted declaration was neither intact state")
					}
				}
				if action == "stage" {
					checkInterruptedStage(t, op, committed)
				}
				if action == "republish" {
					checkInterruptedRepublication(t, op, step)
				}
				if action == "activate" && step == "rename handoff.json" {
					// The interrupted intent leaves a journal temporary file but neither
					// candidate below has a generation of its own yet.
					for _, sequence := range []uint64{2, 3} {
						next := payloadNext(t, op.input, sequence)
						if _, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, root); err != ReasonGenerationInvalid {
							t.Fatal("journal remnant did not block fresh staging")
						}
					}
				}
			})
		}
	}
}

func checkInterruptedSwitchProjections(t *testing.T) {
	for _, row := range []struct {
		action, step, state string
		entryAdvanced       bool
		bindingAdvanced     bool
	}{
		{action: "switch", step: "04-rename handoff.json", state: "staged"},
		{action: "switch", step: "05-published handoff.json", state: "activating"},
		{action: "switch", step: "07-rename handoff.json", state: "activating"},
		{action: "switch", step: "08-published handoff.json", state: "activated"},
		{action: "republish", step: "01-entry rename", state: "activated"},
		{action: "republish", step: "02-entry sync", state: "activated", entryAdvanced: true},
		{action: "republish", step: "03-temporary binding.json", state: "activated", entryAdvanced: true},
		{action: "republish", step: "04-rename binding.json", state: "activated", entryAdvanced: true},
		{action: "republish", step: "05-published binding.json", state: "activated", entryAdvanced: true, bindingAdvanced: true},
	} {
		t.Run(row.action+"/"+row.step, func(t *testing.T) {
			f := payloadInput(t)
			previous, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
			requireInstallationPublishFixture(t, err)
			_, _, err = Activate(t.Context(), f.root, previous.Name, f.clock)
			requireInstallationPublishFixture(t, err)
			oldBinding := bindingTestPair(t, f.root)
			bindingTestPut(t, f.root, "binding.json", bindingTestEncode(t, oldBinding))
			retireFixtureEntry(t, f.root, installationEntryName, previous)
			f = payloadNext(t, f, 2)
			successor, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
			requireInstallationPublishFixture(t, err)
			if row.action == "republish" {
				_, _, err = Activate(t.Context(), f.root, successor.Name, f.clock)
				requireInstallationPublishFixture(t, err)
			}
			finish := startWriterPeer(t, f.root, row.action, row.step)
			finish(true)

			journal := handoverJournalFixture(t, f.root).journal
			if journal.Generations[successor.Name].State != row.state {
				t.Fatal("cut did not leave the expected activation state")
			}
			entry := previous
			if row.entryAdvanced {
				entry = successor
			}
			if got, ok := entryTestLeaf(t, f.root, installationEntryName); !ok || got != installationEntryText(entry.Name, entry.Host) {
				t.Fatal("cut did not leave the expected complete entry text")
			}
			binding := oldBinding
			if row.bindingAdvanced {
				binding.Generation = successor.Name
				binding.ActivationRevision = journal.Generations[successor.Name].Revision
				binding.Revision++
			}
			bindingTestIs(t, f.root, binding)

			holdHandoverLock(t, f.root)
			before := installationSnapshot(t, f.root)
			observe := func(g Generation) (HostStart, error) {
				file := hostStartFixtureFor(f.root, g).host
				image, err := readHostIdentity(file)
				requireInstallationPublishFixture(t, err)
				return (runningHostClaim{g.Name, file, image}).observe(t.Context(), f.root)
			}
			old, oldErr := observe(previous)
			current, currentErr := observe(successor)
			switch row.state {
			case "staged":
				if oldErr != nil || old.Generation.Name != previous.Name || old.Predecessor != (HandoffPredecessor{}) {
					t.Fatalf("previous active host refused before intent: %s", reasonOf(oldErr))
				}
				requireRunningRefusal(t, "staged successor", current, currentErr, ReasonPayloadIdentity)
			case "activating":
				requireRunningRefusal(t, "previous host while intent remains", old, oldErr, ReasonHandoffTransition)
				requireRunningRefusal(t, "successor host while intent remains", current, currentErr, ReasonHandoffTransition)
			case "activated":
				requireHandoverStart(t, old, oldErr, hostStartFixtureFor(f.root, successor).host)
				want := HandoffPredecessor{Generation: oldBinding.Generation, Revision: oldBinding.ActivationRevision}
				if currentErr != nil || current.Generation.Name != successor.Name || current.Predecessor != want {
					t.Fatalf("activated host refused the committed cut or lost its predecessor: %s", reasonOf(currentErr))
				}
			}
			requireUnchangedInstallation(t, f.root, before)
		})
	}
}

func checkInterruptedJournal(t *testing.T, op writerOperation, want HandoffJournal, steps []string) {
	t.Helper()
	root, name := op.input.root, op.generation.Name
	got, err := loadHandoff(root)
	requireInstallationPublishFixture(t, err)
	// SWAP1: the model starts from the journal as it was before the writer
	// ran and computes each value that the writer records. The staging anchor
	// comes from the generation's document and its installed record. The claim
	// is the empty pair when no row is activated in want at the intent save,
	// else the activated row's name and own revision. The own revision equals
	// the journal's revision after the completion save. One value is read from
	// got: the receipt time of a reconciliation, which is the wall clock's.
	anchor := func() HandoffAnchor {
		t.Helper()
		state, err := ReadInstallationTrust(root)
		requireInstallationPublishFixture(t, err)
		record, ok := state.Installed[digestBytes(op.generation.Document)]
		if !ok {
			t.Fatal("staged generation has no installed record")
		}
		return HandoffAnchor{Document: digestBytes(op.generation.Document), Installed: installedCommitment(record)}
	}
	if r, present := want.Generations[name]; present && r.StagingAnchor != anchor() {
		t.Fatal("fixture row does not carry the anchor of its document and installed record")
	}
	for _, step := range steps {
		if step != "published handoff.json" {
			continue
		}
		want.Revision++
		switch op.action {
		case "stage":
			want.Generations[name] = HandoffRecord{State: "staged", StagingAnchor: anchor()}
		case "discard":
			r := want.Generations[name]
			r.State = "faulted"
			want.Generations[name] = r
		case "retire":
			r := want.Generations[name]
			r.State = "retired"
			want.Generations[name] = r
		case "activate", "reconcile":
			r := want.Generations[name]
			if r.State == "staged" {
				// Intent save: compute the pair-match claim from want.
				var claim HandoffPredecessor
				for other, record := range want.Generations {
					if other != name && record.State == "activated" {
						claim = HandoffPredecessor{Generation: other, Revision: record.Revision}
						break
					}
				}
				c := claim
				r.State = "activating"
				r.Predecessor = &c
				want.Generations[name] = r
				continue
			}
			// Completion save: the previously activated row becomes
			// superseded (state only) and the pending row becomes activated
			// with its own revision equal to want.Revision after this save.
			for other, record := range want.Generations {
				if other != name && record.State == "activated" {
					record.State = "superseded"
					want.Generations[other] = record
				}
			}
			host := filepath.Join(root, "payload", name, op.generation.Host)
			identity, err := readHostIdentity(host)
			requireInstallationPublishFixture(t, err)
			when := op.input.clock.Now
			if op.action == "reconcile" {
				receipt := got.Generations[name].Receipt
				if receipt == nil || receipt.ActivatedAt.IsZero() {
					t.Fatal("interrupted reconciliation lost receipt time")
				}
				when = receipt.ActivatedAt
			}
			r.State = "activated"
			r.Receipt = &ActivationReceipt{Version: 1, Generation: name, Host: host, Identity: identity, ActivatedAt: when}
			r.Revision = want.Revision
			want.Generations[name] = r
		}
	}
	if got.Generations[name].StagingAnchor != want.Generations[name].StagingAnchor {
		t.Fatal("interruption left another staging anchor than the model's")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("interruption left an unexpected journal")
	}
	if op.action == "discard" {
		// The next run is the same discard. It writes the row, or finds that the
		// killed one did.
		r := want.Generations[name]
		again := error(ReasonNothingToDiscard)
		if r.State == "activating" {
			again = nil
			r.State = "faulted"
			want.Generations[name] = r
			want.Revision++
		}
		if err := DiscardPendingActivation(t.Context(), root, name, *r.Predecessor); err != again {
			t.Fatalf("discard after an interrupted one returned %s", reasonOf(err))
		}
		if !reflect.DeepEqual(claimJournal(t, root), want) {
			t.Fatal("a second discard left an unexpected journal")
		}
		// A discard killed before its rename leaves its temporary file, and the
		// second one does not remove it. The capacity check of staging refuses
		// every file directly under payload but the lock and the journal, so
		// nothing more is staged, as after any other killed save of the journal
		// (M569.1).
		var staging error
		if steps[len(steps)-1] == "rename handoff.json" {
			staging = ReasonGenerationInvalid
		}
		next := payloadNext(t, op.input, 3)
		if _, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, root); err != staging {
			t.Fatalf("staging after an interrupted discard returned %s", reasonOf(err))
		}
		return
	}
	recovered, err := InspectHandoff(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	if want.Generations[name].State == "activating" {
		if recovered.Generations[name].State != "activated" {
			t.Fatal("interrupted activation not recovered")
		}
	} else if !reflect.DeepEqual(got, recovered) {
		t.Fatal("recovery changed unrelated journal")
	}
	if op.action == "retire" {
		requireInstallationPublishFixture(t, fixtureRetire(t.Context(), root, name, noGenerationProcess))
		if _, err := os.Lstat(filepath.Join(root, "payload", name)); !os.IsNotExist(err) {
			t.Fatal("retirement did not recover removal")
		}
	}
}

func checkInterruptedStage(t *testing.T, op writerOperation, steps []string) {
	t.Helper()
	f := op.input
	var same, other error
	if slices.Contains(steps, "mkdir generation") {
		same = ReasonGenerationExists
	}
	if same != nil && !slices.Contains(steps, "seal generation") || steps[len(steps)-1] == "rename handoff.json" {
		other = ReasonGenerationInvalid
	}
	if _, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root); err != same {
		t.Fatalf("same set after interruption returned %s", reasonOf(err))
	}
	next := payloadNext(t, f, 2)
	if _, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, f.root); err != other {
		t.Fatalf("other set after interruption returned %s", reasonOf(err))
	}
}

func checkInterruptedRepublication(t *testing.T, op writerOperation, step string) {
	t.Helper()
	root := op.input.root
	if text, _ := entryTestLeaf(t, root, installationEntryName); text != installationEntryText(op.generation.Name, op.generation.Host) {
		t.Fatal("interruption lost the entry that was written before the record")
	}
	pair := bindingTestPair(t, root)
	written := pair
	written.Revision = bindingTestStaleRevision + 1
	leftovers := func() []string {
		names, err := filepath.Glob(filepath.Join(root, "service", ".handoff-tmp-*"))
		requireInstallationPublishFixture(t, err)
		return names
	}
	want, left := RepublishResult{Right: true, BindingWritten: true, BindingMayHaveWritten: true, BindingDue: true}, 0
	switch step {
	case "rename binding.json":
		left = 1
	case "published binding.json":
		want = RepublishResult{Right: true, BindingRight: true}
	}
	if want.BindingRight {
		bindingTestIs(t, root, written)
	} else if raw, err := os.ReadFile(bindingTestPath(root)); err != nil || string(raw) != bindingTestStale {
		t.Fatalf("interruption at %q left the record %q", step, raw)
	}
	before := leftovers()
	if len(before) != left {
		t.Fatalf("interruption at %q left %d temporary files, want %d", step, len(before), left)
	}
	if got, err := Republish(t.Context(), root, testInstallationID, allowRepublish); err != nil || got != want {
		t.Fatalf("the next republication gives %+v and %v, want %+v", got, err, want)
	}
	bindingTestIs(t, root, written)
	if !slices.Equal(leftovers(), before) {
		t.Fatal("the next republication swept the interrupted one's temporary file")
	}
}

// Isolate a journal temporary file from any generation of the same name.
func TestInstallationWriterJournalRemnant(t *testing.T) {
	f := payloadInput(t)
	finish := startWriterPeer(t, f.root, "journal", "01-rename handoff.json")
	finish(true)
	requireWriterRoundTrip(t, f.root)
	payload := filepath.Join(f.root, "payload")
	files := installationSnapshot(t, payload)
	if len(files) != 4 {
		t.Fatal("journal cut did not leave exactly one extra file")
	}
	for i := range 2 {
		if i == 1 {
			f = payloadNext(t, f, 2)
		}
		if _, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root); err != ReasonGenerationInvalid {
			t.Fatal("pending journal admitted staging")
		}
		requireUnchangedInstallation(t, payload, files)
	}
}
