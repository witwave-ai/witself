package trust

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func projectionPair(j HandoffJournal, source, target string, side update.ProjectionSide) (update.ProjectionPair, error) {
	a, b := j.Generations[source], j.Generations[target]
	for _, row := range j.Generations {
		if row.State == "activating" {
			return update.ProjectionPair{}, ReasonHandoffTransition
		}
	}
	bound := b.UpdateBinding != nil && b.Predecessor != nil &&
		*b.Predecessor == (HandoffPredecessor{Generation: source, Revision: a.Revision})
	sourceSelected := side == update.ProjectionSource && a.State == "activated" &&
		(b.State == "" || b.State == "staged" || b.State == "faulted" && bound)
	targetSelected := side == update.ProjectionTarget && a.State == "superseded" &&
		b.State == "activated" && bound && b.Revision == j.Revision
	if !validGenerationName(source) || !validGenerationName(target) || source == target || !sourceSelected && !targetSelected {
		return update.ProjectionPair{}, ReasonHandoffTransition
	}
	project := func(name string, row HandoffRecord) (p update.ProjectionRow) {
		if row.State != "" {
			p.Release = update.ProjectionRelease{Generation: name, Revision: row.Revision}
		}
		if h := row.Predecessor; h != nil {
			p.Predecessor = update.ProjectionRelease{Generation: h.Generation, Revision: h.Revision}
		}
		return p
	}
	pair := update.ProjectionPair{Source: project(source, a), Target: project(target, b)}
	if b.State == "faulted" {
		pair.TargetDiscardRevision = j.Revision
	}
	return pair, nil
}

func projectionRelease(root string, j HandoffJournal, name, target string, member update.HostMember) (string, error) {
	g, err := LoadGeneration(root, name)
	if name == target {
		text := member.EntryText(target)
		if member.Role != "service_host" || !update.ValidDigest(member.Digest) || !installationEntryShape(text) {
			return "", ReasonEntryInvalid
		}
		if err != nil {
			if projectionTargetUnavailable(root, target, err) {
				return text, nil
			}
			return "", err
		}
		actual, err := HandoffSignedHost(g)
		if err != nil || member != (update.HostMember{Path: actual.Path, Role: actual.Role, Size: actual.Size, Digest: actual.Digest}) {
			return "", ReasonGenerationInvalid
		}
	}
	if err == nil && g.ManifestDigest != j.Generations[name].StagingAnchor.Document {
		err = ReasonGenerationInvalid
	}
	return installationEntryText(name, g.Host), err
}

func projectionTargetUnavailable(root, target string, loadErr error) bool {
	dir := filepath.Join(root, "payload", target)
	info, err := os.Lstat(dir)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission)
	}
	if !info.IsDir() || !privateOwned(info) {
		return false
	}
	record, err := os.Lstat(filepath.Join(dir, "generation.json"))
	if info.Mode().Perm() != 0500 {
		return errors.Is(err, os.ErrPermission)
	}
	return errors.Is(err, os.ErrPermission) || errors.Is(loadErr, os.ErrNotExist) ||
		errors.Is(loadErr, ReasonStateIO) && err == nil && record.Mode().IsRegular() && record.Mode().Perm() == 0600 && privateOwned(record)
}

func projectionEntryState(root string, j HandoffJournal, pair update.ProjectionPair, side update.ProjectionSide, found installationEntryFound, member update.HostMember) (update.ProjectionRelease, update.ProjectionClass, error) {
	selected, other := pair.Rows(side)
	var err error
	target := pair.Target.Release.Generation
	selected.Release.Entry, err = projectionRelease(root, j, selected.Release.Generation, target, member)
	if err != nil {
		return selected.Release, update.ProjectionUnknown, err
	}
	kind := update.ProjectionUnowned
	switch found.kind {
	case installationEntryAbsent:
		kind = update.ProjectionMissing
	case installationEntryValid:
		kind = update.ProjectionPresent
		name := strings.SplitN(found.text, "/", 3)[1]
		switch name {
		case other.Release.Generation:
			other.Release.Entry, err = projectionRelease(root, j, name, target, member)
		case selected.Predecessor.Generation:
			receipt := predecessorReceipt(j, HandoffPredecessor{Generation: name, Revision: selected.Predecessor.Revision})
			if receipt == nil || !handoverReceipt(root, receipt) {
				return selected.Release, update.ProjectionUnknown, ReasonEntryInvalid
			}
			selected.Predecessor.Entry = strings.TrimPrefix(receipt.Host, root+"/")
		}
	}
	return selected.Release, pair.ClassifyEntry(side, kind, found.text), err
}

func (s *updateSession) projectionCheck(expected HandoffJournal, step string) error {
	if step != "" && s.projectionProbe != nil {
		if err := s.projectionProbe(step); err != nil {
			return err
		}
	}
	s.failed = revalidateUpdateJournal(s.ctx, s.writer.root, expected, s.check)
	if _, ok := s.failed.(Reason); s.failed != nil && !ok {
		s.failed = ReasonInstallationInvalid
	}
	return s.failed
}

