//go:build linux || darwin

package lockfile

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallationPhysicalPath(t *testing.T) {
	t.Run("existing", func(t *testing.T) {
		root := installationPathFixture(t)
		directory := filepath.Join(root, "install")
		makeInstallationPathDirectory(t, directory)
		checkInstallationPathTreeUnchanged(t, root)

		physical := checkInstallationPathSuccess(t, directory, directory, "existing directory")
		checkInstallationPathSuccess(t, physical, directory, "idempotent spelling")
	})

	t.Run("alias", func(t *testing.T) {
		root := installationPathFixture(t)
		parent := filepath.Join(root, "parent")
		directory := filepath.Join(parent, "install")
		alias := filepath.Join(root, "alias")
		makeInstallationPathDirectory(t, directory)
		makeInstallationPathLink(t, parent, alias)
		checkInstallationPathTreeUnchanged(t, root)

		proposed := filepath.Join(alias, "install")
		physical := checkInstallationPathSuccess(t, proposed, directory, "aliased directory")
		if physical == proposed {
			t.Fatal("alias lost its distinct spelling")
		}
	})

	t.Run("missing", func(t *testing.T) {
		root := installationPathFixture(t)
		parent := filepath.Join(root, "parent")
		alias := filepath.Join(root, "alias")
		makeInstallationPathDirectory(t, parent)
		makeInstallationPathLink(t, parent, alias)
		checkInstallationPathTreeUnchanged(t, root)

		checkInstallationPathSuccess(t, filepath.Join(alias, "single"),
			filepath.Join(parent, "single"), "single missing component")
		checkInstallationPathSuccess(t, filepath.Join(alias, "first", "second", "third"),
			filepath.Join(parent, "first", "second", "third"), "ordered missing suffix")
	})

	t.Run("lexical", func(t *testing.T) {
		root := installationPathFixture(t)
		makeInstallationPathDirectory(t, filepath.Join(root, "install"))
		checkInstallationPathTreeUnchanged(t, root)

		for _, row := range []struct{ label, proposed string }{
			{"empty", ""},
			{"relative", "install"},
			{"filesystem root", "/"},
			{"repeated separator", root + "//install"},
			{"trailing separator", root + "/install/"},
			{"dot component", root + "/./install"},
			{"traversal component", root + "/install/../install"},
		} {
			checkInstallationPathRefusal(t, row.proposed, row.label)
		}
	})

	t.Run("divergent", func(t *testing.T) {
		root := installationPathFixture(t)
		physicalParent := filepath.Join(root, "physical")
		aliasTarget := filepath.Join(physicalParent, "base")
		aliasChild := filepath.Join(aliasTarget, "child")
		alias := filepath.Join(root, "alias")
		makeInstallationPathDirectory(t, aliasChild)
		makeInstallationPathDirectory(t, filepath.Join(physicalParent, "install"))
		makeInstallationPathDirectory(t, filepath.Join(root, "install"))
		makeInstallationPathLink(t, aliasTarget, alias)
		checkInstallationPathTreeUnchanged(t, root)

		proposed := alias + "/../install"
		walked, walkErr := os.Stat(proposed)
		cleaned, cleanErr := os.Stat(filepath.Clean(proposed))
		if walkErr != nil || cleanErr != nil || !walked.IsDir() || !cleaned.IsDir() || os.SameFile(walked, cleaned) {
			t.Fatal("physical walk and lexical cleanup must reach distinct directories")
		}
		checkInstallationPathSuccess(t, filepath.Join(alias, "child"), aliasChild, "ordinary parent alias")
		checkInstallationPathRefusal(t, proposed, "divergent spelling")
	})

	t.Run("final_link", func(t *testing.T) {
		root := installationPathFixture(t)
		directory := filepath.Join(root, "install")
		link := filepath.Join(root, "link")
		dangling := filepath.Join(root, "dangling")
		makeInstallationPathDirectory(t, directory)
		makeInstallationPathLink(t, directory, link)
		makeInstallationPathLink(t, filepath.Join(root, "absent"), dangling)
		checkInstallationPathTreeUnchanged(t, root)

		checkInstallationPathRefusal(t, link, "final directory link")
		checkInstallationPathRefusal(t, dangling, "final dangling link")
	})

	t.Run("broken_parent", func(t *testing.T) {
		root := installationPathFixture(t)
		parent := filepath.Join(root, "parent")
		dangling := filepath.Join(parent, "dangling")
		cycle := filepath.Join(parent, "cycle-a")
		makeInstallationPathDirectory(t, parent)
		makeInstallationPathLink(t, "absent", dangling)
		makeInstallationPathLink(t, "cycle-b", cycle)
		makeInstallationPathLink(t, "cycle-a", filepath.Join(parent, "cycle-b"))
		checkInstallationPathTreeUnchanged(t, root)

		checkInstallationPathRefusal(t, filepath.Join(dangling, "first", "second"), "dangling parent")
		checkInstallationPathRefusal(t, filepath.Join(cycle, "first", "second"), "cyclic parent")
	})

	t.Run("nondirectory", func(t *testing.T) {
		root := installationPathFixture(t)
		file := filepath.Join(root, "file")
		makeInstallationPathFile(t, file)
		checkInstallationPathTreeUnchanged(t, root)

		checkInstallationPathRefusal(t, file, "final regular file")
		checkInstallationPathRefusal(t, filepath.Join(file, "missing"), "intermediate regular file")
		checkInstallationPathRefusal(t, filepath.Join(file, "first", "second"), "regular file before missing suffix")
	})
}

