//go:build linux || darwin

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFolderRepairs(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 2)
	for _, signed := range []bool{false, true} {
		if signed {
			f.advance(3, 3)
		}
		for _, row := range []struct{ folder, code, file string }{
			{"inputs", "folder_differs", releaseFile},
			{"files", "release_changed", checks},
			{"document", "document", docFile + ".info.json"},
			{"signed", "signature", docFile + sig},
		} {
			t.Run(fmt.Sprintf("%s/signed-%t", row.folder, signed), func(t *testing.T) {
				g := f.clone(t)
				empty := row.folder == "signed" && !signed
				if empty {
					must(t, os.Mkdir(g.path("signed"), 0700))
				}
				for _, extra := range []string{".DS_Store", "signer's $output"} {
					path := g.path(row.folder, extra)
					must(t, write(path, []byte("extra")))
					g.refuse(row.code, g.step(0), "move only "+quote(path)+" out of this folder, then retry")
					moveAside(t, path)
					if empty {
						// An empty signed/ is itself incomplete.
						g.refuse("signature", g.step(0), quote(g.path("signed", delegationFile)), "missing")
						moveAside(t, g.path("signed"))
						g.advance(0, 0)
						return
					}
					g.advance(0, 0)
				}
				path := g.path(row.folder, row.file)
				data := load(t, path)
				must(t, os.Remove(path))
				got := g.refuse(row.code, g.step(0), quote(path), "missing")
				switch row.folder {
				case "files":
					containsAll(t, got, "move "+quote(g.path("files")), "repeat prepare")
					moveAside(t, g.path("files"))
				case "signed":
					containsAll(t, got, "move "+quote(g.path("signed")), "finish --signature")
					moveAside(t, g.path("signed"))
					g.invoke("", "finish", "--signature", filepath.Join(g.dir, "signature"))
				default:
					containsAll(t, got, "restore the original")
					must(t, write(path, data))
				}
				g.advance(0, 0)
			})
		}
	}
}

func TestReleaseRepairs(t *testing.T) {
	f := fixtureFor(t, 0)
	for _, name := range []string{checks, names[6], pg} {
		g := f.clone(t)
		delete(g.release, name)
		g.refuse("release_incomplete", g.step(0), "wait for")
		g.release[name] = f.release[name]
		g.advance(0, 0)
		delete(g.release, name)
		got := g.refuse("release_incomplete", g.step(0), quote(name), "missing from the release", "restore the original file there")
		if strings.Contains(got, "wait") {
			t.Fatal("waited for previously downloaded asset")
		}
		g.release[name] = load(t, g.path("files", name))
		g.advance(0, 0)
	}
	for _, test := range []string{"garbage", "expiry", "unreproducible", "too-old", "local"} {
		t.Run(test, func(t *testing.T) {
			g := f.clone(t)
			code := "document"
			switch test {
			case "garbage":
				g.release[docFile] = []byte("garbage")
			case "expiry":
				g.release[docFile] = documentAt(g, epoch, 179*day)
			case "unreproducible":
				g.release[docFile] = append(documentAt(g, epoch, 180*day), '\n')
			case "too-old":
				g.release[docFile] = documentAt(g, epoch, 180*day)
				g.now = epoch.Add(91 * day)
				code = "too_short"
			case "local":
				g.advance(0, 0)
				must(t, os.WriteFile(g.path("document", docFile), []byte("garbage"), 0600))
			}
			got := g.refuse(code, g.step(0), "remove "+quote(g.path())+" by hand and begin again")
			if test != "local" {
				containsAll(t, got, "remove only "+quote(docFile)+" from the release by hand, then remove")
				delete(g.release, docFile)
			} else if strings.Contains(got, "from the release") {
				t.Fatal("told to delete an absent release document")
			}
			must(t, os.RemoveAll(g.path()))
			g.advance(0, 0)
		})
	}
	issue := epoch.Add(time.Hour)
	f.release[docFile] = documentAt(f, issue, 180*day)
	got := f.refuse("document", f.step(0), issue.Format(time.RFC3339), epoch.Format(time.RFC3339), "correct the clock or retry after")
	if strings.Contains(got, "remove") {
		t.Fatal("clock error recommended deletion")
	}
	signRelease(f, 3)
	f.refuse("document", f.step(0), issue.Format(time.RFC3339), epoch.Format(time.RFC3339), "correct the clock or retry after")
	f.now = issue
	f.advance(0, 0)
	delete(f.release, docFile+sig)
	f.release[docFile] = []byte("garbage")
	f.refuse("release_changed", f.step(0), "remove only "+quote(docFile)+" from the release by hand and retry")
	delete(f.release, docFile)
	f.advance(0, 0)
}

func TestCopyOrRelease(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 2)
	for _, state := range []string{"unsigned", "unsigned-document", "remote", "signed", "published"} {
		t.Run(state, func(t *testing.T) {
			g := f.clone(t)
			switch state {
			case "unsigned-document", "remote":
				g.release[docFile] = load(t, g.path("document", docFile))
				if state == "remote" {
					signRelease(g, 3)
				}
			case "signed":
				g.advance(3, 3)
			case "published":
				g.advance(3, 4)
			}
			step := "move " + quote(g.path("files")) + " out of " + quote(g.path()) + " and repeat prepare"
			for _, name := range []string{checks, names[6]} {
				path := g.path("files", name)
				must(t, os.WriteFile(path, []byte("damage"), 0600))
				got := g.refuse("release_changed", g.step(0), quote(path), step)
				if strings.Contains(got, "remove only") {
					t.Fatal("advised deleting a reproducible release document")
				}
				moveAside(t, g.path("files"))
				g.advance(0, 0)
				if !matches(path, g.release[name]) {
					t.Fatal("did not repair local copy")
				}
			}
			if state == "signed" || state == "published" {
				path := g.path("document", docFile)
				source := g.path("signed", docFile)
				must(t, os.WriteFile(path, []byte("damage"), 0600))
				code := "document"
				if state == "published" {
					code = "release_changed"
				}
				g.refuse(code, g.step(0), "copy "+quote(source)+" back to "+quote(path))
				must(t, os.WriteFile(path, load(t, source), 0600))
				g.advance(0, 0)
			}
			g.release[checks] = []byte("changed release")
			g.refuse("release_changed", g.step(0), step)
			moveAside(t, g.path("files"))
			g.advance(0, 0)
		})
	}
}

func TestPreserveOriginals(t *testing.T) {
	f := fixtureFor(t, 1)
	f.buildCeremony()
	f.advance(0, 3)
	g := f.clone(t)
	g.count = 0
	got := g.refuse("folder_differs", g.step(0), quote(g.path("inputs", rotation(0))), "supply the original --rotation arguments")
	if strings.Contains(got, "remove") {
		t.Fatal("advised removing a member of the original chain")
	}
	g.count = 1
	g.advance(0, 0)

	path := f.path("signed", docFile)
	must(t, os.WriteFile(path, []byte("damage"), 0600))
	got = f.refuse("document", f.step(0), "move "+quote(f.path("signed")), "finish --signature")
	if strings.Contains(got, "copy "+quote(path)) {
		t.Fatal("recommended copying a damaged signed document")
	}
	moveAside(t, f.path("signed"))
	f.invoke("", "finish", "--signature", filepath.Join(f.dir, "signature"))
	f.advance(0, 0)
}

func moveAside(t *testing.T, path string) {
	t.Helper()
	must(t, os.Rename(path, filepath.Join(t.TempDir(), filepath.Base(path))))
}
