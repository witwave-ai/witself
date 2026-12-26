//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func requireWriterRefusal(t *testing.T, root string, want Reason) {
	t.Helper()
	s, err := openWriterSession(t.Context(), root)
	if s != nil {
		_ = s.close()
	}
	if s != nil || err != want {
		t.Fatalf("open: got session=%t error=%v, want %v", s != nil, err, want)
	}
}

func requireWriterRoundTrip(t *testing.T, root string) {
	t.Helper()
	s, err := openWriterSession(t.Context(), root)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.revalidate(t.Context()); err != nil {
		t.Error(err)
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
}

func TestWriterSessionEntries(t *testing.T) {
	files := append(sessionFenceTestNames(), "payload/handoff.json", "trust/trust-state.json", "channel/receipt.json", ".witself-installation.json")
	for _, name := range append(files, ".", "payload", "trust", "channel") {
		isFile := slices.Contains(files, name)
		changes := []string{"absent", "type", "mode", "special", "symlink"}
		if isFile {
			changes = append(changes, "hardlink")
		}
		for _, change := range changes {
			t.Run(change+"/"+name, func(t *testing.T) {
				root := installedRoot(t)
				parent := filepath.Dir(root)
				path := filepath.Join(root, name)
				spare := filepath.Join(parent, "spare")
				switch change {
				case "absent", "type", "symlink":
					requireInstallationPublishFixture(t, os.Rename(path, spare))
					if change == "symlink" {
						requireInstallationPublishFixture(t, os.Symlink(spare, path))
					}
					if change == "type" {
						if isFile {
							makeSessionFenceDirectory(t, path)
						} else {
							writeSessionFenceFile(t, path)
						}
					}
				case "mode", "special":
					mode := os.FileMode(0o700)
					if isFile {
						mode = 0o600
					}
					if change == "special" {
						mode |= os.ModeSticky
					} else {
						mode |= 0o040
					}
					requireInstallationPublishFixture(t, os.Chmod(path, mode))
				case "hardlink":
					requireInstallationPublishFixture(t, os.Link(path, spare))
				}
				before := installationSnapshot(t, parent)
				requireWriterRefusal(t, root, ReasonInstallationInvalid)
				requireUnchangedInstallation(t, parent, before)
			})
		}
	}
}

func TestWriterSessionMarker(t *testing.T) {
	for _, change := range []string{"root", "uid", "format", "extra", "missing", "duplicate", "oversize", "moved", "fifo"} {
		t.Run(change, func(t *testing.T) {
			root := installedRoot(t)
			parent := filepath.Dir(root)
			path := filepath.Join(root, installationMarker)
			contents, err := os.ReadFile(path)
			requireInstallationPublishFixture(t, err)
			raw := string(contents)
			switch change {
			case "root", "uid":
				other, uid := root, strconv.Itoa(os.Geteuid())
				if change == "root" {
					other += "other"
				} else {
					uid += "1"
				}
				b, err := lockfile.EncodeInstallationRecord(other, uid, testInstallationID)
				requireInstallationPublishFixture(t, err)
				raw = string(b)
			case "format":
				raw = strings.Replace(raw, `"format":1`, `"format":2`, 1)
			case "extra":
				raw = `{"other":"",` + raw[1:]
			case "missing":
				raw = strings.Replace(raw, `"format":1,`, "", 1)
			case "duplicate":
				raw = `{"format":1,` + raw[1:]
			case "oversize":
				raw += strings.Repeat(" ", lockfile.InstallationRecordMaxBytes+1-len(raw))
			case "moved":
				moved := filepath.Join(parent, "moved")
				requireInstallationPublishFixture(t, os.Rename(root, moved))
				root = moved
			case "fifo":
				requireInstallationPublishFixture(t, os.Remove(path))
				requireInstallationPublishFixture(t, unix.Mkfifo(path, 0o600))
			}
			if change != "moved" && change != "fifo" {
				if raw == string(contents) {
					t.Fatal("unchanged marker fixture")
				}
				requireInstallationPublishFixture(t, os.WriteFile(path, []byte(raw), 0o600))
			}
			before := installationSnapshot(t, parent)
			requireWriterRefusal(t, root, ReasonInstallationInvalid)
			requireAvailableSessionFences(t, root, "")
			requireUnchangedInstallation(t, parent, before)
		})
	}
}

func TestWriterSessionMutableRecords(t *testing.T) {
	root := installedRoot(t)
	makeSessionFenceDirectory(t, filepath.Join(root, "journal"))
	for _, name := range append(sessionFenceTestNames(), "payload/handoff.json", "trust/trust-state.json", "channel/receipt.json") {
		path := filepath.Join(root, name)
		next := filepath.Join(root, "next")
		requireInstallationPublishFixture(t, os.WriteFile(next, []byte("unparsed private content"), 0o600))
		requireInstallationPublishFixture(t, os.Rename(next, path))
		before := installationSnapshot(t, root)
		requireWriterRoundTrip(t, root)
		requireUnchangedInstallation(t, root, before)
	}
}

func TestWriterSessionPeer(t *testing.T) {
	for i, name := range sessionFenceTestNames() {
		t.Run(sessionFenceLabel(name), func(t *testing.T) {
			root := installedRoot(t)
			before := installationSnapshot(t, root)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			peer := startSessionFencePeer(ctx, t, root, i)
			peer.expect(t, "held\n")
			requireWriterRefusal(t, root, ReasonInstallationBusy)
			requireAvailableSessionFences(t, root, name)
			peer.send(t, "confirm\n")
			peer.expect(t, "still held\n")
			peer.send(t, "release\n")
			peer.expect(t, "released\n")
			peer.join(t)
			requireWriterRoundTrip(t, root)
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestWriterSessionOrder(t *testing.T) {
	for i, refuse := range append(sessionFenceTestNames(), "") {
		root := installedRoot(t)
		trace := &sessionFenceTrace{root: root, refuse: filepath.Base(refuse)}
		s, err := openWriterSessionWith(t.Context(), root, func(ctx context.Context, root string) (*sessionFences, error) {
			return acquireSessionFencesWith(ctx, root, trace.acquire)
		})
		if refuse != "" {
			if err != ReasonInstallationBusy || s != nil {
				t.Fatal("missing busy refusal")
			}
		} else {
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, s.close())
		}
		var events []string
		for _, event := range trace.events {
			if !strings.HasPrefix(event, "check ") {
				events = append(events, event)
			}
		}
		want := slices.Clone([]string{"take payload", "take trust", "take channel", "take host"}[:min(i+1, 4)])
		want = append(want, []string{"drop host", "drop channel", "drop trust", "drop payload"}[4-i:]...)
		if !slices.Equal(events, want) {
			t.Fatalf("take/release order: %v, want %v", events, want)
		}
		requireAvailableSessionFences(t, root, "")
	}
}

func TestWriterSessionLifetime(t *testing.T) {
	var empty *writerSession
	if empty.revalidate(t.Context()) != ReasonInstallationInvalid || empty.close() != ReasonInstallationInvalid {
		t.Fatal("nil session accepted")
	}
	root := installedRoot(t)
	s, err := openWriterSession(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	dir, marker := s.dir, s.marker
	for _, name := range sessionFenceTestNames() {
		requireSessionFenceProbe(t.Context(), t, filepath.Join(root, name), lockfile.ErrBusy)
	}
	requireWriterRefusal(t, root, ReasonInstallationBusy)
	requireWriterRoundTrip(t, installedRoot(t))
	requireInstallationPublishFixture(t, s.close())
	for _, f := range []*os.File{dir, marker} {
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatal("handle survived close")
		}
	}
	if s.revalidate(t.Context()) != ReasonInstallationInvalid || s.close() != nil {
		t.Fatal("incorrect closed session lifetime")
	}
	requireWriterRoundTrip(t, root)
}

func TestWriterSessionContext(t *testing.T) {
	root := installedRoot(t)
	for _, deadline := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if deadline {
			ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			defer cancel()
		}
		if err := CreateInstallation(ctx, filepath.Join(root, "other"), testInstallationID); err != ReasonStateIO {
			t.Fatalf("creation context: %v", err)
		}
		if s, err := openWriterSession(ctx, root); s != nil || err != ReasonStateIO {
			t.Fatalf("opening context: %v", err)
		}
		s, err := openWriterSessionWith(t.Context(), root, func(_ context.Context, root string) (*sessionFences, error) {
			return acquireSessionFences(ctx, root)
		})
		if s != nil || err != ReasonStateIO {
			t.Fatalf("fence context: %v", err)
		}
		s, err = openWriterSession(t.Context(), root)
		requireInstallationPublishFixture(t, err)
		if err := s.revalidate(ctx); err != ReasonStateIO {
			t.Fatalf("revalidation context: %v", err)
		}
		requireInstallationPublishFixture(t, s.close())
		if s, err := openWriterSession(ctx, root+"-absent"); s != nil || err != ReasonStateIO {
			t.Fatalf("ended context with an absent root: %v", err)
		}
	}

	holder, err := openWriterSession(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	busy := false
	s, err := openWriterSessionWith(ctx, root, func(ctx context.Context, root string) (*sessionFences, error) {
		return acquireSessionFencesWith(ctx, root, func(ctx context.Context, dir, name string) (sessionFenceGuard, error) {
			guard, err := lockfile.AcquireExisting(ctx, dir, name)
			busy = err == lockfile.ErrBusy
			cancel()
			return guard, err
		})
	})
	if !busy {
		t.Fatal("the held lock was not refused as busy")
	}
	if s != nil || err != ReasonStateIO {
		t.Fatalf("context ended during a busy refusal: %v", err)
	}
	requireInstallationPublishFixture(t, holder.close())
}

// The holder of the locks replaces a record while others try to open a session.
// They must learn that the installation is busy, never that it is unsound.
func TestWriterSessionBusyDuringReplacement(t *testing.T) {
	const opens = 1000
	root := installedRoot(t)
	holder, err := openWriterSession(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	next := filepath.Join(root, "payload", "next")
	replace := func() error {
		if err := os.WriteFile(next, []byte("replacement"), 0o600); err != nil {
			return err
		}
		return os.Rename(next, filepath.Join(root, "payload", "handoff.json"))
	}
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			err := replace()
			select {
			case <-stop:
				stopped <- err
				return
			default:
			}
			if err != nil {
				stopped <- err
				return
			}
		}
	}()
	wrong := 0
	for range opens {
		s, err := openWriterSession(t.Context(), root)
		if s != nil {
			_ = s.close()
		}
		if s != nil || err != ReasonInstallationBusy {
			wrong++
		}
	}
	close(stop)
	requireInstallationPublishFixture(t, <-stopped)
	if wrong != 0 {
		t.Errorf("%d of %d opens did not report a busy installation", wrong, opens)
	}
	requireInstallationPublishFixture(t, holder.close())
	requireWriterRoundTrip(t, root)
}

func TestWriterSessionChecksAroundFences(t *testing.T) {
	for _, when := range []string{"before", "during"} {
		t.Run(when, func(t *testing.T) {
			root := installedRoot(t)
			path := filepath.Join(root, "channel", "receipt.json")
			change := func() { requireInstallationPublishFixture(t, os.Chmod(path, 0o640)) }
			if when == "before" {
				change()
			}
			called := false
			s, err := openWriterSessionWith(t.Context(), root, func(ctx context.Context, root string) (*sessionFences, error) {
				called = true
				change()
				return acquireSessionFences(ctx, root)
			})
			if s != nil || err != ReasonInstallationInvalid || called != (when == "during") {
				t.Fatal("structure checked on wrong side of acquisition")
			}
			requireAvailableSessionFences(t, root, "")
		})
	}
}

func TestWriterSessionReasons(t *testing.T) {
	for reason, want := range map[Reason]string{
		ReasonInstallationInvalid: "installation_invalid", ReasonInstallationBusy: "installation_busy",
		ReasonInstallationIncomplete: "installation_incomplete", ReasonInstallationUnconfirmed: "installation_unconfirmed",
		ReasonInstallationManaged: "installation_managed", ReasonInstallationOutdated: "installation_outdated",
		ReasonInstallationRegressed: "installation_regressed", ReasonActivationPendingRetry: "activation_pending_retry",
		ReasonActivationPendingDiscard: "activation_pending_discard", ReasonActivationPendingReinstall: "activation_pending_reinstall",
		ReasonServiceBindingInvalid: "service_binding_invalid", ReasonServiceBindingWrite: "service_binding_write_failed",
	} {
		if reason.Error() != want {
			t.Error("unexpected installation reason")
		}
	}
	root := installedRoot(t)
	s, err := openWriterSessionWith(t.Context(), root, func(context.Context, string) (*sessionFences, error) {
		return nil, errors.Join(lockfile.ErrBusy, lockfile.ErrUnsafe)
	})
	if err != ReasonInstallationInvalid || s != nil {
		t.Fatal("unsafe release was reported as contention")
	}
}

// A record whose last link just disappeared is a sign of a busy writer only
// until this session holds the locks.
func TestWriterSessionReplacedRecord(t *testing.T) {
	for _, row := range []struct {
		name     string
		unlinked bool // While the locks are held; before that it is the reverse.
		want     error
	}{
		{"before_locks", false, nil},
		{"under_locks", true, ReasonInstallationInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := installedRoot(t)
			record := filepath.Join(root, installationRecordNames()[0])
			locked := false
			s, err := openWriterSessionLooking(t.Context(), root, func(path string) (os.FileInfo, error) {
				info, err := os.Lstat(path)
				if err != nil || path != record || locked != row.unlinked {
					return info, err
				}
				return linkedInstallationInfo{info, 0}, nil
			}, func(ctx context.Context, root string) (*sessionFences, error) {
				locked = true
				return acquireSessionFences(ctx, root)
			})
			if !locked {
				t.Fatal("a replaced record was judged before the attempt to lock")
			}
			if row.want == nil {
				if err != nil {
					t.Fatalf("a sound installation was refused: %s", reasonOf(err))
				}
				requireInstallationPublishFixture(t, s.close())
			} else if s != nil || err != row.want {
				t.Fatal("an unlinked record was accepted under the locks")
			}
			requireAvailableSessionFences(t, root, "")
		})
	}
}

func TestWriterSessionFenceContinuity(t *testing.T) {
	root := installedRoot(t)
	s, err := openWriterSession(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, s.fences.guards[1].Close())
	if s.revalidate(t.Context()) != ReasonInstallationInvalid || s.close() != ReasonInstallationInvalid {
		t.Fatal("session accepted a released fence")
	}
	requireAvailableSessionFences(t, root, "")
}

func TestWriterSessionChecksMarkerBeforeFences(t *testing.T) {
	root := installedRoot(t)
	path := filepath.Join(root, installationMarker)
	requireInstallationPublishFixture(t, os.WriteFile(path, []byte("{}"), 0o600))
	s, err := openWriterSessionWith(t.Context(), root, func(context.Context, string) (*sessionFences, error) {
		t.Fatal("acquired fences before authenticating marker")
		return nil, lockfile.ErrUnsafe
	})
	if s != nil || err != ReasonInstallationInvalid {
		t.Fatal("invalid marker accepted")
	}
}

func TestWriterSessionRootSpelling(t *testing.T) {
	root := installedRoot(t)
	parent := filepath.Dir(root)
	link := filepath.Join(parent, "alias")
	requireInstallationPublishFixture(t, os.Symlink(root, link))
	before := installationSnapshot(t, parent)
	// The target remains exactly where the marker says it belongs.
	requireWriterRefusal(t, link, ReasonInstallationInvalid)
	requireWriterRefusal(t, parent+"/./cell", ReasonInstallationInvalid)
	requireUnchangedInstallation(t, parent, before)
	requireWriterRoundTrip(t, root)
}

func TestReadInstallationReplacedRecord(t *testing.T) {
	for _, row := range []struct {
		name  string
		after bool
		want  error
	}{
		{"before_read", false, nil},
		{"after_read", true, ReasonInstallationInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := installedRoot(t)
			record := filepath.Join(root, installationRecordNames()[0])
			read, observed := false, false
			err := readInstallationLooking(root, func(path string) (os.FileInfo, error) {
				info, err := os.Lstat(path)
				if err != nil || path != record || read != row.after {
					return info, err
				}
				observed = true
				return linkedInstallationInfo{info, 0}, nil
			}, func(id string) error {
				read = id == testInstallationID
				return nil
			})
			if !read || !observed || err != row.want {
				t.Fatalf("replaced record: read=%t observed=%t got %v, want %v", read, observed, err, row.want)
			}
		})
	}
}
