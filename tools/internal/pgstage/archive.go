package pgstage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
	"unsafe"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

const (
	stageManifestLimit = 8 << 20
	storedZIPTrailer   = 22
	storedZIPOverhead  = 92

	// Linux amd64 open(2) flags. The operation refuses other hosts before
	// using them. O_PATH avoids opening a FIFO or device for I/O.
	linuxPathOnly     = 0x200000
	linuxNoFollow     = 0x20000
	linuxLinkAt       = 265
	linuxFollowLinkAt = 0x400
)

var (
	errStageShape         = errors.New("stage JSON shape")
	errStageMember        = errors.New("stage member mapping")
	errStageNotice        = errors.New("required notice set")
	errStageAlias         = errors.New("stage alias mapping")
	errStageTree          = errors.New("closed stage tree")
	errStageIdentity      = errors.New("stage object identity")
	errStageMode          = errors.New("stage member mode")
	errStageSize          = errors.New("stage member size")
	errStageDigest        = errors.New("stage member digest")
	errStageFit           = errors.New("stage ZIP byte cap")
	errStageCompact       = errors.New("stage compact component fit")
	errStageLinking       = errors.New("stage program or library linking")
	errArchiveInspection  = errors.New("archive inspection disagreement")
	errArchivePublication = errors.New("archive publication refused")
	errAliasRecordShape   = errors.New("invalid alias record shape")
)

type stageTarget struct {
	Goos      string `json:"goos"`
	Goarch    string `json:"goarch"`
	LibcFloor string `json:"libc_floor"`
}

type stageMember struct {
	Path   string `json:"path"`
	Source string `json:"source"`
	Mode   string `json:"mode"`
	Size   uint64 `json:"size"`
	SHA256 string `json:"sha256"`
}

type stageAlias struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

type stageMapping struct {
	Role    string        `json:"role"`
	Major   uint64        `json:"major"`
	Minor   uint64        `json:"minor"`
	Target  stageTarget   `json:"target"`
	Members []stageMember `json:"members"`
	Aliases []stageAlias  `json:"aliases"`
	Notices []string      `json:"notices"`
}

var linuxAMD64Stage = stageTarget{Goos: "linux", Goarch: "amd64", LibcFloor: "glibc-2.35"}

// PackagePostgresql verifies a closed, materialized PostgreSQL stage and
// exclusively publishes its independently inspected private ZIP.
func PackagePostgresql(ctx context.Context, stagePath, outputPath string) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errArchivePublication
	}
	stagePath, err := absoluteStagePath(stagePath)
	if err != nil {
		return errStageTree
	}
	outputPath, err = absoluteStagePath(outputPath)
	if err != nil || filepath.Base(outputPath) != archiveName {
		return errArchivePublication
	}
	parentPath := filepath.Dir(outputPath)
	if parentPath == stagePath || strings.HasPrefix(parentPath, stagePath+"/") {
		return errArchivePublication
	}
	stage, err := openStageDirectory(stagePath)
	if err != nil {
		return errStageTree
	}
	defer closeStageFile(stage)

	manifest, manifestInfo, err := readStageFile(stage, "stage.json", stageManifestLimit, nil, nil)
	if err != nil {
		return err
	}
	mapping, err := decodeStageMapping(manifest)
	if err != nil {
		return err
	}
	inventory, err := validateStageMapping(mapping)
	if err != nil {
		return err
	}
	length, err := stageArchiveLength(inventory)
	if err != nil {
		return err
	}
	if err := stageComponentFit(inventory, trust.Archive{
		Name: archiveName, Size: length, SHA256: strings.Repeat("0", 64), Format: "zip",
	}); err != nil {
		return err
	}

	parent, err := openStageDirectory(parentPath)
	if err != nil {
		return errArchivePublication
	}
	defer closeStageFile(parent)
	if !privateStageDirectory(parent) || !absentArchiveDestination(parent) {
		return errArchivePublication
	}

	snapshot, members, err := checkStageTree(ctx, stage, inventory, nil)
	if err != nil {
		return err
	}
	if err := checkStageSnapshot(manifestInfo, manifest, snapshot, inventory, members); err != nil {
		return err
	}
	raw, err := privatezip.Archive(pgRole, members)
	if err != nil || uint64(len(raw)) != length {
		return errArchiveInspection
	}

	return publishStageArchive(ctx, parent, parentPath, raw, inventory, func() error {
		_, _, err := checkStageTree(ctx, stage, inventory, &snapshot)
		if err != nil {
			return err
		}
		if !sameStageDirectory(stagePath, stage) {
			return errStageIdentity
		}
		return nil
	})
}

func absoluteStagePath(name string) (string, error) {
	if name == "" || slices.Contains(strings.Split(name, "/"), "..") {
		return "", errStageTree
	}
	return filepath.Abs(name)
}

