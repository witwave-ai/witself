package localcell

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	updateCopyPendingWitness = ".pending-witness"
	updateCopyWitnessLimit   = 4096
)

type updateCopyWitness struct {
	Operation       string `json:"operation"`
	Generation      int    `json:"generation"`
	CandidateData   string `json:"candidate_data"`
	SourceData      string `json:"source_data"`
	Custody         string `json:"custody"`
	Inventory       string `json:"inventory"`
	SourceInventory string `json:"source_inventory"`
	Control         string `json:"control"`
	Bytes           int64  `json:"bytes"`
}

func (c *updateCopySession) copyWitnessBytes(raw []byte, total int64) (updateCopyWitness, []byte) {
	p := c.prep
	w := updateCopyWitness{p.OperationID, p.Fence.Generation, p.Data, p.Initial.Data,
		update.CustodyIdentifier(c.key.installation, p.OperationID, uint64(p.Fence.Generation), p.SourceInventory),
		update.Digest(raw), p.SourceInventory, hex.EncodeToString(c.witness.initial.pg.controlDigest[:]), total}
	data, _ := json.Marshal(w)
	return w, data
}

func (c *updateCopySession) readCopyWitness(inventory []byte, total int64) (updateTxnPresence, string, error) {
	_, want := c.copyWitnessBytes(inventory, total)
	final, finalErr := c.readCopyMember(checkpointWitnessName, updateCopyWitnessLimit, nil)
	pending, pendingErr := c.readCopyMember(updateCopyPendingWitness, updateCopyWitnessLimit, nil)
	switch {
	case finalErr == nil && pendingErr == os.ErrNotExist && bytes.Equal(final, want):
		return updateTxnPresent, update.Digest(final), nil
	case finalErr == os.ErrNotExist && (pendingErr == os.ErrNotExist || pendingErr == nil && bytes.HasPrefix(want, pending)):
		return updateTxnAbsent, "", nil
	default:
		return updateTxnUnknown, "", errUpdateCopyInvalid
	}
}

func (c *updateCopySession) readCopyMember(name string, limit int64, expected *unix.Stat_t) (raw []byte, err error) {
	var st unix.Stat_t
	switch unix.Fstatat(int(c.dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) {
	case unix.ENOENT:
		return nil, os.ErrNotExist
	case nil:
	default:
		return nil, errUpdateCopyInvalid
	}
	if !updateCopyMember(st, uint64(st.Dev), false, limit) || expected != nil && !sameUpdateCopySource(st, *expected) {
		return nil, errUpdateCopyInvalid
	}
	err = c.withCopyMember(c.dir, name, st, func(r io.Reader) error {
		raw, err = io.ReadAll(r)
		if err != nil || int64(len(raw)) != st.Size {
			return errUpdateCopyInvalid
		}
		return nil
	})
	return raw, err
}

func (c *updateCopySession) withCopyMember(dir *os.File, name string, before unix.Stat_t, read func(io.Reader) error) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	f, err := openUpdateCapacityEntry(dir, name, unix.O_RDONLY|unix.O_NOATIME|unix.O_NONBLOCK|unix.O_NOCTTY)
	if err != nil {
		return errUpdateCopyInvalid
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || !sameUpdateCopySource(st, before) ||
		read(io.LimitReader(checkpointContextReader{c.ctx, f}, before.Size+1)) != nil ||
		unix.Fstat(int(f.Fd()), &st) != nil || !sameUpdateCopySource(st, before) {
		return errUpdateCopyInvalid
	}
	named, err := updateCopyStat(dir, name)
	if err != nil || !sameUpdateCopySource(named, before) {
		return errUpdateCopyInvalid
	}
	return nil
}

func (c *updateCopySession) readCopyInventory() (checkpointInventory, []byte, int64, error) {
	var inv checkpointInventory
	raw, err := c.readCopyMember(checkpointInventoryName, math.MaxInt64-1, nil)
	if err != nil || json.Unmarshal(raw, &inv) != nil || inv.Format != 1 || inv.CheckpointID != c.key.operation {
		return inv, nil, 0, errUpdateCopyInvalid
	}
	canonical, _ := json.Marshal(inv)
	_, _, total, err := checkpointInventoryShape(inv)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return inv, nil, 0, errUpdateCopyInvalid
	}
	return inv, raw, total, nil
}

func (c *updateCopySession) compareCopyTree(inv checkpointInventory, source bool) error {
	dir, prefix := c.dir, "."
	if source {
		prefix = "pg"
		var err error
		dir, err = c.openDirectory(c.store.hold.directories[0], prefix)
		if err != nil {
			return errUpdateColdChanged
		}
		defer func() { _ = dir.Close() }()
	}
	allowed := make(map[string]checkpointInventoryEntry, len(inv.Entries)+2)
	for _, e := range inv.Entries {
		if !source || strings.HasPrefix(e.Path, "pg/") {
			allowed[e.Path] = e
		}
	}
	if !source {
		limit := int64(math.MaxInt64 - 1)
		allowed[checkpointInventoryName] = checkpointInventoryEntry{Type: "file", Size: &limit}
		if !c.writing {
			allowed[checkpointWitnessName] = checkpointInventoryEntry{Type: "file", Size: &limit}
		}
	}
	var root unix.Stat_t
	seen := make(map[string]unix.Stat_t, len(allowed))
	if unix.Fstat(int(dir.Fd()), &root) != nil ||
		c.scan(dir, prefix, uint64(root.Dev), allowed, seen, true) != nil || len(seen) != len(allowed) {
		return errUpdateCopyInvalid
	}
	if source && !updateCopyNamed(c.store.hold.directories[0], prefix, dir, true) {
		return errUpdateColdChanged
	}
	return nil
}

