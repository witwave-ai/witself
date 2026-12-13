package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type censusTargets uint8

const (
	censusLinuxAMD64 censusTargets = 1 << iota
	censusLinuxARM64
	censusDarwinAMD64
	censusDarwinARM64

	censusAll   = censusLinuxAMD64 | censusLinuxARM64 | censusDarwinAMD64 | censusDarwinARM64
	censusAMD64 = censusLinuxAMD64 | censusDarwinAMD64
	censusARM64 = censusLinuxARM64 | censusDarwinARM64
)

type censusBasis uint8

const (
	censusEvaluated censusBasis = 1 << iota
	censusEmbedded
	censusBlankImporter
	censusBlankTarget
)

type censusEffect uint16

const (
	censusLocal censusEffect = 1 << iota
	censusRegister
	censusEnvironment
	censusObserve
	censusDeferred
	censusCompiler
	censusImport

	censusEvaluatedEffects = censusLocal | censusRegister | censusEnvironment | censusObserve | censusDeferred
)

type censusSourceReview struct {
	basis                censusBasis
	effect               censusEffect
	reference, rationale string
}

type censusReviewedPackage struct {
	path    string
	targets censusTargets
	sources []censusSourceReview
}

func censusComputed(path, reference, rationale string) censusReviewedPackage {
	return censusReviewedPackage{path, censusAll, []censusSourceReview{{censusEvaluated, censusLocal, reference, rationale}}}
}

type censusRegistrarReview struct {
	path                         string
	targets                      censusTargets
	phase, reference, table, use string
	seals                        [4]string
}

func censusSameSeal(value string) [4]string {
	return [4]string{value, value, value, value}
}

const (
	censusDistributionScope = "<Go distribution>"
	censusModuleScope       = "<module graph>"
)

type censusSealedSites struct {
	scope, kind, digest string
}

type censusTargetReview struct {
	name  string
	flag  censusTargets
	seals []censusSealedSites
}

type censusExpectation struct {
	minor, startup string
	targets        []censusTargetReview
	packages       []censusReviewedPackage
	registrars     []censusRegistrarReview
}

type censusFinding struct{ target, pkg, invariant string }

func (f censusFinding) Error() string {
	return fmt.Sprintf("target=%s package=%s invariant=%s", f.target, f.pkg, f.invariant)
}

func (review censusExpectation) targetSet(declared []string) error {
	covered, flags := make(map[string]bool), censusTargets(0)
	for _, target := range review.targets {
		if target.name == "" || covered[target.name] || target.flag == 0 ||
			target.flag&(target.flag-1) != 0 || flags&target.flag != 0 || target.flag & ^censusAll != 0 {
			return censusFinding{target.name, censusDistributionScope, "ambiguous_target"}
		}
		covered[target.name] = true
		flags |= target.flag
	}
	seen := make(map[string]bool)
	for _, target := range declared {
		if !covered[target] {
			return censusFinding{"<undeclared>", censusDistributionScope, "unsupported_target"}
		}
		if seen[target] {
			return censusFinding{target, censusDistributionScope, "duplicate_target"}
		}
		seen[target] = true
	}
	for _, target := range review.targets {
		if !seen[target.name] {
			return censusFinding{target.name, censusDistributionScope, "missing_target"}
		}
	}
	return nil
}

type censusCheckedSite struct {
	censusSite
	value string
}

// The seal covers logical sites, with each field framed by its byte length.
// The caller checks target identity before projecting its target-specific graph.
// Runtime enters the projection through its package membership alone.
func censusSeal(sites []censusCheckedSite, kind string) string {
	sum := sha256.New()
	for _, site := range sites {
		if kind != "" && site.Kind != kind {
			continue
		}
		for _, field := range [...]string{site.Package, site.File, site.Kind, strconv.Itoa(site.Index), site.value} {
			fmt.Fprintf(sum, "%d:%s", len(field), field)
		}
	}
	return hex.EncodeToString(sum.Sum(nil)[:12])
}

func censusProjection(graph censusGraph, target string) ([]censusCheckedSite, error) {
	sites := make([]censusCheckedSite, 0, len(graph.Rows))
	for site, value := range graph.Rows {
		if site.Target != target {
			return nil, censusFinding{target, censusDistributionScope, "site_target"}
		}
		if site.Package != "runtime" || site.Kind == "package" {
			sites = append(sites, censusCheckedSite{site, value})
		}
	}
	slices.SortFunc(sites, func(a, b censusCheckedSite) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.File, b.File),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Index, b.Index))
	})
	return sites, nil
}

func censusCheckedSources(target string, row censusReviewedPackage) (censusBasis, error) {
	var sources censusBasis
	for _, source := range row.sources {
		var allowed censusEffect
		switch source.basis {
		case censusEvaluated:
			allowed = censusEvaluatedEffects
		case censusEmbedded:
			allowed = censusCompiler
		case censusBlankImporter, censusBlankTarget:
			allowed = censusImport
		}
		switch {
		case source.effect == 0 || source.reference == "" || source.rationale == "":
			return 0, censusFinding{target, row.path, "missing_class_evidence"}
		case source.effect & ^allowed != 0:
			return 0, censusFinding{target, row.path, "unsupported_class"}
		case sources&source.basis != 0:
			return 0, censusFinding{target, row.path, "duplicate_class_source"}
		}
		sources |= source.basis
	}
	if sources == 0 {
		return 0, censusFinding{target, row.path, "missing_class_evidence"}
	}
	return sources, nil
}

