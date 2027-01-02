package install

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/store"
	"golang.org/x/sys/unix"
)

type updatePair struct {
	root, baseline, installationID string
	first, second                  Request
	oldSet, newSet                 trust.ComponentSet
	binaries                       localcell.Binaries
	token                          Token
	memories                       []updatePairMemory
}

// The last memory of a pair was deleted again.
type updatePairMemory struct{ id, content string }

// The command measures the version in the same way.
var updatePairPostgresNumber = regexp.MustCompile(`\b([0-9]+\.[0-9]+)(?:\.[0-9]+)?\b`)

func updatePairPostgres(line string) string {
	number := updatePairPostgresNumber.FindStringSubmatch(line)
	if number == nil {
		return ""
	}
	return number[1]
}

func newUpdatePair(t *testing.T) updatePair {
	t.Helper()
	started := time.Now()
	shortRootParent(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_RUNTIME", "local")
	first, oldSet, second, newSet := updatePairSets(t)
	if err := checkUpdatePair(oldSet, newSet); err != nil {
		t.Fatal(err)
	}
	parent := shortTempDir(t)
	pair := updatePair{
		root: filepath.Join(parent, "cell"), baseline: filepath.Join(parent, "baseline"),
		first: first, second: second, oldSet: oldSet, newSet: newSet,
	}
	pair.first.Root, pair.second.Root = pair.root, pair.root
	t.Cleanup(func() {
		if errors.Join(removeUpdatePairTree(pair.root), removeUpdatePairTree(pair.baseline)) != nil {
			t.Error("cannot remove paired fixture trees")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	got, err := Install(ctx, pair.first)
	if err != nil || got.InstallationID == "" || got.AccountID == "" {
		t.Fatal("paired fixture installation failed")
	}
	pair.installationID = got.InstallationID
	active := serviceActiveRecord(t, pair.root)
	g, err := trust.LoadGeneration(pair.root, active.Generation)
	removeMust(t, err)
	if g.Tag != pair.oldSet.ReleaseTag || g.Sequence != pair.oldSet.ReleaseSequence {
		t.Fatal("paired fixture did not select the first release")
	}
	var schema uint64
	var postgres string
	for _, c := range g.Components {
		switch c.Component.Role {
		case "server":
			schema = c.Component.Schema.Target
		case "postgresql":
			postgres = c.Component.Version
		}
	}
	cfg, err := configuration(pair.root, g)
	removeMust(t, err)
	pair.binaries = cfg.Binaries
	cell, err := localcell.New(cfg)
	removeMust(t, err)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			cleanup, cancelCleanup := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancelCleanup()
			if cell.Stop(cleanup) != nil {
				t.Error("cannot stop paired fixture after setup failure")
			}
		}
	})
	if cell.Start(ctx) != nil {
		t.Fatal("paired fixture did not start")
	}
	i, err := cell.Inspect(ctx)
	if err != nil || i.Manifest == nil || i.Manifest.AccountID != got.AccountID ||
		schema == 0 || uint64(i.Manifest.LastVerifiedSchemaVersion) != schema {
		t.Fatal("paired fixture did not verify the default account and schema")
	}
	if postgres == "" || updatePairPostgres(i.Manifest.PostgreSQLVersion) != postgres {
		t.Fatal("paired fixture signed another PostgreSQL version than the cell has measured")
	}
	pair.token = got.AgentToken
	pair.memories = seedUpdatePair(ctx, t, i.Manifest.Ports.ServerAPI, got.AgentToken.Reveal())
	if cell.Stop(ctx) != nil {
		t.Fatal("paired fixture did not stop cleanly")
	}
	i, err = cell.Inspect(ctx)
	if err != nil || i.Interrupted != nil {
		t.Fatal("paired fixture stop left an unknown state")
	}
	for _, p := range i.Processes {
		if p.Alive {
			t.Fatal("paired fixture stop left a live process")
		}
	}
	stopped = true
	t.Logf("update pair took %s", time.Since(started))
	copied := time.Now()
	if copyUpdatePairTree(pair.root, pair.baseline) != nil {
		t.Fatal("cannot copy the original stopped fixture")
	}
	t.Logf("update copy took %s", time.Since(copied))
	return pair
}

func updatePairSets(t *testing.T) (Request, trust.ComponentSet, Request, trust.ComponentSet) {
	t.Helper()
	oldTree, oldPack := os.Getenv("WITSELF_UPDATE_OLD_TREE"), os.Getenv("WITSELF_UPDATE_OLD_PACK")
	newTree, newPack := os.Getenv("WITSELF_UPDATE_NEW_TREE"), os.Getenv("WITSELF_UPDATE_NEW_PACK")
	if oldTree != "" || oldPack != "" || newTree != "" || newPack != "" {
		first, oldSet := packedHandoverSet(t, oldTree, oldPack)
		second, newSet := packedHandoverSet(t, newTree, newPack)
		return first, oldSet, second, newSet
	}
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		t.Skip("NOT RUN: no PostgreSQL binaries")
	}
	line, err := exec.CommandContext(t.Context(), filepath.Join(pg, "postgres"), "--version").Output()
	version := updatePairPostgres(string(line))
	if err != nil || version == "" {
		t.Fatal("cannot read the version of the given PostgreSQL")
	}
	first, oldSet := fixture(t, "")
	for index := range oldSet.Platforms[0].Components {
		c := &oldSet.Platforms[0].Components[index]
		if c.Role == "postgresql" {
			fixtureArchive(t, first.SetDir, pg, "", c)
			postgres := *c.PostgreSQL
			postgres.Version = version
			c.Version, c.PostgreSQL = version, &postgres
		}
	}
	first.ReleaseTag = oldSet.ReleaseTag
	buildUpdatePairPrograms(t, first.SetDir, &oldSet)
	writeSet(t, first.SetDir, oldSet)

	second := first
	second.SetDir, second.ReleaseTag = t.TempDir(), "v1.2.4"
	for _, name := range []string{"delegation.json", "delegation.json.sig.json", "postgresql.zip"} {
		releaseArchive(t, filepath.Join(first.SetDir, name), filepath.Join(second.SetDir, name))
	}
	newSet := oldSet
	newSet.ReleaseTag = second.ReleaseTag
	newSet.ReleaseSequence++
	newSet.Platforms = append([]trust.Platform(nil), oldSet.Platforms...)
	newSet.Platforms[0].Components = append([]trust.Component(nil), oldSet.Platforms[0].Components...)
	buildUpdatePairPrograms(t, second.SetDir, &newSet)
	writeSet(t, second.SetDir, newSet)
	return first, oldSet, second, newSet
}