func decodeStageMapping(raw []byte) (stageMapping, error) {
	var stage stageMapping
	if !utf8.Valid(raw) {
		return stage, errStageShape
	}
	fields, err := stageObject(raw, "role", "major", "minor", "target", "members", "aliases", "notices")
	if err != nil || !stageString(fields["role"], &stage.Role) ||
		!stageInteger(fields["major"], &stage.Major) || !stageInteger(fields["minor"], &stage.Minor) {
		return stage, errStageShape
	}
	target, err := stageObject(fields["target"], "goos", "goarch", "libc_floor")
	if err != nil || !stageString(target["goos"], &stage.Target.Goos) ||
		!stageString(target["goarch"], &stage.Target.Goarch) || !stageString(target["libc_floor"], &stage.Target.LibcFloor) {
		return stage, errStageShape
	}
	stage.Members, err = stageArray(fields["members"], trust.MaxInventoryEntries, decodeStageMember)
	if err != nil {
		return stage, err
	}
	stage.Aliases, err = stageArray(fields["aliases"], trust.MaxInventoryEntries, decodeStageAlias)
	if err != nil {
		return stage, err
	}
	stage.Notices, err = stageArray(fields["notices"], len(approvedStageNotices), func(raw json.RawMessage) (string, error) {
		var name string
		if !stageString(raw, &name) {
			return "", errStageShape
		}
		return name, nil
	})
	return stage, err
}

func stageObject(raw []byte, names ...string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if !stageDelimiter(decoder, '{') {
		return nil, errStageShape
	}
	fields := make(map[string]json.RawMessage, len(names))
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || !slices.Contains(names, name) || fields[name] != nil {
			return nil, errStageShape
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, errStageShape
		}
		fields[name] = value
	}
	if len(fields) != len(names) || !stageEnd(decoder, '}') {
		return nil, errStageShape
	}
	return fields, nil
}

