package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/build"
	"go/version"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

const censusRoot = "github.com/witwave-ai/witself/cmd/witself-server"
const censusFields = "ImportPath,Standard,Name,Dir,GoFiles,CgoFiles,Imports,ImportMap,EmbedFiles,EmbedPatterns,Incomplete,Error,DepsErrors,Module,ForTest,CFiles,CXXFiles,MFiles,HFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles"

type censusFailure string

func (reason censusFailure) Error() string { return string(reason) }

type censusGo func(...string) ([]byte, error)

func censusCommand(t *testing.T, tree, executable, repo, target string) censusGo {
	t.Helper()
	home := filepath.Join(tree, "home-"+strings.ReplaceAll(target, "/", "-"))
	for _, name := range []string{"", "config", "tmp", "telemetry"} {
		if err := os.MkdirAll(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal("NOT RUN: private_directory")
		}
	}
	parts := strings.Split(target, "/")
	return func(args ...string) ([]byte, error) {
		command := exec.CommandContext(t.Context(), executable, args...)
		command.Dir = repo
		command.Env = []string{
			"HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
			"TMPDIR=" + filepath.Join(home, "tmp"), "GOTELEMETRYDIR=" + filepath.Join(home, "telemetry"),
			"GOPATH=" + filepath.Join(home, "gopath"), "GOMODCACHE=" + filepath.Join(tree, "modules"),
			"GOCACHE=" + filepath.Join(tree, "objects"), "GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local",
			"GOPROXY=off", "GOFLAGS=-mod=readonly -modcacherw", "GOVCS=*:off", "CGO_ENABLED=" + censusReleaseSettings.cgo,
			"GOOS=" + parts[0], "GOARCH=" + parts[1],
		}
		return command.Output()
	}
}

var censusVersion = regexp.MustCompile(`^go([1-9][0-9]*\.(0|[1-9][0-9]*))(\.(0|[1-9][0-9]*))?$`)

func censusCheckoutToolchain(repo string) error {
	manifest, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	if err != nil {
		return censusFailure("toolchain_pin_read: could not read checkout go.mod")
	}
	return censusCheckToolchainPin(manifest)
}

func censusCheckToolchainPin(manifest []byte) error {
	var directive []string
	inBlock := false
	for line := range strings.SplitSeq(string(manifest), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if inBlock {
			inBlock = len(fields) != 1 || fields[0] != ")"
			continue
		}
		if fields[0] == "toolchain" {
			if directive != nil {
				return censusFailure("toolchain_pin_ambiguous: repeated toolchain directive in go.mod")
			}
			directive = fields
		}
		inBlock = strings.HasSuffix(fields[len(fields)-1], "(")
	}
	if directive == nil {
		return censusFailure("toolchain_pin_missing: no toolchain directive in go.mod")
	}
	if len(directive) != 2 {
		return censusFailure("toolchain_pin_invalid: expected one exact Go release in go.mod")
	}
	match := censusVersion.FindStringSubmatch(directive[1])
	if match == nil || match[3] == "" {
		return censusFailure("toolchain_pin_invalid: expected one exact Go release in go.mod")
	}
	if reviewed := censusInitializerReview.toolchain; directive[1] != reviewed {
		return fmt.Errorf("toolchain_pin_version: go.mod pins %s, distribution review requires %s", directive[1], reviewed)
	}
	return nil
}

func censusTool(goCommand censusGo, compiler, host string) (string, error) {
	out, err := goCommand("version")
	if err != nil {
		return "", censusFailure("NOT RUN: missing_tool")
	}
	fields := strings.Fields(string(out))
	if len(fields) != 4 || fields[0] != "go" || fields[1] != "version" || !version.IsValid(fields[2]) {
		return "", censusFailure("tool_identity")
	}
	running := fields[2]
	if reviewed := censusInitializerReview.toolchain; running != reviewed {
		return "", fmt.Errorf("tool_running_version: running Go command is %s, distribution review requires %s; run under the pinned toolchain", running, reviewed)
	}
	match := censusVersion.FindStringSubmatch(compiler)
	if running != compiler || fields[3] != host || match == nil {
		return "", censusFailure("tool_identity")
	}
	return match[1], nil
}

type censusModule struct {
	Path, Version, Dir string
	Main               bool
	Replace            *censusModule
}