func buildUpdatePairPrograms(t *testing.T, dir string, set *trust.ComponentSet) {
	t.Helper()
	build := t.TempDir()
	version := strings.TrimPrefix(set.ReleaseTag, "v")
	const versionSymbol = "github.com/witwave-ai/witself/internal/version.Version"
	cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-X="+versionSymbol+"="+version, "-o", build+"/",
		"./cmd/witself", "./cmd/witself-server", "./cmd/witself-worker", "./cmd/witself-service-host")
	cmd.Dir = "../../.."
	for _, name := range []string{"PATH", "HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "TMPDIR", "GOMAXPROCS"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	if cmd.Run() != nil {
		t.Fatal("cannot build paired fixture programs")
	}
	target := uint64(store.SchemaVersion())
	schema := trust.Schema{Target: target, AcceptedMin: target, AcceptedMax: target}
	for i := range set.Platforms[0].Components {
		c := &set.Platforms[0].Components[i]
		c.Schema = schema
		if c.Role == "postgresql" {
			continue
		}
		name := "witself"
		if c.Role != "app" {
			name += "-" + strings.ReplaceAll(c.Role, "_", "-")
		}
		archive := filepath.Join(dir, c.Role+".zip")
		if writeUpdatePairArchive(archive, c.Role+"/"+name, filepath.Join(build, name)) != nil {
			t.Fatal("cannot pack paired fixture program")
		}
		var err error
		c.Archive, c.Inventory, err = trust.InspectArchive(t.Context(), archive, "zip")
		removeMust(t, err)
		c.Version = version
		c.Ownership.PrivatePayloadPaths = []string{c.Inventory[0].Path}
	}
}

func writeUpdatePairArchive(path, member, source string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	pack := zip.NewWriter(out)
	header := &zip.FileHeader{Name: member, Method: zip.Store}
	header.SetMode(0o755)
	w, err := pack.CreateHeader(header)
	if err == nil {
		_, err = io.Copy(w, in)
	}
	return errors.Join(err, pack.Close(), out.Close())
}

func checkUpdatePair(oldSet, newSet trust.ComponentSet) error {
	if oldSet.ReleaseTag == newSet.ReleaseTag || newSet.ReleaseSequence <= oldSet.ReleaseSequence {
		return errors.New("paired release versions do not advance")
	}
	old, next := make(map[string]trust.Component), make(map[string]trust.Component)
	for _, c := range oldSet.Platforms[0].Components {
		old[c.Role] = c
	}
	for _, c := range newSet.Platforms[0].Components {
		next[c.Role] = c
	}
	oldPG, nextPG := old["postgresql"], next["postgresql"]
	if oldPG.PostgreSQL == nil || !reflect.DeepEqual(oldPG.PostgreSQL, nextPG.PostgreSQL) ||
		oldPG.Archive != nextPG.Archive || !slices.Equal(oldPG.Inventory, nextPG.Inventory) {
		return errors.New("paired releases must use the same PostgreSQL")
	}
	for _, role := range []string{"app", "server", "worker", "service_host"} {
		if !differentUpdatePairProgram(old[role], next[role]) {
			return errors.New("paired release has an unchanged " + role + " program")
		}
	}
	return nil
}

func differentUpdatePairProgram(old, next trust.Component) bool {
	var a, b string
	for _, member := range old.Inventory {
		if member.Executable {
			a = member.SHA256
			break
		}
	}
	for _, member := range next.Inventory {
		if member.Executable {
			b = member.SHA256
			break
		}
	}
	return a != "" && b != "" && a != b && old.Version != next.Version
}

// The token is held only in memory. The local server's capture and deletion
// handlers write through the shipped store, including a genuine tombstone.
func seedUpdatePair(ctx context.Context, t *testing.T, port int, token string) []updatePairMemory {
	t.Helper()
	api := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	var deleted string
	var memories []updatePairMemory
	for i, content := range []string{"Café Ελληνικά", "日本語 🐘", strings.Repeat("large 雪 ", 16*1024), "Supprimé"} {
		result, err := client.CaptureMemory(ctx, api, token, client.CaptureMemoryInput{
			Content: content, Kind: "observation", CaptureReason: "explicit", IdempotencyKey: "pair-row-" + strconv.Itoa(i),
			Evidence: []client.MemoryEvidenceInput{{Type: "conversation", State: "unavailable", UnavailableReason: "not_recorded"}},
		})
		if err != nil || result.Memory.ID == "" || result.Memory.Content != content || result.Memory.Version != 1 {
			t.Fatal("paired data row was not captured")
		}
		deleted = result.Memory.ID
		memories = append(memories, updatePairMemory{deleted, content})
	}
	preview, err := client.PreviewDeleteMemory(ctx, api, token, deleted)
	if err != nil || preview.MemoryID != deleted || preview.PriorVersion != 1 || preview.Blocked {
		t.Fatal("paired deletion preview failed")
	}
	result, err := client.DeleteMemory(ctx, api, token, client.DeleteMemoryInput{
		MemoryID: deleted, ExpectedVersion: preview.PriorVersion, ScrubSetRevision: preview.ScrubSetRevision,
		IdempotencyKey: "pair-row-delete", DirectUserAuthorized: true,
	})
	if err != nil || !result.Applied || result.MemoryID != deleted || result.DeletedAt == nil {
		t.Fatal("paired row was not deleted")
	}
	return memories
}

