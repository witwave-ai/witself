package pgstage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	selectorKey      = "WITSELF_TEST_PG16_NATIVE_ARTIFACTS"
	requireNativeKey = "WITSELF_TEST_REQUIRE_PG16_NATIVE"
	requireFloorKey  = "WITSELF_TEST_REQUIRE_PG16_FLOOR"
	phaseA           = "phase-a"
	phaseB           = "phase-b"
	artifactIndex    = "inputs.json"
	generation       = "stable-1-0123456789abcdef"
)

type artifactSelection struct {
	Phase        string               `json:"phase"`
	Inventory    string               `json:"inventory"`
	Aliases      string               `json:"aliases"`
	Build        string               `json:"build"`
	Members      string               `json:"members,omitempty"`
	Archive      *archiveSelection    `json:"archive,omitempty"`
	Relocation   *relocationSelection `json:"relocation,omitempty"`
	SchemaTarget uint64               `json:"schema_target"`
}

type archiveSelection struct {
	File   string `json:"file"`
	Size   uint64 `json:"size"`
	SHA256 string `json:"sha256"`
}

type relocationSelection struct {
	Prefixes    []string `json:"prefixes"`
	Generation  string   `json:"generation"`
	SelectedBin string   `json:"selected_bin"`
}

type aliasRecord struct {
	Aliases []materializedAlias `json:"aliases"`
}

type layoutControl struct {
	Exit       int    `json:"exit"`
	Diagnostic string `json:"diagnostic"`
	Line       int    `json:"line"`
}

type layoutRecord struct {
	Version            uint64                     `json:"version"`
	Values             map[string]json.RawMessage `json:"values"`
	Headers            map[string]string          `json:"headers"`
	Controls           map[string]layoutControl   `json:"controls"`
	CC                 string                     `json:"cc"`
	CFlags             []string                   `json:"cflags"`
	CPPFlags           []string                   `json:"cppflags"`
	Defines            []string                   `json:"defines"`
	PositiveExit       *int                       `json:"positive_exit"`
	RepeatExit         *int                       `json:"repeat_exit"`
	ConfigHeaderSHA256 string                     `json:"pg_config_h_sha256"`
	ProbeSHA256        string                     `json:"probe_sha256"`
	ConfiguredMacros   map[string]uint64          `json:"configured_macros"`
	Configure          string                     `json:"configure"`
}

var layoutV1 = [...]struct {
	macro, value, header string
	line                 int
}{
	{"PG_CONTROL_VERSION", "1300", "catalog/pg_control.h", 6},
	{"CATALOG_VERSION_NO", "202307071", "catalog/catversion.h", 7},
	{"BLCKSZ", "8192", "pg_config.h", 8},
	{"RELSEG_SIZE", "131072", "pg_config.h", 9},
	{"XLOG_BLCKSZ", "8192", "pg_config.h", 10},
	{"NAMEDATALEN", "64", "pg_config_manual.h", 11},
	{"INDEX_MAX_KEYS", "32", "pg_config_manual.h", 12},
	{"MAXIMUM_ALIGNOF", "8", "pg_config.h", 13},
	{"TOAST_MAX_CHUNK_SIZE", "1996", "access/heaptoast.h", 14},
	{"LOBLKSIZE", "2048", "storage/large_object.h", 15},
	{"FLOATFORMAT_VALUE", "1234567", "catalog/pg_control.h", 16},
	{"USE_FLOAT8_BYVAL", "true", "pg_config_manual.h", 19},
}

var layoutSizeOverride = regexp.MustCompile(`(?:^|[[:space:]'"])--with-(?:blocksize|segsize(?:-blocks)?|wal-blocksize)(?:[=[:space:]'"]|$)`)

type buildRecord struct {
	Builder         string            `json:"builder"`
	Glibc           string            `json:"glibc"`
	ISA             string            `json:"isa"`
	SourceName      string            `json:"source_name"`
	SourceSHA256    string            `json:"source_sha256"`
	SourceDateEpoch uint64            `json:"source_date_epoch"`
	CompilerVersion string            `json:"compiler_version"`
	ToolVersions    map[string]string `json:"tool_versions"`
	Packages        map[string]string `json:"packages"`
	WindowsLocator  string            `json:"windows_locator"`
	CurrentMinor    int               `json:"current_minor"`
	ICU             *bool             `json:"icu"`
	SystemLibPQ     string            `json:"system_libpq"`
	Layout          layoutRecord      `json:"layout"`
	Versions        map[string]string `json:"versions"`
	ImageDigest     string            `json:"image_digest,omitempty"`
	PackageSnapshot string            `json:"package_snapshot,omitempty"`
}

