package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/version"
)

const (
	invalidArguments = "witself-service-host: invalid arguments\n"
	runtimeRequired  = "witself-service-host: local runtime required\n"
	admissionClosed  = "witself-service-host: launch is closed\n"
	hostHangLimit    = 30 * time.Second
	hostBuildLimit   = 5 * time.Minute

	// What every staged program but the host itself prints and returns.
	stagedProgramOutput = "unexpected execution\n"
	stagedProgramCode   = 97
)

func TestHostEntryArguments(t *testing.T) {
	host := buildHost(t)
	for _, row := range []struct {
		name string
		args []string
	}{
		{"unknown", []string{"status"}},
		{"empty_argument", []string{""}},
		{"version_with_extra", []string{"--version", "extra"}},
		{"short_helper", []string{"--localcell-internal-exec", "root", "server"}},
		{"long_helper", []string{"--localcell-internal-exec", "root", "server", "binary", "extra"}},
	} {
		t.Run(runtime.GOOS+"_"+row.name, func(t *testing.T) {
			assertHostResult(t, runHost(t, host, "local", row.args...), 3, "", invalidArguments)
		})
	}
	t.Run(runtime.GOOS+"_version", func(t *testing.T) {
		result := runHost(t, host, "wrong", "--version")
		if runtime.GOOS == "windows" {
			assertHostResult(t, result, 3, "", invalidArguments)
			return
		}
		assertHostResult(t, result, 0, version.String("witself-service-host")+"\n", "")
	})
	t.Run("inert_refusal_fixture", func(t *testing.T) {
		fixture := inertRefusalFixture(t)
		if !filepath.IsAbs(fixture.root) || filepath.Base(fixture.root) != "local cell" {
			t.Fatal("refusal fixture does not have an absolute root with spaces")
		}
		run, err := os.ReadDir(filepath.Join(fixture.root, "run"))
		if err != nil || len(run) != 0 {
			t.Fatal("refusal fixture does not have an empty run directory")
		}
		dir := filepath.Join(fixture.root, "payload", "stable-1-0123456789abcdef")
		for _, member := range []struct{ path, role, name string }{
			{fixture.host, "service_host", "witself-service-host"},
			{fixture.server, "server", "witself-server"},
			{fixture.worker, "worker", "witself-worker"},
		} {
			if member.path != filepath.Join(dir, member.role, member.role, member.name) {
				t.Fatal("refusal fixture member has the wrong path")
			}
			info, err := os.Lstat(member.path)
			if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
				t.Fatal("refusal fixture member is not an empty regular file")
			}
		}
		assertNoHostRecords(t, fixture.root)
	})
}

func TestHostEntryRuntimeGate(t *testing.T) {
	code, message := 5, admissionClosed
	if runtime.GOOS == "linux" {
		code, message = 6, "witself-service-host: start refused: location_invalid\n"
	}
	host := buildHost(t)
	for _, row := range []struct {
		name, runtime string
		code          int
		stderr        string
	}{
		{"absent", "", 4, runtimeRequired},
		{"wrong", "hosted", 4, runtimeRequired},
		{"local", "local", code, message},
	} {
		t.Run(runtime.GOOS+"_"+row.name, func(t *testing.T) {
			assertHostResult(t, runHost(t, host, row.runtime), row.code, "", row.stderr)
		})
	}
}

func TestHostEntryDependencies(t *testing.T) {
	const module = "github.com/witwave-ai/witself/internal/"
	for _, target := range []string{"linux", "darwin", "windows"} {
		t.Run(target, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), hostBuildLimit)
			defer cancel()
			command := exec.CommandContext(ctx, "go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
			command.Env = append(hostGoEnvironment(t), "GOOS="+target, "GOARCH=amd64", "CGO_ENABLED=0")
			raw, err := command.Output()
			if err != nil {
				t.Fatal("could not list service host dependencies for target")
			}
			trustPresent := false
			for _, pkg := range strings.Fields(string(raw)) {
				trustPresent = trustPresent || pkg == module+"localcell/trust"
				for _, forbidden := range []string{"syncharness", "syncmodel", "capturemix", "testenv", "tools"} {
					if pkg == module+forbidden || strings.HasPrefix(pkg, module+forbidden+"/") {
						t.Fatal("service host has a forbidden dependency")
					}
				}
			}
			if !trustPresent {
				t.Fatal("service host dependency closure lacks trust")
			}
		})
	}
}

