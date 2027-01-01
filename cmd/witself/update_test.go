package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	witself "github.com/witwave-ai/witself"
	"github.com/witwave-ai/witself/internal/localcell/install"
)

func updateTestDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func updateTestFile(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic program\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateCommand(t *testing.T) {
	installed := updateTestInstallation(t, updateTestDirectory(t))
	brewed := updateTestFile(t, filepath.Join(updateTestDirectory(t), "Cellar", "witself", "0.0.8", "bin", filepath.Base(installed)))
	alone := updateTestFile(t, filepath.Join(updateTestDirectory(t), filepath.Base(installed)))
	for _, row := range []struct {
		name, path, version, newest string
		args                        []string
		newestErr, installErr       error
		code                        int
		asks, installs              bool
		out, errOut                 string
	}{
		{name: "updated", path: installed, version: "0.0.8", newest: "v0.0.10", asks: true, installs: true, out: "Updated Witself from 0.0.8 to 0.0.10."},
		{name: "same version", path: installed, version: "0.0.10", newest: "v0.0.10", asks: true, out: "Witself 0.0.10 is up to date."},
		{name: "never older", path: installed, version: "0.1.0", newest: "v0.0.10", asks: true, out: "Witself 0.1.0 is up to date."},
		{name: "check", args: []string{"--check"}, path: installed, version: "0.0.8", newest: "v0.0.10", asks: true, out: "Update it with: witself update"},
		{name: "check without update", args: []string{"--check"}, path: installed, version: "0.0.10", newest: "v0.0.10", asks: true, out: "Witself 0.0.10 is up to date."},
		{name: "check Homebrew", args: []string{"--check"}, path: brewed, version: "0.0.8", newest: "v0.0.10", asks: true, out: "Update it with: brew upgrade witself"},
		{name: "check other copy", args: []string{"--check"}, path: alone, version: "0.0.8", newest: "v0.0.10", asks: true, out: "Update it the way it was installed."},
		{name: "Homebrew", path: brewed, version: "0.0.8", newest: "v0.0.10", asks: true, code: 1, errOut: "Update it with: brew upgrade witself"},
		{name: "other copy", path: alone, version: "0.0.8", newest: "v0.0.10", asks: true, code: 1, errOut: "Update it the way it was installed."},
		{name: "development build", path: installed, version: "dev", newest: "v0.0.10", code: 1, errOut: "development build (dev)"},
		{name: "snapshot build", path: installed, version: "0.0.8-SNAPSHOT-1234", newest: "v0.0.10", code: 1, errOut: "development build"},
		{name: "no answer", path: installed, version: "0.0.8", newestErr: errors.New("synthetic outage"), asks: true, code: 1, errOut: "synthetic outage"},
		{name: "unexpected release name", path: installed, version: "0.0.8", newest: "v0.0.10;id", asks: true, code: 1, errOut: "unexpected name"},
		{name: "installer failed", path: installed, version: "0.0.8", newest: "v0.0.10", installErr: errors.New("exit status 1"), asks: true, installs: true, code: 1, errOut: "did not succeed"},
		{name: "missing program", path: installed + ".gone", version: "0.0.8", newest: "v0.0.10", code: 1, errOut: "could not find the installed program"},
		{name: "argument", args: []string{"0.0.9"}, path: installed, version: "0.0.8", newest: "v0.0.10", code: 2, errOut: "takes no arguments"},
		{name: "unknown flag", args: []string{"--force"}, path: installed, version: "0.0.8", newest: "v0.0.10", code: 2, errOut: "usage: witself update"},
		{name: "help", args: []string{"--help"}, path: installed, version: "0.0.8", newest: "v0.0.10", errOut: "usage: witself update"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			asked, targets := 0, []string{}
			code := programUpdater{
				version:    row.version,
				executable: func() (string, error) { return row.path, nil },
				newest: func(context.Context) (string, error) {
					asked++
					return row.newest, row.newestErr
				},
				install: func(_ context.Context, dir, tag string, _ io.Writer) error {
					targets = append(targets, dir+" "+tag)
					return row.installErr
				},
				cells: func(context.Context) []install.RegisteredCell { return nil },
				out:   &out, errOut: &errOut,
			}.run(t.Context(), row.args)
			if code != row.code {
				t.Fatalf("exit code %d, want %d", code, row.code)
			}
			if (asked == 1) != row.asks {
				t.Fatalf("the newest version was asked for %d times", asked)
			}
			var want []string
			if row.installs {
				want = []string{filepath.Dir(installed) + " v0.0.10"}
			}
			if !slices.Equal(targets, want) {
				t.Fatalf("installations %q, want %q", targets, want)
			}
			if !strings.Contains(out.String(), row.out) || (row.out == "" && out.Len() != 0) {
				t.Fatalf("output %q, want %q", out.String(), row.out)
			}
			if !strings.Contains(errOut.String(), row.errOut) || (row.errOut == "" && errOut.Len() != 0) {
				t.Fatalf("error output %q, want %q", errOut.String(), row.errOut)
			}
		})
	}
}