func (review censusExpectation) check(target string, graph censusGraph) error {
	index := slices.IndexFunc(review.targets, func(row censusTargetReview) bool { return row.name == target })
	if index < 0 {
		return censusFinding{"<undeclared>", censusDistributionScope, "unsupported_target"}
	}
	selected := review.targets[index]
	if graph.Minor != review.minor || review.minor == "" || review.startup == "" {
		return censusFinding{target, censusDistributionScope, "tool_minor"}
	}
	sites, err := censusProjection(graph, target)
	if err != nil {
		return err
	}

	groups := make(map[string][]censusCheckedSite)
	modules := make(map[string]bool)
	observed := make(map[string]censusBasis)
	for _, site := range sites {
		groups[site.Package] = append(groups[site.Package], site)
		switch site.Kind {
		case "module":
			modules[site.Package] = true
		case "var", "init":
			observed[site.Package] |= censusEvaluated
		case "embed":
			observed[site.Package] |= censusEmbedded
		case "blank":
			observed[site.Package] |= censusBlankImporter
			observed[site.value] |= censusBlankTarget
		}
	}
	for _, site := range sites {
		scope := censusDistributionScope
		if modules[site.Package] {
			scope = censusModuleScope
		}
		groups[scope] = append(groups[scope], site)
	}

	approved := make(map[string]bool)
	for _, row := range review.packages {
		if approved[row.path] {
			return censusFinding{target, row.path, "duplicate_row"}
		}
		approved[row.path] = true
		basis, err := censusCheckedSources(target, row)
		if err != nil {
			return err
		}
		if row.targets == 0 || row.targets & ^censusAll != 0 {
			return censusFinding{target, row.path, "unsupported_target"}
		}
		if row.targets&selected.flag == 0 {
			if modules[row.path] && observed[row.path] != 0 {
				return censusFinding{target, row.path, "wrong_target"}
			}
			continue
		}
		switch {
		case len(groups[row.path]) == 0:
			return censusFinding{target, row.path, "missing_package"}
		case !modules[row.path]:
			return censusFinding{target, row.path, "changed_module"}
		case observed[row.path] == 0:
			return censusFinding{target, row.path, "stale_row"}
		case observed[row.path] != basis:
			return censusFinding{target, row.path, "unclassified_source"}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(modules)) {
		if observed[path] != 0 && !approved[path] {
			label := censusModuleScope
			if slices.ContainsFunc(selected.seals, func(proof censusSealedSites) bool { return proof.scope == path }) {
				label = path
			}
			return censusFinding{target, label, "missing_row"}
		}
	}

	registrars := make(map[string]censusTargets)
	for _, row := range review.registrars {
		if row.targets == 0 || row.targets & ^censusAll != 0 || registrars[row.path]&row.targets != 0 ||
			row.phase != "init" && row.phase != "var" || row.reference == "" || row.table == "" || row.use == "" {
			return censusFinding{target, row.path, "unsupported_registrar"}
		}
		registrars[row.path] |= row.targets
		if row.targets&selected.flag == 0 {
			continue
		}
		if modules[row.path] || !slices.ContainsFunc(groups[row.path], func(site censusCheckedSite) bool { return site.Kind == row.phase }) {
			return censusFinding{target, row.path, "registrar_missing"}
		}
		ordinal := slices.Index([]censusTargets{censusLinuxAMD64, censusLinuxARM64, censusDarwinAMD64, censusDarwinARM64}, selected.flag)
		if censusSeal(groups[row.path], row.phase) != row.seals[ordinal] {
			return censusFinding{target, row.path, "registrar_changed"}
		}
	}
	for _, proof := range selected.seals {
		if censusSeal(groups[proof.scope], proof.kind) != proof.digest {
			invariant := proof.kind
			if invariant == "" {
				invariant = "normalized_sites"
			}
			return censusFinding{target, proof.scope, invariant}
		}
	}
	return nil
}

// Repository and dependency classifications refer to what can execute during
// initialization. A deferred class identifies a callable value or hook here
// whose body needs an explicit invocation. Blank sites have reviews at both ends
// when both packages belong to modules. The distribution seal covers its ends.
var censusPackageReviews = []censusReviewedPackage{
	censusComputed("github.com/fyne-io/oksvg", "path_cursor.go:47, path_style.go:33, utils.go:20", "Builds path and style defaults and an error sentinel."),
	censusComputed("github.com/jackc/pgpassfile", "pgpass.go:54", "Compiles the line matcher. The password-file reader is a later call."),
	{"github.com/jackc/pgx/v5", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal, "conn.go:108, large_objects.go:14, tx.go:58", "Creates error values and the transaction SQL cache through renderBeginSQL."},
		{censusBlankImporter, censusImport, "doc.go:238", "Includes pgconn for documentation links and its package initialization."},
	}},
	censusComputed("github.com/jackc/pgx/v5/internal/iobufpool", "iobufpool.go:16", "Constructs size classes and supplies allocation functions to the pools."),
	censusComputed("github.com/jackc/pgx/v5/internal/pgio", "read.go:12", "Creates short-input error sentinels."),
	censusComputed("github.com/jackc/pgx/v5/internal/sanitize", "sanitize.go:34", "Sets parser sentinels and a local pool."),
	{"github.com/jackc/pgx/v5/pgconn", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "config.go:132, defaults.go:15, errors.go:109, require_auth.go:22, saslprep_unassigned.go:12", "Creates matching and default data. Environment, file and network operations in configuration and connection functions run later."},
		{censusBlankTarget, censusImport, "pgx/v5/doc.go:238", "Receives the documentation import. Its ordinary imports share the same initialization."},
	}},
	{"github.com/jackc/pgx/v5/pgtype", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "convert.go:91, datetime_text.go:40, numeric.go:39, pgtype.go:536, pgtype_default.go:16", "Populates kindTypes via reflect.TypeFor, builds replacers and number and date values. Default codec map construction runs through the later once path."},
	}},
	censusComputed("github.com/jackc/pgx/v5/pgxpool", "pool.go:19", "Sets integer and duration defaults. Connection creation is a later pool operation."),
	{"github.com/jackc/pgx/v5/stdlib", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusRegister, "sql.go:108, sql_go1.27.go:18", "Creates the driver configuration map and registers driver names via sql.Register. The migration code later uses database/sql driver lookup."},
		{censusBlankTarget, censusImport, "witself/internal/store/migrate.go:13", "The migration import selects the driver registration."},
	}},
	{"github.com/jackc/puddle/v2", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusObserve, "nanotime.go:16, pool.go:24", "Samples time.Now as a duration baseline and creates error sentinels."},
	}},
	{"github.com/pressly/goose/v3", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "dialect.go:34, globals.go:10, create.go:19, goose.go:22, osfs.go:24", "NewStore selects the legacy query implementation. Regex and template parsing and migration maps are local. The default filesystem and logger are called later."},
	}},
	censusComputed("github.com/pressly/goose/v3/database", "dialects.go:85, sql_extended.go:20, store.go:12", "Creates dialect mappings, type checks and errors. SQL methods execute on later calls."),
	censusComputed("github.com/pressly/goose/v3/internal/controller", "store.go:15", "Checks the store interface and represents the later controller."),
	censusComputed("github.com/pressly/goose/v3/internal/dialects", "postgres.go:17 and dialect interface assertions", "Initializes interface checks. The dialect constructors supply query objects to NewStore."),
	censusComputed("github.com/pressly/goose/v3/internal/legacystore", "legacystore.go:51,98", "Checks the implementation and builds an in-memory query wrapper when called by the parent initializer."),
	censusComputed("github.com/pressly/goose/v3/internal/sqlparser", "parser.go:86", "Sets parser error and annotation data."),
	{"github.com/pressly/goose/v3/lock", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "locker.go:12, postgres.go:107, session_locker_options.go:92", "Creates errors and stores option callbacks. The lock actions run when called."},
	}},
	censusComputed("github.com/pressly/goose/v3/lock/internal/store", "mysql.go:24, postgres.go:24", "Checks the private lock-store interface. Query methods run later."),
	{"github.com/sethvargo/go-retry", censusAll, []censusSourceReview{
		{censusEvaluated, censusDeferred, "backoff.go:16", "Converts a callback into the no-retry backoff value. The callback runs on use."},
	}},
	censusComputed("github.com/srwiley/rasterx", "matrix.go:82, scan.go:54, stroke.go:129", "Sets matrix, cap, join and stroking defaults."),
	{"github.com/witwave-ai/witself", censusAll, []censusSourceReview{
		{censusEmbedded, censusCompiler, "plans.go:16", "The compiler supplies plan data for later consumers."},
		{censusBlankImporter, censusImport, "plans.go:10", "The embed import enables the compiler directive."},
	}},
	censusComputed("github.com/witwave-ai/witself/cmd/witself-server", "agent_email_artifact_helper.go:26", "Creates an error sentinel. The selected restricted probe has callable functions and no startup wiring."),
	censusComputed("github.com/witwave-ai/witself/internal/activity", "catalog.go:17,46", "Catalog makes an independent map of activity descriptors."),
	censusComputed("github.com/witwave-ai/witself/internal/agentemail", "address.go:19, mime.go:100, relay.go:40", "Builds parsing state and error sentinels. Relay execution has a later entry point."),
	censusComputed("github.com/witwave-ai/witself/internal/avatar", "domain.go:36, placeholder.go:21, stylepack.go:32, svg.go:25", "Sets profile and placeholder data, error sentinels and compiled SVG matchers."),
	censusComputed("github.com/witwave-ai/witself/internal/client", "client.go:24, account_console.go:39, planverbs.go:20", "Prepares endpoint and error metadata and compiled matchers. Requests run from the client methods."),
	censusComputed("github.com/witwave-ai/witself/internal/export", "import.go:27, upgrade.go:32", "Creates format errors and upgrade descriptors."),
	censusComputed("github.com/witwave-ai/witself/internal/id", "id.go:13", "Derives a base32 encoding with WithPadding."),
	censusComputed("github.com/witwave-ai/witself/internal/jsonstrict", "jsonstrict.go:13", "Sets a decoder error sentinel."),
	{"github.com/witwave-ai/witself/internal/localcell", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "fixed_cause.go:10, files.go:20, drill_config_publish.go:16, drill_copy.go:19, service.go:70", "Constructs fixed error and matching data. Selected drill hooks store write and close function values for later fixtures and operations."},
	}},
	censusComputed("github.com/witwave-ai/witself/internal/placement", "policy.go:26", "Sets placement sentinels and policy data."),
	censusComputed("github.com/witwave-ai/witself/internal/plans", "plans.go:289", "Sets plan rule inventories."),
	censusComputed("github.com/witwave-ai/witself/internal/runtimeconfig", "config.go:41, shutdown.go:15, spool_unix.go:13, sync_status.go:20", "Sets configuration errors and status metadata. Runtime environment and spool operations are explicit calls."),
	censusComputed("github.com/witwave-ai/witself/internal/sealed", "errors.go:11", "Creates sealed-service error sentinels."),
	censusComputed("github.com/witwave-ai/witself/internal/server", "server.go:1333, agent_email.go:54, metrics.go:164, transcript_redaction.go:16", "Constructs configuration errors and compiled filters. Route and metric operations execute from server construction or handling."),
	censusComputed("github.com/witwave-ai/witself/internal/signuplegal", "protocol.go:30", "Compiles signup matchers and supplies protocol defaults."),
	{"github.com/witwave-ai/witself/internal/store", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal, "events.go:227, support.go:128,705, sync_archive_tables.go:28,39,63,73,130, sync_writer_inventory.go:16", "Builds error, event and transition collections, validates simple patterns and builds table metadata. SQL work runs in later methods."},
		{censusEmbedded, censusCompiler, "migrate.go:18, sync_migrate.go:19, sync_proof.go:17", "Migration and proof inputs are compiler-filled. Later migration and verification code can consume them."},
		{censusBlankImporter, censusImport, "migrate.go:13, sync_proof.go:6", "Selects pgx driver registration and enables embedding."},
	}},
	censusComputed("github.com/witwave-ai/witself/internal/version", "version.go:7", "Sets version strings later eligible for linker stamping."),
	{"github.com/witwave-ai/witself/regions", censusAll, []censusSourceReview{
		{censusEmbedded, censusCompiler, "catalog.go:13", "The compiler supplies catalog data. The catalog loader is callable later."},
	}},
	censusComputed("go.uber.org/multierr", "error.go:155", "Initializes interface checks and error formatting state."),
	{"golang.org/x/crypto/argon2", censusAMD64, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "blamka_amd64.go:11, blamka_amd64.s", "Copies the x/sys/cpu SSE capability. The block mixing assembly runs on later hashing calls."},
	}},
	{"golang.org/x/crypto/blake2b", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusRegister | censusDeferred, "register.go:12, blake2b.go:45, blake2bAVX2_amd64.go:11", "Registers constructor closures in crypto hashes. On AMD64 it copies CPU capabilities. Constructor and compression calls run later."},
	}},
	censusComputed("golang.org/x/image/colornames", "table.go:8", "Initializes the named-color values and lookup collections."),
	{"golang.org/x/image/vector", censusAMD64, []censusSourceReview{
		{censusEvaluated, censusLocal | censusObserve | censusDeferred, "acc_amd64.go:9,11, acc_amd64.s", "Queries CPUID through haveSSE4_1 and stores the feature bit. Accumulation assembly is called by later drawing."},
	}},
	censusComputed("golang.org/x/net/html", "const.go:10, entity.go:16, foreign.go:70, parse.go:68", "Sets HTML parser error, tag and character data."),
	censusComputed("golang.org/x/net/html/atom", "table.go:383", "Initializes the generated atom index."),
	censusComputed("golang.org/x/net/html/charset", "charset.go:250", "Sets lookup and parser tables for later charset detection."),
	{"golang.org/x/sys/cpu", censusAMD64, []censusSourceReview{
		{censusEvaluated, censusLocal | censusEnvironment | censusObserve | censusDeferred, "cpu.go:265,289, cpu_x86.go:70, cpu_gc_x86.s, asm_darwin_x86_gc.s, runtime_auxv_go121.go:16", "Reads processor and OS feature data and controlled runtime options. Bad options can emit a diagnostic. The auxv hook stores a function for later use."},
		{censusBlankImporter, censusImport, "runtime_auxv_go121.go:10", "Imports the compiler builtin needed by the auxv link binding."},
	}},
	{"golang.org/x/sys/unix", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "syscall_unix.go:18, syscall_linux.go:970, fcntl.go:13, mmap_nomremap.go:9, mremap.go:16", "Builds errno values and syscall and mapper state. Mapped operations and the assembler trampolines execute on later calls."},
		{censusBlankImporter, censusImport, "syscall_darwin_libSystem.go:9, vgetrandom_linux.go:9", "Uses compiler-builtin imports for platform-specific linkage."},
	}},
	censusComputed("golang.org/x/text/cases", "map.go:40,59, trieval.go:176", "Sets Unicode case matchers and tries through language coverage and inheritance construction."),
	censusComputed("golang.org/x/text/encoding", "encoding.go:132", "Supplies transformer values and error sentinels."),
	censusComputed("golang.org/x/text/encoding/charmap", "charmap.go:24, tables.go:11", "Constructs generated character maps and encodings."),
	censusComputed("golang.org/x/text/encoding/htmlindex", "htmlindex.go:35, map.go:19, tables.go:51", "Creates the encoding index and constructs the UTF-16 option values."),
	censusComputed("golang.org/x/text/encoding/internal", "internal.go:23", "Creates encoding fallback and error values."),
	censusComputed("golang.org/x/text/encoding/japanese", "eucjp.go:17,220, tables.go:8", "Creates codec data and checks generated table bounds."),
	censusComputed("golang.org/x/text/encoding/korean", "euckr.go:17,172, tables.go:8", "Creates codec data and checks generated table bounds."),
	censusComputed("golang.org/x/text/encoding/simplifiedchinese", "gbk.go:18,268, tables.go:7", "Creates codec data and checks generated table bounds."),
	censusComputed("golang.org/x/text/encoding/traditionalchinese", "big5.go:17,194, tables.go:8", "Creates codec data and checks generated table bounds."),
	censusComputed("golang.org/x/text/encoding/unicode", "unicode.go:30, override.go:48", "Constructs Unicode encodings and replacement transformers."),
	censusComputed("golang.org/x/text/internal/language", "language.go:329, lookup.go:362, tables.go:261", "Sets parser errors and language tag data."),
	censusComputed("golang.org/x/text/internal/language/compact", "compact.go:55, tags.go:8", "Parses language tags and fills the compact index."),
	censusComputed("golang.org/x/text/internal/utf8internal", "utf8internal.go:47", "Supplies UTF-8 decoding data."),
	censusComputed("golang.org/x/text/language", "language.go:219, match.go:715, tags.go:62", "Builds and canonicalizes language tags and match data."),
	censusComputed("golang.org/x/text/secure/bidirule", "bidirule.go:47", "Sets bidirectional rule data."),
	{"golang.org/x/text/secure/precis", censusAll, []censusSourceReview{
		{censusEvaluated, censusLocal | censusDeferred, "context.go:39, options.go:52, profiles.go:17", "Builds property data and Unicode profile options. Transformation callbacks are applied to later inputs."},
	}},
	censusComputed("golang.org/x/text/transform", "transform.go:21", "Creates transformer values and error sentinels."),
	censusComputed("golang.org/x/text/unicode/bidi", "prop.go:15, tables17.0.0.go:12", "Constructs the generated bidi trie."),
	censusComputed("golang.org/x/text/unicode/norm", "forminfo.go:64, tables17.0.0.go:20, trie.go:17", "Constructs generated normalization tries and metadata."),
	censusComputed("golang.org/x/text/width", "width.go:70, tables17.0.0.go:197", "Constructs generated character width metadata."),
}

