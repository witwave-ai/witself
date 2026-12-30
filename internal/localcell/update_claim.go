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

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const errUpdateStageClaim fixedCause = "update_stage_claim"
const updateStageLimit = 256

type updateInstallationHold interface {
	RevalidateInstallation(context.Context, string) error
}

func (s updateStore) updateStageClaimPath(c update.StageClaim) string {
	leaf := "builder.json"
	if c.Location == update.StageIntroduced {
		leaf = "introduced.json"
	}
	return s.cell.path("journal", "updates", c.Operation, "claims", leaf)
}

func readUpdateStageNames(ctx context.Context, dir string) ([]string, error) {
	info, err := updateLockDirectory(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errUpdateStageClaim
	}
	names, err := readUpdateHistoryNames(ctx, dir, info)
	if err != nil {
		return nil, errUpdateStageClaim
	}
	return names, nil
}

func (s updateStore) readUpdateStageClaims(ctx context.Context) (map[string]update.StageMember, error) {
	if !s.checkReadUpdateStore(ctx) {
		return nil, errUpdateStageClaim
	}
	root := s.cell.path("journal", "updates")
	names, err := readUpdateStageNames(ctx, root)
	if err != nil {
		return nil, err
	}
	members, err := s.readUpdateStageMembers(ctx, root, names)
	if err != nil || !s.checkReadUpdateStore(ctx) {
		return nil, errUpdateStageClaim
	}
	return members, nil
}

