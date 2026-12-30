//go:build linux || darwin

package trust

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

type writerOperation struct {
	input      payloadFixtureInput
	generation Generation
	action     string
}

func newWriterOperation(t *testing.T, action string) writerOperation {
	t.Helper()
	f := payloadInput(t)
	snapshot, err := f.state.Load()
	requireInstallationPublishFixture(t, err)
	g := stagePlatformReady(t, f, snapshot)
	switch action {
	case "activate", "reconcile", "retire":
		_, err = StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		requireInstallationPublishFixture(t, err)
		if action == "reconcile" {
			funnelRecordActivatingIntent(t, f.root, g.Name)
		}
		if action == "retire" {
			_, _, err := Activate(t.Context(), f.root, g.Name, f.clock)
			requireInstallationPublishFixture(t, err)
			next := payloadNext(t, f, 2)
			second, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, next.root)
			requireInstallationPublishFixture(t, err)
			_, _, err = Activate(t.Context(), f.root, second.Name, f.clock)
			requireInstallationPublishFixture(t, err)
		}
	case "republish":
		// The entry is missing, and the record names a generation that is gone.
		_, err = StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		requireInstallationPublishFixture(t, err)
		_, _, err = Activate(t.Context(), f.root, g.Name, f.clock)
		requireInstallationPublishFixture(t, err)
		bindingTestPut(t, f.root, servicebinding.FileName, bindingTestStale)
	case "discard":
		// The pending row is the first generation's, as in every other action.
		// The second one is activated, so that the claim is a pair. The first
		// one's check would therefore refuse; a pending generation that passes
		// it is discarded in TestDiscardPendingActivation.
		_, err = StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		requireInstallationPublishFixture(t, err)
		next := payloadNext(t, f, 2)
		second, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, next.root)
		requireInstallationPublishFixture(t, err)
		_, _, err = Activate(t.Context(), f.root, second.Name, f.clock)
		requireInstallationPublishFixture(t, err)
		funnelRecordActivatingIntent(t, f.root, g.Name)
	}
	return writerOperation{f, g, action}
}

func noGenerationProcess(context.Context, string) (bool, error) { return false, nil }

func (op writerOperation) run(ctx context.Context, t *testing.T, s *writerSession) error {
	t.Helper()
	f, g := op.input, op.generation
	switch op.action {
	case "stage":
		return stageAcceptedGeneration(ctx, s, g, f.archives, f.clock, DefaultPayloadBudget)
	case "activate":
		_, _, err := activate(ctx, s, g.Name, f.clock)
		return err
	case "reconcile":
		_, err := inspectHandoff(ctx, s)
		return err
	case "discard":
		journal, err := loadHandoff(s.root)
		requireInstallationPublishFixture(t, err)
		return discardPendingActivation(ctx, s, g.Name, *journal.Generations[g.Name].Predecessor)
	case "retire":
		return retireGeneration(ctx, s, g.Name, noGenerationProcess)
	case "receipt":
		return writeChannelReceipt(ctx, s, channelTestReceipt(s.root, "shell"))
	case "republish":
		_, err := republishInstallationEntry(ctx, s)
		return err
	default:
		t.Fatal("unknown writer fixture")
		return nil
	}
}

func recordSteps(name string) []string {
	return []string{"temporary " + name, "rename " + name, "published " + name}
}

// The two activation journal replacements are distinct, even though the
// second is the only one visible after success.
func expectedWriterSteps(action string) []string {
	trust := recordSteps("trust-state.json")
	journal := recordSteps("handoff.json")
	switch action {
	case "stage":
		steps := append(trust, "mkdir generation")
		for _, role := range []string{"app", "postgresql", "server", "service_host", "worker"} {
			steps = append(steps, "mkdir component "+role, "chmod component "+role)
		}
		steps = append(steps, recordSteps("generation.json")...)
		steps = append(steps, "seal generation")
		return append(steps, journal...)
	case "activate":
		return slices.Concat(trust, journal, journal)
	case "reconcile":
		return slices.Concat(trust, journal)
	case "discard":
		return journal
	case "retire":
		return append(journal, "unseal generation", "remove generation")
	case "receipt":
		return recordSteps("receipt.json")
	case "republish":
		return append([]string{"entry link", "entry rename", "entry sync"}, recordSteps("binding.json")...)
	}
	return nil
}

