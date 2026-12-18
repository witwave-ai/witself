//go:build linux || darwin

package trust

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func sessionFenceTestNames() []string {
	return []string{
		"payload/.handoff.lock",
		"trust/.trust-state.lock",
		"channel/.channel-receipt.lock",
		".service-host.lock",
	}
}

func TestInstallationFenceLocations(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "first")
	otherRoot := filepath.Join(parent, "second")
	t.Cleanup(func() {
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("describing fence locations created entries in the empty parent: %v", entries)
		}
	})

	requireLocations := func(t *testing.T, root string, got [4]struct{ Dir, Name string }) {
		t.Helper()
		want := [4]struct{ Dir, Name string }{
			{Dir: filepath.Join(root, "payload"), Name: ".handoff.lock"},
			{Dir: filepath.Join(root, "trust"), Name: ".trust-state.lock"},
			{Dir: filepath.Join(root, "channel"), Name: ".channel-receipt.lock"},
			{Dir: root, Name: ".service-host.lock"},
		}
		for index, location := range got {
			if location != want[index] {
				t.Errorf("fence location %d for %q = %+v, want %+v", index, root, location, want[index])
			}
		}
	}

	t.Run("ordered", func(t *testing.T) {
		requireLocations(t, root, InstallationFenceLocations(root))
	})
	t.Run("independent", func(t *testing.T) {
		retained := InstallationFenceLocations(root)
		retainedOther := InstallationFenceLocations(otherRoot)
		changed := InstallationFenceLocations(root)
		changed[0].Dir = otherRoot
		changed[0].Name = ".changed.lock"
		if changed == retained {
			t.Fatal("mutating a result changed the retained result")
		}
		requireLocations(t, root, retained)
		requireLocations(t, otherRoot, retainedOther)
		requireLocations(t, root, InstallationFenceLocations(root))
		requireLocations(t, otherRoot, InstallationFenceLocations(otherRoot))
	})
}

func TestSessionFencesOrder(t *testing.T) {
	t.Run("all_four_before_revalidation_and_reverse_release", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		trace := &sessionFenceTrace{root: root}
		held, err := acquireSessionFencesWith(t.Context(), root, trace.acquire)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { requireSessionFenceClose(t, held) })
		trace.require(t, "take payload", "take trust", "take channel", "take host",
			"check payload", "check trust", "check channel", "check host")
		for _, name := range sessionFenceTestNames() {
			requireSessionFenceProbe(t.Context(), t, filepath.Join(root, name), lockfile.ErrBusy)
		}
		if err := held.revalidate(t.Context()); err != nil {
			t.Fatal(err)
		}
		trace.require(t, "check payload", "check trust", "check channel", "check host")
		requireSessionFenceClose(t, held)
		trace.require(t, "check payload", "check trust", "check channel", "check host",
			"drop host", "drop channel", "drop trust", "drop payload")
		if err := held.revalidate(t.Context()); !errors.Is(err, lockfile.ErrUnsafe) {
			t.Fatalf("closed set revalidation: %v", err)
		}
		requireSessionFenceClose(t, held)
		trace.require(t)
		requireAvailableSessionFences(t, root, "")
	})

	t.Run("partial_acquisition_releases_in_reverse", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		trace := &sessionFenceTrace{root: root, refuse: ".service-host.lock"}
		held, err := acquireSessionFencesWith(t.Context(), root, trace.acquire)
		requireSessionFenceRefusal(t, held, err, lockfile.ErrBusy)
		trace.require(t, "take payload", "take trust", "take channel", "take host",
			"check payload", "check trust", "check channel",
			"drop channel", "drop trust", "drop payload")
		requireAvailableSessionFences(t, root, "")
	})

	t.Run("incomplete_set_refused", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		trace := &sessionFenceTrace{root: root}
		guard, err := trace.acquire(t.Context(), filepath.Join(root, "payload"), ".handoff.lock")
		if err != nil {
			t.Fatal(err)
		}
		held := &sessionFences{guards: []sessionFenceGuard{guard}}
		t.Cleanup(func() { requireSessionFenceClose(t, held) })
		if err := held.revalidate(t.Context()); !errors.Is(err, lockfile.ErrUnsafe) {
			t.Fatalf("incomplete set revalidation: %v", err)
		}
		trace.require(t, "take payload")
		requireSessionFenceClose(t, held)
		trace.require(t, "check payload", "drop payload")
		requireAvailableSessionFences(t, root, "")
	})
}