func TestUpdateLocalCells(t *testing.T) {
	const (
		updated = "Updated Witself from 0.0.8 to 0.0.10.\nA dashboard or AI tool that is running now uses the new version after its next start.\n"
		kept    = " keeps the release that is installed there. This command did not change it.\n"
		refused = "witself: an update of the local cell at /srv/b is running or waits for your decision. Nothing was changed.\n" +
			"Run witself local status with --root and this path, and do what it says. Then run this command again.\n"
	)
	installed := updateTestInstallation(t, updateTestDirectory(t))
	brewed := updateTestFile(t, filepath.Join(updateTestDirectory(t), "Cellar", "witself", "0.0.8", "bin", filepath.Base(installed)))
	alone := updateTestFile(t, filepath.Join(updateTestDirectory(t), filepath.Base(installed)))
	none := []install.RegisteredCell{}
	closed := []install.RegisteredCell{{Root: "/srv/a"}}
	two := []install.RegisteredCell{{Root: "/srv/a"}, {Root: "/srv/c d%s"}}
	open := []install.RegisteredCell{{Root: "/srv/a"}, {Root: "/srv/b", Open: true}}
	outage := errors.New("synthetic outage")
	for _, row := range []struct {
		name, path, version, newest string
		args                        []string
		cells                       []install.RegisteredCell
		newestErr, installErr       error
		code                        int
		calls, out, errOut          string
	}{
		{name: "no_cell", path: installed, cells: none, calls: "cells install", out: updated},
		{name: "one_closed_cell", path: installed, cells: closed, calls: "cells install", out: updated + "The local cell at /srv/a" + kept},
		{name: "two_closed_cells", path: installed, cells: two, calls: "cells install", out: updated + "The local cell at /srv/a" + kept + "The local cell at /srv/c d%s" + kept},
		{name: "second_cell_open", path: installed, cells: open, code: 1, calls: "cells", errOut: refused},
		{name: "open_cell_and_Homebrew", path: brewed, cells: open, code: 1, calls: "cells", errOut: refused},
		{name: "open_cell_and_other_copy", path: alone, cells: open, code: 1, calls: "cells", errOut: refused},
		{name: "closed_cell_and_Homebrew", path: brewed, cells: closed, code: 1, calls: "cells",
			errOut: "witself: 0.0.10 is available, but Homebrew installed this copy (0.0.8). Nothing was changed.\nUpdate it with: brew upgrade witself\n"},
		{name: "installer_failed", path: installed, cells: closed, installErr: errors.New("exit status 1"), code: 1, calls: "cells install",
			errOut: "witself: the update to 0.0.10 did not succeed: exit status 1\n"},
		// Nobody asks for cells here.
		{name: "check", args: []string{"--check"}, path: installed, cells: open, out: "Witself 0.0.10 is available. This is 0.0.8.\nUpdate it with: witself update\n"},
		{name: "up_to_date", path: installed, newest: "v0.0.8", cells: open, out: "Witself 0.0.8 is up to date.\n"},
		{name: "development_build", path: installed, version: "dev", cells: open, code: 1,
			errOut: "witself: this is a development build (dev); only a released version can be updated\n"},
		{name: "no_answer", path: installed, newestErr: outage, cells: open, code: 1,
			errOut: "witself: could not find out the newest version: synthetic outage\n"},
		{name: "missing_program", cells: open, code: 1, errOut: "witself: could not find the installed program: synthetic outage\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			var calls []string
			code := programUpdater{
				version: cmp.Or(row.version, "0.0.8"),
				executable: func() (string, error) {
					if row.path == "" {
						return "", outage
					}
					return row.path, nil
				},
				newest: func(context.Context) (string, error) { return cmp.Or(row.newest, "v0.0.10"), row.newestErr },
				install: func(context.Context, string, string, io.Writer) error {
					calls = append(calls, "install")
					return row.installErr
				},
				cells: func(context.Context) []install.RegisteredCell {
					calls = append(calls, "cells")
					return row.cells
				},
				out: &out, errOut: &errOut,
			}.run(t.Context(), row.args)
			if code != row.code {
				t.Errorf("exit code %d, want %d", code, row.code)
			}
			if got := strings.Join(calls, " "); got != row.calls {
				t.Errorf("calls %q, want %q", got, row.calls)
			}
			if out.String() != row.out {
				t.Errorf("output %q, want %q", out.String(), row.out)
			}
			if errOut.String() != row.errOut {
				t.Errorf("error output %q, want %q", errOut.String(), row.errOut)
			}
		})
	}
}