func TestHostEntryHelperLiteral(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "../../internal/localcell/launch_unix.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal("could not parse the Unix helper source")
	}
	matches := 0
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			values := spec.(*ast.ValueSpec)
			for i, name := range values.Names {
				if name.Name != "childLaunchArgument" {
					continue
				}
				matches++
				if i >= len(values.Values) {
					t.Fatal("Unix helper argument is not a string literal")
				}
				literal, ok := values.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatal("Unix helper argument is not a string literal")
				}
				argument, err := strconv.Unquote(literal.Value)
				if err != nil || argument != internalExecArgument {
					t.Fatal("entry point helper argument differs from the Unix helper literal")
				}
			}
		}
	}
	if matches != 1 {
		t.Fatal("Unix helper argument declaration is missing or ambiguous")
	}
}

type hostResult struct {
	code           int
	stdout, stderr string
}

func assertHostResult(t *testing.T, got hostResult, code int, stdout, stderr string) {
	t.Helper()
	if got.code != code {
		t.Fatal("service host returned the wrong exit status")
	}
	if got.stdout != stdout || got.stderr != stderr {
		t.Fatal("service host returned unexpected stream bytes")
	}
}

func hostExitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatal("could not run the built service host")
	}
	return exit.ExitCode()
}

func runHost(t *testing.T, host, targetRuntime string, args ...string) hostResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hostHangLimit)
	defer cancel()
	command := exec.CommandContext(ctx, host, args...)
	command.Dir = t.TempDir()
	command.Env = hostEnvironment(t, targetRuntime)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() != nil {
		if command.ProcessState == nil || command.ProcessState.ExitCode() == -1 {
			t.Fatal("service host exceeded the execution bound")
		}
		return hostResult{command.ProcessState.ExitCode(), stdout.String(), stderr.String()}
	}
	return hostResult{hostExitCode(t, err), stdout.String(), stderr.String()}
}

func buildHost(t *testing.T) string {
	t.Helper()
	name := "witself-service-host"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(t.TempDir(), name)
	ctx, cancel := context.WithTimeout(t.Context(), hostBuildLimit)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	command.Env = append(hostGoEnvironment(t), "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if command.Run() != nil {
		t.Fatal("could not build the service host fixture")
	}
	return binary
}

func hostEnvironment(t *testing.T, targetRuntime string) []string {
	t.Helper()
	home, temp := t.TempDir(), t.TempDir()
	environment := []string{
		"HOME=" + home, "USERPROFILE=" + home, "WITSELF_HOME=" + t.TempDir(),
		"DSH_HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + t.TempDir(), "APPDATA=" + home, "LOCALAPPDATA=" + home,
		"TMPDIR=" + temp, "TEMP=" + temp, "TMP=" + temp,
	}
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if slices.Contains([]string{"SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "PATHEXT"}, strings.ToUpper(name)) {
			environment = append(environment, variable)
		}
	}
	if targetRuntime != "" {
		environment = append(environment, "WITSELF_RUNTIME="+targetRuntime)
	}
	return environment
}

func hostGoEnvironment(t *testing.T) []string {
	t.Helper()
	environment := hostEnvironment(t, "")
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if slices.Contains([]string{"PATH", "GOMODCACHE", "GOCACHE", "GOSUMDB"}, strings.ToUpper(name)) {
			environment = append(environment, variable)
		}
	}
	if os.Getenv("GOMODCACHE") == "" {
		workspace, err := os.UserHomeDir()
		if err != nil {
			t.Fatal("could not resolve the installed module cache")
		}
		gopath := filepath.SplitList(os.Getenv("GOPATH"))
		if len(gopath) > 0 && gopath[0] != "" {
			workspace = gopath[0]
		} else {
			workspace = filepath.Join(workspace, "go")
		}
		environment = append(environment, "GOMODCACHE="+filepath.Join(workspace, "pkg", "mod"))
	}
	if os.Getenv("GOCACHE") == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal("could not resolve the installed build cache")
		}
		environment = append(environment, "GOCACHE="+filepath.Join(cache, "go-build"))
	}
	return append(environment, "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=readonly")
}

type stagedHost struct {
	root, host, generation string
	server, worker         string
}

