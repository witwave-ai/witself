package hostentry

import (
	"archive/zip"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

var fixturePrograms = []string{"postgres", "initdb", "pg_ctl", "psql", "createdb", "pg_controldata"}

func exampleGeneration() trust.Generation {
	executable := func(path string) trust.InventoryEntry {
		return trust.InventoryEntry{Path: path, Executable: true, Mode: "0755"}
	}
	postgres := make([]trust.InventoryEntry, 0, len(fixturePrograms)+1)
	for _, program := range fixturePrograms {
		postgres = append(postgres, executable("postgresql/bin/"+program))
	}
	postgres = append(postgres, trust.InventoryEntry{Path: "postgresql/lib/fixture", Mode: "0644"})
	return trust.Generation{
		Name: "stable-1-0123456789abcdef",
		Host: "service_host/service_host/witself-service-host",
		Components: []trust.GenerationComponent{
			{Directory: "app", Component: trust.Component{Role: "app", Inventory: []trust.InventoryEntry{executable("app/witself")}}},
			{Directory: "postgresql", Component: trust.Component{Role: "postgresql", Inventory: postgres}},
			{Directory: "server", Component: trust.Component{Role: "server", Inventory: []trust.InventoryEntry{executable("server/witself-server")}}},
			{Directory: "worker", Component: trust.Component{Role: "worker", Inventory: []trust.InventoryEntry{executable("worker/witself-worker")}}},
			{Directory: "service_host", Component: trust.Component{Role: "service_host", Inventory: []trust.InventoryEntry{executable("service_host/witself-service-host")}}},
		},
	}
}

func TestGenerationBinariesLayout(t *testing.T) {
	root, generation := stageMappingFixture(t, exampleGeneration())
	assertGenerationBinariesLayout(t, root, generation)
	if runtime.GOOS != "windows" {
		info, err := os.Lstat(filepath.Join(root, "payload", generation.Name, "generation.json"))
		if err != nil || !info.Mode().IsRegular() {
			t.Fatal("signed fixture generation metadata is not a regular file")
		}
	}
	t.Run("inert_mapping_fixture", func(t *testing.T) {
		example := exampleGeneration()
		root, generation := inertMappingFixture(t, example)
		assertGenerationBinariesLayout(t, root, generation)
		if generation.Name != example.Name {
			t.Fatal("inert fixture changed the example generation name")
		}
		dir := filepath.Join(root, "payload", example.Name)
		for _, component := range example.Components {
			for _, entry := range component.Component.Inventory {
				name := filepath.Join(dir, component.Directory, filepath.FromSlash(entry.Path))
				relative, err := filepath.Rel(dir, name)
				if err != nil || !filepath.IsLocal(relative) {
					t.Fatal("inert mapping member is outside its generation")
				}
				data, err := os.ReadFile(name)
				if err != nil || string(data) != inertMember(entry.Path) {
					t.Fatal("inert mapping member has the wrong bytes")
				}
			}
		}
	})
}

func assertGenerationBinariesLayout(t *testing.T, root string, generation trust.Generation) {
	t.Helper()
	layout, err := Map(root, generation)
	if err != nil {
		t.Fatal("staged generation mapping was refused")
	}
	generationDir := filepath.Join(root, "payload", generation.Name)
	expectedHost := filepath.Join(generationDir, "service_host", "service_host", "witself-service-host")
	expectedServer := filepath.Join(generationDir, "server", "server", "witself-server")
	expectedWorker := filepath.Join(generationDir, "worker", "worker", "witself-worker")
	expectedPostgres := filepath.Join(generationDir, "postgresql", "postgresql", "bin")
	if layout.Config.Root != root || !filepath.IsAbs(layout.Config.Root) {
		t.Fatal("configuration root disagrees with the canonical fixture root")
	}
	if layout.Host != expectedHost || !filepath.IsAbs(layout.Host) {
		t.Fatal("host path disagrees with the staged member")
	}
	if layout.Config.Binaries.Server != expectedServer || !filepath.IsAbs(layout.Config.Binaries.Server) {
		t.Fatal("server path disagrees with the staged member")
	}
	if layout.Config.Binaries.Worker != expectedWorker || !filepath.IsAbs(layout.Config.Binaries.Worker) {
		t.Fatal("worker path disagrees with the staged member")
	}
	if layout.Config.Binaries.PostgresDir != expectedPostgres || !filepath.IsAbs(layout.Config.Binaries.PostgresDir) {
		t.Fatal("PostgreSQL path disagrees with the staged bin directory")
	}
	for _, component := range generation.Components {
		for _, entry := range component.Component.Inventory {
			name := filepath.Join(generationDir, component.Directory, filepath.FromSlash(entry.Path))
			info, err := os.Lstat(name)
			if err != nil || !info.Mode().IsRegular() || uint64(info.Size()) != entry.Size {
				t.Fatal("staged inventory member is not a regular file of the declared size")
			}
			data, err := os.ReadFile(name)
			sum := sha256.Sum256(data)
			if err != nil || string(data) != inertMember(entry.Path) || hex.EncodeToString(sum[:]) != entry.SHA256 {
				t.Fatal("staged inventory member bytes do not match the declaration")
			}
		}
	}
}

func TestGenerationBinariesInvalid(t *testing.T) {
	root := mappingRoot(t, t.TempDir())
	refused := func(t *testing.T, supplied string, generation trust.Generation) {
		t.Helper()
		got, err := Map(supplied, generation)
		if err == nil || err.Error() != "localcell: invalid service host generation layout" {
			t.Fatal("invalid generation did not receive the fixed layout refusal")
		}
		if got.Host != "" || got.Config.Root != "" || got.Config.Binaries != (localcell.Binaries{}) ||
			got.Config.Jobs != nil || got.Config.Timeout != 0 || got.Config.MigrationWait != 0 || got.Config.JobRestartPolicy != "" {
			t.Fatal("invalid generation returned a partial layout")
		}
	}
	for _, program := range fixturePrograms {
		t.Run("missing_"+program, func(t *testing.T) {
			generation := exampleGeneration()
			component := mappingComponent(&generation, "postgresql")
			component.Inventory = slices.DeleteFunc(component.Inventory, func(entry trust.InventoryEntry) bool {
				return entry.Path == "postgresql/bin/"+program
			})
			refused(t, root, generation)
		})
	}
	for _, row := range []struct {
		name string
		role string
		edit func(*trust.Component)
	}{
		{"wrong_prefix", "postgresql", func(c *trust.Component) { c.Inventory[0].Path = "server/bin/postgres" }},
		{"absent_prefix", "server", func(c *trust.Component) { c.Inventory[0].Path = "witself-server" }},
		{"flattened_postgres_bin", "postgresql", func(c *trust.Component) { c.Inventory[0].Path = "postgresql/postgres" }},
		{"noncanonical_member", "postgresql", func(c *trust.Component) { c.Inventory[0].Path = "postgresql/bin/../bin/postgres" }},
		{"non_executable_postgres", "postgresql", markNonExecutable},
		{"non_executable_server", "server", markNonExecutable},
		{"non_executable_worker", "worker", markNonExecutable},
		{"non_executable_host", "service_host", markNonExecutable},
		{"missing_server_member", "server", func(c *trust.Component) { c.Inventory = nil }},
		{"server_named_worker", "server", func(c *trust.Component) { c.Inventory[0].Path = "server/witself-worker" }},
		{"worker_named_server", "worker", func(c *trust.Component) { c.Inventory[0].Path = "worker/witself-server" }},
		{"duplicate_member", "server", func(c *trust.Component) { c.Inventory = append(c.Inventory, c.Inventory[0]) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			generation := exampleGeneration()
			row.edit(mappingComponent(&generation, row.role))
			refused(t, root, generation)
		})
	}
	t.Run("relative_root", func(t *testing.T) {
		refused(t, "relative", exampleGeneration())
	})
	t.Run("unclean_root", func(t *testing.T) {
		refused(t, root+string(filepath.Separator)+".", exampleGeneration())
	})
	t.Run("malformed_generation", func(t *testing.T) {
		generation := exampleGeneration()
		generation.Name = "../" + generation.Name
		refused(t, root, generation)
	})
	t.Run("mismatched_host_member", func(t *testing.T) {
		generation := exampleGeneration()
		generation.Host = "service_host/witself-service-host"
		refused(t, root, generation)
	})
	t.Run("mismatched_component_directory", func(t *testing.T) {
		generation := exampleGeneration()
		generation.Components[2].Directory = "other"
		refused(t, root, generation)
	})
	t.Run("multiple_worker_components", func(t *testing.T) {
		generation := exampleGeneration()
		generation.Components = append(generation.Components, generation.Components[3])
		refused(t, root, generation)
	})
	for _, role := range []string{"server", "worker"} {
		t.Run("ambiguous_"+role, func(t *testing.T) {
			generation := exampleGeneration()
			component := mappingComponent(&generation, role)
			component.Inventory = append(component.Inventory, trust.InventoryEntry{
				Path: role + "/zz-other", Mode: "0755", Executable: true,
			})
			stagedRoot, staged := stageMappingFixture(t, generation)
			refused(t, stagedRoot, staged)
		})
	}
}

func TestGenerationBinariesInitAgreement(t *testing.T) {
	root := mappingRoot(t, t.TempDir())
	generation := exampleGeneration()
	got, err := Map(root, generation)
	if err != nil {
		t.Fatal("fixed generation shape was refused")
	}
	fixed := filepath.Join(root, "payload", "stable-1-0123456789abcdef")
	expectedHost := filepath.Join(fixed, "service_host", "service_host", "witself-service-host")
	derivedRoot, derivedGeneration, ok := ExecutableLayout(expectedHost)
	if !ok || derivedRoot != root || derivedGeneration != generation.Name || got.Host != expectedHost {
		t.Fatal("entry point and mapper disagree on the fixed host layout")
	}
	if HostExecutable(root, generation.Name) != expectedHost {
		t.Fatal("E1 the host's path below a generation is not the mapped member")
	}
	for _, row := range []struct{ role, mapped, name string }{
		{"server", got.Config.Binaries.Server, "witself-server"},
		{"worker", got.Config.Binaries.Worker, "witself-worker"},
	} {
		t.Run(row.role, func(t *testing.T) {
			want := filepath.Join(fixed, row.role, row.role, row.name)
			if row.mapped != want || ComponentBinary(derivedRoot, derivedGeneration, row.role) != want {
				t.Fatal("entry point and mapper disagree on the fixed component layout")
			}
		})
	}
}

func TestEntryPath(t *testing.T) {
	root := mappingRoot(t, t.TempDir())
	entry := EntryPath(root)
	if entry != filepath.Join(root, "witself-service-host") {
		t.Fatal("E2 the entry is not the fixed name in the root")
	}
	if _, _, ok := ExecutableLayout(entry); ok {
		t.Fatal("E2 the entry has the layout of a generation's member")
	}
}

// The form of a generation's name is held here and in the service record's
// package. The names are those that the trust package's test judges.
func TestGenerationNameForm(t *testing.T) {
	const digest = "0123456789abcdef"
	valid := 0
	names := []string{
		"stable-1-" + digest, "stable-9-" + digest, "stable-10-ffffffffffffffff", "stable-12345678901234567890-" + digest,
		"stable-0-" + digest, "stable-01-" + digest, "stable--" + digest, "stable-123456789012345678901-" + digest, "stable-1a-" + digest,
		"stable-1-" + digest[:15], "stable-1-" + digest + "0", "stable-1-" + digest[:15] + "g", "stable-1-0123456789ABCDEF", "stable-1", "stable-1-",
		"Stable-1-" + digest, "beta-1-" + digest, "-1-" + digest, "1-" + digest, "stable-1-" + digest + "\n", "\nstable-1-" + digest,
		"stable-1-" + digest + "-" + digest, "stable-1/" + digest, "stable-1-01234567/9abcdef", "..", "../stable-1-" + digest, "",
	}
	for _, name := range names {
		if servicebinding.ValidGeneration(name) != generationName.MatchString(name) {
			t.Errorf("E3 the two forms judge %q differently", name)
		}
		if generationName.MatchString(name) {
			valid++
		}
	}
	if len(names) != 27 || valid != 4 {
		t.Fatalf("E3 %d of %d names are valid, want 4 of 27", valid, len(names))
	}
}

func TestGenerationJobsEmpty(t *testing.T) {
	got, err := Map(mappingRoot(t, t.TempDir()), exampleGeneration())
	if err != nil || got.Config.Jobs == nil || len(got.Config.Jobs) != 0 ||
		got.Config.Timeout != 0 || got.Config.MigrationWait != 0 || got.Config.JobRestartPolicy != "" {
		t.Fatal("service configuration must use the fixed empty jobs list and existing runtime defaults")
	}
}

func markNonExecutable(c *trust.Component) {
	c.Inventory[0].Executable = false
	c.Inventory[0].Mode = "0644"
}

func mappingComponent(g *trust.Generation, role string) *trust.Component {
	for i := range g.Components {
		if g.Components[i].Component.Role == role {
			return &g.Components[i].Component
		}
	}
	panic("unknown fixture role")
}

func shortMappingTempDir(t *testing.T) string {
	t.Helper()
	parent, err := os.MkdirTemp("/tmp", "lche-")
	if err != nil {
		t.Fatal("could not create a short mapping fixture parent")
	}
	t.Cleanup(func() {
		if os.RemoveAll(parent) != nil {
			t.Error("could not remove the short mapping fixture parent")
		}
	})
	return parent
}

func mappingRoot(t *testing.T, parent string) string {
	t.Helper()
	root := filepath.Join(parent, "local cell")
	if os.Mkdir(root, 0700) != nil {
		t.Fatal("could not create private mapping fixture")
	}
	root, err := localcell.CanonicalRoot(root)
	if err != nil {
		t.Fatal("could not canonicalize mapping fixture")
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(name, 0700)
			}
			return nil
		})
	})
	return root
}