var censusRegistrarReviews = []censusRegistrarReview{
	{"archive/tar", censusAll, "init", "stat_unix.go:18", "sysStat hook", "FileInfoHeader can select the platform metadata adapter when making an archive header.", censusSameSeal("9a83f5fa0d61423d28a95658")},
	{"crypto/internal/fips140/aes", censusAll, "init", "aes_asm.go:27 via impl.Register", "crypto implementation registry", "Records available AES implementations and capabilities used by the AES implementation paths.", censusSameSeal("b01195be0ebbf9b5aecbd7e0")},
	{"crypto/internal/fips140/aes/gcm", censusAll, "init", "gcm_asm.go:37 via impl.Register", "crypto implementation registry", "Records target GCM capabilities for AEAD used by TLS and sealed data paths.", censusSameSeal("8996d4ff1e62c44ab8094d1b")},
	{"crypto/internal/fips140/bigmod", censusAll, "init", "nat_asm.go:24 via impl.Register", "crypto implementation registry", "Records target modular-arithmetic implementations used in public key operations.", censusSameSeal("bec512acccda0b245f9d18d1")},
	{"crypto/internal/fips140/sha256", censusAll, "init", "sha256block_amd64.go:17 or sha256block_arm64.go:16 via impl.Register", "crypto implementation registry", "Records acceleration for SHA-256 used by TLS, HMAC and digest paths.", [4]string{"90a32658a6ea42f68e65db06", "6f5340c3ab787eefeb57a72c", "90a32658a6ea42f68e65db06", "6f5340c3ab787eefeb57a72c"}},
	{"crypto/internal/fips140/sha3", censusARM64, "init", "sha3_arm64.go:20 via impl.Register", "crypto implementation registry", "Records the ARM64 acceleration capability in the selected crypto implementation registry.", [4]string{"", "492a8ccd71cb7b3b4b5b6246", "", "492a8ccd71cb7b3b4b5b6246"}},
	{"crypto/internal/fips140/sha512", censusAll, "init", "sha512block_amd64.go:16 or sha512block_arm64.go:16 via impl.Register", "crypto implementation registry", "Records acceleration for SHA-512 family hashes used in public key and digest paths.", [4]string{"773bda4eedb42844b629707b", "55cdf9946d5614f3441d5d5d", "773bda4eedb42844b629707b", "55cdf9946d5614f3441d5d5d"}},
	{"crypto/md5", censusAll, "init", "md5.go:21 via crypto.RegisterHash", "crypto hash constructors", "Supplies a compatibility entry in the hash table used by crypto.Hash.New and Available.", censusSameSeal("3b86bccdf05b9bf271184955")},
	{"crypto/sha1", censusAll, "init", "sha1.go:20 via crypto.RegisterHash and architecture sha1block init", "crypto hash constructors and implementation registry", "Supplies the SHA-1 constructor and records target hash acceleration.", [4]string{"1147e91a098099317ae0b243", "a105563c18d1ce23c598c408", "1147e91a098099317ae0b243", "a105563c18d1ce23c598c408"}},
	{"crypto/sha256", censusAll, "init", "sha256.go:16 via crypto.RegisterHash", "crypto hash constructors", "Populates SHA-224 and SHA-256 for crypto.Hash lookup in signing, X.509 and TLS.", censusSameSeal("0f7069686a727b71b7f4fd9a")},
	{"crypto/sha3", censusAll, "init", "sha3.go:16 via crypto.RegisterHash", "crypto hash constructors", "Supplies SHA-3 family entries in the same hash table.", censusSameSeal("c5fef1a60cc72fb8854c0456")},
	{"crypto/sha512", censusAll, "init", "sha512.go:20 via crypto.RegisterHash", "crypto hash constructors", "Supplies SHA-384 and SHA-512 variants for crypto.Hash lookup in X.509 and TLS.", censusSameSeal("6178034a2c7cf573916d8008")},
	{"database/sql", censusAll, "var", "sql.go:49", "SQL driver registry", "Allocates the registry before pgx sql.Register. The migration functions later use sql.Open.", censusSameSeal("92ad6d2934264b7622bc0bdd")},
	{"encoding/json", censusAll, "init", "v2_inject.go:22", "JSON compatibility hooks", "Supplies number and error adapters for the JSON serialization paths.", censusSameSeal("19d82ce3944453b306090475")},
	{"encoding/json/v2", censusAll, "init", "options.go:274", "JSON option callbacks", "Supplies compatibility option callbacks to common JSON option processing.", censusSameSeal("083f19b8e41c5276cec3ddfa")},
	{"internal/godebug", censusAll, "init", "godebug.go:217 via setUpdate and setNewIncNonDefault", "runtime environment update and metrics hooks", "Installs callbacks that support settings and non-default counters used by HTTP and crypto.", censusSameSeal("1305d376a5d6ecaa50c64089")},
	{"log", censusAll, "init", "log.go:248", "log internal DefaultOutput hook", "Makes default logging available to the slog adapter. The hook writes only when logging is invoked.", censusSameSeal("1b7410099b8bb12383013880")},
	{"log/slog", censusAll, "init", "logger.go:50 via New and newDefaultHandler", "default slog logger", "Installs the handler used by default application logging calls.", censusSameSeal("e1309f66e95430b0d1bfb9ce")},
	{"mime", censusAll, "init", "type_unix.go:15", "osInitMime hook", "Selects the MIME map provider. Extension lookup can later call initMime and read platform MIME files.", censusSameSeal("7a1fc1faf2476aaf79c89742")},
	{"net/http", censusAll, "init", "http2.go:37", "HTTP/2 adapter hooks", "Supplies the address context key and NoBody value to the HTTP/2 layer. App mux registration occurs later.", censusSameSeal("97d6268a267dde0d8c77e1ce")},
	{"os/signal", censusAll, "init", "signal_unix.go:27", "watchSignalLoop hook", "Defers starting the signal receiver to Notify called during managed shutdown setup.", censusSameSeal("6643acaeacb4249f28433c72")},
	{"sync", censusAll, "init", "pool.go:297 via runtime_registerPoolCleanup", "runtime pool cleanup hook", "Connects pool cleanup used by package-level and request pools to runtime collection.", censusSameSeal("2e8b7f000cc289f278ae9600")},
}

