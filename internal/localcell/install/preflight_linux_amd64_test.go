package install

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func testHost() prerequisites {
	return prerequisites{
		glibc: func(context.Context) string { return "2.17" },
		uid:   func() int { return 1000 },
		free:  func(string) uint64 { return math.MaxUint64 },
	}
}

type directoryEntry struct {
	mode     fs.FileMode
	modified time.Time
	bytes    string
}

// Only for synthetic fixtures without credentials or running processes.
func snapshot(t *testing.T, dir string) map[string]directoryEntry {
	t.Helper()
	got := map[string]directoryEntry{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		value := directoryEntry{mode: info.Mode(), modified: info.ModTime()}
		if info.Mode().IsRegular() {
			value.bytes = string(fixtureBytes(t, path))
		}
		got[path] = value
		return nil
	})
	if err != nil {
		t.Fatal("cannot snapshot fixture")
	}
	return got
}

// The roots of these tests must leave room for the control socket below any
// outer temporary folder, or every row is refused for its length. Call this
// before the test's first TempDir, which fixes the parent of the later ones
// and prefers GOTMPDIR to TMPDIR.
func shortRootParent(t *testing.T) {
	t.Helper()
	t.Setenv("TMPDIR", shortTempDir(t))
	t.Setenv("GOTMPDIR", "")
}