func inertMappingFixture(t *testing.T, example trust.Generation) (string, trust.Generation) {
	t.Helper()
	root := mappingRoot(t, t.TempDir())
	dir := filepath.Join(root, "payload", example.Name)
	example.Components = slices.Clone(example.Components)
	for i := range example.Components {
		component := &example.Components[i]
		component.Component.Inventory = slices.Clone(component.Component.Inventory)
		for j := range component.Component.Inventory {
			entry := &component.Component.Inventory[j]
			name := filepath.Join(dir, component.Directory, filepath.FromSlash(entry.Path))
			data := []byte(inertMember(entry.Path))
			if os.MkdirAll(filepath.Dir(name), 0700) != nil || os.WriteFile(name, data, 0600) != nil {
				t.Fatal("could not write the inert mapping member")
			}
			sum := sha256.Sum256(data)
			entry.Size = uint64(len(data))
			entry.SHA256 = hex.EncodeToString(sum[:])
		}
	}
	return root, example
}

func stageMappingFixture(t *testing.T, example trust.Generation) (string, trust.Generation) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return inertMappingFixture(t, example)
	}
	base := readTrustVector(t, "positive-built-dist.json")
	set, err := trust.ParseComponentSet(base)
	if err != nil {
		t.Fatal("could not parse the component-set template")
	}
	root := mappingRoot(t, shortMappingTempDir(t))
	if trust.CreateInstallation(t.Context(), root, "lc_abcdefghijklmnop") != nil {
		t.Fatal("could not create mapping installation")
	}
	archives := make(map[string]string)
	for i := range set.Platforms[0].Components {
		component := &set.Platforms[0].Components[i]
		name := filepath.Join(t.TempDir(), component.Role+".zip")
		writeMappingArchive(t, name, mappingComponent(&example, component.Role).Inventory)
		component.Archive, component.Inventory, err = trust.InspectArchive(t.Context(), name, "zip")
		if err != nil {
			t.Fatal("could not inspect fixture archive")
		}
		component.Ownership.PrivatePayloadPaths = make([]string, 0, len(component.Inventory))
		for _, entry := range component.Inventory {
			component.Ownership.PrivatePayloadPaths = append(component.Ownership.PrivatePayloadPaths, entry.Path)
		}
		archives[component.Role] = name
	}
	document, err := json.Marshal(set)
	if err != nil {
		t.Fatal("could not encode the component-set fixture")
	}
	parsed, err := trust.ParseComponentSet(document)
	if err != nil {
		t.Fatal("could not parse the role-prefixed component set")
	}
	envelope, err := trust.SignDocument(document, parsed.Kind, mappingKey(t, "release-1"))
	if err != nil {
		t.Fatal("could not sign the component-set fixture")
	}
	public, err := trust.PublicKeyFromRSA(&mappingKey(t, "root-a").PublicKey)
	if err != nil {
		t.Fatal("could not prepare the fixture trust root")
	}
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	state := trust.NewMemoryState()
	verifier := trust.NewVerifier(trust.Options{Roots: []trust.PublicKey{public}, State: state, Clock: clock, OS: "linux", Arch: "amd64"})
	if !verifier.VerifyDelegation(readTrustVector(t, "setup-delegation.json"), readTrustVector(t, "setup-delegation.json.sig.json")).Accepted {
		t.Fatal("fixture setup delegation was refused")
	}
	components := parsed.Platforms[0].Components
	if !verifier.AcceptSet(document, envelope, components).Accepted {
		t.Fatal("role-prefixed component set was refused")
	}
	g, err := trust.StageGeneration(t.Context(), verifier, state, trust.VerifiedSet{Document: document, Envelope: envelope}, components, archives, root)
	sum := sha256.Sum256(document)
	if err != nil || g.Name != "stable-1-"+hex.EncodeToString(sum[:8]) {
		t.Fatal("fixture did not stage under its document-derived generation name")
	}
	payload, receipt, err := trust.Activate(t.Context(), root, g.Name, clock)
	if err != nil || payload.Generation != g.Name || receipt.Generation != g.Name || len(payload.Args) != 0 ||
		payload.Host != filepath.Join(root, "payload", g.Name, "service_host", "service_host", "witself-service-host") {
		t.Fatal("fixture generation did not activate the declared host")
	}
	return root, g
}