func inertRefusalFixture(t *testing.T) stagedHost {
	t.Helper()
	root := filepath.Join(t.TempDir(), "local cell")
	if os.MkdirAll(filepath.Join(root, "run"), 0700) != nil {
		t.Fatal("could not create the refusal fixture run directory")
	}
	dir := filepath.Join(root, "payload", "stable-1-0123456789abcdef")
	fixture := stagedHost{
		root:   root,
		host:   filepath.Join(dir, "service_host", "service_host", "witself-service-host"),
		server: filepath.Join(dir, "server", "server", "witself-server"),
		worker: filepath.Join(dir, "worker", "worker", "witself-worker"),
	}
	for _, member := range []string{fixture.host, fixture.server, fixture.worker} {
		if os.MkdirAll(filepath.Dir(member), 0700) != nil || os.WriteFile(member, nil, 0600) != nil {
			t.Fatal("could not create the inert refusal fixture member")
		}
	}
	return fixture
}

func stageHost(t *testing.T, binary string, alternate bool) (stagedHost, string) {
	t.Helper()
	if alternate {
		fixture, successors := stageHostWithAlternate(t, binary, "", nil, "v1.2.4")
		if len(successors) != 0 {
			return fixture, filepath.Join(fixture.root, "payload", successors[0], "server", "server", "witself-server")
		}
		return fixture, ""
	}
	fixture, _ := stageHostWithAlternate(t, binary, "", nil)
	return fixture, ""
}

func stageHostWithAlternate(t *testing.T, binary, alternateBinary string, afterStage func(root, generation string), successorTags ...string) (stagedHost, []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return inertRefusalFixture(t), nil
	}
	// The staged host binds a Unix socket below the installation root.
	parent, err := os.MkdirTemp("/tmp", "lcsh-")
	if err != nil {
		t.Fatal("could not create a short cell fixture parent")
	}
	t.Cleanup(func() {
		if os.RemoveAll(parent) != nil {
			t.Error("could not remove the short cell fixture parent")
		}
	})
	root := filepath.Join(parent, "local cell")
	if os.Mkdir(root, 0700) != nil {
		t.Fatal("could not create private cell fixture")
	}
	root, err = localcell.CanonicalRoot(root)
	if err != nil {
		t.Fatal("could not canonicalize the cell fixture")
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(name, 0700)
			}
			return nil
		})
	})
	if trust.CreateInstallation(t.Context(), root, "lc_abcdefghijklmnop") != nil {
		t.Fatal("could not create host installation")
	}
	for _, directory := range []string{"run", "logs", "service"} {
		if os.Mkdir(filepath.Join(root, directory), 0700) != nil {
			t.Fatal("could not create a private runtime directory")
		}
	}
	image, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal("could not read the built service host")
	}
	set, err := trust.ParseComponentSet(hostTrustFile(t, "vectors", "positive-built-dist.json"))
	if err != nil {
		t.Fatal("could not parse the host fixture template")
	}
	platform := &set.Platforms[0]
	platform.OS, platform.Arch = runtime.GOOS, runtime.GOARCH
	switch runtime.GOOS {
	case "darwin":
		platform.MinOS, platform.GlibcFloor = "13.0", ""
	case "windows":
		platform.MinOS, platform.GlibcFloor = "10.0", ""
	}
	archives := hostArchives(t, &set, image)
	signingKey := hostFixtureKey(t, "release-1")
	public, err := trust.PublicKeyFromRSA(&hostFixtureKey(t, "root-a").PublicKey)
	if err != nil {
		t.Fatal("could not prepare the host fixture trust root")
	}
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	state := trust.NewMemoryState()
	verifier := trust.NewVerifier(trust.Options{Roots: []trust.PublicKey{public}, State: state, Clock: clock, OS: runtime.GOOS, Arch: runtime.GOARCH})
	if !verifier.VerifyDelegation(hostTrustFile(t, "vectors", "setup-delegation.json"), hostTrustFile(t, "vectors", "setup-delegation.json.sig.json")).Accepted {
		t.Fatal("host fixture setup delegation was refused")
	}
	stage := func() trust.Generation {
		document, err := json.Marshal(set)
		if err != nil {
			t.Fatal("could not encode the host fixture set")
		}
		parsed, err := trust.ParseComponentSet(document)
		if err != nil {
			t.Fatal("could not parse the host fixture set")
		}
		envelope, err := trust.SignDocument(document, parsed.Kind, signingKey)
		if err != nil {
			t.Fatal("could not sign the host fixture set")
		}
		components := parsed.Platforms[0].Components
		if !verifier.AcceptSet(document, envelope, components).Accepted {
			t.Fatal("host fixture set was refused")
		}
		g, err := trust.StageGeneration(t.Context(), verifier, state, trust.VerifiedSet{Document: document, Envelope: envelope}, components, archives, root)
		if err != nil {
			t.Fatal("could not stage the host fixture set")
		}
		return g
	}
	generation := stage()
	dir := filepath.Join(root, "payload", generation.Name)
	fixture := stagedHost{
		root: root, generation: generation.Name,
		host:   filepath.Join(dir, "service_host", "service_host", "witself-service-host"),
		server: filepath.Join(dir, "server", "server", "witself-server"),
		worker: filepath.Join(dir, "worker", "worker", "witself-worker"),
	}
	payload, receipt, err := trust.Activate(t.Context(), root, generation.Name, clock)
	if err != nil || payload.Host != fixture.host || payload.Generation != generation.Name ||
		receipt.Generation != generation.Name || len(payload.Args) != 0 {
		t.Fatal("host fixture did not activate the staged executable")
	}
	writeStoppedDescriptor(t, fixture, localcell.ServicePayload{
		Host: filepath.Join(root, "witself-service-host"), Generation: "lc_abcdefghijklmnop-1", Args: []string{},
	})
	result, err := trust.Republish(t.Context(), root, "lc_abcdefghijklmnop", func(context.Context) error { return nil })
	if err != nil || !result.Written || !result.BindingWritten {
		t.Fatal("republication did not enroll the fixture entry and binding")
	}
	entry, err := os.Readlink(filepath.Join(root, "witself-service-host"))
	member, relErr := filepath.Rel(root, fixture.host)
	journal, journalErr := trust.InspectHandoff(t.Context(), root)
	if err != nil || relErr != nil || entry != member || journalErr != nil {
		t.Fatal("fixture entry does not name the activated member")
	}
	if record := hostBinding(t, root); record != (servicebinding.Record{
		Generation: generation.Name, ActivationRevision: journal.Generations[generation.Name].Revision, Revision: 1,
	}) {
		t.Fatal("fixture binding does not name the activated row")
	}
	if alternateBinary != "" {
		image, err := os.ReadFile(alternateBinary)
		if err != nil {
			t.Fatal("could not read the alternate host fixture")
		}
		archives = hostArchives(t, &set, image)
	}
	var successors []string
	for _, tag := range successorTags {
		set.ReleaseSequence++
		set.ReleaseTag = tag
		name := stage().Name
		successors = append(successors, name)
		if afterStage != nil {
			afterStage(root, name)
		}
	}
	return fixture, successors
}