func TestInstallationWriterOrder(t *testing.T) {
	for _, action := range []string{"stage", "activate", "reconcile", "discard", "retire", "receipt", "republish"} {
		t.Run(action, func(t *testing.T) {
			op := newWriterOperation(t, action)
			var got []string
			err := withWriterSession(t.Context(), op.input.root, func(s *writerSession) error {
				s.observe = func(step string) {
					got = append(got, step)
					checkPendingDirectoryEffect(t, filepath.Join(s.root, "payload", op.generation.Name), step)
				}
				return op.run(t.Context(), t, s)
			})
			if err != nil || !slices.Equal(got, expectedWriterSteps(action)) {
				t.Fatalf("unexpected write order %v (%s)", got, reasonOf(err))
			}
		})
	}
	t.Run("component-cleanup", func(t *testing.T) {
		f := payloadInput(t)
		c := f.components[0]
		entries, total, err := inventoryMap(c)
		requireInstallationPublishFixture(t, err)
		dir := filepath.Join(installationParent(t), "component")
		// Make the chmod observable even though mkdir also requests 0700.
		withInstallationMask(0200, func() {
			err = extractVerified(t.Context(), filepath.Join(f.root, "absent"), c.Archive, entries, total, dir, func(step string) error {
				if step == "mkdir component" {
					return nil
				}
				want := os.ModeDir | 0700
				if step == "chmod component" {
					want = os.ModeDir | 0500
				}
				if info, err := os.Lstat(dir); err != nil || info.Mode() != want {
					t.Fatalf("%s check expected directory mode %o before effect", step, want.Perm())
				}
				return nil
			})
		})
		if err != ExtractFilesystem {
			t.Fatal("missing archive did not exercise cleanup")
		}
	})
	t.Run("sealed-recheck", func(t *testing.T) {
		op := newWriterOperation(t, "stage")
		root, name := op.input.root, op.generation.Name
		dir := filepath.Join(root, "payload", name)
		var flushed bool
		previous := syncPayload
		defer func() { syncPayload = previous }()
		syncPayload = func(file *os.File) error {
			if file.Name() == dir {
				info, err := file.Stat()
				requireInstallationPublishFixture(t, err)
				flushed = info.Mode() == os.ModeDir|0500
			}
			return previous(file)
		}
		err := withWriterSession(t.Context(), root, func(s *writerSession) error {
			s.observe = func(step string) {
				if step == "seal generation" {
					requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, "extra"), nil, 0600))
				}
				if step == "unseal generation" {
					checkPendingDirectoryEffect(t, dir, step)
				}
			}
			return op.run(t.Context(), t, s)
		})
		if err != ExtractUndeclared {
			t.Fatalf("sealed generation with extra file returned %s", reasonOf(err))
		}
		if !flushed {
			t.Fatal("sealed generation directory was not flushed before recheck")
		}
		j, err := loadHandoff(root)
		requireInstallationPublishFixture(t, err)
		if _, recorded := j.Generations[name]; recorded {
			t.Fatal("journal named a generation that failed its sealed recheck")
		}
	})
}

func checkPendingDirectoryEffect(t *testing.T, dir, step string) {
	t.Helper()
	if role, ok := strings.CutPrefix(step, "mkdir component "); ok {
		dir = filepath.Join(dir, role)
	} else if step != "mkdir generation" && step != "seal generation" && step != "unseal generation" && step != "remove generation" {
		return
	}
	info, err := os.Lstat(dir)
	if strings.HasPrefix(step, "mkdir ") {
		if !os.IsNotExist(err) {
			t.Fatalf("%s check ran after creation", step)
		}
		return
	}
	want := os.ModeDir | 0700
	if step == "unseal generation" {
		want = os.ModeDir | 0500
	}
	if err != nil || info.Mode() != want {
		t.Fatalf("%s check expected directory mode %o before effect", step, want.Perm())
	}
}