const sessionFencePeerRoot = "WITSELF_TEST_SESSION_FENCE_PEER_ROOT"

func TestSessionFencesBusyAndReuse(t *testing.T) {
	if root := os.Getenv(sessionFencePeerRoot); root != "" {
		runSessionFencePeer(t, root)
		return
	}

	for index, name := range sessionFenceTestNames() {
		t.Run(sessionFenceLabel(name)+"_held_by_peer", func(t *testing.T) {
			root := newSessionFenceFixture(t, "")
			otherRoot := newSessionFenceFixture(t, "")
			before := snapshotSessionFenceTree(t, root)
			otherBefore := snapshotSessionFenceTree(t, otherRoot)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			peer := startSessionFencePeer(ctx, t, root, index)
			peer.expect(t, "held\n")

			held, err := acquireSessionFences(ctx, root)
			requireSessionFenceRefusal(t, held, err, lockfile.ErrBusy)
			for _, otherName := range sessionFenceTestNames() {
				if otherName != name {
					requireSessionFenceProbe(ctx, t, filepath.Join(root, otherName), nil)
				}
			}
			requireSessionFenceRoundTrip(ctx, t, otherRoot)
			peer.send(t, "confirm\n")
			peer.expect(t, "still held\n")
			requireSessionFenceTree(t, root, before)
			requireSessionFenceTree(t, otherRoot, otherBefore)

			peer.send(t, "release\n")
			peer.expect(t, "released\n")
			peer.join(t)
			requireSessionFenceRoundTrip(ctx, t, root)
			requireSessionFenceTree(t, root, before)
		})
	}
}

func TestSessionFencesMissingNoCreate(t *testing.T) {
	for _, name := range []string{".", "payload", "trust", "channel"} {
		label := name
		if name == "." {
			label = "root"
		}
		t.Run("missing_directory_"+label, func(t *testing.T) {
			assertMissingSessionFence(t, name, lockfile.ErrUnsafe)
		})
	}
	for _, name := range sessionFenceTestNames() {
		t.Run("missing_lock_"+sessionFenceLabel(name), func(t *testing.T) {
			assertMissingSessionFence(t, name, lockfile.ErrAbsent)
		})
	}

	for _, change := range []struct {
		label        string
		path         string
		replace      func(*testing.T, string)
		heldLockRels []string
	}{
		{"name_loss", "trust/.trust-state.lock", nil, []string{"."}},
		{"name_substitution", "trust/.trust-state.lock", writeSessionFenceFile, []string{"."}},
		{"host_name_substitution", ".service-host.lock", writeSessionFenceFile, []string{"."}},
		{"parent_substitution", "trust", writeSessionFenceTrustDirectory, []string{".trust-state.lock"}},
		{"root_substitution", ".", rewriteSessionFenceRoot, sessionFenceTestNames()},
	} {
		for _, firstCheck := range []string{"revalidation", "release"} {
			t.Run(change.label+"_before_"+firstCheck, func(t *testing.T) {
				root := newSessionFenceFixture(t, "")
				held, err := acquireSessionFences(t.Context(), root)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = held.close() })

				path := filepath.Join(root, change.path)
				moved := path + ".moved"
				if err := os.Rename(path, moved); err != nil {
					t.Fatal(err)
				}
				if change.replace != nil {
					change.replace(t, path)
				}
				base := filepath.Dir(root)
				before := snapshotSessionFenceTree(t, base)
				probeRetained := func(want error) {
					t.Helper()
					for _, name := range change.heldLockRels {
						requireSessionFenceProbe(t.Context(), t, filepath.Join(moved, name), want)
					}
				}
				if change.label == "host_name_substitution" {
					requireSessionFenceProbe(t.Context(), t, path, nil)
				}
				probeRetained(lockfile.ErrBusy)
				if firstCheck == "revalidation" {
					if err := held.revalidate(t.Context()); !errors.Is(err, lockfile.ErrUnsafe) {
						t.Fatalf("changed path revalidation: %v", err)
					}
					if change.label == "host_name_substitution" {
						requireSessionFenceProbe(t.Context(), t, path, nil)
					}
					probeRetained(lockfile.ErrBusy)
				}
				if err := held.close(); !errors.Is(err, lockfile.ErrUnsafe) {
					t.Fatalf("changed path release: %v", err)
				}
				probeRetained(nil)
				omitted := ""
				if change.replace == nil {
					omitted = change.path
				}
				requireAvailableSessionFences(t, root, omitted)
				requireSessionFenceTree(t, base, before)
			})
		}
	}
}

