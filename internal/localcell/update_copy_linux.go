package localcell

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	errUpdateCopyInvalid fixedCause = "localcell: update copy invalid"
	errUpdateCopyEffect  fixedCause = "localcell: update copy effect failed"
	updateCopyDirectory             = "copy"
	updateCopyPending               = ".pending-inventory"
	updateCopyChunk                 = 1 << 20
)

type updateCopyPhase uint8

const (
	updateCopyAbsent updateCopyPhase = iota
	updateCopyPartial
	updateCopyComplete
	updateCopyWitnessed
	updateCopyInvalid
)

type updateCopyReason uint8

const (
	updateCopyAbort updateCopyReason = iota + 1
	updateCopyDisposal
)

type updateCopyState struct {
	phase     updateCopyPhase
	inventory checkpointInventory
	members   map[string]unix.Stat_t
}

type updateCopyPlan struct {
	entries []checkpointEntry
	source  map[string]unix.Stat_t
}

var beforeUpdateCopyEffect func(string) error // cut immediately before an effect

func planUpdateCopy(ctx context.Context, c *Cell, installationID string) (*updateCopyPlan, error) {
	m, err := readManifestBy(ctx, c.cfg.Root, readUpdateColdRecord)
	if err != nil || m.InstallationID != installationID {
		return nil, errUpdateCopyInvalid
	}
	plan, err := c.planCheckpointWith(m, func(add func(string, bool, bool, int64) error) error {
		return walkUpdateColdPG(ctx, c.cfg.Root, syscall.Fstat, func(f *os.File, st *syscall.Stat_t) error {
			return add(f.Name(), st.Mode&unix.S_IFMT == unix.S_IFDIR, st.Mode&unix.S_IFMT == unix.S_IFREG, st.Size)
		}, nil)
	})
	if err != nil {
		return nil, errUpdateCopyInvalid
	}
	root, err := openUpdateColdReader(ctx, c.cfg.Root)
	if err != nil {
		return nil, errUpdateCopyInvalid
	}
	defer func() { _ = root.Close() }()
	p := &updateCopyPlan{entries: plan.entries, source: make(map[string]unix.Stat_t)}
	for _, e := range p.entries {
		if !checkpointVerifyPath(e.path) {
			return nil, errUpdateCopyInvalid
		}
		if e.directory {
			continue
		}
		st, err := updateCopyStat(root, e.path)
		if err != nil || st.Size != e.size || !updateCopyMember(st, st.Dev, false, e.size) {
			return nil, errUpdateCopyInvalid
		}
		p.source[e.path] = st
	}
	return p, nil
}

func updateCopyStat(parent *os.File, name string) (st unix.Stat_t, err error) {
	f, err := openUpdateCapacityEntry(parent, name, unix.O_PATH)
	if err != nil {
		return st, errUpdateCopyInvalid
	}
	defer func() { _ = f.Close() }()
	if unix.Fstat(int(f.Fd()), &st) != nil {
		return st, errUpdateCopyInvalid
	}
	return st, nil
}

func updateCopyMember(st unix.Stat_t, device uint64, directory bool, limit int64) bool {
	if uint64(st.Dev) != device || st.Uid != uint32(os.Geteuid()) {
		return false
	}
	if directory {
		return st.Mode == unix.S_IFDIR|0o700
	}
	return st.Mode == unix.S_IFREG|0o600 && st.Nlink == 1 && st.Size >= 0 && st.Size <= limit
}

