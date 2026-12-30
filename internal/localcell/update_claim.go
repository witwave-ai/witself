//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const errUpdateStageClaim fixedCause = "update_stage_claim"
const updateStageLimit = 256

type updateStageInstallationHold interface {
	RevalidateInstallation(context.Context, string) error
}

func (s updateStore) updateStageClaimPath(c update.StageClaim) string {
	leaf := "builder.json"
	if c.Location == update.StageIntroduced {
		leaf = "introduced.json"
	}
	return s.cell.path("journal", "updates", c.Operation, "claims", leaf)
}

func readUpdateStageNames(dir string) ([]string, error) {
	info, err := updateLockDirectory(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errUpdateStageClaim
	}
	f, err := os.Open(dir + "/.")
	if err != nil {
		return nil, errUpdateStageClaim
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, errUpdateStageClaim
	}
	names, err := f.Readdirnames(updateStageLimit + 1)
	if len(names) > updateStageLimit || err != nil && !errors.Is(err, io.EOF) || !sameUpdateReapDir(dir, info) {
		return nil, errUpdateStageClaim
	}
	return names, nil
}

func (s updateStore) readUpdateStageClaims(ctx context.Context) (map[string]update.StageMember, error) {
	if !s.checkUpdateStore(ctx) {
		return nil, errUpdateStageClaim
	}
	root := s.cell.path("journal", "updates")
	names, err := readUpdateStageNames(root)
	if err != nil {
		return nil, err
	}
	members := make(map[string]update.StageMember)
	remaining := updateStageLimit
	for _, op := range names {
		if op == "high-water.json" || op == updateReferenceName || op == "tickets" || updateCounterPendingName(op) {
			continue
		}
		dir := filepath.Join(root, op, "claims")
		suffix, issued := strings.CutPrefix(op, "update_")
		if !issued || len(suffix) != 16 || strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyz234567") != "" ||
			privateDir(filepath.Dir(dir), false) != nil {
			members[dir] = update.StageMember{Invalid: true}
			continue
		}
		leaves, err := readUpdateStageNames(dir)
		remaining -= len(leaves)
		if err != nil || remaining < 0 {
			return nil, errUpdateStageClaim
		}
		for _, leaf := range leaves {
			path := filepath.Join(dir, leaf)
			var c update.StageClaim
			if s.readUpdateStageTemporary(ctx, path, op, members) {
				continue
			}
			if _, err := readUpdateProgressRecord(ctx, path, &c); err != nil || !c.Valid() ||
				c.Installation != s.scope.InstallationID || path != s.updateStageClaimPath(c) {
				members[path] = update.StageMember{Invalid: true}
				continue
			}
			key := c.Object()
			m := members[key]
			m.Claims = append(m.Claims, c)
			members[key] = m
		}
	}
	if err := s.readUpdateStageTickets(ctx, filepath.Join(root, "tickets"), members); err != nil || !s.checkUpdateStore(ctx) {
		return nil, errUpdateStageClaim
	}
	return members, nil
}

func (s updateStore) readUpdateStageTemporary(ctx context.Context, path, operation string, members map[string]update.StageMember) bool {
	if !updateCounterPendingName(filepath.Base(path)) {
		return false
	}
	raw, err := readUpdateStoreBytes(ctx, path)
	// A pending publication is attributable to its managed directory and scope.
	scope := `{"Installation":"` + s.scope.InstallationID + `",`
	prefix := scope + `"Operation":"` + operation + `",`
	if operation == "" {
		prefix = `{"Claims":[` + scope
	}
	var record json.RawMessage
	parseErr := json.NewDecoder(bytes.NewReader(raw)).Decode(&record)
	owned := err == nil && (bytes.HasPrefix([]byte(prefix), raw) || bytes.HasPrefix(raw, []byte(prefix)) &&
		(errors.Is(parseErr, io.ErrUnexpectedEOF) || parseErr == nil && bytes.Equal(record, raw)))
	members[path] = update.StageMember{Temporary: owned, Invalid: !owned}
	return true
}