func TestSessionFencesCancellation(t *testing.T) {
	t.Run("canceled_before_any_acquisition", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		trace := &sessionFenceTrace{root: root}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		held, err := acquireSessionFencesWith(ctx, root, trace.acquire)
		requireSessionFenceRefusal(t, held, err, context.Canceled)
		trace.require(t)
		requireAvailableSessionFences(t, root, "")
	})

	t.Run("canceled_after_two_acquisitions", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		trace := &sessionFenceTrace{root: root}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		held, err := acquireSessionFencesWith(ctx, root, func(ctx context.Context, dir, name string) (sessionFenceGuard, error) {
			guard, err := trace.acquire(ctx, dir, name)
			if name == ".trust-state.lock" {
				cancel()
			}
			return guard, err
		})
		requireSessionFenceRefusal(t, held, err, context.Canceled)
		trace.require(t, "take payload", "take trust",
			"check payload", "check trust", "drop trust", "drop payload")
		requireAvailableSessionFences(t, root, "")
	})

	t.Run("canceled_after_four_acquisitions", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		trace := &sessionFenceTrace{root: root, checkContextErrors: []error{}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		held, err := acquireSessionFencesWith(ctx, root, func(ctx context.Context, dir, name string) (sessionFenceGuard, error) {
			guard, err := trace.acquire(ctx, dir, name)
			if err == nil && name == ".service-host.lock" {
				cancel()
			}
			return guard, err
		})
		requireSessionFenceRefusal(t, held, err, context.Canceled)
		trace.require(t, "take payload", "take trust", "take channel", "take host",
			"check payload", "check trust", "check channel", "check host",
			"check payload", "check trust", "check channel", "check host",
			"drop host", "drop channel", "drop trust", "drop payload")
		wantCheckContextErrors := []error{
			context.Canceled, context.Canceled, context.Canceled, context.Canceled,
			nil, nil, nil, nil,
		}
		if !slices.Equal(trace.checkContextErrors, wantCheckContextErrors) {
			t.Fatalf("revalidation context errors: got %v, want %v", trace.checkContextErrors, wantCheckContextErrors)
		}
		requireAvailableSessionFences(t, root, "")
	})

	t.Run("post_lifetime_check_failure_releases_every_guard", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		witness := errors.New("synthetic post-acquisition revalidation error")
		trace := &sessionFenceTrace{root: root, failCheck: "trust", checkErr: witness}
		held, err := acquireSessionFencesWith(t.Context(), root, trace.acquire)
		requireSessionFenceRefusal(t, held, err, witness)
		trace.require(t, "take payload", "take trust", "take channel", "take host",
			"check payload", "check trust", "check channel", "check host",
			"check payload", "check trust", "check channel", "check host",
			"drop host", "drop channel", "drop trust", "drop payload")
		requireAvailableSessionFences(t, root, "")
	})

	t.Run("canceled_recheck_still_allows_release", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		trace := &sessionFenceTrace{root: root}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		held, err := acquireSessionFencesWith(ctx, root, trace.acquire)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { requireSessionFenceClose(t, held) })
		trace.require(t, "take payload", "take trust", "take channel", "take host",
			"check payload", "check trust", "check channel", "check host")
		cancel()
		if err := held.revalidate(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled set revalidation: %v", err)
		}
		trace.require(t, "check payload", "check trust", "check channel", "check host")
		requireSessionFenceClose(t, held)
		trace.require(t, "check payload", "check trust", "check channel", "check host",
			"drop host", "drop channel", "drop trust", "drop payload")
		requireAvailableSessionFences(t, root, "")
	})

	t.Run("partial_release_preserves_acquisition_check_and_close_errors", func(t *testing.T) {
		root := newSessionFenceFixture(t, "")
		checkErr := errors.New("synthetic release revalidation error")
		closeErr := errors.New("synthetic release close error")
		trace := &sessionFenceTrace{
			root: root, refuse: ".service-host.lock",
			failCheck: "channel", checkErr: checkErr,
			failClose: "channel", closeErr: closeErr,
		}
		held, err := acquireSessionFencesWith(t.Context(), root, trace.acquire)
		requireSessionFenceRefusal(t, held, err, lockfile.ErrBusy)
		if !errors.Is(err, checkErr) || !errors.Is(err, closeErr) {
			t.Fatalf("release failures lost: %v", err)
		}
		trace.require(t, "take payload", "take trust", "take channel", "take host",
			"check payload", "check trust", "check channel",
			"drop channel", "drop trust", "drop payload")
		requireAvailableSessionFences(t, root, "")
	})
}