func TestPreflight(t *testing.T) {
	shortRootParent(t)
	for _, tc := range []struct {
		name   string
		reason Reason
		detail trust.Reason
	}{
		{"no_root", SetRefused, trust.ReasonNoTrustRoot}, {"bad_key", SetRefused, trust.ReasonInvalidKey},
		{"precision", RequestInvalid, ""}, {"year", RequestInvalid, ""}, {"clock", RequestInvalid, ""}, {"system", RequestInvalid, ""},
		{"missing", SetRefused, SetUnreadable}, {"oversize", SetRefused, SetUnreadable}, {"linked", SetRefused, SetUnreadable}, {"hard_link", SetRefused, SetUnreadable}, {"dir_link", SetRefused, SetUnreadable},
		{"rotation_gap", SetRefused, trust.ReasonInvalidDocument}, {"unpaired_rotation", SetRefused, SetUnreadable}, {"delegation", SetRefused, trust.ReasonSignatureInvalid}, {"signature", SetRefused, trust.ReasonSignatureInvalid},
		{"platform", SetRefused, trust.ReasonWrongPlatform}, {"roles", SetRefused, trust.ReasonRoles}, {"sequence", SetRefused, trust.ReasonSequence},
		{"missing_archive", ArchiveRefused, ""}, {"size", ArchiveRefused, ""}, {"digest", ArchiveRefused, ""}, {"inventory", ArchiveRefused, ""},
		{"mapping", SetRefused, trust.ReasonRoles}, {"glibc", PrerequisiteMissing, ""}, {"unavailable", PrerequisiteMissing, ""},
		{"uid", PrerequisiteMissing, ""}, {"space", PrerequisiteMissing, ""},
		{"cancelled", Cancelled, ""}, {"late_cancel", Cancelled, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, set := fixture(t, "")
			host := testHost()

			p := &set.Platforms[0]
			c := &p.Components[0]
			for i := range p.Components {
				if p.Components[i].Role == "server" {
					c = &p.Components[i]
				}
			}
			doc := filepath.Join(r.SetDir, "component-set.json")
			switch tc.name {
			case "cancelled":
				r.Roots = nil
			case "no_root":
				r.Roots = nil
				r.SetDir = "" // Missing roots take precedence over document access.
			case "bad_key":
				r.Roots[0].KeyID = "bad"
			case "precision":
				r.Expiry = r.Expiry.Add(time.Nanosecond)
			case "year":
				r.Expiry = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			case "clock":
				r.Clock.Now = r.Expiry
			case "system":
				r.Expiry = r.Clock.Now.Add(-time.Second)
				r.Clock.Now = r.Expiry.Add(-time.Second)
			case "missing":
				if os.Remove(doc) != nil {
					t.Fatal("remove fixture")
				}
			case "oversize":
				fixtureWrite(t, doc, make([]byte, trust.MaxComponentSetBytes+1))
			case "linked":
				if os.Rename(doc, doc+".real") != nil || os.Symlink(doc+".real", doc) != nil {
					t.Fatal("link fixture")
				}
			case "hard_link":
				if os.Link(doc, doc+".link") != nil {
					t.Fatal("hard link fixture")
				}
			case "dir_link":
				alias := filepath.Join(t.TempDir(), "link")
				if os.Symlink(r.SetDir, alias) != nil {
					t.Fatal("link directory")
				}
				r.SetDir = alias
			case "unpaired_rotation":
				fixtureWrite(t, filepath.Join(r.SetDir, "root-rotation-1.json"), []byte("{}"))
			case "rotation_gap":
				for _, suffix := range []string{"", ".sig.json"} {
					fixtureWrite(t, filepath.Join(r.SetDir, "root-rotation-2.json"+suffix), []byte("{}"))
				}
			case "delegation", "signature":
				if tc.name == "delegation" {
					doc = filepath.Join(r.SetDir, "delegation.json")
				}
				fixtureWrite(t, doc, append(fixtureBytes(t, doc), ' '))
			case "platform":
				p.Arch = "arm64"
				writeSet(t, r.SetDir, set)
			case "roles":
				extra := *c
				extra.Role = "extension"
				extra.Archive.Name = "extra.zip"
				extra.Inventory = slices.Clone(c.Inventory)
				extra.Inventory[0].Path = "extension/extra"
				extra.Ownership.PrivatePayloadPaths = []string{"extension/extra"}
				p.Components = append(p.Components, extra)
				writeSet(t, r.SetDir, set)
			case "sequence":
				set.ReleaseSequence = math.MaxInt64 + 1
				writeSet(t, r.SetDir, set)
			case "missing_archive":
				if os.Remove(filepath.Join(r.SetDir, c.Archive.Name)) != nil {
					t.Fatal("remove archive")
				}
			case "size":
				c.Archive.Size++
				writeSet(t, r.SetDir, set)
			case "digest":
				c.Archive.SHA256 = strings.Repeat("b", 64)
				writeSet(t, r.SetDir, set)
			case "inventory":
				c.Inventory[0].SHA256 = strings.Repeat("c", 64)
				writeSet(t, r.SetDir, set)
			case "mapping":
				// Repack a correctly signed server archive whose executable has the wrong name.
				c.Role = "wrong"
				fixtureArchive(t, r.SetDir, "", "", c)
				c.Role = "server"
				writeSet(t, r.SetDir, set)
			case "glibc":
				host.glibc = func(context.Context) string { return "2.9" }
			case "unavailable":
				host.glibc = func(context.Context) string { return "" }
			case "uid":
				host.uid = func() int { return 0 }
			case "space":
				var size uint64
				for _, component := range p.Components {
					for _, entry := range component.Inventory {
						size += entry.Size
					}
				}
				host.free = func(string) uint64 { return (1 << 30) + 2*size - 1 }
			}
			for _, existing := range []bool{false, true} {
				if existing && os.Mkdir(r.Root, 0700) != nil {
					t.Fatal("create empty root")
				}
				ctx, cancel := context.WithCancel(t.Context())
				if tc.name == "cancelled" {
					cancel()
				}
				if tc.name == "late_cancel" {
					host.free = func(string) uint64 { cancel(); return 0 }
				}
				before := snapshot(t, filepath.Dir(r.Root))
				got, err := install(ctx, r, host)
				cancel()
				requireRefusal(t, got, err, tc.reason, tc.detail)
				if !reflect.DeepEqual(snapshot(t, filepath.Dir(r.Root)), before) {
					t.Fatal("preflight changed disk")
				}
			}
		})
	}
}

func TestCancellationPrecedence(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := Install(ctx, Request{})
	requireRefusal(t, got, err, Cancelled, "")
}