func validateLayout(l layoutRecord) error {
	if l.Version != layoutVersion || l.PositiveExit == nil || *l.PositiveExit != 0 ||
		l.RepeatExit == nil || *l.RepeatExit != 0 || !digestPattern.MatchString(l.ConfigHeaderSHA256) ||
		!digestPattern.MatchString(l.ProbeSHA256) || l.CC != "/usr/bin/gcc" ||
		l.CFlags == nil || l.CPPFlags == nil || l.Defines == nil || l.Configure == "" {
		return errors.New("incomplete layout probe evidence")
	}
	if layoutSizeOverride.MatchString(l.Configure) {
		return errors.New("layout configure size override")
	}
	for _, def := range layoutV1 {
		actual, found := l.Values[def.macro]
		if !found {
			return fmt.Errorf("missing layout value %s", def.macro)
		}
		if string(actual) != def.value {
			return fmt.Errorf("layout value mismatch %s", def.macro)
		}
		if l.Headers[def.macro] != def.header {
			return fmt.Errorf("layout header mismatch %s", def.macro)
		}
		control := l.Controls[def.macro]
		msg := `static assertion failed: "layout v1 ` + def.macro + `"`
		if def.macro == "USE_FLOAT8_BYVAL" {
			msg = `#error "layout v1 USE_FLOAT8_BYVAL"`
		}
		if control.Exit != 1 || control.Line != def.line || control.Diagnostic != msg {
			return fmt.Errorf("layout control missing or mismatched %s", def.macro)
		}
	}
	if len(l.Values) != len(layoutV1) || len(l.Headers) != len(layoutV1) || len(l.Controls) != len(layoutV1) {
		return errors.New("unexpected layout evidence fields")
	}
	for name, want := range map[string]uint64{"BLCKSZ": 8192, "RELSEG_SIZE": 131072, "XLOG_BLCKSZ": 8192, "MAXIMUM_ALIGNOF": 8, "SIZEOF_VOID_P": 8} {
		if l.ConfiguredMacros[name] != want {
			return errors.New("configured layout macros mismatch")
		}
	}
	return nil
}

func (b buildRecord) validate() error {
	if b.SourceSHA256 != sourceSHA256 || b.SourceName != sourceName ||
		b.SourceDateEpoch != 1794256078 || b.CompilerVersion == "" || len(b.ToolVersions) == 0 ||
		len(b.Packages) == 0 || b.ICU == nil || *b.ICU || len(b.Versions) != len(programs) {
		return errors.New("incomplete or mismatched build record")
	}
	version, err := sourceRelease(b.SourceName, b.WindowsLocator, b.ISA, b.CurrentMinor)
	if err != nil {
		return err
	}
	for _, program := range programs {
		if b.Versions[program] != version {
			return errors.New("program version mismatch")
		}
	}
	switch b.Builder {
	case "native":
		if b.Glibc != "2.39" || b.ImageDigest != "" || b.PackageSnapshot != "" || b.SystemLibPQ != "present" {
			return errors.New("native builder identity mismatch")
		}
	case "floor":
		if !floorBuilder(b, b.Glibc) || !slices.Contains([]string{"present", "absent"}, b.SystemLibPQ) {
			return errors.New("floor builder identity mismatch")
		}
	default:
		return errors.New("unknown builder identity")
	}
	return validateLayout(b.Layout)
}

func floorBuilder(b buildRecord, live string) bool {
	return b.Builder == "floor" && b.Glibc == "2.35" && live == "2.35" && b.ISA == "x86_64-linux-gnu" &&
		strings.HasPrefix(b.ImageDigest, "sha256:") && digestPattern.MatchString(strings.TrimPrefix(b.ImageDigest, "sha256:")) &&
		b.PackageSnapshot != "" && len(b.Packages) != 0
}

type nativeInputs struct {
	selection     artifactSelection
	build         buildRecord
	inventory     runtimeInventory
	aliases       []materializedAlias
	tree, archive string
}

func readRecord[T any](filename string) (T, error) {
	var out T
	before, err := os.Lstat(filename)
	if err != nil || !before.Mode().IsRegular() || before.Size() > 8<<20 {
		return out, errors.New("missing or invalid artifact record")
	}
	f, err := os.Open(filename)
	if err != nil {
		return out, errors.New("artifact record open failed")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return out, errors.New("artifact record identity mismatch")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 8<<20+1))
	if err != nil || int64(len(raw)) != before.Size() || trust.StrictProfile(raw) != nil {
		return out, errors.New("invalid artifact record encoding")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, errors.New("invalid artifact record fields")
	}
	return out, nil
}

func relativeArtifact(root, name string) (string, error) {
	if !trust.ValidPath(name) {
		return "", errors.New("invalid artifact relative path")
	}
	current := root
	for _, element := range strings.Split(name, "/") {
		current = filepath.Join(current, element)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("missing or linked artifact path")
		}
	}
	return current, nil
}

func readBuild(root, filename string) (buildRecord, error) {
	path, err := relativeArtifact(root, filename)
	if err != nil {
		return buildRecord{}, errors.New("missing build record")
	}
	return readRecord[buildRecord](path)
}