func sameUpdateCopySource(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Uid == b.Uid && a.Mode == b.Mode &&
		a.Nlink == b.Nlink && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

type updateCopySession struct {
	ctx       context.Context
	store     updateStore
	key       updateTxnKey
	witness   updateColdWitness
	prep      updatePreparation
	fence     maintenanceFence
	parent    *os.File
	dir       *os.File
	budget    updateReserveRecord
	returned  uint64
	writing   bool
	inventory checkpointInventory
	template  []byte
}

func (s updateStore) withUpdateCopy(ctx context.Context, key updateTxnKey, w updateColdWitness, use func(*updateCopySession) error) error {
	if w.plan == nil {
		return errUpdateCopyInvalid
	}
	return s.withUpdateCopyReader(ctx, key, w, func(c *updateCopySession) error {
		c.inventory = checkpointInventory{Format: 1, CheckpointID: key.operation}
		for _, e := range w.plan.entries {
			item := checkpointInventoryEntry{Path: e.path, Type: "dir"}
			if !e.directory {
				item.Type, item.Size, item.SHA256 = "file", &e.size, strings.Repeat("0", 64)
			}
			c.inventory.Entries = append(c.inventory.Entries, item)
		}
		slices.SortFunc(c.inventory.Entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
		c.template, _ = json.Marshal(c.inventory)
		c.template = append(c.template, '\n')
		return use(c)
	})
}

func (s updateStore) withUpdateCopyReader(ctx context.Context, key updateTxnKey, w updateColdWitness, use func(*updateCopySession) error) error {
	return s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		if w.initial.source.cell != s.cell || w.initial.source.installationID != key.installation ||
			prep.Barrier != w.barrier || w.initial.pg.updateColdDurableDigest() != prep.SourceInventory {
			return errUpdateCopyInvalid
		}
		c := updateCopySession{ctx: ctx, store: s, key: key, witness: w, prep: prep, fence: prep.Fence, parent: parent}
		if err := c.checkCopyHolds(); err != nil {
			return err
		}
		// Only a proved missing basename classifies as absent.
		var st unix.Stat_t
		switch unix.Fstatat(int(parent.Fd()), updateCopyDirectory, &st, unix.AT_SYMLINK_NOFOLLOW) {
		case unix.ENOENT:
			return use(&c)
		case nil:
		default:
			return errUpdateCopyInvalid
		}
		dir, err := c.openDirectory(parent, updateCopyDirectory)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		c.dir = dir
		return use(&c)
	})
}

func (c *updateCopySession) checkCopyHolds() error {
	ctx := c.ctx
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.store.checkUpdateStore(ctx) {
		return errUpdateStoreScope
	}
	if err := c.witness.initial.source.checkUpdateColdHolds(ctx); err != nil {
		return err
	}
	if !updateCopyNamed(c.store.hold.directories[0], "journal/updates/"+c.key.operation, c.parent, true) ||
		c.dir != nil && !updateCopyNamed(c.parent, updateCopyDirectory, c.dir, true) {
		return errUpdateCopyInvalid
	}
	if c.writing {
		f, err := c.store.cell.readMaintenanceFenceWith(func(name string, dst any) error {
			return readUpdateColdRecord(ctx, name, dst)
		})
		if err != nil || f == nil || f.OperationID != c.fence.OperationID ||
			f.Generation != c.fence.Generation || !f.Since.Equal(c.fence.Since) {
			return errUpdateColdMaintenance
		}
	}
	return nil
}

func (c *updateCopySession) admitCopyEffects(ctx context.Context) error {
	log, err := c.store.cell.readUpdateLog(ctx)
	if err != nil || log.pending == nil || log.updateID != c.key.operation || log.tornTail || log.competing {
		return errUpdateCopyInvalid
	}
	c.writing = true
	return c.checkCopyHolds()
}

func updateCopyNamed(parent *os.File, name string, f *os.File, directory bool) bool {
	current, err := updateCopyStat(parent, name)
	var held unix.Stat_t
	return err == nil && unix.Fstat(int(f.Fd()), &held) == nil &&
		current.Dev == held.Dev && current.Ino == held.Ino && updateCopyMember(current, uint64(held.Dev), directory, held.Size)
}

func (c *updateCopySession) openDirectory(parent *os.File, name string) (*os.File, error) {
	f, err := openUpdateCapacityEntry(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOATIME)
	if err != nil {
		return nil, errUpdateCopyInvalid
	}
	if !updateCopyNamed(parent, name, f, true) {
		_ = f.Close()
		return nil, errUpdateCopyInvalid
	}
	return f, nil
}