func (p updatePair) stage(ctx context.Context, t *testing.T) trust.Generation {
	t.Helper()
	g := stageHandoverSet(ctx, t, p.second)
	if g.Tag != p.newSet.ReleaseTag || g.Sequence != p.newSet.ReleaseSequence {
		t.Fatal("paired fixture did not stage the second release")
	}
	return g
}

// Release receipts name the original absolute root. Keep a cold copy at a
// sibling and restore it to that root before each independent cut.
func (p updatePair) reset(t *testing.T) {
	t.Helper()
	started := time.Now()
	if removeUpdatePairTree(p.root) != nil || copyUpdatePairTree(p.baseline, p.root) != nil {
		t.Fatal("cannot restore the stopped paired fixture")
	}
	t.Logf("update copy took %s", time.Since(started))
}

func removeUpdatePairTree(root string) error {
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return os.Chmod(path, 0o700)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return errors.Join(err, os.RemoveAll(root))
}

func copyUpdatePairTree(source, target string) error {
	from, err := os.Lstat(source)
	if err != nil {
		return err
	}
	parent, err := os.Stat(filepath.Dir(target))
	if err != nil {
		return err
	}
	device := from.Sys().(*syscall.Stat_t).Dev
	if !from.IsDir() || device != parent.Sys().(*syscall.Stat_t).Dev {
		return errors.New("fixture copy requires one file system")
	}
	var dirs []string
	var modes []fs.FileMode
	err = filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		i, err := entry.Info()
		if err != nil {
			return err
		}
		if i.Sys().(*syscall.Stat_t).Dev != device {
			return errors.New("fixture copy crossed a file system")
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(target, rel)
		switch {
		case i.IsDir():
			dirs, modes = append(dirs, dest), append(modes, i.Mode().Perm())
			return os.Mkdir(dest, 0o700)
		case i.Mode().Type() == fs.ModeSymlink:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, dest)
		case i.Mode().IsRegular():
			return copyUpdatePairMember(path, dest, i.Mode().Perm())
		default:
			return errors.New("fixture copy found an unexpected member type")
		}
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i], modes[i]); err != nil {
			return err
		}
	}
	return nil
}

func copyUpdatePairMember(source, target string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	// Preserve fixture-generated credential leaves as opaque kernel copies,
	// including on file systems without reflink support.
	if err := unix.IoctlFileClone(int(out.Fd()), int(in.Fd())); err != nil {
		for {
			n, err := unix.Sendfile(int(out.Fd()), int(in.Fd()), nil, 1<<20)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				return errors.Join(err, out.Close())
			}
			if n == 0 {
				break
			}
		}
	}
	return errors.Join(out.Chmod(mode), out.Close())
}

func TestUpdatePairCopy(t *testing.T) {
	parent := t.TempDir()
	pair := updatePair{root: filepath.Join(parent, "active"), baseline: filepath.Join(parent, "baseline")}
	dir := filepath.Join(pair.baseline, "dir")
	member := filepath.Join(dir, "row")
	removeMust(t, os.MkdirAll(dir, 0o700))
	removeMust(t, os.WriteFile(member, []byte("row before"), 0o640))
	removeMust(t, os.Chmod(member, 0o640))
	removeMust(t, os.Symlink("dir/row", filepath.Join(pair.baseline, "entry")))
	removeMust(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() {
		if errors.Join(removeUpdatePairTree(pair.root), removeUpdatePairTree(pair.baseline)) != nil {
			t.Error("cannot remove copy test trees")
		}
	})
	pair.reset(t)
	path := filepath.Join(pair.root, "dir", "row")
	info, err := os.Stat(path)
	removeMust(t, err)
	before, err := os.Stat(member)
	removeMust(t, err)
	if os.SameFile(info, before) {
		t.Fatal("fixture copy reused the source file")
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatal("fixture copy changed the file mode")
	}
	dirInfo, err := os.Stat(filepath.Join(pair.root, "dir"))
	removeMust(t, err)
	if dirInfo.Mode().Perm() != 0o500 {
		t.Fatal("fixture copy changed the directory mode")
	}
	link, err := os.Readlink(filepath.Join(pair.root, "entry"))
	removeMust(t, err)
	if link != "dir/row" {
		t.Fatal("fixture copy changed the relative entry")
	}
	removeMust(t, os.WriteFile(path, []byte("row after"), 0o640))
	pair.reset(t)
	if string(fixtureBytes(t, path)) != "row before" {
		t.Fatal("fixture reset did not restore the original bytes")
	}
}

const updatePictureEntryPending = ".witself-service-host.next"

type updatePictureFile struct {
	mode   fs.FileMode
	digest [sha256.Size]byte
}

type updatePicture struct {
	files            map[string]updatePictureFile
	processes        map[int]string
	processesKnown   bool
	databaseMeasured bool
	rows             map[string][sha256.Size]byte
	settings         map[string]string
	selected         string
	projectionsAgree bool
}

// takeUpdatePictureFiles only observes the installation. PostgreSQL storage is observed
// logically by takeUpdatePicture. The configuration files and directory mode
// are still part of this view, as are incomplete publication names.
func takeUpdatePictureFiles(t *testing.T, root string) updatePicture {
	t.Helper()
	picture := updatePicture{files: make(map[string]updatePictureFile)}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if strings.HasPrefix(name, "pg/") && !slices.Contains([]string{
			"pg/PG_VERSION", "pg/postgresql.conf", "pg/postgresql.auto.conf", "pg/pg_hba.conf", "pg/pg_ident.conf", "pg/postmaster.pid",
		}, name) || strings.HasPrefix(name, "logs/") || strings.HasPrefix(name, "home/") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		observed := updatePictureFile{mode: info.Mode()}
		switch {
		case entry.Type()&os.ModeSymlink != 0:
			value, err := os.Readlink(path)
			if err != nil {
				return err
			}
			observed.digest = sha256.Sum256([]byte(value))
		case info.Mode().IsRegular() && !updatePicturePrivate(name):
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			hash := sha256.New()
			_, err = io.Copy(hash, f)
			if err := errors.Join(err, f.Close()); err != nil {
				return err
			}
			hash.Sum(observed.digest[:0])
		}
		picture.files[name] = observed
		return nil
	}); err != nil {
		t.Fatal("installation file observations are unknown")
	}
	picture.processes, picture.processesKnown = updatePictureProcesses(root)
	picture.selected, picture.projectionsAgree = updatePictureSelection(root)
	return picture
}