func TestInstallationWriterCancellation(t *testing.T) {
	for _, action := range []string{"activate", "reconcile", "discard", "retire", "receipt", "stage", "republish"} {
		t.Run("between/"+action, func(t *testing.T) {
			op := newWriterOperation(t, action)
			root := op.input.root
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := withWriterSession(ctx, root, func(s *writerSession) error {
				r := channelTestReceipt(root, "shell")
				r.OwnedPaths = nil
				requireInstallationPublishFixture(t, writeChannelReceipt(ctx, s, r))
				before := installationSnapshot(t, root)
				cancel()
				var err error
				switch action {
				case "activate":
					// An unknown name would fail before checkActivation sees cancellation.
					_, _, err = activate(ctx, s, "stable-2-0000000000000001", op.input.clock)
				case "reconcile":
					var got HandoffJournal
					got, err = inspectHandoff(ctx, s)
					if got.Generations != nil {
						t.Fatal("cancelled inspection read the journal")
					}
				case "receipt":
					r.Revision++
					err = writeChannelReceipt(ctx, s, r)
				default:
					err = op.run(ctx, t, s)
				}
				requireUnchangedInstallation(t, root, before)
				return err
			})
			if err != ReasonStateIO {
				t.Fatalf("operation after cancellation returned %s", reasonOf(err))
			}
		})
	}
	for _, action := range []string{"activate", "discard", "retire", "stage", "republish"} {
		t.Run(action, func(t *testing.T) {
			op := newWriterOperation(t, action)
			root := op.input.root
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var steps []string
			err := withWriterSession(ctx, root, func(s *writerSession) error {
				s.observe = func(step string) {
					steps = append(steps, step)
					if action == "stage" && step == "chmod component app" || action != "stage" && strings.HasPrefix(step, "published ") {
						cancel()
					}
				}
				return op.run(ctx, t, s)
			})
			if ctx.Err() == nil {
				t.Fatal("cancellation point was missed")
			}
			if action == "stage" {
				if err != ExtractCancelled || len(steps) < 3 || !slices.Equal(steps[len(steps)-3:], []string{"remove component app", "unseal generation", "remove generation"}) {
					t.Fatalf("cancelled extraction did not clean up: %s %v", reasonOf(err), steps)
				}
				if _, err := os.Stat(filepath.Join(root, "payload", op.generation.Name)); !os.IsNotExist(err) {
					t.Fatal("cancelled generation survived")
				}
			} else if err != nil || !slices.Equal(steps, expectedWriterSteps(action)) {
				t.Fatalf("cancellation interrupted commit: %s", reasonOf(err))
			}
			requireWriterRoundTrip(t, root)
		})
	}
}

// moveWriterTree takes an installation from its place and returns where it is.
func moveWriterTree(t *testing.T, root string) string {
	t.Helper()
	old := filepath.Join(installationParent(t), "old")
	requireInstallationPublishFixture(t, os.Rename(root, old))
	t.Cleanup(func() {
		_ = filepath.WalkDir(old, func(path string, e os.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				return os.Chmod(path, 0700)
			}
			return err
		})
	})
	return old
}

// Recreate under exactly the same recorded spelling. Both roots contain the
// target name, so cleanup through the wrong pathname destroys valid bytes.
func exchangeWriterTree(t *testing.T, op writerOperation, step string) func() {
	t.Helper()
	root := op.input.root
	old := moveWriterTree(t, root)
	requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, "lc_abcdefghijklmnox"))
	f := payloadInput(t)
	g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, root)
	if err != nil || g.Name != op.generation.Name {
		t.Fatal("replacement installation did not stage the matching generation")
	}
	// Make an unchecked chmod observable even if the new tree would
	// ordinarily have exactly the requested mode already.
	dir := filepath.Join(root, "payload", g.Name)
	if step == "seal generation" {
		requireInstallationPublishFixture(t, os.Chmod(dir, 0700))
	}
	if role, ok := strings.CutPrefix(step, "chmod component "); ok {
		requireInstallationPublishFixture(t, os.Chmod(filepath.Join(dir, role), 0500))
	}
	before, replacement := installationSnapshot(t, old), installationSnapshot(t, root)
	temps := 0
	for name := range before {
		leaf := filepath.Base(name)
		if strings.HasPrefix(leaf, ".handoff-tmp-") || strings.HasPrefix(leaf, ".trust-state-") {
			temps++
		}
	}
	if strings.HasPrefix(step, "rename ") && temps != 1 || !strings.HasPrefix(step, "rename ") && temps != 0 {
		t.Fatal("wrong number of pending files at exchange")
	}
	return func() {
		t.Helper()
		requireUnchangedInstallation(t, old, before)
		requireUnchangedInstallation(t, root, replacement)
		requireWriterRoundTrip(t, root)
	}
}