var censusInitializerReview = censusExpectation{
	minor:   "1.27",
	startup: "Go runtime startup is inherent. The launcher must provide a closed environment and private sinks.",
	targets: []censusTargetReview{
		{"linux/amd64", censusLinuxAMD64, []censusSealedSites{{censusDistributionScope, "", "afdcbfa664f125accac464df"}, {censusModuleScope, "", "b6aea96a17614dbdbf455c20"}}},
		{"linux/arm64", censusLinuxARM64, []censusSealedSites{{censusDistributionScope, "", "3dd884a3c8d0cd2e86006ea9"}, {censusModuleScope, "", "2f19d5d4adcf31205800965d"}}},
		{"darwin/amd64", censusDarwinAMD64, []censusSealedSites{{censusDistributionScope, "", "04e009245a9d3197011eba5f"}, {censusModuleScope, "", "ef57601debe9aad049bdf4b0"}}},
		{"darwin/arm64", censusDarwinARM64, []censusSealedSites{{censusDistributionScope, "", "4532aef00ab6bcd6e08390e8"}, {censusModuleScope, "", "7387102c734047946716febe"}}},
	},
	packages:   censusPackageReviews,
	registrars: censusRegistrarReviews,
}

const (
	censusFixtureImporter   = "example.com/importer"
	censusFixtureARM        = "example.com/arm"
	censusFixtureRegistry   = "crypto/sha256"
	censusFixtureRegistered = "func init() { register() }"
)