func TestUpdateReleaseVersion(t *testing.T) {
	for _, text := range []string{"", "dev", "1.2", "1.2.3.4", "01.2.3", "1.2.3-rc1", "1.2.3+x", " 1.2.3", "1.2.3\n", "vv1.2.3", "1.2.9999999999"} {
		if v, ok := parseReleaseVersion(text); ok {
			t.Errorf("%q was read as %s", text, v)
		}
	}
	ascending := []string{"0.0.9", "v0.0.10", "0.1.0", "0.1.1", "v1.0.0", "10.0.0"}
	for i, left := range ascending {
		for j, right := range ascending {
			a, okA := parseReleaseVersion(left)
			b, okB := parseReleaseVersion(right)
			if !okA || !okB || a.newerThan(b) != (i > j) {
				t.Errorf("%s newer than %s: %t", left, right, a.newerThan(b))
			}
		}
	}
}

func TestUpdateNewestRelease(t *testing.T) {
	if !strings.Contains(witself.InstallPS1, "'"+newestReleaseURL+"'") {
		t.Fatal("the command and the installers ask different addresses")
	}
	for _, row := range []struct {
		name, body, want string
		status           int
		fails            bool
	}{
		{name: "release", status: http.StatusOK, body: `{"tag_name":"v0.0.10","name":"synthetic"}`, want: "v0.0.10"},
		{name: "refused", status: http.StatusForbidden, body: `{"tag_name":"v0.0.10"}`, fails: true},
		{name: "unreadable", status: http.StatusOK, body: `<html>`, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			}))
			defer server.Close()
			tag, err := newestRelease(t.Context(), server.URL)
			if (err != nil) != row.fails || tag != row.want {
				t.Fatalf("got %q, %v", tag, err)
			}
		})
	}
}

func TestUpdateInstallerEnvironment(t *testing.T) {
	got := installerEnvironment([]string{
		"PATH=/bin", "HOME=/home/x", "HTTPS_PROXY=http://proxy", "WITSELF_HOME=/home/x/.witself",
		"WS_VERSION=v0.0.1", "ws_release_dir=/old", "WS_COMPONENT_SET_DIR=/set", "WITSELF_BINARY=witself-infra", "PSModulePath=C:\\7",
	}, "/opt/tools", "v0.0.10")
	want := []string{
		"PATH=/bin", "HOME=/home/x", "HTTPS_PROXY=http://proxy", "WITSELF_HOME=/home/x/.witself",
		"WS_INSTALL_DIR=/opt/tools", "WS_UPDATE=1", "WS_VERSION=v0.0.10",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("installer environment %q, want %q", got, want)
	}
}