func (s updateStore) readUpdateStageTickets(ctx context.Context, dir string, members map[string]update.StageMember) error {
	names, err := readUpdateStageNames(dir)
	if err != nil {
		return err
	}
	primary := make(map[string]bool)
	places := make(map[string]string)
	for _, name := range names {
		path := filepath.Join(dir, name)
		if s.readUpdateStageTemporary(ctx, path, "", members) {
			continue
		}
		kind, id, _ := strings.Cut(name, "-")
		var t update.StageTicket
		_, err := readUpdateProgressRecord(ctx, path, &t)
		if err != nil || !t.Valid() || id != t.ID+".json" || t.Claims[0].Installation != s.scope.InstallationID {
			members[path] = update.StageMember{Invalid: true}
			continue
		}
		key := t.Claims[0].Object()
		m := members[key]
		place := t.SweepPlace()
		if other, exists := places[place]; exists && other != key {
			prior := members[other]
			prior.Invalid = true
			members[other] = prior
			m.Invalid = true
		}
		places[place] = key
		m.Invalid = m.Invalid || m.Ticket != nil && (t.ID != m.Ticket.ID || t.Operation != m.Ticket.Operation ||
			t.Digest != m.Ticket.Digest || !slices.Equal(t.Claims, m.Ticket.Claims))
		m.Ticket = &t
		switch kind {
		case "ticket":
			primary[key] = true
		case "absent":
			m.Absent = true
		case "consumed":
			m.Consumed = true
		case "retiring":
			m.Retiring = true
		default:
			m.Invalid = true
		}
		members[key] = m
	}
	for key, m := range members {
		if m.Ticket != nil {
			_, step := update.ClassifyStageClaim(m, update.StageObservation{Kind: update.StageAbsentSynced}, false)
			m.Invalid = step == update.StageRefuse || primary[key] == m.Retiring
			members[key] = m
		}
	}
	return nil
}

func (s updateStore) ensureUpdateStageDir(ctx context.Context, dir string) bool {
	if privateDir(filepath.Dir(dir), false) != nil || !s.checkUpdateStore(ctx) {
		return false
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return false
	}
	return privateDir(dir, false) == nil && s.checkUpdateStore(ctx) && syncUpdateJournalDirectory(filepath.Dir(dir)) == nil
}

func (s updateStore) writeUpdateStageClaim(ctx context.Context, c update.StageClaim) (err error) {
	if s.stageInstallation == nil || s.cold == nil || !s.checkUpdateStore(ctx) || !c.Valid() || c.Installation != s.scope.InstallationID ||
		c.Operation != s.operation || int(c.Maintenance) != s.issued {
		return errUpdateStageClaim
	}
	path := s.updateStageClaimPath(c)
	dir := s.cell.path("journal", "updates", c.Operation)
	if privateDir(filepath.Dir(dir), false) != nil || privateDir(dir, false) != nil {
		return errUpdateStageClaim
	}
	var p updatePreparation
	preparation, err := readUpdateStoreBytes(ctx, filepath.Join(dir, "preparation.json"))
	if err == nil {
		p, err = s.decodeUpdatePreparation(preparation)
	}
	if err != nil || p.OperationID != c.Operation || p.Initial.Counter != int(c.Maintenance) ||
		p.Generation != c.Generation || p.Target.ManifestDigest != c.Document {
		return errUpdateStageClaim
	}
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil || log.updateID != c.Operation || log.pending == nil || log.competing || log.tornTail {
		return errUpdateStageClaim
	}
	defer func() { s.hold.failUpdatePublication(err) }()
	if _, err := s.cell.settleUpdateLog(ctx, s.hold, log, updateLogSuffix{}, &s); err != nil {
		return errUpdateStageClaim
	}
	if !s.ensureUpdateStageDir(ctx, filepath.Dir(path)) {
		return errUpdateStageClaim
	}
	raw, _ := json.Marshal(c)
	return s.ensureUpdateStoreRecord(ctx, path, raw)
}

func (s updateStore) writeUpdateStageTicket(ctx context.Context, t update.StageTicket, o update.StageObservation, abort bool) (err error) {
	if !t.Valid() || t.Operation != s.operation || t.Claims[0].Installation != s.scope.InstallationID || o.Digest != t.Digest {
		return errUpdateStageClaim
	}
	members, ok := s.updateStageWriteView(ctx)
	m := members[t.Claims[0].Object()]
	_, step := update.ClassifyStageClaim(m, o, abort)
	if !ok || step != update.StageIssue || !slices.Equal(m.Claims, t.Claims) {
		return errUpdateStageClaim
	}
	for _, member := range members {
		if member.Ticket != nil && member.Ticket.ID == t.ID {
			return errUpdateStageClaim
		}
	}
	dir := s.cell.path("journal", "updates", "tickets")
	defer func() { s.hold.failUpdatePublication(err) }()
	for _, claim := range t.Claims {
		data, _ := json.Marshal(claim)
		if s.settleUpdateStoreRecord(ctx, s.updateStageClaimPath(claim), data) != nil {
			return errUpdateStageClaim
		}
	}
	if !s.ensureUpdateStageDir(ctx, dir) {
		return errUpdateStageClaim
	}
	raw, _ := json.Marshal(t)
	return s.ensureUpdateStoreRecord(ctx, filepath.Join(dir, "ticket-"+t.ID+".json"), raw)
}

func (s updateStore) updateStageWriteView(ctx context.Context) (map[string]update.StageMember, bool) {
	if s.stageInstallation == nil || s.cold == nil {
		return nil, false
	}
	members, err := s.readUpdateStageClaims(ctx)
	for _, m := range members {
		if m.Invalid {
			return nil, false
		}
	}
	return members, err == nil
}