func censusReviewFixture(t *testing.T, target string) (censusFixture, map[string]string) {
	t.Helper()
	f := newCensusFixture(t)
	f.input.Target = target
	root := &f.packages[0]
	root.Imports = []string{censusRegistrar, "embed", "math", censusFixtureImporter, censusFixtureARM}
	root.ImportMap = map[string]string{"example.com/old": censusRegistrar}
	root.EmbedFiles, root.EmbedPatterns = []string{"asset.txt"}, []string{"asset.txt"}
	f.main = "package main\nimport (\n_ \"example.com/old\"\n_ \"embed\"\n\"math\"\n\"example.com/importer\"\n"
	if target == "linux/arm64" {
		f.main += "_ "
	}
	f.main += "\"example.com/arm\"\n)\nvar item = 1\nvar zero int\n//go:embed asset.txt\nvar asset string\nfunc init() {}\nfunc prepare() {}\n"
	for _, path := range []string{censusFixtureImporter, censusFixtureARM} {
		mod := &censusModule{Path: path, Version: "v1.0.0", Dir: filepath.Join(f.input.Cache, path+"@v1.0.0")}
		f.packages = append(f.packages, censusPackage{ImportPath: path, Name: filepath.Base(path), Dir: mod.Dir,
			Module: mod, GoFiles: []string{"source.go"}})
	}
	f.packages[2].Imports = []string{censusFixtureRegistry}
	for _, path := range []string{"embed", "math", censusFixtureRegistry} {
		f.packages = append(f.packages, censusPackage{ImportPath: path, Name: filepath.Base(path),
			Standard: true, Dir: filepath.Join(f.input.GOROOT, "src", path), GoFiles: []string{"source.go"}})
	}
	return f, map[string]string{
		censusRegistrar:       "package registrar\nvar seen = 1\n",
		censusFixtureImporter: "package importer\nimport _ \"crypto/sha256\"\n",
		censusFixtureARM:      "package arm\nvar inert int\n",
		"embed":               "package embed\n",
		"math":                "package math\n",
		censusFixtureRegistry: "package sha256\nvar registry = make(map[string]int)\n" + censusFixtureRegistered +
			"\nfunc register() { registry[\"fixture\"] = 1 }\n",
	}
}