func TestRootRefusals(t *testing.T) {
	shortRootParent(t)
	r, _ := fixture(t, "")
	r.Roots = nil
	parent := filepath.Dir(r.Root)
	for _, tc := range []struct {
		target string
		want   Reason
	}{
		{"relative", RequestInvalid}, {filepath.Join(r.Root, "missing"), RequestInvalid}, {filepath.Join(parent, strings.Repeat("a", 108-len(parent)-len("/service/control.sock")-1)), RequestInvalid},
		{filepath.Join(parent, strings.Repeat("a", 107-len(parent)-len("/service/control.sock")-1)), SetRefused},
	} {
		r.Root = tc.target
		got, err := Install(t.Context(), r)
		var detail trust.Reason
		if tc.want == SetRefused {
			detail = trust.ReasonNoTrustRoot
		}
		requireRefusal(t, got, err, tc.want, detail)
	}
	r.Root = filepath.Join(parent, "foreign")
	if os.Mkdir(r.Root, 0700) != nil {
		t.Fatal("foreign root")
	}
	for _, name := range []string{"private", "manifest.json", ".witself-installation.json"} {
		fixtureWrite(t, filepath.Join(r.Root, name), []byte("unreadable"))
		before := snapshot(t, parent)
		got, err := Install(t.Context(), r)
		requireRefusal(t, got, err, Unreadable, "")
		if !reflect.DeepEqual(before, snapshot(t, parent)) || strings.Contains(strings.ToLower(err.Error()), "remove") || strings.Contains(err.Error(), parent) {
			t.Fatal("foreign content affected")
		}
	}
}

func TestPreflightOrder(t *testing.T) {
	shortRootParent(t)
	r, _ := fixture(t, "")
	var seen []string
	host := testHost()
	host.glibc = func(context.Context) string { seen = append(seen, "glibc"); return "2.100" }
	host.uid = func() int { seen = append(seen, "user"); return 1 }
	host.free = func(location string) uint64 {
		if location != filepath.Dir(r.Root) {
			t.Fatal("absent root filesystem")
		}
		if _, err := os.Lstat(r.Root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("created root before space check")
		}
		seen = append(seen, "space")
		return math.MaxUint64
	}
	got, err := install(t.Context(), r, host)
	requireRefusal(t, got, err, Failed, "")
	if !slices.Equal(seen, []string{"glibc", "user", "space"}) {
		t.Fatal("wrong prerequisite order")
	}
	if strings.Contains(err.Error(), "remove") {
		t.Fatal("unsafe cleanup advice")
	}
	got, err = Install(t.Context(), r)
	requireRefusal(t, got, err, Unfinished, "")
}

func TestCreationRecheck(t *testing.T) {
	shortRootParent(t)
	r, set := fixture(t, "")
	var size uint64
	for _, component := range set.Platforms[0].Components {
		for _, entry := range component.Inventory {
			size += entry.Size
		}
	}
	minimum := 2*size + (1 << 30)
	host := testHost()
	parent := filepath.Dir(r.Root)
	for _, existing := range []bool{false, true} {
		if existing && os.Mkdir(r.Root, 0700) != nil {
			t.Fatal("empty fixture")
		}
		// A recorded ancestor is refused only by creation. No new files in
		// either an absent or empty root means the input itself was invalid.
		ancestor := filepath.Join(parent, ".witself-installation.json")
		fixtureWrite(t, ancestor, nil)
		before := snapshot(t, parent)
		host.free = func(path string) uint64 {
			if existing && path != r.Root || !existing && path != parent {
				t.Fatal("wrong filesystem selected")
			}
			return minimum
		}
		got, err := install(t.Context(), r, host)
		requireRefusal(t, got, err, RequestInvalid, "")
		if !reflect.DeepEqual(before, snapshot(t, parent)) {
			t.Fatal("invalid creation changed disk")
		}
		if os.Remove(ancestor) != nil {
			t.Fatal("remove fixture marker")
		}
	}
	// The same ancestor refusal after a competing mkdir must report contention.
	removeMust(t, os.Remove(r.Root))
	ancestor := filepath.Join(parent, removeMarker)
	fixtureWrite(t, ancestor, nil)
	host.free = func(string) uint64 { removeMust(t, os.Mkdir(r.Root, 0700)); return minimum }
	got, err := install(t.Context(), r, host)
	requireRefusal(t, got, err, Busy, "")
	removeMust(t, os.Remove(ancestor))
	// Losing the parent invalidates both spellings of the location.
	vanished := r
	vanished.Root = filepath.Join(t.TempDir(), "cell")
	host.free = func(path string) uint64 { removeMust(t, os.Remove(path)); return minimum }
	got, err = install(t.Context(), vanished, host)
	requireRefusal(t, got, err, RequestInvalid, "")
	// A different writer wins the root immediately before creation.
	var winner map[string]directoryEntry
	host.free = func(string) uint64 {
		fixtureWrite(t, filepath.Join(r.Root, "winner"), []byte("preserve"))
		winner = snapshot(t, parent)
		return minimum
	}
	got, err = install(t.Context(), r, host)
	requireRefusal(t, got, err, Busy, "")
	if !reflect.DeepEqual(winner, snapshot(t, parent)) {
		t.Fatal("second creator changed the winner")
	}
}