func loadNativeInputs(root, phase string) (nativeInputs, error) {
	var n nativeInputs
	info, err := os.Lstat(root)
	if err != nil || !filepath.IsAbs(root) || !info.IsDir() {
		return n, errors.New("missing native artifact directory")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || filepath.Clean(root) != resolved {
		return n, errors.New("linked native artifact directory")
	}
	n.selection, err = readRecord[artifactSelection](filepath.Join(root, artifactIndex))
	if err != nil {
		return n, errors.New("missing or invalid native artifact index")
	}
	s := n.selection
	if s.Phase != phase || phase == phaseA && (s.Archive != nil || s.Relocation != nil) ||
		phase == phaseB && s.Members != "" {
		return n, errors.New("native artifact phase mismatch")
	}
	if s.Inventory == "" || s.Aliases == "" || s.Build == "" ||
		phase == phaseA && s.Members == "" || phase == phaseB && (s.Archive == nil || s.Relocation == nil) {
		return n, errors.New("incomplete native artifact index")
	}
	if _, err := schemaFor(s.SchemaTarget); err != nil {
		return n, err
	}
	n.build, err = readBuild(root, s.Build)
	if err != nil {
		return n, err
	}
	if err := n.build.validate(); err != nil {
		return n, err
	}
	invPath, err := relativeArtifact(root, s.Inventory)
	if err != nil {
		return n, err
	}
	n.inventory, err = readRecord[runtimeInventory](invPath)
	if err != nil {
		return n, err
	}
	aliasPath, err := relativeArtifact(root, s.Aliases)
	if err != nil {
		return n, err
	}
	aliasIdentity, err := os.Lstat(aliasPath)
	if err != nil || !aliasIdentity.Mode().IsRegular() {
		return n, errors.New("missing or invalid artifact record")
	}
	record, err := readRecord[aliasRecord](aliasPath)
	if err != nil {
		return n, err
	}
	n.aliases = record.Aliases
	if err := validateInventory(n.inventory, n.aliases); err != nil {
		return n, err
	}
	for i, member := range n.inventory.ordered() {
		if n.inventory.Members[i] != member {
			return n, errors.New("native inventory order mismatch")
		}
	}
	projectionPath, err := relativeArtifact(root, "source-aliases.json")
	if err != nil {
		return n, err
	}
	projectionIdentity, err := os.Lstat(projectionPath)
	if err != nil || !projectionIdentity.Mode().IsRegular() || os.SameFile(aliasIdentity, projectionIdentity) {
		return n, errors.New("source alias record must be a separate regular file")
	}
	projection, err := readRecord[aliasRecord](projectionPath)
	if err != nil {
		return n, err
	}
	aliasAfter, aliasErr := os.Lstat(aliasPath)
	projectionAfter, projectionErr := os.Lstat(projectionPath)
	if aliasErr != nil || projectionErr != nil || !os.SameFile(aliasIdentity, aliasAfter) || !os.SameFile(projectionIdentity, projectionAfter) {
		return n, errors.New("artifact record identity mismatch")
	}
	if err := checkAliasAgreement(projection.Aliases, n.aliases); err != nil {
		return n, err
	}
	if phase == phaseA {
		n.tree, err = relativeArtifact(root, s.Members)
		if err != nil {
			return n, err
		}
		if err := checkNativeInventorySize(n.inventory.Bytes); err != nil {
			return n, err
		}
		return n, recheckMappedTree(n.tree, n.inventory)
	}
	if err := checkRelocationSelection(root, *s.Relocation); err != nil {
		return n, err
	}
	a := s.Archive
	if filepath.Base(a.File) != archiveName || !digestPattern.MatchString(a.SHA256) || a.Size == 0 || a.Size > trust.MaxArchiveBytes {
		return n, errors.New("archive admission mismatch")
	}
	n.archive, err = relativeArtifact(root, a.File)
	if err != nil {
		return n, err
	}
	x, err := os.Lstat(n.archive)
	if err != nil || !x.Mode().IsRegular() || uint64(x.Size()) != a.Size {
		return n, errors.New("archive size or type mismatch")
	}
	return n, nil
}

func checkRelocationSelection(root string, r relocationSelection) error {
	if len(r.Prefixes) != 2 || r.Generation != generation || !strings.Contains(r.Prefixes[1], " ") {
		return errors.New("relocation selection mismatch")
	}
	inside := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	work := filepath.Dir(filepath.Dir(root))
	for _, p := range r.Prefixes {
		resolved, err := filepath.EvalSymlinks(p)
		info, statErr := os.Lstat(p)
		if !filepath.IsAbs(p) || p != filepath.Clean(p) || !inside(work, p) || err != nil || resolved != p ||
			statErr != nil || !info.IsDir() {
			return errors.New("relocation prefix mismatch")
		}
	}
	first, second := r.Prefixes[0], r.Prefixes[1]
	if first == second || inside(first, second) || inside(second, first) || inside(first, root) || inside(second, root) {
		return errors.New("nested relocation prefixes")
	}
	return nil
}

var glibcBanner = regexp.MustCompile(`^glibc ([0-9]+\.[0-9]+)\n$`)