func censusScanReviewFixture(t *testing.T, fixture censusFixture, source map[string]string) censusGraph {
	t.Helper()
	graph, err := censusScan(fixture.input, fixture.packages, func(file string) ([]byte, error) {
		for _, p := range fixture.packages {
			if file == filepath.Join(p.Dir, p.GoFiles[0]) {
				if p.ImportPath == censusRoot {
					return []byte(fixture.main), nil
				}
				return []byte(source[p.ImportPath]), nil
			}
		}
		return nil, fs.ErrNotExist
	})
	if err != nil {
		t.Fatalf("synthetic scanner invariant: %v", err)
	}
	return graph
}

// These are the expected logical sites of the synthetic fixture, written
// independently of the scanner's output.
func censusFixtureSites(t *testing.T, target string) map[string][]censusCheckedSite {
	t.Helper()
	graph := censusGraph{Minor: "1.27", Rows: make(map[censusSite]string)}
	add := func(path, file, kind string, port int, value string) {
		graph.Rows[censusSite{target, path, file, kind, port}] = value
	}
	for _, pkg := range []struct{ path, name, file, module string }{
		{censusRoot, "main", "main.go", "github.com/witwave-ai/witself@"},
		{censusRegistrar, "registrar", "registrar.go", "example.com/registrar@v1.0.0"},
		{censusFixtureImporter, "importer", "source.go", "example.com/importer@v1.0.0"},
		{censusFixtureARM, "arm", "source.go", "example.com/arm@v1.0.0"},
		{"embed", "embed", "source.go", ""},
		{"math", "math", "source.go", ""},
		{censusFixtureRegistry, "sha256", "source.go", ""},
	} {
		add(pkg.path, "", "package", 0, pkg.name)
		add(pkg.path, pkg.file, "file", 0, "")
		if pkg.module != "" {
			add(pkg.path, "", "module", 0, pkg.module)
		}
	}
	for i, route := range []string{"example.com/old -> example.com/registrar", "embed -> embed",
		"math -> math", "example.com/importer -> example.com/importer", "example.com/arm -> example.com/arm"} {
		add(censusRoot, "main.go", "import", i, route)
	}
	add(censusRoot, "main.go", "blank", 0, "example.com/registrar")
	add(censusRoot, "main.go", "blank", 1, "embed")
	if target == "linux/arm64" {
		add(censusRoot, "main.go", "blank", 4, "example.com/arm")
	}
	add(censusRoot, "main.go", "var", 0, "item = 1")
	add(censusRoot, "main.go", "embed", 1, "asset.txt\nasset string")
	add(censusRoot, "main.go", "init", 2, "func init() {\n}")
	add(censusRoot, "asset.txt", "embed_file", 0, "")
	add(censusRegistrar, "registrar.go", "var", 0, "seen = 1")
	add(censusFixtureImporter, "source.go", "import", 0, "crypto/sha256 -> crypto/sha256")
	add(censusFixtureImporter, "source.go", "blank", 0, "crypto/sha256")
	add(censusFixtureRegistry, "source.go", "var", 0, "registry = make(map[string]int)")
	add(censusFixtureRegistry, "source.go", "init", 1, "func init() {\n\tregister()\n}")
	sites, err := censusProjection(graph, target)
	if err != nil {
		t.Fatal(err)
	}
	groups := make(map[string][]censusCheckedSite)
	for _, site := range sites {
		groups[site.Package] = append(groups[site.Package], site)
		scope := censusDistributionScope
		if strings.HasPrefix(site.Package, "example.com/") || site.Package == censusRoot {
			scope = censusModuleScope
		}
		groups[scope] = append(groups[scope], site)
	}
	return groups
}