func stageArray[T any](raw []byte, limit int, decode func(json.RawMessage) (T, error)) ([]T, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if !stageDelimiter(decoder, '[') {
		return nil, errStageShape
	}
	values := []T{}
	for decoder.More() {
		if len(values) == limit {
			return nil, errStageShape
		}
		var field json.RawMessage
		if decoder.Decode(&field) != nil {
			return nil, errStageShape
		}
		value, err := decode(field)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	if !stageEnd(decoder, ']') {
		return nil, errStageShape
	}
	return values, nil
}

func stageDelimiter(decoder *json.Decoder, want json.Delim) bool {
	value, err := decoder.Token()
	return err == nil && value == want
}

func stageEnd(decoder *json.Decoder, closing json.Delim) bool {
	if !stageDelimiter(decoder, closing) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

func stageString(raw json.RawMessage, dest *string) bool {
	return len(raw) > 0 && raw[0] == '"' && validStageSurrogates(raw) && json.Unmarshal(raw, dest) == nil
}

func validStageSurrogates(raw []byte) bool {
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' || i+4 >= len(raw) {
			continue
		}
		first, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil || first >= 0xdc00 && first <= 0xdfff {
			return false
		}
		i += 4
		if first < 0xd800 || first > 0xdbff {
			continue
		}
		if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		second, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || second < 0xdc00 || second > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

func stageInteger(raw json.RawMessage, dest *uint64) bool {
	value, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil || strconv.FormatUint(value, 10) != string(raw) {
		return false
	}
	*dest = value
	return true
}

func decodeStageMember(raw json.RawMessage) (stageMember, error) {
	var member stageMember
	f, err := stageObject(raw, "path", "source", "mode", "size", "sha256")
	if err != nil || !stageString(f["path"], &member.Path) || !stageString(f["source"], &member.Source) ||
		!stageString(f["mode"], &member.Mode) || !stageInteger(f["size"], &member.Size) ||
		!stageString(f["sha256"], &member.SHA256) {
		return member, errStageShape
	}
	if !digestPattern.MatchString(member.SHA256) || len(f["sha256"]) != 66 {
		return member, errStageDigest
	}
	return member, nil
}

func decodeStageAlias(raw json.RawMessage) (stageAlias, error) {
	var alias stageAlias
	f, err := stageObject(raw, "path", "target")
	if err != nil || !stageString(f["path"], &alias.Path) || !stageString(f["target"], &alias.Target) {
		return alias, errStageShape
	}
	return alias, nil
}

func (record *aliasRecord) UnmarshalJSON(raw []byte) error {
	fields, err := stageObject(raw, "aliases")
	if err != nil {
		return errAliasRecordShape
	}
	// The native record reader already bounds the bytes. Every row uses at
	// least one byte, so this keeps the native record's existing size limit.
	aliases, err := stageArray(fields["aliases"], len(raw), decodeAliasRecordRow)
	if err != nil {
		return errAliasRecordShape
	}
	record.Aliases = aliases
	return nil
}

func decodeAliasRecordRow(raw json.RawMessage) (materializedAlias, error) {
	var row materializedAlias
	fields, err := stageObject(raw, "source", "kind", "target", "target_member", "entry")
	if err != nil || !stageString(fields["source"], &row.Source) || !stageString(fields["kind"], &row.Kind) ||
		!stageString(fields["target"], &row.Target) || !stageString(fields["target_member"], &row.TargetMember) {
		return materializedAlias{}, errAliasRecordShape
	}
	entry, err := stageObject(fields["entry"], "path", "size", "sha256", "mode", "executable")
	if err != nil || !stageString(entry["path"], &row.Entry.Path) || !stageInteger(entry["size"], &row.Entry.Size) ||
		!stageString(entry["sha256"], &row.Entry.SHA256) || !stageString(entry["mode"], &row.Entry.Mode) {
		return materializedAlias{}, errAliasRecordShape
	}
	switch string(entry["executable"]) {
	case "true":
		row.Entry.Executable = true
	case "false":
	default:
		return materializedAlias{}, errAliasRecordShape
	}
	return row, nil
}

func validateStageMapping(stage stageMapping) (runtimeInventory, error) {
	if stage.Role != pgRole || fmt.Sprintf("%d.%d", stage.Major, stage.Minor) != sourceVersion {
		return runtimeInventory{}, errors.New("stage role or version")
	}
	if stage.Target != linuxAMD64Stage {
		return runtimeInventory{}, errors.New("stage target")
	}

	inventory := runtimeInventory{Members: make([]mappedMember, 0, len(stage.Members))}
	members := make(map[string]mappedMember, len(stage.Members))
	for _, row := range stage.Members {
		member, err := deriveStageMember(row)
		if err != nil {
			return inventory, err
		}
		if _, duplicate := members[row.Path]; duplicate {
			return inventory, errStageMember
		}
		members[row.Path] = member
		inventory.Members = append(inventory.Members, member)
	}
	if err := checkStageNotices(stage.Notices, members); err != nil {
		return inventory, err
	}
	aliases, err := checkStageAliases(stage.Aliases, members)
	if err != nil {
		return inventory, err
	}
	inventory.Bytes, err = memberBytes(inventory.Members)
	if err != nil {
		return inventory, err
	}
	if err := checkNativeInventorySize(inventory.Bytes); err != nil {
		return inventory, err
	}
	return inventory, validateInventory(inventory, aliases)
}

func deriveStageMember(row stageMember) (mappedMember, error) {
	if !trust.ValidPath(row.Path) || row.Source != "members/"+row.Path {
		return mappedMember{}, errStageMember
	}
	role := stageMemberRole(row.Path)
	source := "stage/" + row.Path
	if role == noticeRole {
		source = "source/" + strings.TrimPrefix(row.Path, "postgresql/share/licenses/")
		if outside, ok := outsideNotices[row.Path]; ok {
			source = outside
		}
	}
	executable := role == programRole || role == libraryRole
	mode := "0644"
	if executable {
		mode = "0755"
	}
	if row.Mode != mode {
		return mappedMember{}, errStageMode
	}
	member := mappedMember{Role: role, Source: source, Entry: trust.InventoryEntry{
		Path: row.Path, Size: row.Size, SHA256: row.SHA256, Mode: mode, Executable: executable,
	}}
	if !validMapping(member) {
		return mappedMember{}, errStageMember
	}
	return member, nil
}

// PostgreSQL sets libpq SO_MINOR_VERSION to MAJORVERSION.
func libpqFile(version string) string {
	major, _, _ := strings.Cut(version, ".")
	return "postgresql/lib/libpq.so.5." + major
}

func stageMemberRole(name string) string {
	switch {
	case path.Dir(name) == "postgresql/bin":
		return programRole
	case path.Dir(name) == "postgresql/lib":
		ext := path.Ext(name)
		if ext == ".so" || name == "postgresql/lib/libpq.so.5" || name == libpqFile(sourceVersion) {
			return libraryRole
		}
	case strings.HasPrefix(name, "postgresql/share/licenses/"):
		return noticeRole
	case strings.HasPrefix(name, "postgresql/share/timezone/"):
		return timezoneRole
	case strings.HasPrefix(name, "postgresql/share/"):
		switch strings.TrimPrefix(name, "postgresql/share/") {
		case "errcodes.txt", "fix-CVE-2024-4317.sql", "information_schema.sql", "postgres.bki", "snowball_create.sql",
			"sql_features.txt", "system_constraints.sql", "system_functions.sql", "system_views.sql":
			return catalogRole
		default:
			return dataRole
		}
	}
	return ""
}

func checkStageNotices(notices []string, members map[string]mappedMember) error {
	declared := make(map[string]bool, len(notices))
	for _, name := range notices {
		if declared[name] || members[name].Role != noticeRole {
			return errStageNotice
		}
		declared[name] = true
	}
	for name, member := range members {
		if member.Role == noticeRole && !declared[name] {
			return errStageNotice
		}
	}
	relative := make([]string, 0, len(notices))
	for _, name := range notices {
		relative = append(relative, strings.TrimPrefix(name, "postgresql/share/licenses/"))
	}
	slices.Sort(relative)
	if !slices.Equal(relative, approvedStageNotices[:]) {
		return errStageNotice
	}
	return nil
}

func checkStageAliases(rows []stageAlias, members map[string]mappedMember) ([]materializedAlias, error) {
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if seen[row.Path] {
			return nil, errStageAlias
		}
		seen[row.Path] = true
	}
	aliases := make([]materializedAlias, 0, len(rows))
	for _, row := range rows {
		member, exists := members[row.Path]
		target, targetExists := members[row.Target]
		if !exists || !targetExists || seen[row.Target] {
			return nil, errStageAlias
		}
		// The staging contract describes copies. The synthesized source
		// relation lets Phase A validate their metadata without claiming
		// the kind of filesystem link in the original build.
		aliases = append(aliases, materializedAlias{Entry: member.Entry, Source: member.Source,
			Kind: "hardlink", Target: target.Source, TargetMember: row.Target})
	}
	return aliases, nil
}

func stageArchiveLength(inv runtimeInventory) (uint64, error) {
	length := uint64(storedZIPTrailer)
	for _, member := range inv.Members {
		var err error
		length, err = stageZIPAdd(length, uint64(len(member.Entry.Path)), member.Entry.Size)
		if err != nil {
			return 0, err
		}
	}
	return length, validateWriterIndependentCaps(inv, length)
}

func stageZIPAdd(length, name, size uint64) (uint64, error) {
	overhead := storedZIPOverhead + 2*name
	if name > 1024 || length > trust.MaxArchiveBytes || overhead > trust.MaxArchiveBytes-length ||
		size > trust.MaxArchiveBytes-length-overhead {
		return 0, errStageFit
	}
	return length + overhead + size, nil
}

func stageComponentFit(inv runtimeInventory, archive trust.Archive) error {
	component, err := declaredComponent(inv, archive, schemaTarget)
	if err != nil {
		return errStageCompact
	}
	raw, err := json.Marshal(component)
	if err != nil || checkStageComponentSize(countComponentWithArchive(component, archive), uint64(len(raw))) != nil {
		return errStageCompact
	}
	return nil
}

func checkStageComponentSize(counted, measured uint64) error {
	if counted != measured || measured > componentLimit {
		return errStageCompact
	}
	return nil
}

type stageSnapshot struct {
	manifest []byte
	objects  map[string]fs.FileInfo
}

type stageScan struct {
	ctx         context.Context
	before      *stageSnapshot
	snapshot    stageSnapshot
	directories map[string]bool
	files       map[string]trust.InventoryEntry
	members     []privatezip.Member
}

func checkStageTree(ctx context.Context, root *os.File, inventory runtimeInventory, before *stageSnapshot) (stageSnapshot, []privatezip.Member, error) {
	scan := stageScan{
		ctx: ctx, before: before, snapshot: stageSnapshot{objects: make(map[string]fs.FileInfo)},
		directories: make(map[string]bool), files: make(map[string]trust.InventoryEntry, len(inventory.Members)),
	}
	if before == nil {
		scan.members = make([]privatezip.Member, 0, len(inventory.Members))
	}
	for _, member := range inventory.Members {
		key := "members/" + member.Entry.Path
		scan.files[key] = member.Entry
		for parent := path.Dir(key); parent != "."; parent = path.Dir(parent) {
			scan.directories[parent] = true
		}
	}
	if err := scan.walk(root, "."); err != nil {
		return stageSnapshot{}, nil, err
	}
	if scan.snapshot.manifest == nil || len(scan.directories) != 0 || len(scan.files) != 0 {
		return stageSnapshot{}, nil, errStageTree
	}
	if before != nil && !bytes.Equal(before.manifest, scan.snapshot.manifest) {
		return stageSnapshot{}, nil, errStageIdentity
	}
	return scan.snapshot, scan.members, nil
}

func (scan *stageScan) walk(directory *os.File, key string) error {
	info, err := directory.Stat()
	if err != nil || !scan.remember(key, info) {
		return errStageIdentity
	}
	cursor, err := os.Open(stageDescriptorPath(directory))
	if err != nil {
		return errStageTree
	}
	defer closeStageFile(cursor)
	for {
		rows, err := cursor.ReadDir(32)
		for _, row := range rows {
			if scan.ctx.Err() != nil {
				return errStageTree
			}
			if err := scan.visit(directory, row.Name(), path.Join(key, row.Name())); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return errStageTree
		}
	}
	after, err := directory.Stat()
	if err != nil || !sameStageObject(info, after) {
		return errStageIdentity
	}
	return nil
}

func (scan *stageScan) visit(directory *os.File, name, key string) error {
	if scan.directories[key] {
		child, err := openStageChild(directory, name)
		if err != nil {
			return errStageTree
		}
		defer closeStageFile(child)
		info, err := child.Stat()
		if err != nil || !info.IsDir() {
			return errStageTree
		}
		delete(scan.directories, key)
		return scan.walk(child, key)
	}

	var entry *trust.InventoryEntry
	limit := uint64(stageManifestLimit)
	if key != "stage.json" {
		expected, ok := scan.files[key]
		if !ok {
			return errStageTree
		}
		entry, limit = &expected, expected.Size
		delete(scan.files, key)
	}
	var previous fs.FileInfo
	if scan.before != nil {
		previous = scan.before.objects[key]
	}
	data, info, err := readStageFile(directory, name, limit, entry, previous)
	if err != nil {
		return err
	}
	if !scan.remember(key, info) {
		return errStageIdentity
	}
	if entry == nil {
		scan.snapshot.manifest = data
	} else if scan.before == nil {
		scan.members = append(scan.members, privatezip.Member{Name: entry.Path, Mode: stageFileMode(*entry), Data: data})
	}
	return nil
}

func (scan *stageScan) remember(key string, info fs.FileInfo) bool {
	if scan.before != nil && !sameStageObject(scan.before.objects[key], info) {
		return false
	}
	scan.snapshot.objects[key] = info
	return true
}

func readStageFile(directory *os.File, name string, limit uint64, entry *trust.InventoryEntry, previous fs.FileInfo) ([]byte, fs.FileInfo, error) {
	held, err := openStageChild(directory, name)
	if err != nil {
		return nil, nil, errStageIdentity
	}
	defer closeStageFile(held)
	info, err := held.Stat()
	if err != nil || !singleStageFile(info) || previous != nil && !sameStageObject(previous, info) {
		return nil, nil, errStageIdentity
	}
	if err := checkStageReadSize(info.Size(), limit, entry); err != nil {
		return nil, nil, err
	}
	if entry != nil && info.Mode() != stageFileMode(*entry) {
		return nil, nil, errStageMode
	}
	file, err := os.Open(stageDescriptorPath(held))
	if err != nil {
		return nil, nil, errStageIdentity
	}
	defer closeStageFile(file)
	opened, err := file.Stat()
	if err != nil || !sameStageObject(info, opened) {
		return nil, nil, errStageIdentity
	}
	payload, digest, err := readStagePayload(file, info.Size(), previous == nil || entry == nil)
	if err != nil {
		return nil, nil, err
	}
	if entry != nil && digest != entry.SHA256 {
		return nil, nil, errStageDigest
	}
	after, err := os.Lstat(filepath.Join(stageDescriptorPath(directory), name))
	if err != nil || !sameStageObject(info, after) {
		return nil, nil, errStageIdentity
	}
	return payload, info, nil
}

// checkStageSnapshot judges the first tree check's results before the archive
// is built. It first requires that the snapshot's stage.json is the object
// and the bytes the manifest was first read from, and only then judges the
// members' linking, so a replaced manifest is refused as an identity fault
// even when a member also breaks a linking rule.
func checkStageSnapshot(manifestInfo fs.FileInfo, manifest []byte, snapshot stageSnapshot, inv runtimeInventory, members []privatezip.Member) error {
	if !sameStageObject(manifestInfo, snapshot.objects["stage.json"]) || !bytes.Equal(manifest, snapshot.manifest) {
		return errStageIdentity
	}
	return checkStageLinking(inv, members)
}

// checkStageLinking judges every inventory member, with its inventory role,
// on the exact bytes that enter the archive. Nothing is reopened by path.
func checkStageLinking(inv runtimeInventory, members []privatezip.Member) error {
	data := make(map[string][]byte, len(members))
	for _, member := range members {
		if _, duplicate := data[member.Name]; duplicate {
			return errStageTree
		}
		data[member.Name] = member.Data
	}
	inventoried := make(map[string]bool, len(inv.Members))
	for _, member := range inv.Members {
		inventoried[member.Entry.Path] = true
	}
	for name := range data {
		if !inventoried[name] {
			return errStageTree
		}
	}
	links := make([]elfLinks, 0, len(inv.Members))
	for _, member := range inv.Members {
		raw, ok := data[member.Entry.Path]
		if !ok {
			return errStageTree
		}
		judged, err := inspectELFData(raw, member.Role)
		if err != nil {
			return fmt.Errorf("%w: %w", errStageLinking, err)
		}
		links = append(links, judged)
	}
	if err := checkELFLinkClosure(inv, links); err != nil {
		return fmt.Errorf("%w: %w", errStageLinking, err)
	}
	return nil
}

func checkStageReadSize(size int64, limit uint64, entry *trust.InventoryEntry) error {
	if size < 0 || uint64(size) > limit || entry != nil && uint64(size) != entry.Size {
		return errStageSize
	}
	return nil
}

func readStagePayload(file io.Reader, size int64, retain bool) ([]byte, string, error) {
	digest := sha256.New()
	if !retain {
		n, err := io.Copy(digest, io.LimitReader(file, size+1))
		if err != nil || n != size {
			return nil, "", errStageSize
		}
		return nil, hex.EncodeToString(digest.Sum(nil)), nil
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(file, data); err != nil {
		return nil, "", errStageSize
	}
	var extra [1]byte
	if n, err := file.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, "", errStageSize
	}
	return data, stageDigest(data), nil
}

func stageFileMode(entry trust.InventoryEntry) fs.FileMode {
	if entry.Executable {
		return 0o755
	}
	return 0o644
}

func stageDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func stageDescriptorPath(file *os.File) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
}