// Copy only pinned cache entries. With no staged ziphash, Go computes the
// archive hash itself and checks it against go.sum before using the sources.
func censusArchives(goCommand censusGo, repo, cache, destination string) (int, int64, error) {
	var mod struct {
		Module  censusModule
		Require []censusModule
	}
	data, err := goCommand("mod", "edit", "-json")
	if err != nil || json.Unmarshal(data, &mod) != nil || mod.Module.Path+"/cmd/witself-server" != censusRoot {
		return 0, 0, censusFailure("NOT RUN: module_manifest")
	}
	data, err = os.ReadFile(filepath.Join(repo, "go.sum"))
	if err != nil {
		return 0, 0, censusFailure("NOT RUN: module_manifest")
	}
	sums := make(map[[2]string]bool)
	for line := range strings.SplitSeq(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && strings.HasPrefix(fields[2], "h1:") {
			sums[[2]string{fields[0], fields[1]}] = true
		}
	}
	if cache == "" {
		base, _, _ := strings.Cut(build.Default.GOPATH, string(os.PathListSeparator))
		cache = filepath.Join(base, "pkg", "mod")
	}
	cache, err = filepath.EvalSymlinks(cache)
	if err != nil || !filepath.IsAbs(cache) {
		return 0, 0, censusFailure("NOT RUN: missing_input")
	}
	download, err := os.OpenRoot(cache)
	if err != nil {
		return 0, 0, censusFailure("NOT RUN: missing_input")
	}
	defer func() { _ = download.Close() }()
	var count int
	var size int64
	for _, required := range mod.Require {
		path, version := required.Path, required.Version
		if !fs.ValidPath(path) || !censusArchiveName.MatchString(path) || !censusArchiveName.MatchString(version) || strings.Contains(version, "/") {
			return 0, 0, censusFailure("NOT RUN: module_manifest")
		}
		for _, ext := range []string{".info", ".mod", ".zip"} {
			sumVersion := version
			if ext != ".zip" {
				sumVersion += "/go.mod"
			}
			if !sums[[2]string{path, sumVersion}] {
				continue
			}
			name := filepath.Join("cache", "download", censusEscape(path), "@v", censusEscape(version)+ext)
			n, err := censusArchive(download, name, filepath.Join(destination, name), (1<<30)-size)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return 0, 0, censusFailure("NOT RUN: module_input")
			}
			count++
			size += n
		}
	}
	return count, size, nil
}

var (
	censusArchiveName = regexp.MustCompile(`^[A-Za-z0-9._+~/\-]+$`)
	censusUpper       = regexp.MustCompile(`[A-Z]`)
)

func censusEscape(value string) string {
	return censusUpper.ReplaceAllStringFunc(value, func(letter string) string { return "!" + strings.ToLower(letter) })
}

func censusArchive(root *os.Root, name, destination string, budget int64) (int64, error) {
	path := filepath.Join(root.Name(), name)
	resolved, resolveErr := filepath.EvalSymlinks(path)
	info, err := root.Lstat(name)
	if err != nil {
		return 0, err
	}
	if resolveErr != nil || resolved != path || !info.Mode().IsRegular() || info.Size() > min(500<<20, budget) {
		return 0, censusFailure("archive_file")
	}
	src, err := root.Open(name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = src.Close() }()
	opened, err := src.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return 0, censusFailure("archive_file")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return 0, err
	}
	dst, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(dst, io.LimitReader(src, info.Size()+1))
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil || n != info.Size() {
		return 0, censusFailure("archive_copy")
	}
	return n, nil
}

func censusList(goCommand censusGo) ([]censusPackage, error) {
	args := []string{"list", "-deps", "-json=" + censusFields}
	if censusReleaseSettings.tags != "" {
		args = append(args, "-tags="+censusReleaseSettings.tags)
	}
	out, err := goCommand(append(args, censusRoot)...)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, censusFailure("NOT RUN: missing_tool")
		}
		var failure *exec.ExitError
		if errors.As(err, &failure) && bytes.Contains(failure.Stderr, []byte("GOPROXY=off")) {
			return nil, censusFailure("NOT RUN: missing_input")
		}
		return nil, censusFailure("NOT RUN: selection_failed")
	}
	return censusDecode(bytes.NewReader(out))
}

func censusTempRoot(root string) (string, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", censusFailure("NOT RUN: private_directory")
	}
	resolved := censusResolveDirectory(absolute)
	if resolved == "" {
		return "", censusFailure("NOT RUN: private_directory")
	}
	return resolved, nil
}

func censusCheckoutRoot(root string) (string, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", censusFailure("NOT RUN: module_root")
	}
	resolved := censusResolveDirectory(absolute)
	if resolved == "" {
		return "", censusFailure("NOT RUN: module_root")
	}
	return resolved, nil
}

func censusResolveDirectory(absolute string) string {
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return ""
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return ""
	}
	return resolved
}

var censusReleaseSettings = struct {
	targets []string
	cgo     string
	tags    string
}{
	targets: []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"},
	cgo:     "0",
	tags:    "",
}

var censusReleaseTargets = censusReleaseSettings.targets