func TestInstallationWriterExchange(t *testing.T) {
	t.Run("restored-root", func(t *testing.T) {
		op := newWriterOperation(t, "stage")
		root := op.input.root
		old := filepath.Join(installationParent(t), "original")
		s, err := openWriterSession(t.Context(), root)
		requireInstallationPublishFixture(t, err)
		defer func() { _ = s.close() }()
		s.observe = func(step string) {
			if step == "mkdir component app" {
				requireInstallationPublishFixture(t, os.Rename(root, old))
				createTestInstallation(t, root)
			}
		}
		if err := op.run(t.Context(), t, s); err != ReasonInstallationInvalid {
			t.Fatal("exchange did not stop staging")
		}
		requireInstallationPublishFixture(t, os.Rename(root, old+"-replacement"))
		requireInstallationPublishFixture(t, os.Rename(old, root))
		requireInstallationPublishFixture(t, s.revalidate(t.Context()))
		before := installationSnapshot(t, root)
		dir := filepath.Join(root, "payload", op.generation.Name)
		if _, err := os.Stat(dir); err != nil {
			t.Fatal("partial generation missing before cleanup")
		}
		if err := removeGeneration(t.Context(), s, dir); err != ReasonInstallationInvalid || s.failed != ReasonInstallationInvalid {
			t.Fatal("restoring the root cleared the session refusal")
		}
		requireUnchangedInstallation(t, root, before)
	})
	for _, action := range []string{"stage", "activate", "discard", "retire", "receipt", "reconcile", "republish", "cleanup"} {
		steps := expectedWriterSteps(action)
		if action == "cleanup" {
			steps = []string{"remove component app", "unseal generation", "remove generation"}
		}
		for index, step := range steps {
			if strings.HasPrefix(step, "published ") {
				continue
			}
			t.Run(fmt.Sprintf("%s/%02d-%s", action, index, step), func(t *testing.T) {
				op := newWriterOperation(t, action)
				if action == "cleanup" {
					op.action = "stage"
					op.input.archives["app"] = filepath.Join(op.input.root, "absent")
				}
				s, err := openWriterSession(t.Context(), op.input.root)
				requireInstallationPublishFixture(t, err)
				defer func() { _ = s.close() }()
				var verify func()
				pos := 0
				s.observe = func(current string) {
					if action == "cleanup" && !slices.Contains(steps, current) {
						return
					}
					if pos == index {
						if current != step {
							t.Fatal("write sequence changed before exchange")
						}
						verify = exchangeWriterTree(t, op, current)
					}
					pos++
				}
				err = op.run(t.Context(), t, s)
				if verify == nil {
					t.Fatal("exchange was not reached")
				}
				if action == "cleanup" {
					if err != ExtractFilesystem {
						t.Fatalf("original extraction error lost: %s", reasonOf(err))
					}
				} else if err != ReasonInstallationInvalid {
					t.Fatalf("lost ownership returned %s", reasonOf(err))
				}
				if s.close() != ReasonInstallationInvalid {
					t.Fatal("close accepted exchanged root")
				}
				verify()
			})
		}
	}
}

// newPendingPair returns an interrupted activation that would replace another
// generation and passes its check. The "reconcile" fixture is a first activation:
// it has nothing to fall back to, so a settlement offers it neither a retry nor a
// discard.
func newPendingPair(t *testing.T) writerOperation {
	t.Helper()
	f, _, g, _ := discardFixture(t)
	return writerOperation{f, g, "reconcile"}
}