func updatePicturePrivate(name string) bool {
	leaf := filepath.Base(name)
	name = "/" + name
	// Logs, home, and private credentials may contain bearer values. Preserve
	// credential leaves as mode and type observations without opening them.
	// These pending names share the publisher used for control and database
	// passwords. A filename alone does not prove their contents are public.
	credentialPending := strings.HasPrefix(leaf, ".pending-") &&
		(filepath.Dir(name) == "/run" || filepath.Dir(name) == "/service")
	return credentialPending || strings.Contains(name, "/credentials/") || strings.Contains(name, "/tokens/") ||
		strings.Contains(leaf, ".secret") || strings.Contains(leaf, ".token") ||
		strings.Contains(leaf, ".password") || strings.HasSuffix(leaf, ".sops") ||
		strings.HasSuffix(leaf, ".pem") || strings.HasSuffix(leaf, ".key") || leaf == ".credentials.yaml"
}

// ReadActivationPairs validates the selection without reconciling it.
func updatePictureSelection(root string) (selected string, agree bool) {
	var manifest localcell.Manifest
	data, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.InstallationID == "" {
		return "", false
	}
	pairs, err := trust.ReadActivationPairs(root, manifest.InstallationID)
	if err != nil {
		return "", false
	}
	selected = pairs.Active.Generation
	generation, err := trust.LoadGeneration(root, selected)
	if err != nil {
		return selected, false
	}
	entry, err := os.Readlink(filepath.Join(root, repairEntryName))
	if err != nil || entry != filepath.Join("payload", selected, filepath.FromSlash(generation.Host)) {
		return selected, false
	}
	binding, kind, err := readServiceBinding(root)
	if err != nil || kind == bindingDamaged {
		return selected, false
	}
	if kind == bindingRecord {
		return selected, binding.Generation == selected && binding.ActivationRevision == pairs.Active.Revision
	}
	_, err = os.Lstat(filepath.Join(root, removeDescriptor))
	return selected, errors.Is(err, os.ErrNotExist)
}

// A process is attributable by its working directory, executable or an
// absolute argument inside the installation. Start time brackets these reads
// so a recycled process number cannot make another process look attributable.
// On a shared host an unrelated program of this user can hide its places for a
// moment while it starts, so an incomplete list without a finding is taken again.
func updatePictureProcesses(root string) (found map[int]string, complete bool) {
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		found, complete = listUpdatePictureProcesses(root)
		if complete || len(found) != 0 || time.Now().After(end) {
			return found, complete
		}
	}
}

func listUpdatePictureProcesses(root string) (map[int]string, bool) {
	found := make(map[int]string)
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return found, false
	}
	complete := true
	self, err := updatePictureProcessIdentity("/proc/self")
	if err != nil {
		return found, false
	}
	inside := func(path string) bool {
		path = strings.TrimSuffix(path, " (deleted)")
		return path == root || strings.HasPrefix(path, root+"/")
	}
	uid := strconv.Itoa(os.Geteuid())
	for _, dir := range dirs {
		pid, err := strconv.Atoi(dir.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		path := filepath.Join("/proc", dir.Name())
		before, statusErr := updatePictureProcessIdentity(path)
		if statusErr != nil {
			complete = complete && errors.Is(statusErr, os.ErrNotExist)
			continue
		}
		if before == "" {
			continue
		}
		ours, ownerErr := updatePictureProcessOwner(path, uid)
		if ownerErr == nil && !ours {
			continue
		}
		cwd, cwdErr := updatePictureLink(filepath.Join(path, "cwd"))
		exe, exeErr := updatePictureLink(filepath.Join(path, "exe"))
		args, argsErr := os.ReadFile(filepath.Join(path, "cmdline"))
		after, statusErr := updatePictureProcessIdentity(path)
		if errors.Is(statusErr, os.ErrNotExist) || statusErr == nil && after == "" {
			continue
		}
		if statusErr != nil || before != after || ownerErr != nil {
			complete = false
			continue
		}
		argumentFound := false
		for argument := range strings.SplitSeq(string(args), "\x00") {
			for part := range strings.FieldsFuncSeq(argument, func(r rune) bool { return r == '=' || r == '\'' || r == '"' }) {
				if inside(part) {
					argumentFound = true
				}
			}
		}
		if inside(cwd) || inside(exe) || argumentFound {
			found[pid] = before
			continue
		}
		// The installation was made by this test. A login's service manager and
		// session hide their places from their own user, and are older than it.
		if (cwdErr != nil || exeErr != nil || argsErr != nil) && !updatePictureStartedBefore(before, self) {
			complete = false
		}
	}
	return found, complete
}

// updatePictureLink gives nothing for a process that is not dumpable, such as
// the session of a login that began during the test. The kernel refuses its
// links and shows them as root's. The exec of a readable program makes a process
// dumpable, and no program of an installation turns that off, so such a process
// is none of it. The census of the product has the same rule (processSurvey.link).
func updatePictureLink(path string) (string, error) {
	text, err := os.Readlink(path)
	if errors.Is(err, fs.ErrPermission) {
		info, statErr := os.Lstat(path)
		if statErr == nil && info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return "", nil
		}
	}
	return text, err
}

func updatePictureStartedBefore(process, reference string) bool {
	first, err := strconv.ParseUint(process, 10, 64)
	second, referenceErr := strconv.ParseUint(reference, 10, 64)
	return err == nil && referenceErr == nil && first < second
}

func updatePictureProcessIdentity(path string) (string, error) {
	stat, err := os.ReadFile(filepath.Join(path, "stat"))
	if err != nil {
		return "", err
	}
	index := strings.LastIndex(string(stat), ") ")
	if index < 0 {
		return "", errors.New("process identity unknown")
	}
	fields := strings.Fields(string(stat[index+2:]))
	if len(fields) < 20 {
		return "", errors.New("process identity unknown")
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return "", nil
	}
	return fields[19], nil
}

