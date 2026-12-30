//go:build unix

package trust

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

type managedRecord uint8

const (
	managedTrustState managedRecord = iota + 1
	managedChannelReceipt
	managedHandoff
	managedGeneration
)

// The caller holds all relevant writer fences and supplies previously validated
// root and directory identities. A generation must already be bound by that
// caller. Opening this record only checks the binding.
type managedRecordSite struct {
	root       *os.Root
	directory  os.FileInfo
	record     managedRecord
	generation string
}

type managedRecordTarget struct {
	root     *os.Root
	dir      *os.Root
	identity os.FileInfo
	relative string
	name     string
	pending  string
}

func (s managedRecordSite) open() (*managedRecordTarget, error) {
	var relative, name string
	switch s.record {
	case managedTrustState:
		relative, name = "trust", "trust-state.json"
	case managedChannelReceipt:
		relative, name = "channel", "receipt.json"
	case managedHandoff:
		relative, name = "payload", "handoff.json"
	case managedGeneration:
		if !validGenerationName(s.generation) {
			return nil, ReasonStateInvalid
		}
		relative, name = filepath.Join("payload", s.generation), "generation.json"
	default:
		return nil, ReasonStateInvalid
	}
	if s.record != managedGeneration && s.generation != "" {
		return nil, ReasonStateInvalid
	}
	target := &managedRecordTarget{
		root: s.root, identity: s.directory, relative: relative,
		name: name, pending: "." + name + ".pending",
	}
	if err := target.checkDirectory(); err != nil {
		return nil, err
	}
	dir, err := s.root.OpenRoot(relative)
	if err != nil {
		return nil, ReasonStateIO
	}
	target.dir = dir
	if err := target.checkDirectory(); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return target, nil
}

func managedPrivateDirectory(info os.FileInfo) bool {
	return info != nil && info.Mode() == os.ModeDir|0700 && privateOwned(info)
}

func (t *managedRecordTarget) checkDirectory() error {
	if t.root == nil || !managedPrivateDirectory(t.identity) ||
		privatePathComponents(filepath.Join(t.root.Name(), t.relative)) != nil {
		return ReasonStateIO
	}
	root, err := t.root.Stat(".")
	if err != nil || !managedPrivateDirectory(root) {
		return ReasonStateIO
	}
	namedRoot, err := os.Lstat(t.root.Name())
	if err != nil || !managedPrivateDirectory(namedRoot) || !os.SameFile(root, namedRoot) {
		return ReasonStateIO
	}
	namedDir, err := t.root.Lstat(t.relative)
	if err != nil || !managedPrivateDirectory(namedDir) || !os.SameFile(t.identity, namedDir) {
		return ReasonStateIO
	}
	if t.dir != nil {
		dir, err := t.dir.Stat(".")
		if err != nil || !os.SameFile(t.identity, dir) {
			return ReasonStateIO
		}
	}
	return nil
}

func managedPrivatePending(info os.FileInfo) bool {
	if info == nil || info.Mode() != 0600 || !privateOwned(info) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}

func managedPendingInfo(lstat func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
	info, err := lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !managedPrivatePending(info) {
		return nil, ReasonStateIO
	}
	return info, nil
}

// managedCapacityJournalRemnant classifies one entry from a validated payload
// directory. A true result excludes that entry from both capacity counters.
func managedCapacityJournalRemnant(root *os.Root, payload os.FileInfo, name string) (bool, error) {
	if name != ".handoff.json.pending" {
		return false, nil
	}
	target, err := (managedRecordSite{root: root, directory: payload, record: managedHandoff}).open()
	if err != nil {
		return false, err
	}
	defer func() { _ = target.dir.Close() }()
	info, err := managedPendingInfo(target.dir.Lstat, target.pending)
	if err != nil || info == nil || target.checkDirectory() != nil {
		return false, ReasonStateIO
	}
	return true, nil
}