func censusFixtureExpectation(t *testing.T) censusExpectation {
	t.Helper()
	review := censusExpectation{minor: "1.27", startup: "synthetic distribution"}
	review.packages = []censusReviewedPackage{
		{censusRoot, censusAll, []censusSourceReview{
			{censusEvaluated, censusLocal, "main.go", "initialize item"},
			{censusEmbedded, censusCompiler, "main.go", "load embedded asset"},
			{censusBlankImporter, censusImport, "main.go", "select the dependency and embed compiler marker"},
		}},
		{censusRegistrar, censusAll, []censusSourceReview{
			{censusEvaluated, censusLocal, "registrar.go", "initialize seen"},
			{censusBlankTarget, censusImport, "main.go", "select the remapped module"},
		}},
		{censusFixtureImporter, censusAll, []censusSourceReview{{censusBlankImporter, censusImport, "source.go", "select a registrar"}}},
		{censusFixtureARM, censusLinuxARM64, []censusSourceReview{{censusBlankTarget, censusImport, "main.go", "select the ARM64 import"}}},
	}
	for i, name := range []string{"linux/amd64", "linux/arm64"} {
		groups := censusFixtureSites(t, name)
		target := censusTargetReview{name: name, flag: censusTargets(1 << i)}
		for _, item := range []struct{ scope, kind string }{
			{censusRegistrar, "module"}, {censusRoot, "file"}, {censusRoot, "var"},
			{censusRoot, "embed"}, {censusRoot, "init"}, {censusRoot, "blank"}, {censusRoot, "import"},
			{censusDistributionScope, ""}, {censusModuleScope, ""},
		} {
			target.seals = append(target.seals, censusSealedSites{item.scope, item.kind, censusSeal(groups[item.scope], item.kind)})
		}
		review.targets = append(review.targets, target)
		if i == 0 {
			review.registrars = []censusRegistrarReview{{censusFixtureRegistry, censusLinuxAMD64 | censusLinuxARM64,
				"init", "source.go", "fixture table", "fixture registration", censusSameSeal(censusSeal(groups[censusFixtureRegistry], "init"))}}
		}
	}
	return review
}