func openStageChild(parent *os.File, name string) (*os.File, error) {
	return os.OpenFile(filepath.Join(stageDescriptorPath(parent), name), linuxPathOnly|linuxNoFollow, 0)
}

func openStageDirectory(absolute string) (*os.File, error) {
	f, err := os.OpenFile("/", linuxPathOnly|linuxNoFollow, 0)
	if err != nil {
		return nil, err
	}
	for name := range strings.SplitSeq(strings.TrimPrefix(absolute, "/"), "/") {
		if name == "" {
			continue
		}
		next, err := openStageChild(f, name)
		closeStageFile(f)
		if err != nil {
			return nil, err
		}
		f = next
		info, err := f.Stat()
		if err != nil || !info.IsDir() {
			closeStageFile(f)
			return nil, errStageTree
		}
	}
	return f, nil
}

func closeStageFile(f *os.File) {
	_ = f.Close()
}

func sameStageDirectory(absolute string, held *os.File) bool {
	live, err := openStageDirectory(absolute)
	if err != nil {
		return false
	}
	defer closeStageFile(live)
	a, errA := held.Stat()
	b, errB := live.Stat()
	return errA == nil && errB == nil && os.SameFile(a, b)
}

func stageStat(info fs.FileInfo) reflect.Value {
	// os.FileInfo.Sys is *syscall.Stat_t on the admitted Linux amd64 host.
	// Field access keeps this single file eligible for cross-platform vet.
	return reflect.ValueOf(info.Sys()).Elem()
}