func TestRootPrivacy(t *testing.T) {
	r, _ := fixture(t, "")
	if os.Mkdir(r.Root, 0700) != nil || os.Chmod(r.Root, 0755) != nil {
		t.Fatal("root fixture")
	}
	parent := filepath.Dir(r.Root)
	link := filepath.Join(parent, "alias")
	if os.Symlink(r.Root, link) != nil {
		t.Fatal("linked fixture")
	}
	before := snapshot(t, parent)
	got, err := Install(t.Context(), r)
	requireRefusal(t, got, err, Unreadable, "")
	r.Root = link
	got, err = Install(t.Context(), r)
	requireRefusal(t, got, err, Unreadable, "")
	if !reflect.DeepEqual(before, snapshot(t, parent)) {
		t.Fatal("changed unsafe root")
	}
}

func TestRootAnswers(t *testing.T) {
	shortRootParent(t)
	for _, tc := range []struct {
		name string
		want Reason
	}{
		{"mode0750", Unreadable}, {"mode0755", Unreadable}, {"logs", Unreadable},
		{"linked_trust", Unreadable}, {"renamed", Unreadable}, {"foreign", Unreadable},
		{"invalid_trust", Unreadable}, {"missing_trust", Unreadable}, {"journal", Unreadable},
		{"manifest", Unreadable}, {"marker", Unreadable}, {"mismatch", Unreadable},
		{"record", Unfinished}, {"no_manifest", Unfinished}, {"locked_no_manifest", Unfinished}, {"incomplete", Unfinished},
		{"open_install", Unfinished}, {"complete", AlreadyInstalled}, {"locked_complete", AlreadyInstalled},
		{"other_operation", AlreadyInstalled}, {"locked_incomplete", Busy}, {"locked_open", Busy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			root := r.Root
			manifest := filepath.Join(root, "manifest.json")
			state := filepath.Join(root, "trust", "trust-state.json")
			switch tc.name {
			case "mode0750":
				removeMust(t, os.Chmod(root, 0750))
			case "mode0755":
				removeMust(t, os.Chmod(root, 0755))
			case "logs":
				logs := filepath.Join(root, "logs")
				removeMust(t, os.Mkdir(logs, 0700))
				removeMust(t, os.Chmod(logs, 0755))
			case "linked_trust":
				removeMust(t, os.Link(state, filepath.Join(filepath.Dir(root), "linked")))
			case "invalid_trust":
				fixtureWrite(t, state, []byte("{}"))
			case "missing_trust":
				removeMust(t, os.Remove(state))
			case "renamed":
				root += ".moved"
				removeMust(t, os.Rename(r.Root, root))
			case "foreign":
				removeWrite(t, root, "other", nil)
			case "journal":
				removeWrite(t, root, "journal/operations.jsonl", []byte("{}\n"))
			case "manifest":
				fixtureWrite(t, manifest, nil)
			case "marker":
				fixtureWrite(t, filepath.Join(root, removeMarker), nil)
			case "mismatch":
				removeManifest(t, root, "other")
			case "record":
				entries, err := os.ReadDir(root)
				removeMust(t, err)
				for _, entry := range entries {
					if entry.Name() != removeMarker {
						removeMust(t, os.RemoveAll(filepath.Join(root, entry.Name())))
					}
				}
			case "no_manifest", "locked_no_manifest":
				removeMust(t, os.Remove(manifest))
			case "incomplete", "locked_incomplete":
				var m localcell.Manifest
				removeMust(t, json.Unmarshal(fixtureBytes(t, manifest), &m))
				m.Installed = false
				removeJSON(t, root, "manifest.json", m)
			case "open_install", "locked_open":
				removeOpenOperation(t, root, "install")
			case "other_operation":
				removeOpenOperation(t, root, "start")
			}
			if strings.HasPrefix(tc.name, "locked_") {
				removeHeld(t, root, ".owner.lock")
			}
			if tc.name == "locked_open" || tc.name == "open_install" {
				cell, err := localcell.New(localcell.Config{Root: root})
				removeMust(t, err)
				state, err := cell.Inspect(t.Context())
				removeMust(t, err)
				want := "installation did not finish; the owner must remove it with its installation ID"
				if tc.name == "locked_open" {
					want = "installation in progress"
				}
				if state.InstallState != want {
					t.Fatalf("install state = %q, want %q", state.InstallState, want)
				}
			}
			before := snapshot(t, root)
			got, err := Install(t.Context(), Request{Root: root})
			requireRefusal(t, got, err, tc.want, "")
			if !reflect.DeepEqual(before, snapshot(t, root)) {
				t.Fatal("installation probe changed disk")
			}
		})
	}
}