// The trace wraps real leaf calls. The three configured errors are synthetic
// witnesses for paths that would otherwise require timing or OS fault injection.
type sessionFenceTrace struct {
	root                 string
	refuse               string
	failCheck, failClose string
	checkErr, closeErr   error
	events               []string

	// A non-nil slice records the context state seen by each revalidation.
	checkContextErrors []error
}

func (trace *sessionFenceTrace) acquire(ctx context.Context, dir, name string) (sessionFenceGuard, error) {
	rel, err := filepath.Rel(trace.root, filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	label := sessionFenceLabel(rel)
	trace.events = append(trace.events, "take "+label)
	if name == trace.refuse {
		return nil, lockfile.ErrBusy
	}
	guard, err := lockfile.AcquireExisting(ctx, dir, name)
	if err != nil {
		return nil, err
	}
	return &tracedSessionFenceGuard{guard: guard, trace: trace, label: label}, nil
}

func (trace *sessionFenceTrace) require(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(trace.events, want) {
		t.Fatalf("operation order: got %q, want %q", trace.events, want)
	}
	trace.events = nil
}

type tracedSessionFenceGuard struct {
	guard *lockfile.Guard
	trace *sessionFenceTrace
	label string
}

func (g *tracedSessionFenceGuard) Revalidate(ctx context.Context) error {
	g.trace.events = append(g.trace.events, "check "+g.label)
	if g.trace.checkContextErrors != nil {
		g.trace.checkContextErrors = append(g.trace.checkContextErrors, ctx.Err())
	}
	err := g.guard.Revalidate(ctx)
	if g.label == g.trace.failCheck {
		err = errors.Join(err, g.trace.checkErr)
		g.trace.failCheck = ""
	}
	return err
}

func (g *tracedSessionFenceGuard) Close() error {
	g.trace.events = append(g.trace.events, "drop "+g.label)
	err := g.guard.Close()
	if g.label == g.trace.failClose {
		err = errors.Join(err, g.trace.closeErr)
	}
	return err
}

func sessionFenceLabel(name string) string {
	switch name {
	case "payload/.handoff.lock":
		return "payload"
	case "trust/.trust-state.lock":
		return "trust"
	case "channel/.channel-receipt.lock":
		return "channel"
	case ".service-host.lock":
		return "host"
	default:
		return name
	}
}

type sessionFencePeer struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Reader
	joined bool
}