// failActivationCheck makes the check of a pending activation answer with the
// given reason. It returns the clock to check with and what ends the cause.
func failActivationCheck(t *testing.T, op writerOperation, reason Reason) (Clock, func()) {
	t.Helper()
	root, clock := op.input.root, op.input.clock
	dir := filepath.Join(root, "payload", op.generation.Name)
	restore := func() {}
	replace := func(path, body string, mode os.FileMode) {
		data, err := os.ReadFile(path)
		requireInstallationPublishFixture(t, err)
		requireInstallationPublishFixture(t, os.WriteFile(path, []byte(body), mode))
		restore = func() { requireInstallationPublishFixture(t, os.WriteFile(path, data, mode)) }
	}
	switch reason {
	case ReasonStateIO:
		path := filepath.Join(dir, "generation.json")
		requireInstallationPublishFixture(t, os.Chmod(path, 0644))
		restore = func() { requireInstallationPublishFixture(t, os.Chmod(path, 0600)) }
	case ExtractFilesystem:
		// Keep the top-level names intact but make one component unavailable.
		path := filepath.Join(dir, op.generation.Components[0].Directory)
		aside := filepath.Join(root, "aside")
		requireInstallationPublishFixture(t, os.Chmod(dir, 0700))
		requireInstallationPublishFixture(t, os.Rename(path, aside))
		requireInstallationPublishFixture(t, os.WriteFile(path, nil, 0600))
		requireInstallationPublishFixture(t, os.Chmod(dir, 0500))
		restore = func() {
			requireInstallationPublishFixture(t, os.Chmod(dir, 0700))
			requireInstallationPublishFixture(t, os.Remove(path))
			requireInstallationPublishFixture(t, os.Rename(aside, path))
			requireInstallationPublishFixture(t, os.Chmod(dir, 0500))
		}
	case ReasonUnknownClock:
		clock.Trusted = false
	case ReasonNotYetValid:
		clock.Now = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	case ReasonExpired:
		clock.Now = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	case ReasonOwnershipOverlap:
		r := channelTestReceipt(root, "shell")
		requireInstallationPublishFixture(t, WriteChannelReceipt(t.Context(), root, r))
		restore = func() {
			r.OwnedPaths = nil
			r.Revision++
			requireInstallationPublishFixture(t, WriteChannelReceipt(t.Context(), root, r))
		}
	case ReasonReplay, ReasonRevokedKey:
		path := filepath.Join(root, "trust", "trust-state.json")
		data, err := os.ReadFile(path)
		requireInstallationPublishFixture(t, err)
		restore = func() { requireInstallationPublishFixture(t, os.WriteFile(path, data, 0600)) }
		if reason == ReasonReplay {
			// An earlier build saved the trust of release 3 before it settled, and
			// was interrupted between the two.
			_, next := stagingInput(t, op.input, 3)
			requireInstallationPublishFixture(t, withWriterSession(t.Context(), root, func(s *writerSession) error {
				return persistGenerationTrust(t.Context(), s, next)
			}))
			break
		}
		state, release := fixtureState(t, root)
		defer release()
		g := op.generation
		rootKey, _ := verifierFixtureKey(t, "root-a")
		_, key := verifierFixtureKey(t, "release-1")
		v := NewVerifier(Options{Roots: g.Roots, State: state, Clock: clock, OS: g.OS, Arch: g.Arch})
		verifierDelegate(t, v, rootKey, key, func(d *Delegation) { d.DelegationSequence, d.RevokedKeyIDs = 2, []string{key.KeyID} })
	case ExtractEntryDigest:
		replace(filepath.Join(dir, op.generation.Host), "evil", 0755)
	case ReasonStateInvalid:
		replace(filepath.Join(dir, "generation.json"), "{", 0600)
	default:
		t.Fatalf("no fixture for %s", reason)
	}
	return clock, restore
}

// settlementCauses lists reasons of the check with what a settlement answers for
// a pending activation that would replace another generation. The first six can
// pass. The last four stand for every other one: a changed file, a record that
// cannot be read, and trust that has moved past the release or revoked its key.
func settlementCauses() []struct{ cause, want Reason } {
	return []struct{ cause, want Reason }{
		{ReasonStateIO, ReasonActivationPendingRetry},
		{ExtractFilesystem, ReasonActivationPendingRetry},
		{ReasonUnknownClock, ReasonActivationPendingRetry},
		{ReasonNotYetValid, ReasonActivationPendingRetry},
		{ReasonExpired, ReasonActivationPendingRetry},
		{ReasonOwnershipOverlap, ReasonActivationPendingRetry},
		{ExtractEntryDigest, ReasonActivationPendingDiscard},
		{ReasonStateInvalid, ReasonActivationPendingDiscard},
		{ReasonReplay, ReasonActivationPendingDiscard},
		{ReasonRevokedKey, ReasonActivationPendingDiscard},
	}
}