func (c *updateCopySession) checkCopyTarget(parent, file *os.File) error {
	if parent != c.parent && parent != c.dir && !updateCopyNamed(c.dir, parent.Name(), parent, true) ||
		file != nil && !updateCopyNamed(parent, file.Name(), file, false) {
		return errUpdateCopyInvalid
	}
	return nil
}

func (c *updateCopySession) effect(stage string, parent, file *os.File, apply func() error) error {
	if beforeUpdateCopyEffect != nil && beforeUpdateCopyEffect(stage) != nil {
		return errUpdateCopyEffect
	}
	if err := c.checkCopyHolds(); err != nil {
		return err
	}
	if err := c.checkCopyTarget(parent, file); err != nil {
		return err
	}
	if apply() != nil {
		return errUpdateCopyEffect
	}
	return nil
}

func (c *updateCopySession) giveBack(n uint64, parent, file *os.File) error {
	ctx := c.ctx
	block := c.budget.BlockSize
	rounded := n + (block-n%block)%block
	if rounded > c.budget.WorkingBytes-c.returned {
		return errUpdateReserveInsufficient
	}
	if rounded == 0 {
		return nil
	}
	c.returned += rounded
	return c.store.shrinkUpdateReserve(ctx, c.key, c.returned, func() error {
		if err := c.checkCopyHolds(); err != nil {
			return err
		}
		return c.checkCopyTarget(parent, file)
	})
}

func (c *updateCopySession) makeDirectory(parent *os.File, name string) error {
	return c.effect("mkdir", parent, nil, func() error { return unix.Mkdirat(int(parent.Fd()), name, 0o700) })
}