func startSessionFencePeer(ctx context.Context, t *testing.T, root string, index int) *sessionFencePeer {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "profile")
	makeSessionFenceDirectory(t, profile)
	for _, dir := range []string{"witself", "xdg", "tmp"} {
		makeSessionFenceDirectory(t, filepath.Join(profile, dir))
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestSessionFencesBusyAndReuse$")
	cmd.Dir = profile
	cmd.Env = []string{
		"HOME=" + profile,
		"USERPROFILE=" + profile,
		"WITSELF_HOME=" + filepath.Join(profile, "witself"),
		"XDG_CONFIG_HOME=" + filepath.Join(profile, "xdg"),
		"TMPDIR=" + filepath.Join(profile, "tmp"),
		sessionFencePeerRoot + "=" + root,
		"WITSELF_TEST_SESSION_FENCE_PEER_INDEX=" + strconv.Itoa(index),
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	peer := &sessionFencePeer{cmd: cmd, input: input, output: bufio.NewReader(output)}
	t.Cleanup(func() {
		if !peer.joined {
			_ = peer.input.Close()
			_ = peer.cmd.Wait()
		}
	})
	return peer
}

func (peer *sessionFencePeer) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(peer.input, line); err != nil {
		t.Fatal("peer command was interrupted")
	}
}

func (peer *sessionFencePeer) expect(t *testing.T, want string) {
	t.Helper()
	line, err := peer.output.ReadString('\n')
	if err != nil || line != want {
		t.Fatalf("missing peer witness %q", want)
	}
}

func (peer *sessionFencePeer) join(t *testing.T) {
	t.Helper()
	if err := peer.input.Close(); err != nil {
		t.Fatal("closing peer input failed")
	}
	if _, err := io.Copy(io.Discard, peer.output); err != nil {
		t.Fatal("draining peer output failed")
	}
	err := peer.cmd.Wait()
	peer.joined = true
	if err != nil {
		t.Fatal("peer exit was unsuccessful")
	}
}

func runSessionFencePeer(t *testing.T, root string) {
	names := sessionFenceTestNames()
	index, err := strconv.Atoi(os.Getenv("WITSELF_TEST_SESSION_FENCE_PEER_INDEX"))
	if err != nil || index < 0 || index >= len(names) {
		t.Fatal("invalid peer fence index")
	}
	path := filepath.Join(root, names[index])
	guard, err := lockfile.AcquireExisting(t.Context(), filepath.Dir(path), filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := guard.Close(); err != nil {
			t.Error(err)
		}
	})
	input := bufio.NewReader(os.Stdin)
	peerExchange := func(witness, next string) {
		t.Helper()
		if _, err := fmt.Fprintln(os.Stdout, witness); err != nil {
			t.Fatal("writing peer witness failed")
		}
		line, err := input.ReadString('\n')
		if err != nil || line != next {
			t.Fatal("expected peer command was missing")
		}
	}
	peerExchange("held", "confirm\n")
	if err := guard.Revalidate(t.Context()); err != nil {
		t.Fatal(err)
	}
	peerExchange("still held", "release\n")
	if err := guard.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(os.Stdout, "released"); err != nil {
		t.Fatal("writing peer release witness failed")
	}
}

func assertMissingSessionFence(t *testing.T, missing string, want error) {
	t.Helper()
	root := newSessionFenceFixture(t, missing)
	base := filepath.Dir(root)
	before := snapshotSessionFenceTree(t, base)
	held, err := acquireSessionFences(t.Context(), root)
	requireSessionFenceRefusal(t, held, err, want)
	requireAvailableSessionFences(t, root, missing)
	requireSessionFenceTree(t, base, before)
}