func (s updateStore) removeUpdateStageRecord(ctx context.Context, path string, raw []byte) bool {
	got, err := readUpdateStoreBytes(ctx, path)
	if !errors.Is(err, os.ErrNotExist) && (err != nil || !bytes.Equal(got, raw) ||
		!s.checkUpdateStore(ctx) || removePrivateFile(path) != nil) {
		return false
	}
	return s.checkUpdateStore(ctx) && syncUpdateJournalDirectory(filepath.Dir(path)) == nil
}

func (s updateStore) consumeUpdateStageClaim(ctx context.Context, c update.StageClaim, o update.StageObservation, abort bool) (err error) {
	members, ok := s.updateStageWriteView(ctx)
	m := members[c.Object()]
	_, step := update.ClassifyStageClaim(m, o, abort)
	if !ok || !c.Valid() || c.Installation != s.scope.InstallationID || m.Ticket != nil {
		return errUpdateStageClaim
	}
	path := s.updateStageClaimPath(c)
	// A prior unlink can be visible before its parent was synced.
	if !abort && len(m.Claims) == 0 && o.Kind == update.StageAbsentSynced && !o.Needed && !o.Retained {
		if !s.checkUpdateStore(ctx) || syncUpdateJournalDirectory(filepath.Dir(path)) != nil {
			return errUpdateStageClaim
		}
		return nil
	}
	if step != update.StageConsume || len(m.Claims) != 1 || m.Claims[0] != c {
		return errUpdateStageClaim
	}
	// A visible ticket unlink may still need a sync before releasing its claim.
	dir := s.cell.path("journal", "updates", "tickets")
	if _, err := updateLockDirectory(dir); !errors.Is(err, os.ErrNotExist) &&
		(err != nil || !s.checkUpdateStore(ctx) || syncUpdateJournalDirectory(dir) != nil) {
		return errUpdateStageClaim
	}
	defer func() { s.hold.failUpdatePublication(err) }()
	raw, _ := json.Marshal(c)
	if !s.removeUpdateStageRecord(ctx, path, raw) {
		return errUpdateStageClaim
	}
	return nil
}

func (s updateStore) advanceUpdateStageTicket(ctx context.Context, id string, o update.StageObservation, abort bool) (err error) {
	members, ok := s.updateStageWriteView(ctx)
	if !ok {
		return errUpdateStageClaim
	}
	for _, m := range members {
		if m.Ticket != nil && m.Ticket.ID == id {
			_, step := update.ClassifyStageClaim(m, o, abort)
			if step == update.StageConsume || step == update.StageRetire {
				defer func() { s.hold.failUpdatePublication(err) }()
				return s.advanceUpdateStageRecords(ctx, m, step)
			}
			return errUpdateStageClaim
		}
	}
	if !abort && validUpdateOperationID(id) && o.Kind == update.StageAbsentSynced && !o.Needed && !o.Retained &&
		s.checkUpdateStore(ctx) && syncUpdateJournalDirectory(s.cell.path("journal", "updates", "tickets")) == nil {
		return nil
	}
	return errUpdateStageClaim
}

func (s updateStore) advanceUpdateStageRecords(ctx context.Context, m update.StageMember, step update.StageStep) error {
	dir := s.cell.path("journal", "updates", "tickets")
	t := m.Ticket
	raw, _ := json.Marshal(t)
	name := t.ID + ".json"
	ticket, absent, consumed, retiring := filepath.Join(dir, "ticket-"+name), filepath.Join(dir, "absent-"+name),
		filepath.Join(dir, "consumed-"+name), filepath.Join(dir, "retiring-"+name)
	if !m.Retiring && s.settleUpdateStoreRecord(ctx, ticket, raw) != nil {
		return errUpdateStageClaim
	}
	if step == update.StageConsume {
		if s.ensureUpdateStoreRecord(ctx, absent, raw) != nil {
			return errUpdateStageClaim
		}
		for _, claim := range t.Claims {
			data, _ := json.Marshal(claim)
			if !s.removeUpdateStageRecord(ctx, s.updateStageClaimPath(claim), data) {
				return errUpdateStageClaim
			}
		}
		return s.ensureUpdateStoreRecord(ctx, consumed, raw)
	}
	// Rename preserves authority while the separate marks are removed.
	if !m.Retiring && (s.settleUpdateStoreRecord(ctx, consumed, raw) != nil || !s.checkUpdateStore(ctx) ||
		unix.Renameat2(unix.AT_FDCWD, ticket, unix.AT_FDCWD, retiring, unix.RENAME_NOREPLACE) != nil) {
		return errUpdateStageClaim
	}
	if s.settleUpdateStoreRecord(ctx, retiring, raw) != nil || !s.removeUpdateStageRecord(ctx, absent, raw) ||
		!s.removeUpdateStageRecord(ctx, consumed, raw) || !s.removeUpdateStageRecord(ctx, retiring, raw) {
		return errUpdateStageClaim
	}
	return nil
}