func inertMember(path string) string {
	return "inert fixture member: " + path + "\n"
}

func writeMappingArchive(t *testing.T, name string, inventory []trust.InventoryEntry) {
	t.Helper()
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("could not create fixture archive")
	}
	defer func() { _ = file.Close() }()
	archive := zip.NewWriter(file)
	for _, entry := range inventory {
		header := &zip.FileHeader{Name: entry.Path, Method: zip.Store}
		mode := fs.FileMode(0644)
		if entry.Executable {
			mode = 0755
		}
		header.SetMode(mode)
		member, err := archive.CreateHeader(header)
		if err != nil {
			t.Fatal("could not create fixture archive member")
		}
		if _, err := member.Write([]byte(inertMember(entry.Path))); err != nil {
			t.Fatal("could not write fixture archive member")
		}
	}
	if archive.Close() != nil {
		t.Fatal("could not finalize fixture archive")
	}
}

func readTrustVector(t *testing.T, file string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "trust", "testdata", "vectors", file))
	if err != nil {
		t.Fatal("could not read the trust fixture")
	}
	return data
}

func mappingKey(t *testing.T, label string) *rsa.PrivateKey {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "trust", "testdata", "keys", "TEST-ONLY-"+label+".private.pem"))
	block, remainder := pem.Decode(data)
	if err != nil || block == nil || len(remainder) != 0 || !strings.Contains(block.Type, "TEST-ONLY") {
		t.Fatal("could not read the test signing fixture")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		t.Fatal("could not parse the test signing fixture")
	}
	return key
}