func (s *updateSession) projectEntry(expected HandoffJournal, source, target string, side update.ProjectionSide, member ...update.HostMember) error {
	return s.projectUpdateName(expected, source, target, side, member, false)
}

func (s *updateSession) projectBinding(expected HandoffJournal, source, target string, side update.ProjectionSide, member ...update.HostMember) error {
	return s.projectUpdateName(expected, source, target, side, member, true)
}

func (s *updateSession) projectUpdateName(expected HandoffJournal, source, target string, side update.ProjectionSide, members []update.HostMember, binding bool) error {
	return s.use(func() error {
		var member update.HostMember
		if len(members) != 0 {
			if len(members) != 1 {
				return ReasonEntryInvalid
			}
			member = members[0]
		}
		check := func(step string) error { return s.projectionCheck(expected, step) }
		if err := check(""); err != nil {
			return err
		}
		pair, err := projectionPair(expected, source, target, side)
		if err != nil {
			return err
		}
		found, err := readInstallationEntry(s.writer.dir, installationEntryName)
		if err != nil {
			return err
		}
		selected, class, err := projectionEntryState(s.writer.root, expected, pair, side, found, member)
		if err != nil {
			return err
		}
		right := func() error { return expectInstallationEntry(s.writer.dir, installationEntryName, &selected.Entry) }
		if binding {
			if class != update.ProjectionRight {
				return ReasonEntryInvalid
			}
			return s.projectServiceBinding(pair, side, selected, func(step string) error {
				if err := check(step); err != nil {
					return err
				}
				return right()
			})
		}
		switch class {
		case update.ProjectionRight:
			return settleProjection("entry", check, s.writer.dir.Sync, right)
		case update.ProjectionExplained, update.ProjectionAbsentApplicable:
			var prior *string
			if class == update.ProjectionExplained {
				prior = &found.text
			}
			result, err := writeInstallationEntry(s.ctx, s.writer, prior, selected.Entry, check)
			if err != nil && result.MayHaveWritten {
				s.failed = err
			}
			return err
		default:
			return ReasonEntryInvalid
		}
	})
}

func projectionBindingState(root string, pair update.ProjectionPair, side update.ProjectionSide) (servicebinding.Record, update.ProjectionClass, error) {
	kind, record, err := readServiceBinding(root)
	if err != nil {
		return record, update.ProjectionUnknown, err
	}
	descriptor := update.ProjectionUnowned
	if kind == serviceBindingAbsent {
		d, err := readServiceDescriptor(root)
		switch {
		case errors.Is(err, os.ErrNotExist):
			descriptor = update.ProjectionMissing
		case err != nil:
			return record, update.ProjectionUnknown, err
		case d.Adapter == "systemd-user" && d.Payload.Host == filepath.Join(root, installationEntryName) && len(d.Payload.Args) == 0:
			descriptor = update.ProjectionPresent
		}
	}
	return record, pair.ClassifyBinding(side, kind, record.Generation, record.ActivationRevision, descriptor), nil
}

func settleProjection(name string, check func(string) error, sync, readback func() error) error {
	if err := check("settle " + name + " sync"); err != nil {
		return err
	}
	if sync() != nil {
		return ReasonStateIO
	}
	if err := check("settle " + name + " readback"); err != nil {
		return err
	}
	return readback()
}

func (s *updateSession) projectServiceBinding(pair update.ProjectionPair, side update.ProjectionSide, selected update.ProjectionRelease, check func(string) error) error {
	root := s.writer.root
	prior, class, err := projectionBindingState(root, pair, side)
	if err != nil {
		return err
	}
	checkRecord := func(want servicebinding.Record, wantClass update.ProjectionClass) error {
		got, gotClass, err := projectionBindingState(root, pair, side)
		if err == nil && (got != want || gotClass != wantClass) {
			return ReasonServiceBindingInvalid
		}
		return err
	}
	switch class {
	case update.ProjectionAbsentNotApplicable:
		return checkRecord(prior, class)
	case update.ProjectionRight:
		return settleProjection("binding", check, func() error { return syncInstallationDirectory(filepath.Join(root, "service"), nil) },
			func() error { return checkRecord(prior, class) })
	case update.ProjectionExplained, update.ProjectionAbsentApplicable:
		if prior.Revision == math.MaxUint64 {
			return ReasonStateInvalid
		}
		next := servicebinding.Record{Generation: selected.Generation, ActivationRevision: selected.Revision, Revision: prior.Revision + 1}
		result, err := publishServiceBinding(s.ctx, s.writer, next, RepublishResult{}, func(step string) error {
			if err := check(step); err != nil {
				return err
			}
			if step == "temporary binding.json" || step == "rename binding.json" {
				return checkRecord(prior, class)
			}
			return nil
		})
		if err == nil {
			if err = check("binding readback"); err == nil {
				err = checkRecord(next, update.ProjectionRight)
			}
		}
		if err != nil && result.BindingMayHaveWritten {
			s.failed = err
		}
		return err
	default:
		return ReasonServiceBindingInvalid
	}
}