func updatePictureProcessOwner(path, uid string) (bool, error) {
	status, err := os.ReadFile(filepath.Join(path, "status"))
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "Uid:"); ok {
			fields := strings.Fields(value)
			if len(fields) == 4 {
				return fields[0] == uid || fields[1] == uid, nil
			}
		}
	}
	return false, errors.New("process owner unknown")
}

var updatePictureHex = regexp.MustCompile(`[[:xdigit:]]{64}`)

func updatePictureFileName(name string) string {
	switch name {
	case repairEntryName:
		return "entry"
	case updatePictureEntryPending:
		return "entry pending"
	case "payload/handoff.json":
		return "handoff journal"
	case repairBinding:
		return "binding"
	case "manifest.json":
		return "manifest"
	case "journal/updates/current.json":
		return "retained reference"
	case "journal/maintenance.json":
		return "maintenance record"
	case ".":
		return "installation directory"
	}
	if updatePicturePrivate(name) {
		return "private file"
	}
	return "file " + strconv.Quote(updatePictureHex.ReplaceAllString(filepath.Base(name), "<hex>"))
}

// The exceptions concern named filesystem entries. They cannot hide a row,
// a process or the cold PostgreSQL settings from the comparison.
func compareUpdatePictures(before, after updatePicture, except ...string) []string {
	var differences []string
	files := make(map[string]updatePictureFile, len(before.files))
	maps.Copy(files, before.files)
	maps.Copy(files, after.files)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if slices.ContainsFunc(except, func(entry string) bool {
			return entry == name || strings.HasPrefix(name, entry+"/")
		}) {
			continue
		}
		old, oldExists := before.files[name]
		newValue, exists := after.files[name]
		label := updatePictureFileName(name)
		switch {
		case !oldExists:
			differences = append(differences, label+" added")
		case !exists:
			differences = append(differences, label+" removed")
		case old.mode.Type() != newValue.mode.Type():
			differences = append(differences, label+" type changed")
		case old.mode != newValue.mode:
			differences = append(differences, label+" mode changed")
		}
		if oldExists && exists && old.mode.Type() == newValue.mode.Type() && old.digest != newValue.digest {
			differences = append(differences, label+" bytes changed")
		}
	}
	return append(differences, compareUpdatePictureData(before, after)...)
}

func compareUpdatePictureData(before, after updatePicture) []string {
	var differences []string
	if !before.processesKnown || !after.processesKnown {
		differences = append(differences, "installation processes unknown")
	}
	if !maps.Equal(before.processes, after.processes) {
		if len(after.processes) > 0 {
			differences = append(differences, "installation process left alive")
		} else {
			differences = append(differences, "installation process departed")
		}
	}
	if before.databaseMeasured != after.databaseMeasured {
		differences = append(differences, "database measurement missing")
	}
	settings := maps.Clone(before.settings)
	if settings == nil {
		settings = make(map[string]string)
	}
	maps.Copy(settings, after.settings)
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		old, oldExists := before.settings[name]
		newValue, exists := after.settings[name]
		if oldExists != exists || old != newValue {
			differences = append(differences, "PostgreSQL "+name+" changed")
		}
	}
	rows := maps.Clone(before.rows)
	if rows == nil {
		rows = make(map[string][sha256.Size]byte)
	}
	maps.Copy(rows, after.rows)
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		old, oldExists := before.rows[name]
		newValue, exists := after.rows[name]
		switch {
		case !oldExists:
			differences = append(differences, name+" added")
		case !exists:
			differences = append(differences, name+" removed")
		case old != newValue:
			differences = append(differences, name+" changed")
		}
	}
	return differences
}

func expectUpdatePictureUnchanged(t *testing.T, before, after updatePicture) {
	t.Helper()
	expectUpdatePictureExcept(t, before, after)
}

func expectUpdatePictureExcept(t *testing.T, before, after updatePicture, folders ...string) {
	t.Helper()
	if differences := compareUpdatePictures(before, after, folders...); len(differences) != 0 {
		t.Fatalf("update picture differs: %s", strings.Join(differences, "; "))
	}
}

func expectUpdatePictureSelected(t *testing.T, before, after updatePicture, expectedGeneration string) {
	t.Helper()
	if expectedGeneration == "" || before.selected == "" || !before.projectionsAgree ||
		expectedGeneration == before.selected || after.selected != expectedGeneration || !after.projectionsAgree {
		t.Fatal("successor selection and projections disagree")
	}
	if !before.databaseMeasured || !after.databaseMeasured || len(after.processes) != 0 {
		t.Fatal("successor database or stopped state was not established")
	}
	if differences := compareUpdatePictureData(before, after); len(differences) != 0 {
		t.Fatalf("selected successor changed the data or stopped state: %s", strings.Join(differences, "; "))
	}
}

var updatePictureControlKeys = []string{
	"Database system identifier", "Database cluster state", "pg_control version number", "Catalog version number",
	"max_connections setting", "max_worker_processes setting", "max_wal_senders setting",
	"max_prepared_xacts setting", "max_locks_per_xact setting",
}

type updatePicturePostgres struct {
	bin, workspace, role, database string
}

func takeUpdatePicture(t *testing.T, root, postgresBin string) updatePicture {
	t.Helper()
	began := time.Now()
	picture := takeUpdatePictureFiles(t, root)
	if !picture.processesKnown || len(picture.processes) != 0 {
		t.Fatal("cannot observe a cold database while installation processes are alive or unknown")
	}
	withUpdatePicturePostgres(t, root, postgresBin, func(ctx context.Context, pg updatePicturePostgres, settings map[string]string) {
		picture.rows = readUpdatePictureRows(ctx, t, pg, settings["Database system identifier"])
		picture.settings, picture.databaseMeasured = settings, true
	})
	t.Logf("picture elapsed %s", time.Since(began))
	return picture
}