func (t *managedRecordTarget) read() ([]byte, os.FileInfo, error) {
	if err := t.checkDirectory(); err != nil {
		return nil, nil, err
	}
	info, err := t.dir.Lstat(t.name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, t.checkDirectory()
	}
	policy := unixPrivateRecordOps{strict: true}
	if err != nil || info.Size() < 0 || info.Size() > maxStateBytes {
		return nil, nil, ReasonStateIO
	}
	if _, err := policy.validate(info); err != nil {
		return nil, nil, err
	}
	f, err := openInventoryFile(t.dir, t.name)
	if err != nil {
		return nil, nil, ReasonStateIO
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, nil, ReasonStateIO
	}
	if _, err := policy.validate(opened); err != nil {
		return nil, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil || int64(len(b)) != info.Size() || len(b) > maxStateBytes {
		return nil, nil, ReasonStateIO
	}
	named, err := t.dir.Lstat(t.name)
	if err != nil || !os.SameFile(opened, named) || int64(len(b)) != named.Size() || t.checkDirectory() != nil {
		return nil, nil, ReasonStateIO
	}
	if _, err := policy.validate(named); err != nil {
		return nil, nil, err
	}
	return b, named, nil
}

type managedPublicationOutcome uint8

const (
	managedInconclusive managedPublicationOutcome = iota
	managedUnchanged
	managedPublished
	managedPublishedWithError
	managedProgressed
	managedConflicting
	managedSatisfied
)

// The images have already been validated under the caller's fences. A nil
// predecessor describes confirmed absence. The operation owns the semantics
// for an equal transition and for validating greater progress in other bytes.
type managedPublicationChange struct {
	previous       []byte
	next           []byte
	allowSatisfied bool
	classifyOther  func([]byte) managedPublicationOutcome
}

func (c managedPublicationChange) observe(current []byte) managedPublicationOutcome {
	if (current == nil) == (c.previous == nil) && bytes.Equal(c.previous, current) {
		if c.allowSatisfied && bytes.Equal(c.next, current) {
			return managedSatisfied
		}
		return managedUnchanged
	}
	if bytes.Equal(c.next, current) {
		return managedPublished
	}
	if current != nil && c.classifyOther != nil {
		switch c.classifyOther(current) {
		case managedProgressed:
			return managedProgressed
		case managedInconclusive:
			return managedInconclusive
		}
	}
	return managedConflicting
}

func (c managedPublicationChange) compare(current []byte, err error) UpdatePublicationCheck {
	switch {
	case err != nil:
		return UpdatePublicationUnreadable
	case (current == nil) == (c.previous == nil) && bytes.Equal(current, c.previous):
		return UpdatePublicationOld
	case bytes.Equal(current, c.next):
		return UpdatePublicationNew
	default:
		return UpdatePublicationOther
	}
}

type managedPublicationPoint uint8

const (
	managedPendingObserved managedPublicationPoint = iota + 1
	managedCreated
	managedSourceSynced
	managedBeforeRename
	managedRenamed
	managedDirectorySynced
	managedRenameReady
	managedWritten // This checkpoint and those following it are update-only.
	managedClosed
	managedDirectoryOpened
	managedReopened
)

// Observation and interruption seams are local to a single call.
type managedPublicationProbe struct {
	pendingStat func(string) (os.FileInfo, error)
	at          func(managedPublicationPoint) error
	write       func(*os.File, []byte) (int, error)
	checkHolds  func() error
	holdErr     error
	update      bool

	beforeRename      func() error
	finalCheck        func() error
	rename            func(*os.Root, string, string) error
	priorIdentity     *[2]uint64
	publishedIdentity *UpdateFileIdentity
	publishedPin      **os.File
}

func (p managedPublicationProbe) reach(point managedPublicationPoint) error {
	if p.at != nil && (p.update || point < managedWritten) {
		return p.at(point)
	}
	return nil
}

func (p *managedPublicationProbe) revalidateHolds() error {
	if p.checkHolds == nil {
		return nil
	}
	p.holdErr = p.checkHolds()
	return p.holdErr
}

func (t *managedRecordTarget) checkPending(identity os.FileInfo) error {
	if err := t.checkDirectory(); err != nil {
		return err
	}
	info, err := managedPendingInfo(t.dir.Lstat, t.pending)
	if err != nil || info == nil || !os.SameFile(identity, info) {
		return ReasonStateIO
	}
	return nil
}

func (t *managedRecordTarget) createPending(probe *managedPublicationProbe) (*os.File, os.FileInfo, error) {
	if err := t.checkDirectory(); err != nil {
		return nil, nil, err
	}
	lstat := t.dir.Lstat
	if probe.pendingStat != nil {
		lstat = probe.pendingStat
	}
	old, err := managedPendingInfo(lstat, t.pending)
	if err != nil {
		return nil, nil, err
	}
	if old != nil {
		remnant, err := openInventoryFile(t.dir, t.pending)
		if err != nil {
			return nil, nil, ReasonStateIO
		}
		defer func() { _ = remnant.Close() }()
		opened, err := remnant.Stat()
		if err != nil || !managedPrivatePending(opened) || !os.SameFile(old, opened) {
			return nil, nil, ReasonStateIO
		}
	}
	if err := probe.reach(managedPendingObserved); err != nil {
		return nil, nil, err
	}
	if old != nil {
		if err := t.checkPending(old); err != nil {
			return nil, nil, err
		}
		if err := probe.revalidateHolds(); err != nil {
			return nil, nil, err
		}
		if t.dir.Remove(t.pending) != nil {
			return nil, nil, ReasonStateIO
		}
	}
	if err := t.checkDirectory(); err != nil {
		return nil, nil, err
	}
	if err := probe.revalidateHolds(); err != nil {
		return nil, nil, err
	}
	f, err := t.dir.OpenFile(t.pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, nil, ReasonStateIO
	}
	info, err := f.Stat()
	if err != nil || !managedPrivatePending(info) || t.verifySource(f, info, t.pending, 0) != nil {
		_ = f.Close()
		return nil, nil, ReasonStateIO
	}
	return f, info, nil
}

func (t *managedRecordTarget) verifySource(f *os.File, identity os.FileInfo, name string, size int) error {
	info, err := f.Stat()
	if err != nil || !managedPrivatePending(info) || !os.SameFile(identity, info) || info.Size() != int64(size) {
		return ReasonStateIO
	}
	named, err := managedPendingInfo(t.dir.Lstat, name)
	if err != nil || named == nil || !os.SameFile(identity, named) || t.checkDirectory() != nil {
		return ReasonStateIO
	}
	return nil
}

func (t *managedRecordTarget) syncDirectory(stages *UpdatePublicationStages, probe *managedPublicationProbe) error {
	dir, err := t.dir.Open(".")
	if err != nil {
		return ReasonStateIO
	}
	info, statErr := dir.Stat()
	if statErr != nil || !os.SameFile(t.identity, info) {
		_ = dir.Close()
		return ReasonStateIO
	}
	stages.ParentOpened = true
	if err := probe.reach(managedDirectoryOpened); err != nil {
		_ = dir.Close()
		return err
	}
	if err := probe.revalidateHolds(); err != nil {
		_ = dir.Close()
		return err
	}
	syncErr := dir.Sync()
	stages.ParentSynced = syncErr == nil
	if closeErr := dir.Close(); syncErr != nil || closeErr != nil {
		return ReasonStateIO
	}
	return nil
}

func (t *managedRecordTarget) afterFailure(change managedPublicationChange, stages *UpdatePublicationStages, identity os.FileInfo, probe *managedPublicationProbe) managedPublicationOutcome {
	current, named, err := t.read()
	if stages.Check == 0 {
		stages.Check = change.compare(current, err)
		stages.Reopened = !stages.Renamed && stages.Check == UpdatePublicationOld
		if stages.Renamed && stages.Check == UpdatePublicationNew && !os.SameFile(identity, named) {
			stages.Check = UpdatePublicationUnreadable
		}
	}
	if err != nil {
		return managedInconclusive
	}
	if stages.Renamed && bytes.Equal(current, change.next) {
		return managedPublishedWithError
	}
	observed := change.observe(current)
	if probe.holdErr == nil && !stages.RenameTried && !stages.Renamed && identity != nil && observed == managedUnchanged &&
		t.checkPending(identity) == nil && probe.revalidateHolds() == nil {
		_ = t.dir.Remove(t.pending)
	}
	return observed
}

// publish attempts one replacement. The outcome describes visible bytes,
// while the error still belongs to the original attempt.
func (t *managedRecordTarget) publish(change managedPublicationChange, probe managedPublicationProbe, exact bool) (outcome managedPublicationOutcome, stages UpdatePublicationStages, err error) {
	probe.update = exact
	outcome, err = t.publishRecord(change, probe, exact, &stages)
	return outcome, stages, err
}

func (t *managedRecordTarget) publishRecord(change managedPublicationChange, probe managedPublicationProbe, exact bool, stages *UpdatePublicationStages) (outcome managedPublicationOutcome, result error) {
	if len(change.next) == 0 || len(change.next) > maxStateBytes || len(change.previous) > maxStateBytes {
		return managedInconclusive, ReasonStateInvalid
	}
	change.previous, change.next = bytes.Clone(change.previous), bytes.Clone(change.next)
	current, prior, err := t.read()
	if err != nil {
		return managedInconclusive, err
	}
	if exact && change.compare(current, nil) != UpdatePublicationOld {
		return managedConflicting, ReasonStateInvalid
	}
	if probe.priorIdentity != nil {
		info, err := unixPrivateRecordInfo(prior)
		if err != nil || [2]uint64(info.identity[:2]) != *probe.priorIdentity {
			return managedConflicting, ReasonStateInvalid
		}
	}
	switch observed := change.observe(current); observed {
	case managedPublished, managedSatisfied:
		return observed, nil
	case managedUnchanged:
	default:
		return observed, ReasonStateIO
	}

	stages.Attempted = true
	source, identity, err := t.createPending(&probe)
	pin := source
	defer func() {
		if result != nil {
			outcome = t.afterFailure(change, stages, identity, &probe)
		}
		if source != nil {
			closeErr := source.Close()
			stages.Closed = closeErr == nil && result == nil
			if closeErr != nil && result == nil {
				result = ReasonStateIO
				outcome = t.afterFailure(change, stages, identity, &probe)
			}
		}
		if pin != nil && pin != source {
			_ = pin.Close()
		}
	}()
	if err != nil {
		return managedInconclusive, err
	}
	if err := probe.reach(managedCreated); err != nil {
		return managedInconclusive, err
	}
	write := probe.write
	if write == nil {
		write = (*os.File).Write
	}
	if err := probe.revalidateHolds(); err != nil {
		return managedInconclusive, err
	}
	n, err := write(source, change.next)
	stages.FullWrite = n == len(change.next)
	stages.PartialWrite = n > 0 && !stages.FullWrite
	if err != nil || !stages.FullWrite {
		return managedInconclusive, ReasonStateIO
	}
	if err := probe.reach(managedWritten); err != nil {
		return managedInconclusive, err
	}
	if err := probe.revalidateHolds(); err != nil {
		return managedInconclusive, err
	}
	if source.Sync() != nil {
		return managedInconclusive, ReasonStateIO
	}
	stages.FileSynced = true
	if err := probe.reach(managedSourceSynced); err != nil {
		return managedInconclusive, err
	}
	if exact {
		pin, err = openInventoryFile(t.dir, t.pending)
		if err != nil || t.verifySource(pin, identity, t.pending, len(change.next)) != nil {
			return managedInconclusive, ReasonStateIO
		}
		if probe.publishedIdentity != nil {
			info, err := unixPrivateRecordInfo(identity)
			if err != nil {
				return managedInconclusive, err
			}
			*probe.publishedIdentity = UpdateFileIdentity{Device: info.identity[0], Inode: info.identity[1]}
		}
		err = source.Close()
		source = nil
		if err != nil {
			return managedInconclusive, ReasonStateIO
		}
		stages.Closed = true
		if err := probe.reach(managedClosed); err != nil {
			return managedInconclusive, err
		}
	}
	if err := probe.reach(managedBeforeRename); err != nil {
		return managedInconclusive, err
	}
	current, target, err := t.read()
	if err != nil || !bytes.Equal(current, change.previous) ||
		(prior == nil) != (target == nil) || (prior != nil && !os.SameFile(prior, target)) {
		return managedInconclusive, ReasonStateIO
	}
	if err := t.verifySource(pin, identity, t.pending, len(change.next)); err != nil {
		return managedInconclusive, err
	}
	if err := probe.reach(managedRenameReady); err != nil {
		return managedInconclusive, err
	}
	if err := probe.revalidateHolds(); err != nil {
		return managedInconclusive, err
	}
	rename := probe.rename
	if rename == nil {
		rename = (*os.Root).Rename
	}
	if probe.beforeRename != nil {
		if err := probe.beforeRename(); err != nil {
			return managedInconclusive, err
		}
		held, err := io.ReadAll(io.NewSectionReader(pin, 0, int64(len(change.next))+1))
		if err != nil || !bytes.Equal(held, change.next) {
			return managedInconclusive, ReasonStateIO
		}
		if err := t.verifySource(pin, identity, t.pending, len(change.next)); err != nil {
			return managedInconclusive, err
		}
	}
	if probe.priorIdentity != nil {
		current, named, err := t.read()
		if err != nil || named == nil || !os.SameFile(prior, named) || !bytes.Equal(current, change.previous) {
			return managedInconclusive, ReasonStateIO
		}
		if err := probe.revalidateHolds(); err != nil {
			return managedInconclusive, err
		}
	}
	// The switch's liveness check must immediately precede the rename.
	if probe.finalCheck != nil {
		if err := probe.finalCheck(); err != nil {
			return managedInconclusive, err
		}
	}
	stages.RenameTried = exact
	if rename(t.dir, t.pending, t.name) != nil {
		return managedInconclusive, ReasonStateIO
	}
	stages.Renamed = true
	if err := probe.reach(managedRenamed); err != nil {
		return managedInconclusive, err
	}
	if err := t.verifySource(pin, identity, t.name, len(change.next)); err != nil {
		return managedInconclusive, err
	}
	if err := t.syncDirectory(stages, &probe); err != nil {
		return managedInconclusive, err
	}
	if err := probe.reach(managedDirectorySynced); err != nil {
		return managedInconclusive, err
	}
	if !exact {
		return managedPublished, t.verifySource(pin, identity, t.name, len(change.next))
	}
	current, named, err := t.read()
	stages.Check = change.compare(current, err)
	if err == nil && (named == nil || !os.SameFile(identity, named)) {
		stages.Check = UpdatePublicationUnreadable
	}
	if stages.Check != UpdatePublicationNew {
		return managedInconclusive, ReasonStateIO
	}
	stages.Reopened = true
	if err := probe.reach(managedReopened); err != nil {
		return managedPublished, err
	}
	if probe.publishedPin != nil {
		// The independent read must compare while this inode is still pinned.
		*probe.publishedPin, pin = pin, nil
	}
	return managedPublished, nil
}