func (s updateStore) readUpdateStageMembers(ctx context.Context, root string, names []string) (map[string]update.StageMember, error) {
	members := make(map[string]update.StageMember)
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
		leaves, err := readUpdateStageNames(ctx, dir)
		if err != nil {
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
	if err := s.readUpdateStageTickets(ctx, filepath.Join(root, "tickets"), members); err != nil || updateStageObligations(members) > updateStageLimit {
		return nil, errUpdateStageClaim
	}
	return members, nil
}

func updateStageObligations(members map[string]update.StageMember) int {
	count := 0
	for _, m := range members {
		if m.Temporary && !m.Invalid {
			continue
		}
		// A valid ticket takes over its claims. Its progress marks are one obligation.
		if m.Ticket != nil && !m.Invalid {
			count++
		} else {
			count += max(1, len(m.Claims))
		}
	}
	return count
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
	names, err := readUpdateStageNames(ctx, dir)
	if err != nil {
		return err
	}
	primary := make(map[string]bool)
	ids := make(map[string]string)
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
		if other, exists := ids[t.ID]; exists && other != key {
			prior := members[other]
			prior.Invalid = true
			members[other] = prior
			m.Invalid = true
		}
		ids[t.ID] = key
		if len(ids) > updateStageLimit {
			return errUpdateStageClaim
		}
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
			_, step := update.ClassifyStageClaim(m, update.StageObservation{Kind: update.StageAbsent,
				TicketKind: update.StageAbsent, StageTicketID: m.Ticket.ID, Object: key}, false)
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
	if s.cold == nil || !s.checkUpdateStore(ctx) || !c.Valid() || c.Installation != s.scope.InstallationID ||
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
	members, ok := s.updateStageWriteView(ctx)
	m := members[c.Object()]
	retry := slices.Equal(m.Claims, []update.StageClaim{c})
	if !ok || m.Ticket != nil || len(m.Claims) != 0 && !retry ||
		!retry && updateStageObligations(members) == updateStageLimit {
		return errUpdateStageClaim
	}
	if !s.settleUpdateStageOpener(ctx, c.Operation) {
		return errUpdateStageClaim
	}
	defer func() { s.hold.failUpdatePublication(err) }()
	if !s.ensureUpdateStageDir(ctx, filepath.Dir(path)) {
		return errUpdateStageClaim
	}
	raw, _ := json.Marshal(c)
	return s.ensureUpdateStoreRecord(ctx, path, raw)
}

func (s updateStore) settleUpdateStageOpener(ctx context.Context, operation string) bool {
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil || log.updateID != operation || log.pending == nil || log.competing || log.tornTail {
		return false
	}
	_, err = s.cell.settleUpdateLog(ctx, s.hold, log, updateLogSuffix{}, &s)
	return err == nil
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
	if !s.settleUpdateStageOpener(ctx, t.Operation) {
		return errUpdateStageClaim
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

// settleUpdateStageTicket returns the sweep callback's durable read under the command hold.
func (s updateStore) settleUpdateStageTicket(ctx context.Context, object string) (m update.StageMember, err error) {
	members, ok := s.updateStageWriteView(ctx)
	if !ok {
		return m, errUpdateStageClaim
	}
	m = members[object]
	if m.Ticket != nil {
		defer func() { s.hold.failUpdatePublication(err) }()
		name := "ticket-" + m.Ticket.ID
		if m.Retiring {
			name = "retiring-" + m.Ticket.ID
		}
		raw, _ := json.Marshal(m.Ticket)
		if s.settleUpdateStoreRecord(ctx, s.cell.path("journal", "updates", "tickets", name+".json"), raw) != nil {
			return update.StageMember{}, errUpdateStageClaim
		}
		m.TicketDurable = true
	}
	return m, nil
}

func (s updateStore) updateStageWriteView(ctx context.Context) (map[string]update.StageMember, bool) {
	if missingUpdateColdHold(s.installation) || s.cold == nil {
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

func (s updateStore) removeUpdateStageRecord(ctx context.Context, path string, raw []byte, publication *lockfile.Guard) bool {
	check := func() bool {
		return s.checkUpdateStore(ctx) && (publication == nil || publication.Revalidate(ctx) == nil)
	}
	got, err := readUpdateStoreBytes(ctx, path)
	if !errors.Is(err, os.ErrNotExist) && (err != nil || raw == nil || !bytes.Equal(got, raw) ||
		!check() || removePrivateFile(path) != nil) {
		return false
	}
	return check() && syncUpdateJournalDirectory(filepath.Dir(path)) == nil && check()
}

func (s updateStore) consumeUpdateStageClaim(ctx context.Context, c update.StageClaim, o update.StageObservation, abort bool) (err error) {
	members, ok := s.updateStageWriteView(ctx)
	m := members[c.Object()]
	_, step := update.ClassifyStageClaim(m, o, abort)
	if abort || !ok || !c.Valid() || c.Installation != s.scope.InstallationID || m.Ticket != nil {
		return errUpdateStageClaim
	}
	path := s.updateStageClaimPath(c)
	// A prior unlink can be visible before its parent was synced.
	if len(m.Claims) == 0 && o.StageAbsence(c.Object(), "") && !o.Needed && !o.Retained {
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
	if !s.removeUpdateStageRecord(ctx, path, raw, nil) {
		return errUpdateStageClaim
	}
	return nil
}

// consumeUpdateStageClaimOnAbort takes the publication lock after finding the claim.
func (s updateStore) consumeUpdateStageClaimOnAbort(ctx context.Context, c update.StageClaim, observe func() (update.StageObservation, error)) (err error) {
	if s.cold == nil || observe == nil || !c.Valid() || c.Installation != s.scope.InstallationID || c.Location != update.StageIntroduced {
		return errUpdateStageClaim
	}
	members, err := s.readUpdateStageClaims(ctx)
	m := members[c.Object()]
	if err != nil || m.Invalid || m.Ticket != nil || len(m.Claims) != 0 && !slices.Equal(m.Claims, []update.StageClaim{c}) ||
		!s.settleUpdateStageOpener(ctx, c.Operation) {
		return errUpdateStageClaim
	}
	payload := s.cell.path("payload")
	publication, err := lockfile.AcquireExisting(ctx, payload, ".handoff.lock")
	if err != nil {
		return errUpdateStageClaim
	}
	defer func() { _ = publication.Close() }()
	target := filepath.Join(payload, c.Generation)
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) || !s.checkUpdateStore(ctx) ||
		publication.Revalidate(ctx) != nil || syncUpdateJournalDirectory(payload) != nil {
		return errUpdateStageClaim
	}
	o, err := observe()
	_, absence := os.Lstat(target)
	o.Actor = c.Operation
	_, step := update.ClassifyStageClaim(m, o, true)
	if err != nil || !errors.Is(absence, os.ErrNotExist) ||
		step != update.StageConsume && (len(m.Claims) != 0 || !o.StageAbsence(c.Object(), "") || o.Needed || o.Retained) {
		return errUpdateStageClaim
	}
	defer func() { s.hold.failUpdatePublication(err) }()
	var raw []byte
	if len(m.Claims) != 0 {
		raw, _ = json.Marshal(c)
	}
	if !s.removeUpdateStageRecord(ctx, s.updateStageClaimPath(c), raw, publication) {
		return errUpdateStageClaim
	}
	return nil
}

func (s updateStore) advanceUpdateStageTicket(ctx context.Context, id string, o update.StageObservation, abort bool) (err error) {
	if abort || !validUpdateOperationID(id) || o.Object == "" || !o.StageAbsence(o.Object, id) || o.Needed || o.Retained {
		return errUpdateStageClaim
	}
	m, err := s.settleUpdateStageTicket(ctx, o.Object)
	if err != nil {
		return errUpdateStageClaim
	}
	if m.Ticket != nil {
		_, step := update.ClassifyStageClaim(m, o, abort)
		if step != update.StageConsume && step != update.StageRetire {
			return errUpdateStageClaim
		}
		defer func() { s.hold.failUpdatePublication(err) }()
		return s.advanceUpdateStageRecords(ctx, m, step)
	}
	if len(m.Claims) == 0 &&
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
	if step == update.StageConsume {
		if s.ensureUpdateStoreRecord(ctx, absent, raw) != nil {
			return errUpdateStageClaim
		}
		for _, claim := range t.Claims {
			data, _ := json.Marshal(claim)
			if !s.removeUpdateStageRecord(ctx, s.updateStageClaimPath(claim), data, nil) {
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
	if s.settleUpdateStoreRecord(ctx, retiring, raw) != nil || !s.removeUpdateStageRecord(ctx, absent, raw, nil) ||
		!s.removeUpdateStageRecord(ctx, consumed, raw, nil) || !s.removeUpdateStageRecord(ctx, retiring, raw, nil) {
		return errUpdateStageClaim
	}
	return nil
}