func (c *updateCopySession) compareAdmittedCopyMembers(inv checkpointInventory) error {
	remaining := make(map[string]checkpointInventoryEntry)
	for _, e := range inv.Entries {
		if e.Path != "pg" && !strings.HasPrefix(e.Path, "pg/") {
			remaining[e.Path] = e
		}
	}
	root := c.store.hold.directories[0]
	for _, member := range c.witness.plan.entries {
		if member.path == "pg" || strings.HasPrefix(member.path, "pg/") {
			continue
		}
		e, present := remaining[member.path]
		if !present || member.directory != (e.Type == "dir") {
			return errUpdateCopyInvalid
		}
		delete(remaining, member.path)
		if member.directory {
			continue
		}
		st, planned := c.witness.plan.source[e.Path]
		if !planned || c.compareCopyMember(root, e.Path, st, e) != nil {
			return errUpdateCopyInvalid
		}
	}
	if len(remaining) != 0 {
		return errUpdateCopyInvalid
	}
	return nil
}

func (c *updateCopySession) compareCopyMember(dir *os.File, name string, st unix.Stat_t, e checkpointInventoryEntry) error {
	return c.withCopyMember(dir, name, st, func(r io.Reader) error {
		digest, size, err := checkpointHash(r)
		if err != nil || size != *e.Size || hex.EncodeToString(digest[:]) != e.SHA256 {
			return errUpdateCopyInvalid
		}
		return nil
	})
}

func (c *updateCopySession) readCopyManifest(inv checkpointInventory) ([]byte, error) {
	for _, e := range inv.Entries {
		if e.Path == "manifest.json" && e.Type == "file" {
			raw, err := c.readCopyMember(e.Path, min(*e.Size, updateStoreMaxBytes), nil)
			if err == nil && update.Digest(raw) == e.SHA256 {
				return raw, nil
			}
		}
	}
	return nil, errUpdateCopyInvalid
}

func (c *updateCopySession) readWitnessedCopy() (checkpointInventory, error) {
	inv, raw, total, err := c.readCopyInventory()
	if err != nil {
		return inv, err
	}
	presence, _, witnessErr := c.readCopyWitness(raw, total)
	if witnessErr != nil || presence != updateTxnPresent {
		return inv, errUpdateCopyInvalid
	}
	return inv, nil
}

func (s updateStore) publishUpdateCopyWitness(ctx context.Context, key updateTxnKey, w updateColdWitness) (digest string, err error) {
	if s.heldByStartingHost() {
		return "", errUpdateStartingHost
	}
	if w.plan == nil {
		return "", errUpdateCopyInvalid
	}
	err = s.withUpdateCopyReader(ctx, key, w, func(c *updateCopySession) (err error) {
		if c.dir == nil || c.admitCopyEffects(ctx) != nil {
			return errUpdateCopyInvalid
		}
		inv, raw, total, err := c.readCopyInventory()
		if err != nil {
			return err
		}
		if err := c.compareCopyTree(inv, false); err != nil {
			return errUpdateCopyInvalid
		}
		manifest, manifestErr := c.readCopyManifest(inv)
		var m Manifest
		cfg := s.cell.cfg
		cfg.Root = "/proc/self/fd/" + strconv.FormatUint(uint64(c.dir.Fd()), 10) + "/."
		pg, controlErr := (&Cell{cfg: cfg}).readUpdateColdPG(ctx)
		p := w.initial.pg
		if manifestErr != nil || json.Unmarshal(manifest, &m) != nil || m.InstallationID != key.installation ||
			controlErr != nil || pg.control != p.control || pg.controlDigest != p.controlDigest {
			return errUpdateCopyInvalid
		}
		witness, canonical := c.copyWitnessBytes(raw, total)
		stored, plan, err := s.readUpdatePreparationSet(ctx, s.cell.path("journal", "updates", key.operation))
		if err != nil || !reflect.DeepEqual(stored, c.prep) || plan.Custody != witness.Custody || w.checkUpdateColdAfterCopy(ctx, c.fence) != nil {
			return errUpdateCopyInvalid
		}
		if c.compareCopyTree(inv, true) != nil || c.compareAdmittedCopyMembers(inv) != nil {
			return errUpdateCopyInvalid
		}
		if err := c.ctx.Err(); err != nil {
			return err
		}
		c.ctx = updateOperation(c.ctx)
		defer func() { c.store.hold.failUpdatePublication(err) }()
		if err := c.writeUpdateCopyWitness(canonical); err != nil {
			return err
		}
		presence, value, err := c.readCopyWitness(raw, total)
		if err != nil || presence != updateTxnPresent || c.checkCopyHolds() != nil {
			return errUpdateCopyInvalid
		}
		digest = value
		return nil
	})
	return digest, err
}

func (s updateStore) verifyUpdateCopyBytes(ctx context.Context, key updateTxnKey, w updateColdWitness) error {
	return s.verifyWitnessedBytes(ctx, key, w, false)
}

func (s updateStore) verifyUpdateSourceBytes(ctx context.Context, key updateTxnKey, w updateColdWitness) error {
	return s.verifyWitnessedBytes(ctx, key, w, true)
}

func (s updateStore) verifyWitnessedBytes(ctx context.Context, key updateTxnKey, w updateColdWitness, source bool) error {
	return s.withUpdateCopyReader(ctx, key, w, func(c *updateCopySession) error {
		if c.dir == nil {
			return errUpdateCopyInvalid
		}
		inv, err := c.readWitnessedCopy()
		if err != nil {
			return err
		}
		if err := c.compareCopyTree(inv, source); err != nil {
			return err
		}
		return c.checkCopyHolds()
	})
}