func withUpdatePicturePostgres(t *testing.T, root, bin string, visit func(context.Context, updatePicturePostgres, map[string]string)) {
	t.Helper()
	if bin == "" {
		t.Skip("NOT RUN: no PostgreSQL binaries")
	}
	var manifest localcell.Manifest
	raw, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil || json.Unmarshal(raw, &manifest) != nil || manifest.Role == "" || manifest.Database == "" ||
		strings.ContainsFunc(manifest.Role, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
		t.Fatal("database fixture identity unknown")
	}
	dir, err := os.MkdirTemp(filepath.Dir(root), "p.")
	if err != nil {
		t.Fatal("cannot create the private database observation directory")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error("cannot remove the private database observation directory")
		}
	}()
	pg := updatePicturePostgres{bin: bin, workspace: dir, role: manifest.Role, database: manifest.Database}
	source, copyDir := filepath.Join(root, "pg"), filepath.Join(dir, "pg")
	if err := filepath.WalkDir(source, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !entry.Type().IsRegular() {
			return errors.New("database observation copy would reference an external object")
		}
		return err
	}); err != nil || copyUpdatePairTree(source, copyDir) != nil {
		t.Fatal("cannot copy the cold fixture database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	settings := readUpdatePictureControl(ctx, t, pg, copyDir)
	if settings["Database cluster state"] != "shut down" {
		t.Fatal("database fixture was not shut down")
	}

	// The copy keeps the measured data and uses a separate configuration. Its
	// socket is in a 0700 directory and there is no TCP listener. Disable the
	// original automatic configuration on the copy before PostgreSQL starts.
	config, hba := filepath.Join(dir, "postgresql.conf"), filepath.Join(dir, "pg_hba.conf")
	if err := os.Remove(filepath.Join(copyDir, "postgresql.auto.conf")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cannot isolate the copied database settings")
	}
	const observerConfig = "listen_addresses = ''\nautovacuum = off\nmax_logical_replication_workers = 0\n"
	if os.WriteFile(config, []byte(observerConfig), 0600) != nil ||
		os.WriteFile(hba, []byte("local all "+manifest.Role+" trust\n"), 0600) != nil {
		t.Fatal("cannot prepare the private database observation profile")
	}
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "postgres"), "-D", copyDir, "-c", "config_file="+config,
		"-c", "hba_file="+hba, "-c", "unix_socket_directories="+dir, "-c", "port=5432",
		"-c", "max_connections="+settings["max_connections setting"],
		"-c", "max_worker_processes="+settings["max_worker_processes setting"],
		"-c", "max_wal_senders="+settings["max_wal_senders setting"],
		"-c", "max_prepared_transactions="+settings["max_prepared_xacts setting"],
		"-c", "max_locks_per_transaction="+settings["max_locks_per_xact setting"])
	cmd.Env = pg.environment()
	if cmd.Start() != nil {
		t.Fatal("cannot start the copied database")
	}
	defer func() {
		if err := cmd.Process.Signal(syscall.SIGINT); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error("cannot request clean stop of the copied database")
		}
		if err := cmd.Wait(); err != nil {
			t.Error("copied database did not stop cleanly")
		}
	}()
	ready, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		result, err := pg.query(ready, pg.database, `SELECT current_setting('data_directory'), system_identifier, inet_server_addr() IS NULL FROM pg_control_system()`)
		if err == nil {
			want := [][]string{{copyDir, settings["Database system identifier"], "t"}}
			if !reflect.DeepEqual(result, want) {
				t.Fatal("PostgreSQL observer connected to the wrong database")
			}
			break
		}
		select {
		case <-ready.Done():
			t.Fatal("copied database did not become queryable")
		case <-tick.C:
		}
	}
	visit(ctx, pg, settings)
}

func readUpdatePictureControl(ctx context.Context, t *testing.T, pg updatePicturePostgres, dir string) map[string]string {
	t.Helper()
	cmd := exec.CommandContext(ctx, filepath.Join(pg.bin, "pg_controldata"), "-D", dir)
	cmd.Env = pg.environment()
	data, err := cmd.Output()
	if err != nil {
		t.Fatal("PostgreSQL control settings unknown")
	}
	settings := make(map[string]string, len(updatePictureControlKeys))
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, found := strings.Cut(line, ":")
		if !found || !slices.Contains(updatePictureControlKeys, key) {
			continue
		}
		value = strings.TrimSpace(value)
		if _, duplicate := settings[key]; duplicate || value == "" {
			t.Fatal("PostgreSQL control setting unknown")
		}
		if key != "Database cluster state" {
			if _, err := strconv.ParseUint(value, 10, 64); err != nil {
				t.Fatal("PostgreSQL numeric control setting unknown")
			}
		}
		settings[key] = value
	}
	if len(settings) != len(updatePictureControlKeys) {
		t.Fatal("PostgreSQL control settings incomplete")
	}
	return settings
}

func (pg updatePicturePostgres) environment() []string {
	return []string{"LC_ALL=C", "HOME=" + pg.workspace, "TMPDIR=" + pg.workspace, "PATH=" + pg.bin,
		"PGPASSFILE=" + filepath.Join(pg.workspace, "pgpass.disabled"), "PGCONNECT_TIMEOUT=2", "PGCLIENTENCODING=UTF8",
		"PGOPTIONS=-c timezone=UTC -c datestyle=ISO,YMD -c intervalstyle=iso_8601 -c bytea_output=hex -c search_path=pg_catalog"}
}

func (pg updatePicturePostgres) query(ctx context.Context, database, script string) ([][]string, error) {
	// The database name is data. Pass it as one libpq keyword value even if
	// it contains an equals sign or resembles a URL.
	quote := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	db := "dbname='" + quote.Replace(database) + "'"
	cmd := exec.CommandContext(ctx, filepath.Join(pg.bin, "psql"), "-X", "-w", "-q", "--csv", "-t", "-v", "ON_ERROR_STOP=1",
		"-h", pg.workspace, "-p", "5432", "-U", pg.role, "-d", db)
	cmd.Env = pg.environment()
	cmd.Stdin = strings.NewReader(script + "\n")
	data, err := cmd.Output()
	if err != nil {
		return nil, errors.New("private database query failed")
	}
	reader := csv.NewReader(bytes.NewReader(data))
	return reader.ReadAll()
}