func installationPathFixture(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("resolve temporary fixture")
	}
	return root
}

func makeInstallationPathDirectory(t *testing.T, name string) {
	t.Helper()
	if err := os.MkdirAll(name, 0o700); err != nil {
		t.Fatal("create fixture directory")
	}
	makeInstallationPathFile(t, filepath.Join(name, "marker"))
}

func makeInstallationPathFile(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(name, []byte("installation path fixture\n"), 0o600); err != nil {
		t.Fatal("create fixture file")
	}
}

func makeInstallationPathLink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal("create fixture link")
	}
}

func checkInstallationPathSuccess(t *testing.T, proposed, want, label string) string {
	t.Helper()
	got, err := InstallationPhysicalPath(proposed)
	if err != nil || got != want {
		t.Fatalf("%s: expected exact physical path", label)
	}
	return got
}

func checkInstallationPathRefusal(t *testing.T, proposed, label string) {
	t.Helper()
	got, err := InstallationPhysicalPath(proposed)
	if got != "" || err != errInstallationPathRefused || err.Error() != "installation path refused" {
		t.Fatalf("%s: expected an empty path and the fixed refusal", label)
	}
}

type installationPathEntry struct {
	info    fs.FileInfo
	content string
}

func checkInstallationPathTreeUnchanged(t *testing.T, root string) {
	t.Helper()
	before := readInstallationPathTree(t, root)
	t.Cleanup(func() {
		after := readInstallationPathTree(t, root)
		if len(after) != len(before) {
			t.Fatal("fixture entry count changed")
		}
		for name, entry := range before {
			current, ok := after[name]
			if !ok || !os.SameFile(entry.info, current.info) || entry.info.Mode() != current.info.Mode() {
				t.Fatal("fixture entry identity or mode changed")
			}
			if entry.content != current.content {
				t.Fatal("fixture file contents or link target changed")
			}
		}
	})
}

func readInstallationPathTree(t *testing.T, root string) map[string]installationPathEntry {
	t.Helper()
	entries := make(map[string]installationPathEntry)
	walkErr := filepath.WalkDir(root, func(name string, dirEntry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := dirEntry.Info()
		if err != nil {
			return err
		}
		entry := installationPathEntry{info: info}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			entry.content, err = os.Readlink(name)
		case info.Mode().IsRegular():
			var contents []byte
			contents, err = os.ReadFile(name)
			entry.content = string(contents)
		}
		entries[name] = entry
		return err
	})
	if walkErr != nil {
		t.Fatal("inspect fixture tree")
	}
	return entries
}