func sameStageObject(left, right fs.FileInfo) bool {
	return left != nil && right != nil && os.SameFile(left, right) &&
		left.Mode() == right.Mode() && left.Size() == right.Size() && left.ModTime().Equal(right.ModTime()) &&
		stageStat(left).FieldByName("Nlink").Uint() == stageStat(right).FieldByName("Nlink").Uint() &&
		stageStat(left).FieldByName("Ctim").Equal(stageStat(right).FieldByName("Ctim"))
}

func singleStageFile(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && stageStat(info).FieldByName("Nlink").Uint() == 1
}

func privateStageDirectory(dir *os.File) bool {
	info, err := dir.Stat()
	return err == nil && info.IsDir() && info.Mode().Perm() == 0o700 &&
		stageStat(info).FieldByName("Uid").Uint() == uint64(os.Geteuid())
}

func absentArchiveDestination(parent *os.File) bool {
	_, err := os.Lstat(filepath.Join(stageDescriptorPath(parent), archiveName))
	return errors.Is(err, fs.ErrNotExist)
}

func publishStageArchive(ctx context.Context, parent *os.File, parentPath string, raw []byte, inv runtimeInventory, recheck func() error) (result error) {
	scratch, err := os.MkdirTemp(stageDescriptorPath(parent), ".component-release-")
	if err != nil {
		return errArchivePublication
	}
	createdDir, err := os.Lstat(scratch)
	if err != nil {
		return errArchivePublication
	}
	scratchDir, err := openStageChild(parent, filepath.Base(scratch))
	if err != nil {
		return errArchivePublication
	}
	defer closeStageFile(scratchDir)
	dirInfo, err := scratchDir.Stat()
	if err != nil || !sameStageObject(createdDir, dirInfo) || !privateStageDirectory(scratchDir) {
		return errArchivePublication
	}
	defer func() {
		if !stageArchiveNameMatches(scratch, dirInfo) || syscall.Rmdir(scratch) != nil {
			result = errArchivePublication
		}
	}()

	candidate := filepath.Join(stageDescriptorPath(scratchDir), archiveName)
	destination := filepath.Join(stageDescriptorPath(parent), archiveName)
	identity := trust.Archive{Name: archiveName, Size: uint64(len(raw)), SHA256: stageDigest(raw), Format: "zip"}
	file, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL|linuxNoFollow, 0o600)
	if err != nil {
		return errArchivePublication
	}
	created, statErr := file.Stat()
	owned := created
	held := file
	published := false
	defer func() {
		defer closeStageFile(held)
		dirMatched := stageArchiveNameMatches(scratch, dirInfo)
		if !stageArchiveNameMatches(candidate, owned) || syscall.Unlink(candidate) != nil {
			result = errArchivePublication
			return
		}
		// Removing our own candidate changes the scratch directory timestamps.
		if dirMatched {
			if current, ok := stageArchiveScratchInfo(scratchDir, dirInfo); ok {
				dirInfo = current
			}
		}
		if published {
			final, ok := stageArchiveAfterLink(held, owned, 1)
			if !ok || !stageArchiveNameMatches(destination, final) || !sameStageDirectory(parentPath, parent) {
				result = errArchivePublication
			}
		}
	}()
	if statErr != nil || !singleStageFile(created) || created.Mode() != 0o600 {
		owned = nil
		return errArchivePublication
	}
	if current, ok := stageArchiveScratchInfo(scratchDir, dirInfo); ok && stageArchiveNameMatches(scratch, current) {
		dirInfo = current
	} else {
		return errArchivePublication
	}
	// Retain an O_PATH descriptor to the exclusively created file. Closing
	// the writer leaves this identity available for inspection and linking.
	retained, err := os.OpenFile(stageDescriptorPath(file), linuxPathOnly, 0)
	if err != nil {
		return errArchivePublication
	}
	held = retained
	written, writeErr := writeStageArchive(file, raw)
	closeErr := file.Close()
	if written == nil || !os.SameFile(created, written) || !singleStageFile(written) || written.Mode() != 0o600 {
		return errArchivePublication
	}
	owned = written
	if writeErr != nil || closeErr != nil || !stageArchiveNameMatches(candidate, owned) {
		return errArchivePublication
	}
	if err := inspectStageArchive(ctx, candidate, identity, inv); err != nil {
		return err
	}
	if err := recheck(); err != nil {
		return err
	}
	if !stageArchiveNameMatches(candidate, owned) || !stageArchiveNameMatches(scratch, dirInfo) || !privateStageDirectory(parent) ||
		!sameStageDirectory(parentPath, parent) {
		return errArchivePublication
	}
	if err := linkStageArchive(held, parent); err != nil {
		return errArchivePublication
	}
	linked, ok := stageArchiveAfterLink(held, owned, 2)
	if !ok || !stageArchiveNameMatches(candidate, linked) || !stageArchiveNameMatches(destination, linked) {
		return errArchivePublication
	}
	owned = linked
	published = true
	return nil
}