// Each SELECT first emits a table marker, then a digest and ordinal for
// each row. Canonical row text is sorted under the C collation. ONLY keeps
// inherited rows at their own tables. The inner SELECT gives a sequence, which
// has no row type of its own, the shape of a row as well. Relation identifiers are SQL-quoted
// by PostgreSQL, and values stay inside PostgreSQL.
const updatePictureDatabaseRows = `SELECT format($observer$
 SELECT %1$L::text AS schema_name, %2$L::text AS table_name, %3$L::text AS table_type, 0::bigint AS ordinal, ''::text AS digest
 UNION ALL
 SELECT %1$L, %2$L, %3$L, row_number() OVER (ORDER BY content COLLATE "C"),
        encode(sha256(convert_to(content, 'UTF8')), 'hex')
 FROM (SELECT to_jsonb(source)::text AS content FROM (SELECT * FROM ONLY %1$I.%2$I) AS source) AS contents
 ORDER BY 4
 $observer$, n.nspname, c.relname, c.relkind)
 FROM pg_class AS c JOIN pg_namespace AS n ON n.oid=c.relnamespace
 WHERE c.relkind IN ('r','p','m','S') AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
 ORDER BY n.nspname COLLATE "C", c.relname COLLATE "C"
 \gexec`

func readUpdatePictureRows(ctx context.Context, t *testing.T, pg updatePicturePostgres, system string) map[string][sha256.Size]byte {
	t.Helper()
	// No stored rights and the written default are one state. PostgreSQL writes
	// the default out when it grants a right, also when that right goes again.
	const databases = `SELECT datname, datallowconn, encode(sha256(convert_to(((to_jsonb(d)-'datfrozenxid'-'datminmxid')||
  jsonb_build_object('datacl', COALESCE(d.datacl, acldefault('d', d.datdba))::text))::text, 'UTF8')), 'hex')
 FROM pg_database AS d ORDER BY datname COLLATE "C"`
	dbs, err := pg.query(ctx, pg.database, databases)
	if err != nil || len(dbs) == 0 {
		t.Fatal("database inventory unknown")
	}
	observed := make(map[string][sha256.Size]byte)
	const roles = `SELECT encode(sha256(convert_to(to_jsonb(r)::text, 'UTF8')), 'hex') FROM pg_roles AS r ORDER BY rolname COLLATE "C"`
	principals, err := pg.query(ctx, pg.database, roles)
	if err != nil || len(principals) == 0 {
		t.Fatal("database role inventory unknown")
	}
	for index, row := range principals {
		if len(row) != 1 {
			t.Fatal("database role observation incomplete")
		}
		observed[fmt.Sprintf("database role %d", index+1)] = updatePictureDigest(t, row[0])
	}
	for index, db := range dbs {
		if len(db) != 3 {
			t.Fatal("database observation incomplete")
		}
		label := fmt.Sprintf("database %d", index+1)
		observed[label] = updatePictureDigest(t, db[2])
		if db[1] == "f" {
			continue
		}
		if db[1] != "t" {
			t.Fatal("database access state unknown")
		}
		identity, err := pg.query(ctx, db[0], `SELECT system_identifier, current_database(), inet_server_addr() IS NULL FROM pg_control_system()`)
		if err != nil || !reflect.DeepEqual(identity, [][]string{{system, db[0], "t"}}) {
			t.Fatal("database row source identity unknown")
		}
		rows, err := pg.query(ctx, db[0], updatePictureDatabaseRows)
		if err != nil {
			t.Fatal("database table rows unknown")
		}
		for _, row := range rows {
			if len(row) != 5 {
				t.Fatal("database row observation incomplete")
			}
			name := label + " " + strconv.Quote(updatePictureHex.ReplaceAllString(row[0]+"."+row[1], "<hex>"))
			if row[3] == "0" && row[4] == "" {
				observed[name] = sha256.Sum256([]byte(row[2]))
				continue
			}
			observed[name+" row "+row[3]] = updatePictureDigest(t, row[4])
		}
	}
	return observed
}

func updatePictureDigest(t *testing.T, encoded string) [sha256.Size]byte {
	t.Helper()
	var digest [sha256.Size]byte
	if n, err := hex.Decode(digest[:], []byte(encoded)); err != nil || n != len(digest) {
		t.Fatal("database row digest unknown")
	}
	return digest
}

func testUpdatePictureDatabaseRow(t *testing.T, root, bin string) {
	t.Helper()
	withUpdatePicturePostgres(t, root, bin, func(ctx context.Context, pg updatePicturePostgres, settings map[string]string) {
		if _, err := pg.query(ctx, pg.database, `CREATE TABLE public.pairlab_observation_probe (value text NOT NULL);
 INSERT INTO public.pairlab_observation_probe VALUES ('とき');`); err != nil {
			t.Fatal("cannot seed the private picture probe")
		}
		system := settings["Database system identifier"]
		before := updatePicture{processesKnown: true, databaseMeasured: true, rows: readUpdatePictureRows(ctx, t, pg, system)}
		if _, err := pg.query(ctx, pg.database, `UPDATE public.pairlab_observation_probe SET value = 'とけ';`); err != nil {
			t.Fatal("cannot change one private picture row")
		}
		after := updatePicture{processesKnown: true, databaseMeasured: true, rows: readUpdatePictureRows(ctx, t, pg, system)}
		got := compareUpdatePictureData(before, after)
		if len(got) != 1 || !strings.HasSuffix(got[0], ` "public.pairlab_observation_probe" row 1 changed`) {
			t.Fatal("database picture did not detect its single changed row")
		}
	})
}

