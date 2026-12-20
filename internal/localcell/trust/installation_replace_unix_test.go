//go:build linux || darwin

package trust

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// Move the original entries back into a fresh root. Even the marker and
// all lock inodes still match, so the directory identity itself matters.
func exchangeInstallationRoot(t *testing.T, root string) {
	t.Helper()
	spare := filepath.Join(filepath.Dir(root), "original")
	requireInstallationPublishFixture(t, os.Rename(root, spare))
	makeSessionFenceDirectory(t, root)
	entries, err := os.ReadDir(spare)
	requireInstallationPublishFixture(t, err)
	for _, entry := range entries {
		requireInstallationPublishFixture(t, os.Rename(filepath.Join(spare, entry.Name()), filepath.Join(root, entry.Name())))
	}
}

func changeInstallation(t *testing.T, root, what string) {
	t.Helper()
	marker := filepath.Join(root, installationMarker)
	switch what {
	case "root":
		exchangeInstallationRoot(t, root)
	case "root_mode":
		requireInstallationPublishFixture(t, os.Chmod(root, os.ModeSticky|0o700))
	case "marker", "content":
		data, err := os.ReadFile(marker)
		requireInstallationPublishFixture(t, err)
		if what == "marker" {
			requireInstallationPublishFixture(t, os.Rename(marker, filepath.Join(filepath.Dir(root), "original")))
		} else {
			data = bytes.Replace(data, []byte(testInstallationID), []byte("lc_abcdefghijklmnox"), 1)
		}
		requireInstallationPublishFixture(t, os.WriteFile(marker, data, 0o600))
	case "lock":
		lock := filepath.Join(root, ".service-host.lock")
		requireInstallationPublishFixture(t, os.Rename(lock, filepath.Join(filepath.Dir(root), "original")))
		writeSessionFenceFile(t, lock)
	case "lock_mode":
		requireInstallationPublishFixture(t, os.Chmod(filepath.Join(root, ".service-host.lock"), os.ModeSticky|0o600))
	}
}

func TestWriterSessionReplacement(t *testing.T) {
	for _, when := range []string{"acquire", "recheck", "close"} {
		for _, what := range []string{"root", "marker", "content", "root_mode", "lock"} {
			if when == "acquire" && what == "lock" {
				continue
			} // No lock identity is bound yet.
			t.Run(when+"/"+what, func(t *testing.T) {
				root := installedRoot(t)
				parent := filepath.Dir(root)
				var before map[string]installationEntry
				change := func() {
					changeInstallation(t, root, what)
					before = installationSnapshot(t, parent)
				}
				if when == "acquire" {
					s, err := openWriterSessionWith(t.Context(), root, func(ctx context.Context, root string) (*sessionFences, error) {
						change()
						return acquireSessionFences(ctx, root)
					})
					if s != nil || err != ReasonInstallationInvalid {
						t.Fatalf("replacement during acquisition: %v", err)
					}
				} else {
					s, err := openWriterSession(t.Context(), root)
					requireInstallationPublishFixture(t, err)
					dir, marker := s.dir, s.marker
					change()
					if when == "recheck" && s.revalidate(t.Context()) != ReasonInstallationInvalid {
						t.Error("replacement survived revalidation")
					}
					if err := s.close(); err != ReasonInstallationInvalid {
						t.Errorf("close missed replacement: %v", err)
					}
					if s.close() != nil {
						t.Error("second close failed")
					}
					for _, file := range []*os.File{dir, marker} {
						if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
							t.Fatal("refusing close leaked a handle")
						}
					}
				}
				requireUnchangedInstallation(t, parent, before)
				requireAvailableSessionFences(t, root, "")
				if what == "lock" {
					requireSessionFenceProbe(t.Context(), t, filepath.Join(parent, "original"), nil)
				}
			})
		}
	}
}

func TestWriterSessionReleaseFailure(t *testing.T) {
	root := installedRoot(t)
	trace := &sessionFenceTrace{root: root, failClose: "trust", closeErr: lockfile.ErrUnsafe}
	s, err := openWriterSessionWith(t.Context(), root, func(ctx context.Context, root string) (*sessionFences, error) {
		return acquireSessionFencesWith(ctx, root, trace.acquire)
	})
	requireInstallationPublishFixture(t, err)
	if err := s.close(); err != ReasonInstallationInvalid {
		t.Fatalf("lost release failure: %v", err)
	}
	requireAvailableSessionFences(t, root, "")
}

func TestCreateInstallationReplacement(t *testing.T) {
	for _, step := range installationSteps() {
		t.Run(step, func(t *testing.T) {
			parent := installationParent(t)
			root := filepath.Join(parent, "cell")
			original := filepath.Join(parent, "original")
			err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(at string) error {
				if step == at {
					if step != "mkdir ." {
						requireInstallationPublishFixture(t, os.Rename(root, original))
					}
					makeSessionFenceDirectory(t, root)
				}
				return nil
			}, nil)
			want := ReasonInstallationIncomplete
			if step == "mkdir ." {
				want = ReasonInstallationInvalid
			}
			if step == "sync published" {
				want = ReasonInstallationUnconfirmed
			}
			if err != want {
				t.Fatalf("root exchange: got %v, want %v", err, want)
			}
			installationPublishOnly(t, root)
			_, err = os.Lstat(filepath.Join(original, installationMarker))
			if step == "sync published" {
				if err != nil {
					t.Fatal("committed marker removed")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published into displaced root")
			}
		})
	}
}