func stageArchiveNameMatches(name string, want fs.FileInfo) bool {
	got, err := os.Lstat(name)
	return err == nil && sameStageObject(want, got)
}

func stageArchiveScratchInfo(dir *os.File, previous fs.FileInfo) (fs.FileInfo, bool) {
	current, err := dir.Stat()
	return current, err == nil && os.SameFile(previous, current) && current.Mode() == previous.Mode() &&
		stageStat(current).FieldByName("Uid").Uint() == uint64(os.Geteuid()) &&
		stageStat(current).FieldByName("Nlink").Uint() == stageStat(previous).FieldByName("Nlink").Uint()
}

func stageArchiveAfterLink(file *os.File, before fs.FileInfo, links uint64) (fs.FileInfo, bool) {
	// A successful link or unlink changes the link count and ctime. Every
	// other recorded property must still match the inspected file.
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil, false
	}
	oldStat, newStat := stageStat(before), stageStat(after)
	return after, newStat.FieldByName("Nlink").Uint() == links &&
		oldStat.FieldByName("Uid").Equal(newStat.FieldByName("Uid")) &&
		oldStat.FieldByName("Gid").Equal(newStat.FieldByName("Gid"))
}

func linkStageArchive(file, parent *os.File) error {
	// Linux amd64 linkat follows the kernel descriptor link itself. The
	// candidate pathname can no longer select an inode for publication.
	// The syscall signature differs on Windows, where assembly is refused.
	link, ok := any(syscall.Syscall6).(func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr) (uintptr, uintptr, syscall.Errno))
	if !ok {
		return errArchivePublication
	}
	from, err := syscall.BytePtrFromString(stageDescriptorPath(file))
	if err != nil {
		return errArchivePublication
	}
	to, err := syscall.BytePtrFromString(archiveName)
	if err != nil {
		return errArchivePublication
	}
	var pinned runtime.Pinner
	pinned.Pin(from)
	pinned.Pin(to)
	defer pinned.Unpin()
	_, _, errno := link(linuxLinkAt, 0, uintptr(unsafe.Pointer(from)), parent.Fd(), uintptr(unsafe.Pointer(to)), linuxFollowLinkAt, 0)
	runtime.KeepAlive(file)
	runtime.KeepAlive(parent)
	if errno != 0 {
		return errArchivePublication
	}
	return nil
}

