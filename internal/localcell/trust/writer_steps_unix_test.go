//go:build linux || darwin

package trust

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
			j, err := loadHandoff(f.root)
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, handoffTransition(&j, g.Name, "activating"))
			requireInstallationPublishFixture(t, fixtureSaveHandoff(t, f.root, &j))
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
		journal, err := inspectHandoff(ctx, s)
		if err == ReasonInstallationInvalid && journal.Generations[g.Name].State == "faulted" {
			t.Fatal("lost session faulted an activation")
		}
		return err
	case "retire":
		return retireGeneration(ctx, s, g.Name, noGenerationProcess)
	case "receipt":
		return writeChannelReceipt(ctx, s, channelTestReceipt(s.root, "shell"))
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
	case "retire":
		return append(journal, "unseal generation", "remove generation")
	case "receipt":
		return recordSteps("receipt.json")
	}
	return nil
}

func TestInstallationWriterOrder(t *testing.T) {
	for _, action := range []string{"stage", "activate", "reconcile", "retire", "receipt"} {
		t.Run(action, func(t *testing.T) {
			op := newWriterOperation(t, action)
			var got []string
			err := withWriterSession(t.Context(), op.input.root, func(s *writerSession) error {
				s.observe = func(step string) { got = append(got, step) }
				return op.run(t.Context(), t, s)
			})
			if err != nil || !slices.Equal(got, expectedWriterSteps(action)) {
				t.Fatalf("unexpected write order %v (%s)", got, reasonOf(err))
			}
		})
	}
}

func TestInstallationWriterCancellation(t *testing.T) {
	for _, action := range []string{"activate", "retire", "stage"} {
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

// Recreate under exactly the same recorded spelling. Both roots contain the
// target name, so cleanup through the wrong pathname destroys valid bytes.
func exchangeWriterTree(t *testing.T, op writerOperation, step string) func() {
	t.Helper()
	root := op.input.root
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
	for _, action := range []string{"stage", "activate", "retire", "receipt", "reconcile", "cleanup"} {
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

func TestInstallationWriterStageCancellation(t *testing.T) {
	op := newWriterOperation(t, "stage")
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
	if err != ReasonStateIO || !slices.Equal(steps, recordSteps("trust-state.json")) {
		t.Fatal("cancelled stage entered journal work")
	}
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
