//go:build linux || darwin

package lockfile

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallationAncestorRefusal(t *testing.T) {
	const marker = ".witself-installation.json"

	t.Run("target", func(t *testing.T) {
		root := installationPathFixture(t)
		if err := os.WriteFile(filepath.Join(root, marker), nil, 0o600); err != nil {
			t.Fatalf("create empty marker fixture: %v", err)
		}

		checkInstallationAncestorResult(t, physicalPathOutsideInstallation, root, root, "", errInstallationPathRefused)
	})

	t.Run("parent_alias", func(t *testing.T) {
		root := installationPathFixture(t)
		managed := filepath.Join(root, "physical", "managed")
		makeInstallationPathDirectory(t, filepath.Join(managed, "target"))
		makeInstallationPathFile(t, filepath.Join(managed, marker))
		alias := filepath.Join(root, "alias")
		makeInstallationPathLink(t, filepath.Join(root, "physical"), alias)

		proposed := filepath.Join(alias, "managed", "target")
		checkInstallationAncestorResult(t, physicalPathOutsideInstallation, root, proposed, "", errInstallationPathRefused)
	})

	t.Run("missing_suffix", func(t *testing.T) {
		root := installationPathFixture(t)
		managed := filepath.Join(root, "managed")
		makeInstallationPathDirectory(t, managed)
		makeInstallationPathFile(t, filepath.Join(managed, marker))

		proposed := filepath.Join(managed, "missing", "nested", "leaf")
		checkInstallationAncestorResult(t, physicalPathOutsideInstallation, root, proposed, "", errInstallationPathRefused)
	})

	t.Run("other_objects", func(t *testing.T) {
		root := installationPathFixture(t)
		malformed := filepath.Join(root, "malformed")
		directory := filepath.Join(root, "directory")
		dangling := filepath.Join(root, "dangling")
		makeInstallationPathDirectory(t, malformed)
		makeInstallationPathDirectory(t, filepath.Join(directory, marker))
		makeInstallationPathDirectory(t, dangling)
		if err := os.WriteFile(filepath.Join(malformed, marker), []byte("{"), 0o600); err != nil {
			t.Fatalf("create malformed marker fixture: %v", err)
		}
		makeInstallationPathLink(t, filepath.Join(root, "absent"), filepath.Join(dangling, marker))

		for _, fixture := range []string{malformed, directory, dangling} {
			checkInstallationAncestorResult(t, physicalPathOutsideInstallation, root, fixture, "", errInstallationPathRefused)
		}
	})

	t.Run("uncertain", func(t *testing.T) {
		root := installationPathFixture(t)
		parent := filepath.Join(root, "parent")
		target := filepath.Join(parent, "target")
		makeInstallationPathDirectory(t, target)

		observed := false
		check := func(proposed string) (string, error) {
			return physicalPathOutsideInstallationWithLstat(proposed, func(path string) (os.FileInfo, error) {
				if path == filepath.Join(parent, marker) {
					observed = true
					return nil, &os.PathError{Op: "lstat", Path: path, Err: fs.ErrPermission}
				}
				return os.Lstat(path)
			})
		}
		checkInstallationAncestorResult(t, check, root, target, "", errInstallationPathRefused)
		if !observed {
			t.Error("injected marker observation was not reached")
		}
	})

	t.Run("sibling", func(t *testing.T) {
		root := installationPathFixture(t)
		managed := filepath.Join(root, "managed")
		siblingPath := filepath.Join(root, "clear")
		makeInstallationPathDirectory(t, managed)
		makeInstallationPathDirectory(t, siblingPath)
		makeInstallationPathFile(t, filepath.Join(managed, marker))
		makeInstallationPathFile(t, filepath.Join(siblingPath, "installation.json"))
		alias := filepath.Join(root, "alias")
		makeInstallationPathLink(t, siblingPath, alias)

		proposed := filepath.Join(alias, "absent")
		checkInstallationAncestorResult(t, physicalPathOutsideInstallation, root, proposed, filepath.Join(siblingPath, "absent"), nil)

		makeInstallationPathFile(t, filepath.Join(siblingPath, marker))
		checkInstallationAncestorResult(t, physicalPathOutsideInstallation, root, proposed, "", errInstallationPathRefused)
	})
}

func checkInstallationAncestorResult(t *testing.T, check func(string) (string, error), root, proposed, wantPath string, wantErr error) {
	t.Helper()
	before := installationAncestorTreeInfo(t, root)

	gotPath, gotErr := check(proposed)

	if gotPath != wantPath || gotErr != wantErr {
		t.Errorf("location check for %q = (%q, %v), want (%q, %v)", proposed, gotPath, gotErr, wantPath, wantErr)
	}
	after := installationAncestorTreeInfo(t, root)
	for path, old := range before {
		current, exists := after[path]
		if !exists {
			t.Errorf("location check removed %q", path)
			continue
		}
		if !os.SameFile(old, current) || old.Mode() != current.Mode() || old.Size() != current.Size() || !old.ModTime().Equal(current.ModTime()) {
			t.Errorf("location check changed %q", path)
		}
	}
	for path := range after {
		if _, existed := before[path]; !existed {
			t.Errorf("location check created %q", path)
		}
	}
}

func installationAncestorTreeInfo(t *testing.T, root string) map[string]fs.FileInfo {
	t.Helper()
	info := make(map[string]fs.FileInfo)
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entryInfo, err := entry.Info()
		if err != nil {
			return err
		}
		info[path] = entryInfo
		return nil
	}); err != nil {
		t.Fatalf("snapshot fixture tree: %v", err)
	}
	return info
}