// The root keeps its identity while its parent is another directory. The held
// parent is then not the one whose entry for the root must become durable.
func TestCreateInstallationParentReplaced(t *testing.T) {
	for _, step := range installationSteps() {
		if step == "sync .." {
			break
		}
		t.Run(step, func(t *testing.T) {
			parent := filepath.Join(installationParent(t), "parent")
			makeSessionFenceDirectory(t, parent)
			root := filepath.Join(parent, "cell")
			err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(at string) error {
				if at == step {
					former := parent + ".former"
					requireInstallationPublishFixture(t, os.Rename(parent, former))
					makeSessionFenceDirectory(t, parent)
					if step != "mkdir ." {
						requireInstallationPublishFixture(t, os.Rename(filepath.Join(former, "cell"), root))
					}
				}
				return nil
			}, nil)
			if err != ReasonInstallationIncomplete {
				t.Fatalf("parent exchange: got %v, want %v", err, ReasonInstallationIncomplete)
			}
			if _, err := os.Lstat(filepath.Join(root, installationMarker)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published below an exchanged parent")
			}
		})
	}
}

func TestCreateInstallationCollisions(t *testing.T) {
	for _, step := range []string{"mkdir payload", "mkdir channel", "lock .trust-state.lock", "write payload/handoff.json", "publish"} {
		t.Run(step, func(t *testing.T) {
			root := filepath.Join(installationParent(t), "cell")
			var path string
			var saved installationEntry
			err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(at string) error {
				if at != step {
					return nil
				}
				switch at {
				case "mkdir payload":
					path = "payload"
				case "mkdir channel":
					path = "channel"
				case "lock .trust-state.lock":
					path = "trust/.trust-state.lock"
				case "write payload/handoff.json":
					path = "payload/handoff.json"
				case "publish":
					path = installationMarker
				}
				if path == "payload" || path == "channel" {
					makeSessionFenceDirectory(t, filepath.Join(root, path))
				} else {
					writeSessionFenceFile(t, filepath.Join(root, path))
				}
				saved = installationSnapshot(t, root)[path]
				return nil
			}, nil)
			want := ReasonInstallationIncomplete
			if err != want || path == "" || saved != installationSnapshot(t, root)[path] {
				t.Fatalf("collision changed an incumbent or returned %v", err)
			}
		})
	}
}

func TestCreateInstallationCommitChecks(t *testing.T) {
	for _, step := range []string{"publish", "sync published"} {
		for _, what := range []string{"root_mode", "lock", "lock_mode"} {
			if step != "publish" && what == "lock_mode" {
				continue
			} // Releasing a lock does not judge its special mode bits.
			t.Run(step+"/"+what, func(t *testing.T) {
				root := filepath.Join(installationParent(t), "cell")
				err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(at string) error {
					if at == step {
						changeInstallation(t, root, what)
					}
					return nil
				}, nil)
				_, statErr := os.Lstat(filepath.Join(root, installationMarker))
				if step == "publish" {
					if err != ReasonInstallationIncomplete || !errors.Is(statErr, os.ErrNotExist) {
						t.Fatalf("precommit change: %v", err)
					}
				} else if err != ReasonInstallationUnconfirmed || statErr != nil {
					t.Fatalf("postcommit change: %v", err)
				}
				requireAvailableSessionFences(t, root, "")
			})
		}
	}
}

func TestCreateInstallationChangedStructure(t *testing.T) {
	for _, step := range []string{"write payload/handoff.json", "publish"} {
		t.Run(step, func(t *testing.T) {
			root := filepath.Join(installationParent(t), "cell")
			path := filepath.Join(root, "payload", "handoff.json")
			err := createInstallation(t.Context(), root, testInstallationID, os.Geteuid(), func(at string) error {
				if at == step {
					if at == "publish" {
						return os.Chmod(path, 0o640)
					}
					return os.Chmod(filepath.Dir(path), 0o750)
				}
				return nil
			}, nil)
			if err != ReasonInstallationIncomplete {
				t.Fatalf("structure changed: %v", err)
			}
			if step == "publish" {
				path = filepath.Join(root, installationMarker)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("wrote through a changed structure")
			}
		})
	}
}

func TestCreateInstallationParentAliasRetargeted(t *testing.T) {
	parent := installationParent(t)
	other := installationParent(t)
	link := filepath.Join(parent, "alias")
	requireInstallationPublishFixture(t, os.Symlink(parent, link))
	err := createInstallation(t.Context(), filepath.Join(link, "cell"), testInstallationID, os.Geteuid(), func(step string) error {
		if step == "mkdir ." {
			requireInstallationPublishFixture(t, os.Remove(link))
			requireInstallationPublishFixture(t, os.Symlink(other, link))
		}
		return nil
	}, nil)
	requireInstallationPublishFixture(t, err)
	checkInstallationLayout(t, filepath.Join(parent, "cell"))
	installationPublishOnly(t, other)
}