func TestRootAdvice(t *testing.T) {
	for _, reason := range []Reason{Unsupported, RequestInvalid, SetRefused, ArchiveRefused, PrerequisiteMissing, AlreadyInstalled, Unfinished, Unreadable, Busy, Cancelled, Failed} {
		text := (&Error{Reason: reason}).Error()
		if strings.Contains(strings.ToLower(text), "remove") != (reason == Unfinished) {
			t.Fatalf("incorrect removal advice for %s", reason)
		}
		if reason == Unfinished && text != "unfinished: an earlier installation or removal did not finish, or one is still running. If none is running, remove it with its installation ID, then install again." ||
			reason == Unreadable && text != "unreadable: the directory must be absent, or empty and owned by you with mode 0700, and not a link. If it has content, it may still hold an installation, so do not delete it before you know what it is." {
			t.Fatalf("wrong text for %s", reason)
		}
	}
}

func TestPhysicalRootCharacters(t *testing.T) {
	r, _ := fixture(t, "")
	for _, tc := range []struct{ name, value string }{
		{"dollar", "$"}, {"backtick", "`"}, {"quote", "\""}, {"backslash", "\\"},
		{"newline", "\n"}, {"tab", "\t"}, {"delete", "\x7f"}, {"control", "\u0085"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Only the resolved parent contains the character.
			parent := filepath.Join(t.TempDir(), "dir"+tc.value)
			removeMust(t, os.Mkdir(parent, 0700))
			alias := filepath.Join(t.TempDir(), "alias")
			removeMust(t, os.Symlink(parent, alias))
			r.Root = filepath.Join(alias, "cell")
			got, err := install(t.Context(), r, testHost())
			requireRefusal(t, got, err, RequestInvalid, "")
			if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
				t.Fatal("invalid root changed its parent")
			}
		})
	}
}

func TestAvailableBytes(t *testing.T) {
	for _, tc := range []struct {
		name string
		fs   syscall.Statfs_t
		want uint64
	}{
		{"fragments", syscall.Statfs_t{Bavail: 3, Frsize: 512, Bsize: 4096}, 1536},
		{"fallback", syscall.Statfs_t{Bavail: 3, Bsize: 4096}, 12288},
		{"invalid", syscall.Statfs_t{Bavail: 3, Frsize: -1, Bsize: 4096}, 0},
		{"zero", syscall.Statfs_t{Bavail: 3}, 0},
		{"overflow", syscall.Statfs_t{Bavail: math.MaxUint64, Frsize: 512}, math.MaxUint64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := availableBytes(tc.fs); got != tc.want {
				t.Fatalf("available bytes = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCancelledRootInspection(t *testing.T) {
	r, _ := removeFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, damaged := range []bool{false, true} {
		if damaged {
			fixtureWrite(t, filepath.Join(r.Root, "manifest.json"), nil)
		}
		if _, refusal := inspectRoot(ctx, r.Root); refusal == nil || refusal.Reason != Cancelled {
			t.Errorf("cancelled inspection (damaged %t) returned %v", damaged, refusal)
		}
	}
}