func requireSessionFenceRefusal(t *testing.T, held *sessionFences, err, want error) {
	t.Helper()
	if held != nil {
		t.Cleanup(func() { _ = held.close() })
		t.Fatal("unexpected fence set after refusal")
	}
	if !errors.Is(err, want) {
		t.Fatalf("acquisition error: got %v, want %v", err, want)
	}
}

func requireSessionFenceRoundTrip(ctx context.Context, t *testing.T, root string) {
	t.Helper()
	held, err := acquireSessionFences(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.close() })
	if err := held.revalidate(ctx); err != nil {
		t.Fatal(err)
	}
	requireSessionFenceClose(t, held)
}

func requireSessionFenceClose(t *testing.T, held *sessionFences) {
	t.Helper()
	if err := held.close(); err != nil {
		t.Error(err)
	}
}

func requireSessionFenceProbe(ctx context.Context, t *testing.T, path string, want error) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(ctx, filepath.Dir(path), filepath.Base(path))
	if guard != nil {
		if closeErr := guard.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	if !errors.Is(err, want) || (guard == nil) != (want != nil) {
		t.Fatalf("probe %s: got %v, want %v", filepath.Base(path), err, want)
	}
}

func requireAvailableSessionFences(t *testing.T, root, missing string) {
	t.Helper()
	for _, name := range sessionFenceTestNames() {
		if missing != "." && missing != name && missing != filepath.Dir(name) {
			requireSessionFenceProbe(t.Context(), t, filepath.Join(root, name), nil)
		}
	}
}

func newSessionFenceFixture(t *testing.T, missing string) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(base, "parent")
	makeSessionFenceDirectory(t, parent)
	root := filepath.Join(parent, "root")
	writeSessionFenceFixture(t, root, missing)
	return root
}

func rewriteSessionFenceRoot(t *testing.T, path string) {
	t.Helper()
	writeSessionFenceFixture(t, path, "")
}

func writeSessionFenceTrustDirectory(t *testing.T, path string) {
	t.Helper()
	makeSessionFenceDirectory(t, path)
	writeSessionFenceFile(t, filepath.Join(path, ".trust-state.lock"))
}

func writeSessionFenceFixture(t *testing.T, root, missing string) {
	t.Helper()
	if missing == "." {
		return
	}
	makeSessionFenceDirectory(t, root)
	for _, dir := range []string{"payload", "trust", "channel", "service"} {
		if dir != missing {
			makeSessionFenceDirectory(t, filepath.Join(root, dir))
		}
	}
	for _, name := range sessionFenceTestNames() {
		if name != missing && filepath.Dir(name) != missing {
			writeSessionFenceFile(t, filepath.Join(root, name))
		}
	}
	if err := os.WriteFile(filepath.Join(root, "service", "lease.json"), []byte("synthetic diagnostic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func makeSessionFenceDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeSessionFenceFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("synthetic fence\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

type sessionFencePathSnapshot struct {
	info os.FileInfo
	data string
}

func snapshotSessionFenceTree(t *testing.T, root string) map[string]sessionFencePathSnapshot {
	t.Helper()
	snapshot := make(map[string]sessionFencePathSnapshot)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var data []byte
		switch {
		case info.IsDir() && info.Mode().Perm() == 0o700:
		case info.Mode().IsRegular() && info.Mode().Perm() == 0o600:
			data, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected fixture type or permissions for %s", filepath.Base(path))
		}
		snapshot[path] = sessionFencePathSnapshot{info: info, data: string(data)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func requireSessionFenceTree(t *testing.T, root string, before map[string]sessionFencePathSnapshot) {
	t.Helper()
	after := snapshotSessionFenceTree(t, root)
	if len(after) != len(before) {
		t.Errorf("path count changed from %d to %d", len(before), len(after))
	}
	for path, old := range before {
		current, ok := after[path]
		if !ok || !os.SameFile(old.info, current.info) || old.info.Mode() != current.info.Mode() || old.data != current.data {
			t.Errorf("fixture name, identity, mode or bytes changed for %s", filepath.Base(path))
		}
	}
}
