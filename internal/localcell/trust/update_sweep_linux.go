package trust

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const stageEntryLimit = 8 * MaxInventoryEntries
const stageDepthLimit = 128

func openStageName(parent *os.File, name string, flags uint64) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat2(int(parent.Fd()), name, &unix.OpenHow{
		Flags:   flags | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, st, err
	}
	if unix.Fstat(fd, &st) != nil {
		_ = unix.Close(fd)
		return nil, st, ReasonStateIO
	}
	if st.Uid != uint32(os.Geteuid()) || st.Mode&unix.S_IFMT != unix.S_IFDIR &&
		(st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1) {
		_ = unix.Close(fd)
		return nil, st, ReasonGenerationInvalid
	}
	return os.NewFile(uintptr(fd), path.Join(parent.Name(), name)), st, nil
}

func stageForeign(err error) bool {
	return errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ELOOP) ||
		errors.Is(err, unix.ENOTDIR) || err == ReasonGenerationInvalid
}

// openStageParent pins the nearest existing parent even when an intermediate
// directory is absent. That parent must be synced before absence can be used.
func openStageParent(root *os.File, relative string) (*os.File, bool, error) {
	dir, _, err := openStageName(root, ".", unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil || relative == "." {
		return dir, err == nil, err
	}
	for part := range strings.SplitSeq(relative, "/") {
		next, st, err := openStageName(dir, part, unix.O_RDONLY|unix.O_DIRECTORY)
		if errors.Is(err, unix.ENOENT) {
			return dir, false, nil
		}
		_ = dir.Close()
		if err != nil {
			return nil, false, err
		}
		if st.Mode != unix.S_IFDIR|0700 {
			_ = next.Close()
			return nil, false, ReasonGenerationInvalid
		}
		dir = next
	}
	return dir, true, nil
}

func stageNames(dir *os.File, limit int) ([]string, error) {
	names, err := dir.Readdirnames(limit + 1)
	if len(names) > limit {
		return nil, ReasonGenerationInvalid
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, ReasonStateIO
	}
	slices.Sort(names)
	return names, nil
}

func stageTemporary(name string) bool {
	return name == ".handoff.json.pending" || stageTemporaryNumber(name, ".handoff-tmp-")
}

func stageTrustTemporary(name string) bool {
	return name == ".trust-state.json.pending" || stageTemporaryNumber(name, ".trust-state-")
}

func stageTemporaryNumber(name, prefix string) bool {
	suffix, legacy := strings.CutPrefix(name, prefix)
	number, err := strconv.ParseUint(suffix, 10, 32)
	return legacy && err == nil && strconv.FormatUint(number, 10) == suffix
}

func stageOperation(name string) bool {
	suffix, ok := strings.CutPrefix(name, "update_")
	return ok && len(suffix) == 16 && strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyz234567") == ""
}

func stageObjectName(object string) (string, string, bool) {
	if operation, generation, private := strings.Cut(object, "/"); private {
		if operation == "trust" {
			return "trust", generation, stageTrustTemporary(generation)
		}
		return "journal/updates/" + operation + "/build", generation, stageOperation(operation) && validGenerationName(generation)
	}
	return "payload", object, validGenerationName(object) || stageTemporary(object)
}

func stageStatMatches(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Size == b.Size && a.Ctim == b.Ctim
}

type stageNode struct {
	name string
	stat unix.Stat_t
}

// The ticket uses the original name and normalizes the root mode. The mover
// must make the root writable for a cross-parent rename to update '..'.
func stageTree(work context.Context, root *os.File, object stageNode, originalName string) (string, []stageNode, error) {
	hash := sha256.New()
	mode := object.stat.Mode
	if root != nil {
		mode &= unix.S_IFMT
	}
	name := object.name
	if originalName != "" {
		name = originalName
	}
	_, _ = fmt.Fprintf(hash, "%q %o %d\n", name, mode, object.stat.Size)
	nodes := []stageNode{object}
	if root == nil {
		return hex.EncodeToString(hash.Sum(nil)), nodes, nil
	}
	var bytes uint64
	var walk func(*os.File, string, int) error
	walk = func(dir *os.File, prefix string, depth int) error {
		if err := work.Err(); err != nil {
			return err
		}
		names, err := stageNames(dir, stageEntryLimit-len(nodes))
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := work.Err(); err != nil {
				return err
			}
			relative := path.Join(prefix, name)
			if !ValidPath(name) || !ValidPath(relative) || depth == stageDepthLimit || len(nodes) == stageEntryLimit {
				return ReasonGenerationInvalid
			}
			child, st, err := openStageName(dir, name, unix.O_PATH)
			if err != nil {
				return err
			}
			_ = child.Close()
			directory := st.Mode&unix.S_IFMT == unix.S_IFDIR
			if depth == 0 && originalName == "" {
				switch name {
				case "app", "service_host", "server", "worker", "postgresql", "extension":
					if !directory {
						return ReasonGenerationInvalid
					}
				default:
					legacy := strings.HasPrefix(name, ".handoff-tmp-") && stageTemporary(name)
					if directory || name != "generation.json" && name != ".generation.json.pending" && !legacy {
						return ReasonGenerationInvalid
					}
				}
			}
			if st.Size < 0 || !directory && uint64(st.Size) > DefaultPayloadBudget+maxStateBytes-bytes {
				return ReasonGenerationInvalid
			}
			if !directory {
				bytes += uint64(st.Size)
			}
			nodes = append(nodes, stageNode{path.Join(object.name, relative), st})
			_, _ = fmt.Fprintf(hash, "%q %o %d\n", relative, st.Mode, st.Size)
			if directory {
				child, check, err := openStageName(dir, name, unix.O_RDONLY|unix.O_DIRECTORY)
				if err != nil {
					return err
				}
				if !stageStatMatches(check, st) {
					_ = child.Close()
					return ReasonStateIO
				}
				err = walk(child, relative, depth+1)
				_ = child.Close()
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := walk(root, "", 0)
	return hex.EncodeToString(hash.Sum(nil)), nodes, err
}

type stageSite struct {
	parent *os.File
	leaf   string
	full   bool
}

func (site stageSite) object() (*os.File, unix.Stat_t, error) {
	if !site.full {
		return nil, unix.Stat_t{}, unix.ENOENT
	}
	return openStageName(site.parent, site.leaf, unix.O_PATH)
}

func (s *updateSession) openStageSite(directory, leaf string) (stageSite, error) {
	parent, full, err := openStageParent(s.writer.dir, directory)
	return stageSite{parent, leaf, full}, err
}

func (s *updateSession) stageRetained(j HandoffJournal, generation string) bool {
	_, row := j.Generations[generation]
	return row || installationEntryReferences(s.writer, generation) != nil ||
		serviceBindingReferences(s.writer.root, generation) != nil || descriptorReferences(s.writer.root, generation) != nil
}

func observeStageObject(work context.Context, site stageSite, originalName string, temporary, builder, fullCheck bool, document string) (update.StageObservation, []stageNode, error) {
	obs := update.StageObservation{Kind: update.StageAbsent, PayloadTemporary: temporary}
	file, st, err := site.object()
	if errors.Is(err, unix.ENOENT) {
		return obs, nil, nil
	}
	if err != nil {
		return obs, nil, err
	}
	defer func() { _ = file.Close() }()
	node := stageNode{site.leaf, st}
	if temporary {
		if st.Mode != unix.S_IFREG|0600 || st.Size < 0 || st.Size > maxStateBytes {
			return obs, nil, ReasonGenerationInvalid
		}
		obs.Kind = update.StageWhole
		digest, nodes, err := stageTree(work, nil, node, "")
		obs.Digest = digest
		return obs, nodes, err
	}
	if st.Mode != unix.S_IFDIR|0500 && st.Mode != unix.S_IFDIR|0700 {
		return obs, nil, ReasonGenerationInvalid
	}
	dir, check, err := openStageName(file, ".", unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return obs, nil, err
	}
	defer func() { _ = dir.Close() }()
	if !stageStatMatches(check, st) {
		return obs, nil, ReasonStateIO
	}
	digest, nodes, err := stageTree(work, dir, node, originalName)
	obs.Kind, obs.Digest = update.StagePartial, digest
	if err != nil || originalName != "" {
		return obs, nodes, err
	}
	g, err := stageMetadata(dir, site.leaf)
	if errors.Is(err, unix.ENOENT) || builder && document != "" && err == ReasonStateInvalid {
		return obs, nodes, nil
	}
	if err == ReasonStateInvalid {
		return obs, nil, ReasonGenerationInvalid
	}
	if err != nil {
		return obs, nil, err
	}
	if document != "" && g.ManifestDigest != document {
		return obs, nil, ReasonGenerationInvalid
	}
	verify := dir
	if st.Mode == unix.S_IFDIR|0500 && document == "" && !fullCheck {
		verify = nil // Retained trees without staging claims need only census shape.
	}
	complete, err := checkStageInventory(work, verify, nodes, g)
	if complete {
		obs.Kind = update.StageWhole
		if !builder && st.Mode == unix.S_IFDIR|0700 {
			obs.Kind = update.StageUnsealed
		}
	}
	return obs, nodes, err
}

// checkStageInventory compares the measured tree to the authenticated metadata.
// A nil directory requests structural evidence only for an existing sealed tree.
func checkStageInventory(work context.Context, dir *os.File, nodes []stageNode, g Generation) (bool, error) {
	expected := map[string]InventoryEntry{"generation.json": {}}
	for _, component := range g.Components {
		for _, file := range component.Component.Inventory {
			name := path.Join(component.Directory, file.Path)
			expected[name] = file
			for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
				expected[parent] = InventoryEntry{}
			}
			if len(expected) >= stageEntryLimit {
				return false, ReasonGenerationInvalid
			}
		}
	}
	complete := true
	for _, node := range nodes[1:] {
		if err := work.Err(); err != nil {
			return false, err
		}
		name := strings.TrimPrefix(node.name, nodes[0].name+"/")
		file, known := expected[name]
		if !known {
			if stageTemporary(name) || name == ".generation.json.pending" {
				complete = false
				continue
			}
			return false, ReasonGenerationInvalid
		}
		directory := file.Mode == "" && name != "generation.json"
		if directory != (node.stat.Mode&unix.S_IFMT == unix.S_IFDIR) {
			return false, ReasonGenerationInvalid
		}
		delete(expected, name)
		if dir == nil || name == "generation.json" {
			continue
		}
		if directory {
			complete = complete && node.stat.Mode == unix.S_IFDIR|0700
			continue
		}
		mode, _ := entryMode(file.Mode)
		if node.stat.Mode != unix.S_IFREG|uint32(mode) || node.stat.Size != int64(file.Size) {
			complete = false
			continue
		}
		f, before, err := openStageName(dir, name, unix.O_RDONLY|unix.O_NONBLOCK)
		if err != nil {
			return false, err
		}
		hash := sha256.New()
		n, readErr := io.Copy(hash, contextReader{work, io.LimitReader(f, int64(file.Size)+1)})
		var after unix.Stat_t
		statErr := unix.Fstat(int(f.Fd()), &after)
		closeErr := f.Close()
		if readErr != nil || statErr != nil || closeErr != nil || !stageStatMatches(node.stat, before) || !stageStatMatches(before, after) {
			return false, ReasonStateIO
		}
		complete = complete && n == int64(file.Size) && hex.EncodeToString(hash.Sum(nil)) == file.SHA256
	}
	return complete && len(expected) == 0, nil
}

func (s *updateSession) inspectStage(work context.Context, object string, m update.StageMember, retained func(string) bool, fullCheck bool, act func(update.StageObservation, stageSite, stageSite, []stageNode) error) error {
	parent, leaf, valid := stageObjectName(object)
	if !valid || m.Invalid || m.Ticket != nil && (!m.Ticket.Valid() || m.Ticket.Claims[0].Object() != object ||
		m.Ticket.Claims[0].Installation != s.writer.id || !stageOperation(m.Ticket.Operation)) ||
		slices.ContainsFunc(m.Claims, func(c update.StageClaim) bool {
			return !c.Valid() || c.Object() != object || c.Installation != s.writer.id
		}) {
		return ReasonGenerationInvalid
	}
	temporary := parent == "trust" || parent == "payload" && stageTemporary(leaf)
	document := ""
	if m.Ticket != nil {
		document = m.Ticket.Claims[0].Document
	} else if len(m.Claims) != 0 {
		document = m.Claims[0].Document
	}
	readSite := func(site *stageSite, directory, name, originalName string, pending bool) (update.StageObservation, []stageNode, error) {
		var obs update.StageObservation
		var nodes []stageNode
		var err error
		*site, err = s.openStageSite(directory, name)
		if err == nil {
			obs, nodes, err = observeStageObject(work, *site, originalName, pending, parent != "payload", fullCheck, document)
		}
		if stageForeign(err) {
			return update.StageObservation{Kind: update.StageForeign}, nil, nil
		}
		return obs, nodes, err
	}
	var old, slot stageSite
	obs, nodes, err := readSite(&old, parent, leaf, "", temporary)
	if old.parent != nil {
		defer func() { _ = old.parent.Close() }()
	}
	if err != nil {
		return err
	}
	obs.Object, obs.TicketKind = object, update.StageAbsent
	if m.Ticket != nil {
		obs.StageTicketID = m.Ticket.ID
		place := "journal/updates/" + m.Ticket.SweepPlace()
		there, remainder, err := readSite(&slot, path.Dir(place), path.Base(place), leaf, false)
		if slot.parent != nil {
			defer func() { _ = slot.parent.Close() }()
		}
		if err != nil {
			return err
		}
		obs.TicketKind = there.Kind
		if there.Kind == update.StagePartial && there.Digest == m.Ticket.Digest {
			obs.TicketKind = update.StageWhole
		}
		if obs.Kind == update.StageAbsent {
			obs.Digest, nodes = there.Digest, remainder
		}
	}
	obs.Retained = !temporary && (parent == "payload" || obs.Kind != update.StageAbsent || obs.TicketKind != update.StageAbsent) &&
		retained(leaf)
	return act(obs, old, slot, nodes)
}

func (s *updateSession) checkStageParent(parent *os.File) error {
	relative, err := filepath.Rel(s.writer.dir.Name(), parent.Name())
	if err != nil {
		return ReasonStateIO
	}
	named, full, err := openStageParent(s.writer.dir, relative)
	if err != nil {
		return ReasonStateIO
	}
	defer func() { _ = named.Close() }()
	var held, check unix.Stat_t
	if !full || unix.Fstat(int(parent.Fd()), &held) != nil || unix.Fstat(int(named.Fd()), &check) != nil ||
		held.Dev != check.Dev || held.Ino != check.Ino {
		return ReasonStateIO
	}
	return nil
}

func stageMetadata(dir *os.File, name string) (Generation, error) {
	file, st, err := openStageName(dir, "generation.json", unix.O_RDONLY|unix.O_NONBLOCK)
	if err != nil {
		return Generation{}, err
	}
	defer func() { _ = file.Close() }()
	if st.Mode != unix.S_IFREG|0600 || st.Size < 0 || st.Size > maxStateBytes {
		return Generation{}, ReasonGenerationInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxStateBytes+1))
	var after unix.Stat_t
	if err != nil || int64(len(raw)) != st.Size || unix.Fstat(int(file.Fd()), &after) != nil || !stageStatMatches(st, after) {
		return Generation{}, ReasonStateIO
	}
	var g Generation
	if decodePrivateJSON(raw, &g) != nil {
		return Generation{}, ReasonStateInvalid
	}
	if g.Name != name || validateGeneration(g) != nil {
		return Generation{}, ReasonGenerationInvalid
	}
	return g, nil
}

func (s *updateSession) stageEffect(parent *os.File, leaf string, node *stageNode, effect func() error) error {
	if err := s.checkPublicationEffect(); err != nil {
		return err
	}
	if err := s.checkStageParent(parent); err != nil {
		return err
	}
	if node != nil {
		f, st, err := openStageName(parent, leaf, unix.O_PATH)
		if err != nil {
			return ReasonStateIO
		}
		_ = f.Close()
		if st.Dev != node.stat.Dev || st.Ino != node.stat.Ino || st.Mode != node.stat.Mode ||
			st.Mode&unix.S_IFMT == unix.S_IFREG && !stageStatMatches(st, node.stat) {
			return ReasonStateIO
		}
	}
	if effect() != nil {
		return ReasonStateIO
	}
	return nil
}

func (s *updateSession) stageSync(parent *os.File) error {
	return s.stageEffect(parent, "", nil, parent.Sync)
}

// syncStageBuilder makes a builder durable before a ticket fixes its digest.
// An interrupted staging never synced its last file, and a power cut after the
// ticket could shorten it: the tree would then never match the ticket again.
func (s *updateSession) syncStageBuilder(object, digest string) error {
	return s.use(func() error {
		folder, leaf, _ := stageObjectName(object)
		parent, err := s.openStageIssuer(folder)
		if err != nil {
			return err
		}
		defer func() { _ = parent.Close() }()
		dir, st, err := openStageName(parent, leaf, unix.O_RDONLY|unix.O_DIRECTORY)
		if err != nil {
			return ReasonStateIO
		}
		defer func() { _ = dir.Close() }()
		root := stageNode{leaf, st}
		measured, nodes, err := stageTree(s.ctx, dir, root, "")
		if err != nil || measured != digest {
			return ReasonStateIO
		}
		// Every file comes first, then the folders with the deepest first.
		rank := func(node stageNode) int {
			if node.stat.Mode&unix.S_IFMT == unix.S_IFREG {
				return stageDepthLimit + 1
			}
			return strings.Count(node.name, "/")
		}
		slices.SortStableFunc(nodes, func(a, b stageNode) int { return cmp.Compare(rank(b), rank(a)) })
		for _, node := range nodes {
			file, _, err := openStageName(parent, node.name, unix.O_RDONLY|unix.O_NONBLOCK)
			if err != nil {
				return ReasonStateIO
			}
			err = s.stageEffect(parent, leaf, &root, func() error {
				var now unix.Stat_t
				if unix.Fstat(int(file.Fd()), &now) != nil || !stageStatMatches(now, node.stat) {
					return ReasonStateIO
				}
				return file.Sync()
			})
			_ = file.Close()
			if err != nil {
				return err
			}
		}
		return s.stageSync(parent)
	})
}

func (s *updateSession) removeStageNode(parent *os.File, leaf string, node stageNode) error {
	flags := 0
	if node.stat.Mode&unix.S_IFMT == unix.S_IFDIR {
		flags = unix.AT_REMOVEDIR
	}
	return s.stageEffect(parent, leaf, &node, func() error { return unix.Unlinkat(int(parent.Fd()), leaf, flags) })
}

func (s *updateSession) syncStageAbsence(old, slot stageSite, issuer string) error {
	if err := s.stageSync(old.parent); err != nil || slot.parent == nil {
		return err
	}
	if err := s.stageSync(slot.parent); err != nil || !slot.full {
		return err
	}
	parent, err := s.openStageIssuer(issuer)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	if err := s.stageEffect(parent, "", nil, func() error {
		if err := s.checkStageParent(slot.parent); err != nil {
			return err
		}
		err := unix.Unlinkat(int(parent.Fd()), "sweep", unix.AT_REMOVEDIR)
		if errors.Is(err, unix.ENOTEMPTY) {
			return nil
		}
		return err
	}); err != nil {
		return err
	}
	return s.stageSync(parent)
}

func (s *updateSession) openStageIssuer(issuer string) (*os.File, error) {
	parent, full, err := openStageParent(s.writer.dir, issuer)
	if parent != nil && !full {
		_ = parent.Close()
	}
	if err != nil || !full {
		return nil, ReasonStateIO
	}
	return parent, nil
}

func (s *updateSession) moveStage(old, slot stageSite, issuer, digest string, nodes []stageNode) (stageSite, error) {
	parent, err := s.openStageIssuer(issuer)
	if err != nil {
		return slot, err
	}
	defer func() { _ = parent.Close() }()
	if !slot.full {
		if err := s.stageEffect(parent, "", nil, func() error {
			return unix.Mkdirat(int(parent.Fd()), "sweep", 0700)
		}); err != nil {
			return slot, err
		}
		slot, err = s.openStageSite(issuer+"/sweep", slot.leaf)
		if err != nil || !slot.full {
			return slot, ReasonStateIO
		}
	}
	if err := s.stageSync(parent); err != nil {
		return slot, err
	}
	root := &nodes[0]
	dir, check, err := openStageName(old.parent, old.leaf, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return slot, ReasonStateIO
	}
	defer func() { _ = dir.Close() }()
	if !stageStatMatches(check, root.stat) {
		return slot, ReasonStateIO
	}
	if err := s.stageEffect(old.parent, old.leaf, root, func() error { return dir.Chmod(0700) }); err != nil {
		return slot, err
	}
	root.stat.Mode = unix.S_IFDIR | 0700
	if err := s.stageSync(dir); err != nil {
		return slot, err
	}
	err = s.stageEffect(old.parent, old.leaf, root, func() error {
		if unix.Fstat(int(dir.Fd()), &root.stat) != nil || root.stat.Mode != unix.S_IFDIR|0700 {
			return ReasonStateIO
		}
		current, _, err := stageTree(s.ctx, dir, *root, "")
		if err != nil || current != digest || s.ctx.Err() != nil {
			return ReasonStateIO
		}
		return s.stageEffect(old.parent, old.leaf, root, func() error {
			if err := s.checkStageParent(slot.parent); err != nil {
				return err
			}
			return unix.Renameat2(int(old.parent.Fd()), old.leaf, int(slot.parent.Fd()), slot.leaf, unix.RENAME_NOREPLACE)
		})
	})
	return slot, err
}

func (s *updateSession) deleteStage(old, slot stageSite, issuer string, m update.StageMember, obs update.StageObservation, nodes []stageNode) error {
	if obs.PayloadTemporary {
		if err := s.removeStageNode(old.parent, old.leaf, nodes[0]); err != nil {
			return err
		}
		return s.stageSync(old.parent)
	}
	root := nodes[0].stat
	if obs.Kind != update.StageAbsent {
		moved, err := s.moveStage(old, slot, issuer, m.Ticket.Digest, nodes)
		if moved.parent != nil && moved.parent != slot.parent {
			defer func() { _ = moved.parent.Close() }()
		}
		if err != nil {
			return err
		}
		slot = moved
	}
	if err := s.stageSync(slot.parent); err != nil {
		return err
	}
	if err := s.stageSync(old.parent); err != nil {
		return err
	}
	if file, _, err := old.object(); !errors.Is(err, unix.ENOENT) {
		if file != nil {
			_ = file.Close()
		}
		return ReasonStateIO
	}
	there, nodes, err := observeStageObject(s.ctx, slot, old.leaf, false, true, false, "")
	if err != nil || there.Kind == update.StageAbsent || nodes[0].stat.Dev != root.Dev ||
		nodes[0].stat.Ino != root.Ino || there.Digest != obs.Digest {
		return ReasonStateIO
	}
	obs.Kind, obs.TicketKind = update.StageAbsent, there.Kind
	if there.Digest == m.Ticket.Digest {
		obs.TicketKind = update.StageWhole
	}
	obs.OriginalSynced, obs.TicketSynced = true, true
	if _, step := update.ClassifyStageClaim(m, obs, false); step != update.StageDelete {
		return ReasonStateIO
	}
	// A resumed ticket owns this tree. Restore writable directories in
	// parent-first order so their contents can be unlinked through them.
	for i := range nodes {
		node := &nodes[i]
		if node.stat.Mode&unix.S_IFMT != unix.S_IFDIR || node.stat.Mode == unix.S_IFDIR|0700 {
			continue
		}
		leaf := path.Base(node.name)
		parent, _, err := openStageName(slot.parent, path.Dir(node.name), unix.O_RDONLY|unix.O_DIRECTORY)
		if err != nil {
			return ReasonStateIO
		}
		err = s.stageEffect(parent, leaf, node, func() error {
			dir, st, err := openStageName(parent, leaf, unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				return err
			}
			defer func() { _ = dir.Close() }()
			if !stageStatMatches(st, node.stat) {
				return ReasonStateIO
			}
			return dir.Chmod(0700)
		})
		_ = parent.Close()
		if err != nil {
			return err
		}
		node.stat.Mode = unix.S_IFDIR | 0700
	}
	slices.SortStableFunc(nodes, func(a, b stageNode) int {
		return cmp.Compare(strings.Count(b.name, "/"), strings.Count(a.name, "/"))
	})
	for _, node := range nodes {
		parent, _, err := openStageName(slot.parent, path.Dir(node.name), unix.O_RDONLY|unix.O_DIRECTORY)
		if err != nil {
			return ReasonStateIO
		}
		err = s.removeStageNode(parent, path.Base(node.name), node)
		_ = parent.Close()
		if err != nil {
			return err
		}
	}
	return s.syncStageAbsence(old, slot, issuer)
}

func (s *updateSession) stageFolderNames(folder string, limit int) ([]string, error) {
	dir, full, err := openStageParent(s.writer.dir, folder)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	if !full {
		return nil, nil
	}
	return stageNames(dir, limit)
}

func (s *updateSession) stageCensus(work context.Context, operations []string, members map[string]update.StageMember, retained func(string) bool, verify string) (map[string]update.StageObservation, string, error) {
	if len(operations) > 256 {
		return nil, "", ReasonStateInvalid
	}
	// The fixed names let a later sweep sync each folder after a cut erased
	// the only visible temporary.
	keys := map[string]bool{".handoff.json.pending": true, "trust/.trust-state.json.pending": true}
	ops, slots := map[string]bool{}, map[string]string{}
	if operations == nil {
		// The bound on open claims does not include finished operation folders.
		names, err := s.stageFolderNames("journal/updates", 65_536)
		if err != nil {
			return nil, "", err
		}
		for _, name := range names {
			if err := work.Err(); err != nil {
				return nil, "", err
			}
			if stageOperation(name) {
				ops[name] = true
			}
		}
	}
	for _, op := range operations {
		if !stageOperation(op) {
			return nil, "", ReasonStateInvalid
		}
		ops[op] = true
	}
	count := 0
	for _, object := range slices.Sorted(maps.Keys(members)) {
		if err := work.Err(); err != nil {
			return nil, "", err
		}
		member := members[object]
		if _, _, valid := stageObjectName(object); !valid {
			continue
		}
		count++
		if count > 256 {
			return nil, "", ReasonStateInvalid
		}
		keys[object] = true
		if t := member.Ticket; t != nil && t.Valid() && stageOperation(t.Operation) {
			if _, collision := slots[t.SweepPlace()]; collision {
				return nil, "journal/updates/" + t.SweepPlace(), ReasonStateInvalid
			}
			slots[t.SweepPlace()] = object
			if _, named := ops[t.Operation]; !named {
				ops[t.Operation] = false
			}
		}
	}
	found := map[string]update.StageObservation{}
	names, err := s.stageFolderNames("payload", 256)
	if err != nil {
		return nil, s.writer.root + "/payload", err
	}
	for _, name := range names {
		if name != ".handoff.lock" && name != "handoff.json" {
			keys[name] = true
		}
	}
	names, err = s.stageFolderNames("trust", 256)
	if err != nil {
		return nil, s.writer.root + "/trust", err
	}
	for _, name := range names {
		if stageTrustTemporary(name) {
			keys["trust/"+name] = true
		}
	}
	if len(keys) > 768 {
		return nil, "", ReasonStateInvalid
	}
	for _, op := range slices.Sorted(maps.Keys(ops)) {
		if err := work.Err(); err != nil {
			return nil, "", err
		}
		if ops[op] {
			names, err := s.stageFolderNames("journal/updates/"+op+"/build", 256)
			if stageForeign(err) {
				found[op+"/build"] = update.StageObservation{Kind: update.StageForeign, Object: "journal/updates/" + op + "/build"}
			} else if err != nil {
				return nil, "journal/updates/" + op + "/build", ReasonStateIO
			}
			for _, name := range names {
				keys[op+"/"+name] = true
			}
		}
		names, err := s.stageFolderNames("journal/updates/"+op+"/sweep", 256)
		if stageForeign(err) {
			found[op+"/sweep"] = update.StageObservation{Kind: update.StageForeign, Object: "journal/updates/" + op + "/sweep"}
		} else if err != nil {
			return nil, "journal/updates/" + op + "/sweep", ReasonStateIO
		}
		for _, name := range names {
			slot := op + "/sweep/" + name
			if _, known := slots[slot]; !known {
				found[slot] = update.StageObservation{Kind: update.StageForeign, Object: "journal/updates/" + slot}
			}
		}
		if len(keys)+len(found) > 768 {
			return nil, "", ReasonStateInvalid
		}
	}
	for _, object := range slices.Sorted(maps.Keys(keys)) {
		if err := work.Err(); err != nil {
			return nil, "", err
		}
		err := s.inspectStage(work, object, members[object], retained, object == verify, func(obs update.StageObservation, _, _ stageSite, _ []stageNode) error {
			found[object] = obs
			return nil
		})
		if stageForeign(err) {
			found[object] = update.StageObservation{Kind: update.StageForeign}
		} else if err != nil {
			return nil, object, ReasonStateIO
		}
	}
	for object, member := range members {
		if _, exists := found[object]; !exists && member.Temporary && !member.Invalid {
			found[object] = update.StageObservation{Object: object, Kind: update.StageWhole}
		}
	}
	if operations == nil {
		for object, member := range members {
			observed := found[object]
			for _, claim := range member.Claims {
				private := found[claim.Operation+"/"+claim.Generation]
				if claim.Location == update.StageIntroduced && !observed.Retained && observed.Kind > update.StageAbsent && private.Kind > update.StageAbsent {
					found[object] = update.StageObservation{Kind: update.StageForeign, Object: object}
				}
			}
		}
	}
	return found, "", nil
}

func (s *updateSession) observeStages(operations []string, members map[string]update.StageMember) (out map[string]update.StageObservation, result error) {
	result = s.use(func() error {
		if err := s.checkPublicationEffect(); err != nil {
			return err
		}
		journal, err := loadHandoff(s.writer.root)
		if err != nil {
			return err
		}
		out, _, err = s.stageCensus(s.ctx, operations, members, func(name string) bool { return s.stageRetained(journal, name) }, "")
		if err != nil {
			return err
		}
		return s.checkPublicationEffect()
	})
	if result != nil {
		out = nil
	}
	return out, result
}

func (s *updateSession) sweepStage(object string, read func() (update.StageMember, error), abort bool) (form update.StageForm, step update.StageStep, observation update.StageObservation, result error) {
	if read == nil {
		return update.StageUnexplained, update.StageRefuse, observation, ReasonStateInvalid
	}
	if err := s.use(s.checkPublicationEffect); err != nil {
		return update.StageUnexplained, update.StageRefuse, observation, err
	}
	// A store settling a ticket can revalidate this session's host hold.
	m, err := read()
	if err != nil {
		return update.StageUnexplained, update.StageRefuse, observation, err
	}
	result = s.use(func() error {
		if err := s.checkPublicationEffect(); err != nil {
			return err
		}
		journal, err := loadHandoff(s.writer.root)
		if err != nil {
			return err
		}
		retained := func(name string) bool { return s.stageRetained(journal, name) }
		err = s.inspectStage(s.ctx, object, m, retained, false, func(obs update.StageObservation, old, slot stageSite, nodes []stageNode) error {
			m.Temporary = m.Temporary || obs.PayloadTemporary
			observation = obs
			form, step = update.ClassifyStageClaim(m, obs, abort)
			var issuer string
			if m.Ticket != nil {
				issuer = "journal/updates/" + m.Ticket.Operation
			}
			switch {
			case step == update.StageMove || step == update.StageDelete ||
				step == update.StageSync && obs.TicketKind != update.StageAbsent:
				if err := s.deleteStage(old, slot, issuer, m, obs, nodes); err != nil {
					return err
				}
			case step == update.StageSync:
				if err := s.syncStageAbsence(old, slot, issuer); err != nil {
					return err
				}
			default:
				return nil
			}
			if err := s.checkPublicationEffect(); err != nil {
				return err
			}
			err := s.inspectStage(s.ctx, object, m, retained, false, func(after update.StageObservation, _, _ stageSite, _ []stageNode) error {
				if after.Kind != update.StageAbsent || after.TicketKind != update.StageAbsent {
					return ReasonStateIO
				}
				after.OriginalSynced, after.TicketSynced = true, true
				observation = after
				return nil
			})
			if err != nil {
				return ReasonStateIO
			}
			return nil
		})
		if stageForeign(err) {
			observation = update.StageObservation{Kind: update.StageForeign}
			return s.checkPublicationEffect()
		}
		if err != nil {
			if s.failed != nil {
				return s.failed
			}
			return ReasonStateIO
		}
		if observation.OriginalSynced && observation.TicketSynced {
			return nil
		}
		return s.checkPublicationEffect()
	})
	if result != nil {
		form, step, observation = update.StageUnexplained, update.StageRefuse, update.StageObservation{}
	}
	return
}

func (s *updateSession) generationCapacity(next Generation, budget uint64) (out PayloadCapacity, result error) {
	result = s.use(func() error {
		if s.failed = s.check(s.ctx); s.failed != nil {
			return s.failed
		}
		view, err := readUpdateTrust(s.ctx, s.writer.installationView, s.check)
		if err != nil {
			s.failed = err
			return err
		}
		out, err = readGenerationCapacity(s.writer.root, next, budget, view.Journal)
		if s.failed = s.check(s.ctx); s.failed != nil {
			return s.failed
		}
		return err
	})
	if result != nil {
		out = PayloadCapacity{}
	}
	return
}