type censusSelection struct {
	tree, executable, repo, goroot, host string
}

func newCensusSelection(t *testing.T) censusSelection {
	t.Helper()
	tree, err := censusTempRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, err := censusCheckoutRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := censusCheckoutToolchain(repo); err != nil {
		t.Fatal(err)
	}
	executable, err := exec.LookPath("go")
	if err != nil || !filepath.IsAbs(executable) {
		t.Fatal("NOT RUN: missing_tool")
	}
	host := runtime.GOOS + "/" + runtime.GOARCH
	discovery := censusCommand(t, filepath.Join(tree, "discovery"), executable, repo, host)
	minor, err := censusTool(discovery, runtime.Version(), host)
	if err != nil {
		t.Fatal(err)
	}
	root, err := discovery("env", "GOROOT")
	goroot := strings.TrimSpace(string(root))
	if err != nil || !filepath.IsAbs(goroot) {
		t.Fatal("NOT RUN: missing_tool")
	}
	files, bytes, err := censusArchives(discovery, repo, os.Getenv("GOMODCACHE"), filepath.Join(tree, "modules"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("tool=%s minor=%s archive_files=%d archive_bytes=%d", runtime.Version(), minor, files, bytes)
	return censusSelection{tree: tree, executable: executable, repo: repo, goroot: goroot, host: host}
}

func (selection censusSelection) scan(t *testing.T, target string) censusGraph {
	t.Helper()
	start := time.Now()
	goCommand := censusCommand(t, selection.tree, selection.executable, selection.repo, target)
	minor, err := censusTool(goCommand, runtime.Version(), selection.host)
	if err != nil {
		t.Fatal(err)
	}
	packages, err := censusList(goCommand)
	if err != nil {
		t.Fatal(err)
	}
	input := censusInputs{censusRoot, selection.repo, selection.goroot, filepath.Join(selection.tree, "modules"), target, minor}
	graph, err := censusScan(input, packages, censusReadSource)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int)
	for site := range graph.Rows {
		counts[site.Kind]++
	}
	t.Logf("packages=%d module_packages=%d files=%d roots=%d edges=%d blank_edges=%d elapsed=%s", len(packages),
		counts["module"], counts["file"], counts["init"]+counts["var"]+counts["embed"],
		counts["import"], counts["blank"], time.Since(start).Round(time.Millisecond))
	return graph
}

func TestUpdateInitializerCensusSelection(t *testing.T) {
	selection := newCensusSelection(t)
	if err := censusInitializerReview.targetSet(censusReleaseTargets[:]); err != nil {
		t.Fatal(err)
	}
	for _, target := range censusReleaseTargets {
		t.Run(target, func(t *testing.T) {
			if err := censusInitializerReview.check(target, selection.scan(t, target)); err != nil {
				t.Fatal(err)
			}
		})
	}
	var temporaryBytes int64
	if err := filepath.Walk(selection.tree, func(_ string, info fs.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			temporaryBytes += info.Size()
		}
		return err
	}); err != nil {
		t.Fatal("temporary_inventory")
	}
	t.Logf("temporary_bytes=%d", temporaryBytes)
}

func TestUpdateInitializerCensusCheckoutRoot(t *testing.T) {
	switch runtime.GOOS {
	case "linux", "darwin":
	default:
		t.Skip("requires Unix symlink semantics")
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil || !filepath.IsAbs(parent) {
		t.Fatal("checkout fixture requires an absolute physical parent")
	}
	physical := filepath.Join(parent, "checkout")
	if err := os.MkdirAll(filepath.Join(physical, "cmd", "witself-server"), 0o700); err != nil {
		t.Fatal("could not create checkout fixture")
	}
	alias := filepath.Join(parent, "alias")
	if alias == physical {
		t.Fatal("checkout fixture spellings must differ")
	}
	if err := os.Symlink(filepath.Base(physical), alias); err != nil {
		t.Fatal("could not create checkout alias")
	}
	if got, err := censusCheckoutRoot(physical); err != nil || got != physical {
		t.Fatal("direct checkout did not bind to the physical root")
	}
	if got, err := censusCheckoutRoot(alias); err != nil || got != physical {
		t.Fatal("aliased checkout did not bind to the physical root")
	}
	const failure = censusFailure("NOT RUN: module_root")
	if got, err := censusCheckoutRoot(filepath.Join(parent, "missing")); err != failure || got != "" {
		t.Fatal("missing checkout did not fail closed as module_root")
	}
	file := filepath.Join(parent, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal("could not create checkout file fixture")
	}
	if got, err := censusCheckoutRoot(file); err != failure || got != "" {
		t.Fatal("non-directory checkout did not fail closed as module_root")
	}
}