func (c *updateCopySession) createCopyFile(parent *os.File, name, stage string) (f *os.File, err error) {
	err = c.effect(stage, parent, nil, func() error {
		fd, err := unix.Openat(int(parent.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
		if err == nil {
			f = os.NewFile(uintptr(fd), name)
		}
		return err
	})
	return f, err
}

func (c *updateCopySession) writeUpdateCopyChunk(parent, f *os.File, offset int64, raw []byte, writeStage, syncStage string) error {
	if err := c.giveBack(uint64(len(raw)), parent, f); err != nil {
		return err
	}
	// Claim real blocks before writing, including small files that ext4 could
	// otherwise keep inline. A cut during allocation leaves the logical size alone.
	if err := c.effect("allocate", parent, f, func() error {
		return unix.Fallocate(int(f.Fd()), unix.FALLOC_FL_KEEP_SIZE, offset, int64(len(raw)))
	}); err != nil {
		return err
	}
	if err := c.effect(writeStage, parent, f, func() error { _, err := f.Write(raw); return err }); err != nil {
		return err
	}
	// Force delayed allocation before releasing credit for the next chunk.
	return c.effect(syncStage, parent, f, f.Sync)
}

func (c *updateCopySession) copyUpdateFile(parent *os.File, e checkpointEntry, buffer []byte) (string, error) {
	root := c.store.hold.directories[0]
	expected := c.witness.plan.source[e.path]
	if current, err := updateCopyStat(root, e.path); err != nil || !sameUpdateCopySource(current, expected) {
		return "", errUpdateColdChanged
	}
	in, err := openUpdateCapacityEntry(root, e.path, unix.O_RDONLY|unix.O_NOATIME|unix.O_NONBLOCK|unix.O_NOCTTY)
	if err != nil {
		return "", errUpdateColdChanged
	}
	defer func() { _ = in.Close() }()
	var st unix.Stat_t
	if unix.Fstat(int(in.Fd()), &st) != nil || !sameUpdateCopySource(st, expected) {
		return "", errUpdateColdChanged
	}
	out, err := c.createCopyFile(parent, path.Base(e.path), "create")
	if err != nil {
		return "", err
	}
	defer func() { _ = out.Close() }()
	digest := sha256.New()
	if e.size == 0 {
		if err := c.effect("file-sync", parent, out, out.Sync); err != nil {
			return "", err
		}
	}
	for remaining := e.size; remaining > 0; {
		if err := c.ctx.Err(); err != nil {
			return "", err
		}
		raw := buffer[:min(int64(len(buffer)), remaining)]
		if _, err := io.ReadFull(in, raw); err != nil {
			return "", errUpdateColdChanged
		}
		if err := c.writeUpdateCopyChunk(parent, out, e.size-remaining, raw, "write", "file-sync"); err != nil {
			return "", err
		}
		_, _ = digest.Write(raw)
		remaining -= int64(len(raw))
	}
	if n, err := in.Read(buffer[:1]); n != 0 || err != io.EOF ||
		unix.Fstat(int(in.Fd()), &st) != nil || !sameUpdateCopySource(st, expected) {
		return "", errUpdateColdChanged
	}
	if named, err := updateCopyStat(root, e.path); err != nil || !sameUpdateCopySource(named, expected) {
		return "", errUpdateColdChanged
	}
	if err := c.effect("file-close", parent, out, out.Close); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (c *updateCopySession) verifySource() error {
	ctx := c.ctx
	if err := c.witness.checkUpdateColdAfterCopy(ctx, c.fence); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var reason fixedCause
		if errors.As(err, &reason) {
			return reason
		}
		return errUpdateCopyInvalid
	}
	for name, expected := range c.witness.plan.source {
		if named, err := updateCopyStat(c.store.hold.directories[0], name); err != nil || !sameUpdateCopySource(named, expected) {
			return errUpdateColdChanged
		}
	}
	return nil
}

func (s updateStore) copyUpdateCold(ctx context.Context, key updateTxnKey, w updateColdWitness) error {
	return s.withUpdateCopy(ctx, key, w, func(c *updateCopySession) error {
		if err := c.admitCopyEffects(ctx); err != nil {
			return err
		}
		reserve, err := s.readUpdateReserve(ctx, key)
		if err != nil {
			return err
		}
		if c.dir != nil || reserve.phase != updateReserveComplete {
			return errUpdateCopyInvalid
		}
		c.budget = reserve.record
		block := c.budget.BlockSize
		chunk := max(block, updateCopyChunk/block*block)
		if chunk > math.MaxInt {
			return errUpdateCopyInvalid
		}
		remaining := c.budget.WorkingBytes
		sizes := []int64{int64(len(c.template))}
		for _, st := range w.plan.source {
			sizes = append(sizes, st.Size)
		}
		for _, size := range sizes {
			n := uint64(size)
			rounded := n + (block-n%block)%block
			if rounded > remaining {
				return errUpdateReserveInsufficient
			}
			remaining -= rounded
		}
		if err := c.verifySource(); err != nil {
			return err
		}
		if err := c.makeDirectory(c.parent, updateCopyDirectory); err != nil {
			return err
		}
		dir, err := c.openDirectory(c.parent, updateCopyDirectory)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		c.dir = dir
		return c.fill(make([]byte, int(chunk)))
	})
}

func (c *updateCopySession) fill(buffer []byte) error {
	byName := make(map[string]string)
	for _, e := range c.witness.plan.entries {
		parent, err := c.openDirectory(c.dir, path.Dir(e.path))
		if err != nil {
			return err
		}
		if e.directory {
			err = c.makeDirectory(parent, path.Base(e.path))
		} else {
			byName[e.path], err = c.copyUpdateFile(parent, e, buffer)
		}
		_ = parent.Close()
		if err != nil {
			return err
		}
	}
	for _, e := range c.witness.plan.bottomUp() {
		if e.directory {
			dir, err := c.openDirectory(c.dir, e.path)
			if err != nil {
				return err
			}
			err = c.effect("directory-sync", dir, nil, dir.Sync)
			_ = dir.Close()
			if err != nil {
				return err
			}
		}
	}
	if err := c.effect("directory-sync", c.dir, nil, c.dir.Sync); err != nil {
		return err
	}
	if err := c.verifySource(); err != nil {
		return err
	}
	state, err := c.observe()
	if err != nil || state.phase != updateCopyPartial || !c.fullTree(state.members) ||
		len(state.members) != len(c.inventory.Entries) {
		return errUpdateCopyInvalid
	}
	for i := range c.inventory.Entries {
		item := &c.inventory.Entries[i]
		item.SHA256 = byName[item.Path]
	}
	data, _ := json.Marshal(c.inventory)
	if err := c.publishInventory(append(data, '\n'), len(buffer)); err != nil {
		return err
	}
	if err := c.effect("operation-sync", c.parent, nil, c.parent.Sync); err != nil {
		return err
	}
	state, err = c.observe()
	if err != nil || state.phase != updateCopyComplete {
		return errUpdateCopyInvalid
	}
	reopened, _ := json.Marshal(state.inventory)
	if !bytes.Equal(data, reopened) {
		return errUpdateCopyInvalid
	}
	return nil
}

func (c *updateCopySession) publishInventory(data []byte, chunk int) error {
	f, err := c.createCopyFile(c.dir, updateCopyPending, "record-create")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var offset int64
	for len(data) > 0 {
		n := min(len(data), chunk)
		if err := c.writeUpdateCopyChunk(c.dir, f, offset, data[:n], "record-write", "record-sync"); err != nil {
			return err
		}
		offset += int64(n)
		data = data[n:]
	}
	return c.sealCopyRecord(f, updateCopyPending, checkpointInventoryName, "record")
}

func (c *updateCopySession) sealCopyRecord(f *os.File, pending, final, stage string) error {
	written, err := updateCopyStat(c.dir, pending)
	if err != nil {
		return err
	}
	if err := c.effect(stage+"-close", c.dir, f, f.Close); err != nil {
		return err
	}
	if err := c.effect(stage+"-rename", c.dir, nil, func() error {
		current, err := updateCopyStat(c.dir, pending)
		if err != nil || !sameUpdateCopySource(current, written) {
			return errUpdateCopyInvalid
		}
		fd := int(c.dir.Fd())
		return unix.Renameat2(fd, pending, fd, final, unix.RENAME_NOREPLACE)
	}); err != nil {
		return err
	}
	return c.effect(stage+"-directory-sync", c.dir, nil, c.dir.Sync)
}

func (s updateStore) readUpdateCopy(ctx context.Context, key updateTxnKey, w updateColdWitness) (updateCopyState, error) {
	seen := updateCopyState{phase: updateCopyInvalid}
	err := s.withUpdateCopy(ctx, key, w, func(c *updateCopySession) error {
		var err error
		seen, err = c.observe()
		if err == nil {
			err = c.checkCopyHolds()
			if err != nil {
				seen = updateCopyState{phase: updateCopyInvalid}
			}
		}
		return err
	})
	return seen, err
}

func (c *updateCopySession) observe() (updateCopyState, error) {
	if c.dir == nil {
		return updateCopyState{phase: updateCopyAbsent}, nil
	}
	seen := updateCopyState{phase: updateCopyInvalid, members: make(map[string]unix.Stat_t)}
	allowed := make(map[string]checkpointInventoryEntry, len(c.inventory.Entries)+2)
	for _, entry := range c.inventory.Entries {
		allowed[entry.Path] = entry
	}
	limit := int64(len(c.template))
	for _, name := range []string{checkpointInventoryName, updateCopyPending} {
		allowed[name] = checkpointInventoryEntry{Type: "file", Size: &limit}
	}
	witnessLimit := int64(updateCopyWitnessLimit)
	for _, name := range []string{checkpointWitnessName, updateCopyPendingWitness} {
		allowed[name] = checkpointInventoryEntry{Type: "file", Size: &witnessLimit}
	}
	var root unix.Stat_t
	if unix.Fstat(int(c.dir.Fd()), &root) != nil {
		return seen, errUpdateCopyInvalid
	}
	if err := c.scan(c.dir, ".", uint64(root.Dev), allowed, seen.members, false); err != nil {
		return seen, err
	}
	final, sealed := seen.members[checkpointInventoryName]
	pending, unsealed := seen.members[updateCopyPending]
	if _, witnessed := seen.members[checkpointWitnessName]; !sealed && witnessed {
		return seen, errUpdateCopyInvalid
	}
	if _, writing := seen.members[updateCopyPendingWitness]; !sealed && writing {
		return seen, errUpdateCopyInvalid
	}
	if sealed || unsealed {
		if sealed && unsealed || !c.fullTree(seen.members) {
			return seen, errUpdateCopyInvalid
		}
		name, st := updateCopyPending, pending
		if sealed {
			name, st = checkpointInventoryName, final
		}
		data, err := c.readCopyMember(name, limit, &st)
		if err != nil || !c.inventoryPrefix(data) ||
			sealed && (int64(len(data)) != limit || json.Unmarshal(data, &seen.inventory) != nil) {
			return seen, errUpdateCopyInvalid
		}
		if sealed {
			seen.phase = updateCopyComplete
			_, _, total, err := checkpointInventoryShape(seen.inventory)
			presence, _, witnessErr := c.readCopyWitness(data, total)
			if err != nil || witnessErr != nil {
				seen.phase = updateCopyInvalid
				return seen, errUpdateCopyInvalid
			}
			if presence == updateTxnPresent {
				seen.phase = updateCopyWitnessed
			}
			return seen, nil
		}
	}
	seen.phase = updateCopyPartial
	return seen, nil
}

func (c *updateCopySession) scan(parent *os.File, prefix string, dev uint64, allowed map[string]checkpointInventoryEntry, seen map[string]unix.Stat_t, digest bool) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	dir, err := c.openDirectory(parent, ".")
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	var before, after unix.Stat_t
	if unix.Fstat(int(dir.Fd()), &before) != nil {
		return errUpdateCopyInvalid
	}
	names, err := dir.Readdirnames(len(allowed) + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return errUpdateCopyInvalid
	}
	for _, name := range names {
		rel := path.Join(prefix, name)
		e, known := allowed[rel]
		st, err := updateCopyStat(dir, name)
		if !known || err != nil || !updateCopyMember(st, dev, e.Type == "dir", sizeUpdateCopyEntry(e)) {
			return errUpdateCopyInvalid
		}
		if digest && e.SHA256 != "" && c.compareCopyMember(dir, name, st, e) != nil {
			return errUpdateCopyInvalid
		}
		seen[rel] = st
		if e.Type == "dir" {
			child, err := c.openDirectory(dir, name)
			if err != nil {
				return err
			}
			err = c.scan(child, rel, dev, allowed, seen, digest)
			_ = child.Close()
			if err != nil {
				return err
			}
		}
	}
	if unix.Fstat(int(dir.Fd()), &after) != nil || !sameUpdateCopySource(before, after) {
		return errUpdateCopyInvalid
	}
	return nil
}

func sizeUpdateCopyEntry(e checkpointInventoryEntry) int64 {
	if e.Size != nil {
		return *e.Size
	}
	return 0
}

func (p *updateCopyPlan) bottomUp() []checkpointEntry {
	ordered := slices.Clone(p.entries)
	slices.SortStableFunc(ordered, func(a, b checkpointEntry) int {
		return cmp.Compare(strings.Count(b.path, "/"), strings.Count(a.path, "/"))
	})
	return ordered
}

func (c *updateCopySession) fullTree(seen map[string]unix.Stat_t) bool {
	for _, e := range c.inventory.Entries {
		st, ok := seen[e.Path]
		if !ok || e.Type == "file" && st.Size != sizeUpdateCopyEntry(e) {
			return false
		}
	}
	return true
}

// The copy-time inventory is canonical. At a cut its only variable bytes are
// the lowercase hex digests, so even a torn publication has a bounded shape.
func (c *updateCopySession) inventoryPrefix(data []byte) bool {
	if len(data) > len(c.template) {
		return false
	}
	const marker = `"sha256":"`
	template := c.template
	for len(data) > 0 {
		i := bytes.Index(template, []byte(marker))
		if i < 0 || len(data) <= i+len(marker) {
			return bytes.Equal(data, template[:len(data)])
		}
		i += len(marker)
		n := min(len(data), i+sha256.Size*2)
		if !bytes.Equal(data[:i], template[:i]) || strings.Trim(string(data[i:n]), "0123456789abcdef") != "" {
			return false
		}
		data, template = data[n:], template[n:]
	}
	return true
}

func (s updateStore) removeUpdateCopy(ctx context.Context, key updateTxnKey, w updateColdWitness, reason updateCopyReason) error {
	if reason != updateCopyAbort && reason != updateCopyDisposal {
		return errUpdateCopyInvalid
	}
	return s.withUpdateCopy(ctx, key, w, func(c *updateCopySession) error {
		if err := c.admitCopyEffects(ctx); err != nil {
			return err
		}
		seen, err := c.observe()
		if err != nil {
			return err
		}
		if seen.phase == updateCopyAbsent {
			if err := c.effect("remove-sync", c.parent, nil, c.parent.Sync); err != nil {
				return err
			}
			return c.verifyCopyAbsent()
		}
		// Drop the inventory before deleting any file it describes. Settle
		// even an already absent inventory before continuing a previous cut.
		for _, record := range []string{checkpointWitnessName, updateCopyPendingWitness, checkpointInventoryName, updateCopyPending} {
			if st, ok := seen.members[record]; ok {
				if err := c.removeMember(c.dir, record, st); err != nil {
					return err
				}
				delete(seen.members, record)
			}
		}
		if err := c.effect("remove-sync", c.dir, nil, c.dir.Sync); err != nil {
			return err
		}
		for _, entry := range w.plan.bottomUp() {
			name := entry.path
			st, ok := seen.members[name]
			if !ok {
				continue
			}
			parent, err := c.openDirectory(c.dir, path.Dir(name))
			if err != nil {
				return err
			}
			err = errUpdateCopyInvalid
			parentName := path.Dir(name)
			parentBefore, known := seen.members[parentName]
			var opened unix.Stat_t
			if parentName == "." || known && unix.Fstat(int(parent.Fd()), &opened) == nil &&
				parentBefore.Dev == opened.Dev && parentBefore.Ino == opened.Ino {
				err = c.removeMember(parent, path.Base(name), st)
			}
			_ = parent.Close()
			if err != nil {
				return err
			}
		}
		var root unix.Stat_t
		if unix.Fstat(int(c.dir.Fd()), &root) != nil {
			return errUpdateCopyInvalid
		}
		if err := c.removeMember(c.parent, updateCopyDirectory, root); err != nil {
			return err
		}
		return c.verifyCopyAbsent()
	})
}

func (c *updateCopySession) verifyCopyAbsent() error {
	if err := c.checkCopyHolds(); err != nil {
		return err
	}
	var st unix.Stat_t
	if unix.Fstatat(int(c.parent.Fd()), updateCopyDirectory, &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
		return errUpdateCopyInvalid
	}
	return nil
}

func (c *updateCopySession) removeMember(parent *os.File, name string, before unix.Stat_t) error {
	flags := 0
	if before.Mode&unix.S_IFMT == unix.S_IFDIR {
		flags = unix.AT_REMOVEDIR
	}
	if err := c.effect("remove", parent, nil, func() error {
		after, err := updateCopyStat(parent, name)
		if err != nil || after.Ino != before.Ino || after.Dev != before.Dev ||
			!updateCopyMember(after, uint64(before.Dev), flags != 0, before.Size) {
			return errUpdateCopyInvalid
		}
		return unix.Unlinkat(int(parent.Fd()), name, flags)
	}); err != nil {
		return err
	}
	if parent == c.parent {
		c.dir = nil // the held copy basename has just been removed
	}
	return c.effect("remove-sync", parent, nil, parent.Sync)
}