func writeStoppedDescriptor(t *testing.T, fixture stagedHost, payload localcell.ServicePayload) {
	t.Helper()
	const installation = "lc_abcdefghijklmnop"
	secret := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if os.WriteFile(filepath.Join(fixture.root, "service", "control.secret"), []byte(secret), 0600) != nil {
		t.Fatal("could not write the fixture control secret")
	}
	manifest := localcell.Manifest{
		LayoutVersion: localcell.LayoutVersion, InstallationID: installation,
		Database: "witself", Role: "localcell", Installed: true,
		PostgreSQLVersion: "16.1", ServerVersion: "1.2.3", WorkerVersion: "1.2.3",
		Ports: localcell.Ports{Postgres: 16001, ServerAPI: 16002, ServerHealth: 16003, ServerMetrics: 16004, WorkerHealth: 16005, WorkerMetrics: 16006},
	}
	descriptor := localcell.ServiceDescriptor{
		Version: 1, InstallationID: installation, UID: strconv.Itoa(os.Geteuid()),
		Root: fixture.root, Scope: "user", Runtime: "local", Adapter: "systemd-user",
		DesiredState: "stopped", ResourceProfile: "unconfigured", Revision: 1, Payload: payload,
	}
	for name, value := range map[string]any{
		"manifest.json": manifest, filepath.Join("service", "descriptor.json"): descriptor,
	} {
		raw, err := json.Marshal(value)
		if err != nil || os.WriteFile(filepath.Join(fixture.root, name), raw, 0600) != nil {
			t.Fatal("could not write the stopped cell fixture")
		}
	}
}

func hostBinding(t *testing.T, root string) servicebinding.Record {
	t.Helper()
	path := filepath.Join(root, "service", servicebinding.FileName)
	raw, err := os.ReadFile(path)
	record, ok := servicebinding.Decode(raw)
	if err != nil || !ok {
		t.Fatal("could not read fixture binding")
	}
	return record
}

