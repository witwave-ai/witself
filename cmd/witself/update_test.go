package main

import (
	"bytes"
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
				out: &out, errOut: &errOut,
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