func TestUpdateInitializerCensusExpectations(t *testing.T) {
	type fixtureChange func(*censusFixture, map[string]string)
	type reviewChange func(*censusExpectation)
	const host = "linux/amd64"
	const arm = "linux/arm64"
	check := func(t *testing.T, target string, editGraph fixtureChange, editReview reviewChange, pkg, rule string) {
		t.Helper()
		fixture, sources := censusReviewFixture(t, target)
		review := censusFixtureExpectation(t)
		if err := review.targetSet([]string{host, arm}); err != nil {
			t.Fatal(err)
		}
		if err := review.check(target, censusScanReviewFixture(t, fixture, sources)); err != nil {
			t.Fatalf("positive contrast: %v", err)
		}
		if editGraph != nil {
			editGraph(&fixture, sources)
		}
		if editReview != nil {
			editReview(&review)
		}
		err := review.check(target, censusScanReviewFixture(t, fixture, sources))
		if rule == "" {
			if err != nil {
				t.Fatal(err)
			}
		} else if err != (censusFinding{target, pkg, rule}) {
			t.Fatalf("first finding got %v, want %v", err, censusFinding{target, pkg, rule})
		}
	}
	t.Run("accepted", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.main = strings.ReplaceAll(f.main, "\n", "\r\n") }, nil, "", "")
	})
	t.Run("reordered", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { slices.Reverse(f.packages) },
			func(r *censusExpectation) { slices.Reverse(r.packages) }, "", "")
	})
	t.Run("target_only", func(t *testing.T) {
		check(t, host, nil, nil, "", "")
		check(t, arm, nil, nil, "", "")
	})
	t.Run("importer_only", func(t *testing.T) {
		check(t, host, nil, func(r *censusExpectation) {
			if r.packages[2].sources[0].basis != censusBlankImporter || len(r.packages[2].sources) != 1 {
				t.Fatal("fixture importer must have the blank edge as its only source")
			}
		}, "", "")
		check(t, host, func(f *censusFixture, s map[string]string) {
			s[censusFixtureImporter] = strings.Replace(s[censusFixtureImporter], "_ ", "", 1)
		},
			nil, censusFixtureImporter, "stale_row")
	})
	t.Run("missing", func(t *testing.T) {
		check(t, host, nil, func(r *censusExpectation) { r.packages = slices.Delete(r.packages, 1, 2) }, censusRegistrar, "missing_row")
	})
	t.Run("stale", func(t *testing.T) {
		check(t, host, nil, func(r *censusExpectation) { r.packages[3].targets |= censusLinuxAMD64 }, censusFixtureARM, "stale_row")
	})
	t.Run("duplicate", func(t *testing.T) {
		check(t, host, nil, func(r *censusExpectation) { r.packages = append(r.packages, r.packages[0]) }, censusRoot, "duplicate_row")
		review := censusFixtureExpectation(t)
		if err := review.targetSet([]string{host, arm, host}); err != (censusFinding{host, censusDistributionScope, "duplicate_target"}) {
			t.Fatalf("target coverage: %v", err)
		}
		if err := review.targetSet([]string{host}); err != (censusFinding{arm, censusDistributionScope, "missing_target"}) {
			t.Fatalf("target coverage: %v", err)
		}
	})
	t.Run("no_class", func(t *testing.T) {
		for _, where := range []struct{ row, source int }{{0, 0}, {0, 1}, {0, 2}, {1, 1}} {
			path := censusFixtureExpectation(t).packages[where.row].path
			for _, remove := range []func(*censusSourceReview){
				func(s *censusSourceReview) { s.effect = 0 },
				func(s *censusSourceReview) { s.reference = "" },
				func(s *censusSourceReview) { s.rationale = "" },
			} {
				check(t, host, nil, func(r *censusExpectation) { remove(&r.packages[where.row].sources[where.source]) },
					path, "missing_class_evidence")
			}
		}
	})
	t.Run("wrong_class", func(t *testing.T) {
		for _, class := range []censusEffect{censusImport, 1 << 15} {
			check(t, host, nil, func(r *censusExpectation) { r.packages[0].sources[0].effect = class }, censusRoot, "unsupported_class")
		}
	})
	t.Run("wrong_target", func(t *testing.T) {
		check(t, arm, nil, func(r *censusExpectation) { r.packages[3].targets = censusLinuxAMD64 }, censusFixtureARM, "wrong_target")
	})
	t.Run("package_swap", func(t *testing.T) {
		check(t, host, func(f *censusFixture, s map[string]string) {
			path := censusRegistrar + "/swap"
			pkg := &f.packages[1]
			pkg.ImportPath, pkg.Dir = path, filepath.Join(pkg.Dir, "swap")
			f.packages[0].Imports[0], f.packages[0].ImportMap["example.com/old"] = path, path
			s[path] = s[censusRegistrar]
		}, nil, censusRegistrar, "missing_package")
	})
	t.Run("module_change", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) {
			pkg := &f.packages[1]
			pkg.Module.Version = "v1.0.1"
			pkg.Module.Dir = filepath.Join(f.input.Cache, censusRegistrar+"@v1.0.1")
			pkg.Dir = pkg.Module.Dir
		}, nil, censusRegistrar, "module")
	})
	t.Run("file_move", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.packages[0].GoFiles[0] = "moved.go" }, nil, censusRoot, "file")
	})
	t.Run("init_added", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.main += "func init() {}\n" }, nil, censusRoot, "init")
	})
	t.Run("init_change", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.editMain("func init() {}", "func init() { prepare() }") }, nil, censusRoot, "init")
	})
	t.Run("zero_to_initialized", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.editMain("var zero int", "var zero = 0") }, nil, censusRoot, "var")
	})
	t.Run("embed_added", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) {
			f.main += "//go:embed extra.txt\nvar extra string\n"
			pkg := &f.packages[0]
			pkg.EmbedFiles = append(pkg.EmbedFiles, "extra.txt")
			pkg.EmbedPatterns = append(pkg.EmbedPatterns, "extra.txt")
		}, nil, censusRoot, "embed")
	})
	t.Run("blank_added", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.editMain("\"math\"", "_ \"math\"") }, nil, censusRoot, "blank")
	})
	t.Run("blank_removed", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.editMain("_ \"embed\"", "\"embed\"") }, nil, censusRoot, "blank")
	})
	t.Run("remap_change", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) {
			f.editMain("example.com/old", "example.com/legacy")
			f.packages[0].ImportMap = map[string]string{"example.com/legacy": censusRegistrar}
		}, nil, censusRoot, "import")
	})
	t.Run("registrar_missing", func(t *testing.T) {
		check(t, host, func(_ *censusFixture, s map[string]string) {
			s[censusFixtureRegistry] = strings.Replace(s[censusFixtureRegistry], censusFixtureRegistered+"\n", "", 1)
		}, nil, censusFixtureRegistry, "registrar_missing")
	})
	t.Run("registrar_changed", func(t *testing.T) {
		check(t, host, func(_ *censusFixture, s map[string]string) {
			s[censusFixtureRegistry] = strings.Replace(s[censusFixtureRegistry], censusFixtureRegistered, "func init() {}", 1)
		}, nil, censusFixtureRegistry, "registrar_changed")
	})
	t.Run("minor_changed", func(t *testing.T) {
		check(t, host, func(f *censusFixture, _ map[string]string) { f.input.Minor = "1.28" }, nil, censusDistributionScope, "tool_minor")
	})
}