func hostArchives(t *testing.T, set *trust.ComponentSet, image []byte) map[string]string {
	t.Helper()
	members := map[string][]string{
		"app":          {"app/witself"},
		"service_host": {"service_host/witself-service-host"},
		"server":       {"server/witself-server", "server/zz-other"},
		"worker":       {"worker/witself-worker"},
		"postgresql":   {"postgresql/bin/postgres", "postgresql/bin/initdb", "postgresql/bin/pg_ctl", "postgresql/bin/psql", "postgresql/bin/createdb", "postgresql/bin/pg_controldata"},
	}
	archives := make(map[string]string)
	for i := range set.Platforms[0].Components {
		component := &set.Platforms[0].Components[i]
		name := filepath.Join(t.TempDir(), component.Role+".zip")
		writeHostArchive(t, name, members[component.Role], image)
		var err error
		component.Archive, component.Inventory, err = trust.InspectArchive(t.Context(), name, "zip")
		if err != nil {
			t.Fatal("could not inspect the host fixture archive")
		}
		component.Ownership.PrivatePayloadPaths = make([]string, 0, len(component.Inventory))
		for _, entry := range component.Inventory {
			component.Ownership.PrivatePayloadPaths = append(component.Ownership.PrivatePayloadPaths, entry.Path)
		}
		archives[component.Role] = name
	}
	return archives
}

func writeHostArchive(t *testing.T, name string, members []string, image []byte) {
	t.Helper()
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("could not create the host fixture archive")
	}
	defer func() { _ = file.Close() }()
	archive := zip.NewWriter(file)
	for _, member := range members {
		header := &zip.FileHeader{Name: member, Method: zip.Store}
		body := fmt.Appendf(nil, "#!/bin/sh\nprintf '%s\\n'\nexit %d\n", strings.TrimSpace(stagedProgramOutput), stagedProgramCode)
		mode := fs.FileMode(0755)
		switch member {
		case "service_host/witself-service-host":
			body = image
		case "server/zz-other":
			mode = 0644
		}
		header.SetMode(mode)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			t.Fatal("could not create the host fixture member")
		}
		if _, err := writer.Write(body); err != nil {
			t.Fatal("could not write the host fixture member")
		}
	}
	if archive.Close() != nil {
		t.Fatal("could not finalize the host fixture archive")
	}
}

func hostTrustFile(t *testing.T, directory, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../internal/localcell/trust/testdata", directory, name))
	if err != nil {
		t.Fatal("could not read the host trust fixture")
	}
	return data
}

func hostFixtureKey(t *testing.T, label string) *rsa.PrivateKey {
	t.Helper()
	data := hostTrustFile(t, "keys", "TEST-ONLY-"+label+".private.pem")
	block, remainder := pem.Decode(data)
	if block == nil || len(remainder) != 0 || !strings.Contains(block.Type, "TEST-ONLY") {
		t.Fatal("could not read the host test signing fixture")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		t.Fatal("could not parse the host test signing fixture")
	}
	return key
}

type fixtureEntry struct {
	mode fs.FileMode
	sum  [sha256.Size]byte
	link string
}

func fixtureTree(t *testing.T, root string) map[string]fixtureEntry {
	t.Helper()
	tree := make(map[string]fixtureEntry)
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := fixtureEntry{mode: info.Mode()}
		switch {
		case info.Mode().IsRegular():
			file, err := os.Open(name)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			hash := sha256.New()
			if _, err := io.Copy(hash, file); err != nil {
				return err
			}
			copy(value.sum[:], hash.Sum(nil))
		case info.Mode()&os.ModeSymlink != 0:
			value.link, err = os.Readlink(name)
			if err != nil {
				return err
			}
		case !info.IsDir():
			return errors.New("unexpected fixture entry type")
		}
		tree[rel] = value
		return nil
	})
	if err != nil {
		t.Fatal("could not snapshot the private fixture tree")
	}
	return tree
}

func assertFixtureTree(t *testing.T, root string, before map[string]fixtureEntry) {
	t.Helper()
	if !maps.Equal(before, fixtureTree(t, root)) {
		t.Fatal("service host changed the private fixture tree")
	}
}

func assertNoHostRecords(t *testing.T, roots ...string) {
	t.Helper()
	for _, root := range roots {
		for _, role := range []string{"server", "worker"} {
			if _, err := os.Lstat(filepath.Join(root, "run", role+".json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused host invocation left a process record")
			}
		}
	}
}