// A right that was given and taken again leaves no difference, one that stays
// is one changed database.
func testUpdatePictureDatabaseGrant(t *testing.T, root, bin string) {
	t.Helper()
	withUpdatePicturePostgres(t, root, bin, func(ctx context.Context, pg updatePicturePostgres, settings map[string]string) {
		look := func(script string) updatePicture {
			t.Helper()
			if _, err := pg.query(ctx, pg.database, script); err != nil {
				t.Fatal("cannot change the rights of the private picture database")
			}
			rows := readUpdatePictureRows(ctx, t, pg, settings["Database system identifier"])
			return updatePicture{processesKnown: true, databaseMeasured: true, rows: rows}
		}
		before := look(`CREATE ROLE pairlab_observation_role NOLOGIN;`)
		name := `"` + strings.ReplaceAll(pg.database, `"`, `""`) + `"`
		after := look(`GRANT CONNECT ON DATABASE ` + name + ` TO pairlab_observation_role;`)
		got := compareUpdatePictureData(before, after)
		if len(got) != 1 || !regexp.MustCompile(`^database [0-9]+ changed$`).MatchString(got[0]) {
			t.Fatalf("database picture did not detect its single changed right: %q", got)
		}
		after = look(`DROP OWNED BY pairlab_observation_role;`)
		if got := compareUpdatePictureData(before, after); len(got) != 0 {
			t.Fatalf("database picture found a right that was taken again: %q", got)
		}
	})
}

func TestUpdatePictureUnchanged(t *testing.T) {
	root := t.TempDir()
	if os.WriteFile(filepath.Join(root, "manifest.json"), []byte("fixture"), 0600) != nil {
		t.Fatal("cannot write the unchanged picture's manifest")
	}
	before := takeUpdatePictureFiles(t, root)
	expectUpdatePictureUnchanged(t, before, takeUpdatePictureFiles(t, root))
}

const updatePictureLoginArg = "localcell-update-picture-login-child"

// TestUpdatePictureLoginChild hides its places from its own user, as the
// session of a login does, until its input ends.
func TestUpdatePictureLoginChild(t *testing.T) {
	if !slices.Contains(os.Args, updatePictureLoginArg) {
		return
	}
	if unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
		t.Fatal("cannot hide the login fixture")
	}
	_, _ = os.Stdout.WriteString("hidden\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestUpdatePictureLogin(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("NOT RUN: no process hides its places from root")
	}
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), "/proc/self/exe", "-test.run=^TestUpdatePictureLoginChild$", "--", updatePictureLoginArg)
	input, inputErr := cmd.StdinPipe()
	output, outputErr := cmd.StdoutPipe()
	if inputErr != nil || outputErr != nil || cmd.Start() != nil {
		t.Fatal("cannot start the login fixture")
	}
	t.Cleanup(func() {
		_ = input.Close()
		_, _ = io.Copy(io.Discard, output)
		if cmd.Wait() != nil {
			t.Error("cannot reap the login fixture")
		}
	})
	line := make([]byte, len("hidden\n"))
	if _, err := io.ReadFull(output, line); err != nil || string(line) != "hidden\n" {
		t.Fatal("the login fixture did not hide")
	}
	if _, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "cwd")); !errors.Is(err, fs.ErrPermission) {
		t.Fatal("the login fixture is not hidden")
	}
	if found, complete := updatePictureProcesses(t.TempDir()); len(found) != 0 || !complete {
		t.Fatalf("a login hides the processes of an installation: %d found, list complete %t", len(found), complete)
	}
}

func TestUpdatePictureNegative(t *testing.T) {
	for _, row := range []struct {
		name, want string
		change     func(*testing.T, string, string)
	}{
		{"record_byte", "handoff journal bytes changed", func(t *testing.T, _, record string) {
			if os.WriteFile(record, []byte("other"), 0600) != nil {
				t.Fatal("cannot change a handoff record byte image")
			}
		}},
		{"record_mode", "handoff journal mode changed", func(t *testing.T, _, record string) {
			if os.Chmod(record, 0640) != nil {
				t.Fatal("cannot change a handoff record mode")
			}
		}},
		{"left_process", "installation process left alive", func(t *testing.T, root, _ string) {
			// The cleanup closes input before reaping the child. Testing cancels
			// its context first, so keep that cancellation out of this exchange.
			cmd := exec.CommandContext(context.WithoutCancel(t.Context()), "/bin/cat")
			cmd.Dir = root
			input, err := cmd.StdinPipe()
			if err != nil || cmd.Start() != nil {
				t.Fatal("cannot start a process belonging to the picture fixture")
			}
			t.Cleanup(func() {
				if err := errors.Join(input.Close(), cmd.Wait()); err != nil {
					t.Error("cannot reap the picture fixture process")
				}
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "payload")
			record := filepath.Join(dir, "handoff.json")
			if os.Mkdir(dir, 0700) != nil || os.WriteFile(record, []byte("otHer"), 0600) != nil {
				t.Fatal("cannot create the picture fixture record")
			}
			before := takeUpdatePictureFiles(t, root)
			row.change(t, root, record)
			after := takeUpdatePictureFiles(t, root)
			if differences := compareUpdatePictures(before, after); !slices.Contains(differences, row.want) {
				t.Fatalf("picture missed the expected difference %q", row.want)
			}
		})
	}
	t.Run("row", func(t *testing.T) {
		name := `database 1 "public.fixture" row 1`
		before := updatePicture{processesKnown: true, databaseMeasured: true, rows: map[string][sha256.Size]byte{name: sha256.Sum256([]byte("以前"))}}
		after := updatePicture{processesKnown: true, databaseMeasured: true, rows: map[string][sha256.Size]byte{name: sha256.Sum256([]byte("以後"))}}
		if differences := compareUpdatePictures(before, after); !slices.Equal(differences, []string{name + " changed"}) {
			t.Fatal("picture missed the expected database row difference")
		}
	})
	t.Run("process_unknown", func(t *testing.T) {
		before, after := updatePicture{processesKnown: true}, updatePicture{}
		if differences := compareUpdatePictures(before, after); !slices.Equal(differences, []string{"installation processes unknown"}) {
			t.Fatal("picture accepted an unknown process census as stopped")
		}
	})
}