func writeStageArchive(file *os.File, raw []byte) (fs.FileInfo, error) {
	writeErr := writeStageBytes(file, raw)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errArchivePublication
	}
	return info, writeErr
}

func writeStageBytes(dst io.Writer, raw []byte) error {
	if n, err := dst.Write(raw); n != len(raw) || err != nil {
		return errArchivePublication
	}
	return nil
}

func inspectStageArchive(ctx context.Context, name string, identity trust.Archive, inv runtimeInventory) error {
	actual, entries, err := trust.InspectArchive(ctx, name, "zip")
	if err != nil || actual != identity || len(entries) != len(inv.Members) {
		return errArchiveInspection
	}
	for i, member := range inv.ordered() {
		if entries[i] != member.Entry {
			return errArchiveInspection
		}
	}
	return stageComponentFit(inv, actual)
}

// Notice archive names approved for linux/amd64 with the glibc-2.35 target.
var approvedStageNotices = [...]string{
	"COPYRIGHT",
	"src/backend/bootstrap/bootparse.c",
	"src/backend/bootstrap/bootparse.h",
	"src/backend/lib/hyperloglog.c",
	"src/backend/lib/rbtree.c",
	"src/backend/optimizer/geqo/geqo_copy.c",
	"src/backend/regex/COPYRIGHT",
	"src/backend/regex/regc_color.c",
	"src/backend/regex/regc_cvec.c",
	"src/backend/regex/regc_lex.c",
	"src/backend/regex/regc_locale.c",
	"src/backend/regex/regc_nfa.c",
	"src/backend/regex/regcomp.c",
	"src/backend/regex/rege_dfa.c",
	"src/backend/regex/regerror.c",
	"src/backend/regex/regexec.c",
	"src/backend/regex/regfree.c",
	"src/backend/snowball/README",
	"src/backend/utils/adt/cash.c",
	"src/backend/utils/adt/geo_ops.c",
	"src/backend/utils/adt/inet_cidr_ntop.c",
	"src/backend/utils/adt/inet_net_pton.c",
	"src/backend/utils/adt/like_match.c",
	"src/backend/utils/adt/numutils.c",
	"src/backend/utils/hash/dynahash.c",
	"src/backend/utils/mb/README",
	"src/backend/utils/mb/Unicode/euc-jis-2004-std.txt",
	"src/backend/utils/mb/Unicode/sjis-0213-2004-std.txt",
	"src/backend/utils/mb/conversion_procs/README.euc_jp",
	"src/backend/utils/mb/conversion_procs/euc_tw_and_big5/big5.c",
	"src/backend/utils/mb/wstrcmp.c",
	"src/backend/utils/mb/wstrncmp.c",
	"src/bin/pg_controldata/pg_controldata.c",
	"src/common/d2s.c",
	"src/common/d2s_full_table.h",
	"src/common/d2s_intrinsics.h",
	"src/common/f2s.c",
	"src/common/hashfn.c",
	"src/common/md5.c",
	"src/common/md5_int.h",
	"src/common/ryu_common.h",
	"src/common/sha2.c",
	"src/common/sha2_int.h",
	"src/common/unicode/README",
	"src/common/wchar.c",
	"src/include/common/shortest_dec.h",
	"src/include/lib/sort_template.h",
	"src/include/regex/regcustom.h",
	"src/include/regex/regex.h",
	"src/include/regex/regguts.h",
	"src/port/bsearch_arg.c",
	"src/port/getopt.c",
	"src/port/getopt_long.c",
	"src/port/inet_aton.c",
	"src/port/inet_net_ntop.c",
	"src/port/mkdtemp.c",
	"src/port/pgmkdirp.c",
	"src/port/pqsignal.c",
	"src/port/snprintf.c",
	"src/port/strlcat.c",
	"src/port/timingsafe_bcmp.c",
	"src/timezone/README",
	"src/timezone/data/tzdata.zi",
	"src/timezone/localtime.c",
	"src/timezone/private.h",
	"src/timezone/strftime.c",
	"src/timezone/tzfile.h",
	"src/timezone/tznames/README",
	"src/timezone/zic.c",
	"third-party/boost-1.0/LICENSE_1_0.txt",
	"third-party/icu-79.1/LICENSE",
	"third-party/snowball-2.2.0/COPYING",
}