func TestInstallationWriterRecovery(t *testing.T) {
	for _, row := range settlementCauses() {
		t.Run(string(row.cause), func(t *testing.T) {
			op := newPendingPair(t)
			root, name := op.input.root, op.generation.Name
			clock, restore := failActivationCheck(t, op, row.cause)
			j := claimJournal(t, root)
			err := withWriterSession(t.Context(), root, func(s *writerSession) error {
				if _, _, err := checkActivation(t.Context(), s, name, clock, false); err != row.cause {
					t.Fatalf("fixture gave %s, want %s", reasonOf(err), row.cause)
				}
				j, err := loadHandoff(root)
				requireInstallationPublishFixture(t, err)
				return reconcileHandoff(t.Context(), s, &j, clock)
			})
			if err != row.want {
				t.Fatalf("settlement returned %s, want %s", reasonOf(err), row.want)
			}
			if after := claimJournal(t, root); !reflect.DeepEqual(after, j) {
				t.Fatalf("interrupted intent persisted as %s in another journal", after.Generations[name].State)
			}
			// The same command again completes the intent once the cause ends.
			restore()
			payload, receipt, err := Activate(t.Context(), root, name, op.input.clock)
			if err != nil || payload.Generation != name || receipt.Generation != name {
				t.Fatalf("activation after recovery failed (%s)", reasonOf(err))
			}
			after, err := loadHandoff(root)
			if err != nil || after.Revision != j.Revision+2 || after.Generations[name].State != "activated" || !reflect.DeepEqual(after.Generations[name].Receipt, &receipt) {
				t.Fatal("activation did not settle the intent and refresh its receipt")
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		op := newWriterOperation(t, "reconcile")
		root := op.input.root
		before := installationSnapshot(t, root)
		err := withWriterSession(t.Context(), root, func(s *writerSession) error {
			j, err := loadHandoff(root)
			requireInstallationPublishFixture(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return reconcileHandoff(ctx, s, &j, op.input.clock)
		})
		if err != ReasonStateIO {
			t.Fatalf("cancelled recovery returned %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, root, before)
	})
	t.Run("cancel-during-check", func(t *testing.T) {
		op := newWriterOperation(t, "reconcile")
		root := op.input.root
		before := installationSnapshot(t, filepath.Join(root, "payload"))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err := withWriterSession(ctx, root, func(s *writerSession) error {
			j, err := loadHandoff(root)
			requireInstallationPublishFixture(t, err)
			s.observe = func(step string) {
				if step == "published trust-state.json" {
					cancel()
				}
			}
			return reconcileHandoff(ctx, s, &j, op.input.clock)
		})
		if ctx.Err() == nil || err != ReasonStateIO {
			t.Fatalf("cancellation during activation check returned %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, filepath.Join(root, "payload"), before)
	})
	t.Run("retire", func(t *testing.T) {
		op := newWriterOperation(t, "activate")
		root, first := op.input.root, op.generation.Name
		_, _, err := Activate(t.Context(), root, first, op.input.clock)
		requireInstallationPublishFixture(t, err)
		next := payloadNext(t, op.input, 2)
		second, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, root)
		requireInstallationPublishFixture(t, err)
		funnelRecordActivatingIntent(t, root, second.Name)
		if err := fixtureRetire(t.Context(), root, first, noGenerationProcess); err != nil {
			t.Fatalf("retirement with another intent returned %s", reasonOf(err))
		}
		j, err := loadHandoff(root)
		if err != nil || j.Generations[first].State != "retired" || j.Generations[second.Name].State != "activated" {
			t.Fatal("retirement did not reconcile the other intent")
		}
	})
}

func TestInstallationWriterRefusedRetirement(t *testing.T) {
	for _, row := range []struct {
		name string
		want Reason
	}{
		{"process", ReasonGenerationReferenced},
		{"unknown-processes", ReasonStateIO},
		{"descriptor", ReasonGenerationReferenced},
	} {
		t.Run(row.name, func(t *testing.T) {
			op := newWriterOperation(t, "retire")
			root, name := op.input.root, op.generation.Name
			if row.name == "descriptor" {
				dir := filepath.Join(root, "service")
				requireInstallationPublishFixture(t, os.Mkdir(dir, 0700))
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, "descriptor.json"), []byte(`{"payload":{"generation":"`+name+`"}}`), 0600))
			}
			before := installationSnapshot(t, root)
			err := fixtureRetire(t.Context(), root, name, func(context.Context, string) (bool, error) {
				if row.name == "unknown-processes" {
					return false, row.want
				}
				return row.name == "process", nil
			})
			if err != row.want {
				t.Fatalf("retirement of a generation in use returned %s", reasonOf(err))
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestInstallationWriterSeveralOperations(t *testing.T) {
	op := newWriterOperation(t, "stage")
	f, first := op.input, op.generation
	next := payloadNext(t, f, 2)
	// Build the second generation's metadata in an installation of its own.
	second, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, payloadInput(t).root)
	requireInstallationPublishFixture(t, err)
	err = withWriterSession(t.Context(), f.root, func(s *writerSession) error {
		for _, g := range []Generation{first, second} {
			if err := stageAcceptedGeneration(t.Context(), s, g, f.archives, f.clock, DefaultPayloadBudget); err != nil {
				return err
			}
			if _, _, err := activate(t.Context(), s, g.Name, f.clock); err != nil {
				return err
			}
		}
		if err := retireGeneration(t.Context(), s, first.Name, noGenerationProcess); err != nil {
			return err
		}
		if err := writeChannelReceipt(t.Context(), s, channelTestReceipt(f.root, "shell")); err != nil {
			return err
		}
		j, err := inspectHandoff(t.Context(), s)
		if err != nil {
			return err
		}
		if j.Generations[first.Name].State != "retired" || j.Generations[second.Name].State != "activated" {
			t.Fatal("one session did not carry both generations to their end")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("several operations in one session returned %s", reasonOf(err))
	}
	if _, err := os.Lstat(filepath.Join(f.root, "payload", first.Name)); !os.IsNotExist(err) {
		t.Fatal("retired generation remains")
	}
	if r, err := ReadChannelReceipt(f.root); err != nil || r.Revision != 1 {
		t.Fatal("receipt missing after the session")
	}
}

// cancelledFrom is a context that is cancelled from the given look at it on.
type cancelledFrom struct {
	context.Context
	looks *int
	from  int
}

func (c cancelledFrom) Err() error {
	if *c.looks++; *c.looks >= c.from {
		return context.Canceled
	}
	return c.Context.Err()
}

func TestInstallationWriterStageCancellation(t *testing.T) {
	// The two points before the journal is read (ruling M567 F). Nothing is
	// written before them.
	for from, name := range []string{"at_entry", "at_journal_work"} {
		t.Run(name, func(t *testing.T) {
			op := newWriterOperation(t, "stage")
			before := installationSnapshot(t, op.input.root)
			looks := 0
			err := withWriterSession(t.Context(), op.input.root, func(s *writerSession) error {
				return op.run(cancelledFrom{t.Context(), &looks, from + 1}, t, s)
			})
			if err != ReasonStateIO || looks != from+1 {
				t.Fatalf("staging cancelled at look %d returned %s after %d looks", from+1, reasonOf(err), looks)
			}
			requireUnchangedInstallation(t, op.input.root, before)
		})
	}
	// The trust write is no longer followed by such a point. The extraction finds
	// the cancellation and removes what it made.
	t.Run("after_trust_write", func(t *testing.T) {
		op := newWriterOperation(t, "stage")
		journal := claimJournal(t, op.input.root)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var steps []string
		err := withWriterSession(ctx, op.input.root, func(s *writerSession) error {
			s.observe = func(step string) {
				steps = append(steps, step)
				if step == "published trust-state.json" {
					cancel()
				}
			}
			return op.run(ctx, t, s)
		})
		want := append(recordSteps("trust-state.json"), "mkdir generation", "mkdir component app", "chmod component app",
			"remove component app", "unseal generation", "remove generation")
		if err != ExtractCancelled || !slices.Equal(steps, want) {
			t.Fatalf("cancelled stage returned %s after %v", reasonOf(err), steps)
		}
		if _, err := os.Lstat(filepath.Join(op.input.root, "payload", op.generation.Name)); !os.IsNotExist(err) {
			t.Fatal("cancelled generation survived")
		}
		if !reflect.DeepEqual(claimJournal(t, op.input.root), journal) {
			t.Fatal("cancelled stage changed the journal")
		}
	})
}

func TestInstallationWriterExpiredState(t *testing.T) {
	root := installedRoot(t)
	state, release := fixtureState(t, root)
	release()
	before := installationSnapshot(t, root)
	if _, err := state.Load(); err != ReasonInstallationInvalid {
		t.Fatal("state outlived its session")
	}
	if err := state.Update(func(*StateSnapshot) error { t.Fatal("closed session reached update"); return nil }); err != ReasonInstallationInvalid {
		t.Fatal("closed session update refusal changed")
	}
	requireUnchangedInstallation(t, root, before)
}

func TestPayloadDurability(t *testing.T) {
	for _, fail := range []string{"none", "file", "directory", "payload", "seal"} {
		t.Run(fail, func(t *testing.T) {
			op := newWriterOperation(t, "stage")
			parent := filepath.Join(op.input.root, "payload")
			dir := filepath.Join(parent, op.generation.Name)
			synced := map[string]int{}
			var recorded, sealing, sealed, handoffAfterSeal, failed bool
			previous := syncPayload
			defer func() { syncPayload = previous }()
			lastDepth := int(^uint(0) >> 1)
			syncPayload = func(file *os.File) error {
				info, err := file.Stat()
				if err != nil {
					t.Fatal("flush after close")
				}
				name := file.Name()
				kind := "file"
				if recorded {
					if !sealing || sealed || name != dir || info.Mode() != os.ModeDir|0500 {
						t.Fatal("unexpected flush after generation record")
					}
					sealed = true
					kind = "seal"
				} else if info.IsDir() {
					kind = "directory"
					if name == parent {
						kind = "payload"
					}
					depth := strings.Count(name, string(filepath.Separator))
					if depth > lastDepth {
						t.Fatal("parent flushed before deeper directory")
					}
					lastDepth = depth
				}
				if kind == fail {
					failed = true
					return os.ErrPermission
				}
				synced[name]++
				return previous(file)
			}
			err := withWriterSession(t.Context(), op.input.root, func(s *writerSession) error {
				s.observe = func(step string) {
					switch step {
					case "seal generation":
						sealing = true
						return
					case "temporary handoff.json":
						handoffAfterSeal = sealed
						return
					case "temporary generation.json":
						recorded = true
					default:
						return
					}
					if synced[parent] != 1 {
						t.Fatal("payload directory not flushed before generation record")
					}
					if err := filepath.WalkDir(dir, func(name string, d os.DirEntry, err error) error {
						if err == nil && synced[name] != 1 {
							t.Errorf("payload member not flushed exactly once (directory=%t)", d.IsDir())
						}
						return err
					}); err != nil {
						t.Fatal("cannot check generation")
					}
				}
				return op.run(t.Context(), t, s)
			})
			switch fail {
			case "none":
				if err != nil || !recorded {
					t.Fatal("missing durable generation")
				}
				if !handoffAfterSeal {
					t.Fatal("sealed generation directory was not flushed before handoff")
				}
			case "seal":
				if !failed || err != ReasonStateIO {
					t.Fatalf("sealed-directory flush failure returned %s, want %s", reasonOf(err), ReasonStateIO)
				}
				if _, err := os.Lstat(dir); !os.IsNotExist(err) {
					t.Fatal("generation survived a failed seal flush")
				}
				j, err := loadHandoff(op.input.root)
				requireInstallationPublishFixture(t, err)
				if _, recorded := j.Generations[op.generation.Name]; recorded {
					t.Fatal("handoff named a generation whose seal flush failed")
				}
			default:
				if !failed || err != ExtractFilesystem || recorded {
					t.Fatal("flush failure allowed publication or lost filesystem_error")
				}
			}
		})
	}
}

func TestReadActivatedGeneration(t *testing.T) {
	op := newWriterOperation(t, "reconcile")
	root := op.input.root
	before := installationSnapshot(t, root)
	if name, err := ReadActivatedGeneration(t.Context(), root); name != "" || err != ReasonHandoffTransition {
		t.Fatal("removal completed pending activation")
	}
	requireUnchangedInstallation(t, root, before)
	if _, err := InspectHandoff(t.Context(), root); err != nil {
		t.Fatal("activate fixture")
	}
	if name, err := ReadActivatedGeneration(t.Context(), root); err != nil || name != op.generation.Name {
		t.Fatal("missing activated generation")
	}
}
