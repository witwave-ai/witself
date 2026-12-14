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

type managedPublicationPoint uint8

const (
	managedPendingObserved managedPublicationPoint = iota + 1
	managedCreated
	managedSourceSynced
	managedBeforeRename
	managedRenamed
	managedDirectorySynced
	managedRenameReady
)

// Observation and interruption seams are local to a single call.
type managedPublicationProbe struct {
	pendingStat func(string) (os.FileInfo, error)
	at          func(managedPublicationPoint) error
}

func (p managedPublicationProbe) reach(point managedPublicationPoint) error {
	if p.at != nil {
		return p.at(point)
	}
	return nil
}

func (t *managedRecordTarget) removePending(identity os.FileInfo) error {
	if err := t.checkDirectory(); err != nil {
		return err
	}
	info, err := managedPendingInfo(t.dir.Lstat, t.pending)
	if err != nil || info == nil || !os.SameFile(identity, info) || t.dir.Remove(t.pending) != nil {
		return ReasonStateIO
	}
	return nil
}

func (t *managedRecordTarget) createPending(probe managedPublicationProbe) (*os.File, os.FileInfo, error) {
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
		if err := t.removePending(old); err != nil {
			return nil, nil, err
		}
	}
	if err := t.checkDirectory(); err != nil {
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

func (t *managedRecordTarget) syncDirectory() error {
	dir, err := t.dir.Open(".")
	if err != nil {
		return ReasonStateIO
	}
	info, statErr := dir.Stat()
	if statErr != nil || !os.SameFile(t.identity, info) {
		_ = dir.Close()
		return ReasonStateIO
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil || closeErr != nil {
		return ReasonStateIO
	}
	return nil
}

func (t *managedRecordTarget) afterFailure(change managedPublicationChange, renamed bool, identity os.FileInfo) managedPublicationOutcome {
	current, _, err := t.read()
	if err != nil {
		return managedInconclusive
	}
	if renamed && bytes.Equal(current, change.next) {
		return managedPublishedWithError
	}
	observed := change.observe(current)
	if !renamed && identity != nil && observed == managedUnchanged {
		_ = t.removePending(identity)
	}
	return observed
}

// publish attempts one replacement. The outcome describes visible bytes,
// while the error still belongs to the original attempt.
func (t *managedRecordTarget) publish(change managedPublicationChange, probe managedPublicationProbe) (outcome managedPublicationOutcome, result error) {
	if len(change.next) == 0 || len(change.next) > maxStateBytes || len(change.previous) > maxStateBytes {
		return managedInconclusive, ReasonStateInvalid
	}
	change.previous, change.next = bytes.Clone(change.previous), bytes.Clone(change.next)
	current, prior, err := t.read()
	if err != nil {
		return managedInconclusive, err
	}
	switch observed := change.observe(current); observed {
	case managedPublished, managedSatisfied:
		return observed, nil
	case managedUnchanged:
	default:
		return observed, ReasonStateIO
	}

	source, identity, err := t.createPending(probe)
	renamed := false
	defer func() {
		if result != nil {
			outcome = t.afterFailure(change, renamed, identity)
		}
		if source != nil && source.Close() != nil && result == nil {
			result = ReasonStateIO
			outcome = t.afterFailure(change, renamed, identity)
		}
	}()
	if err != nil {
		return managedInconclusive, err
	}
	if err := probe.reach(managedCreated); err != nil {
		return managedInconclusive, err
	}
	if n, err := source.Write(change.next); err != nil || n != len(change.next) {
		return managedInconclusive, ReasonStateIO
	}
	if source.Sync() != nil {
		return managedInconclusive, ReasonStateIO
	}
	if err := probe.reach(managedSourceSynced); err != nil {
		return managedInconclusive, err
	}
	if err := probe.reach(managedBeforeRename); err != nil {
		return managedInconclusive, err
	}
	current, target, err := t.read()
	if err != nil || !bytes.Equal(current, change.previous) ||
		(prior == nil) != (target == nil) || (prior != nil && !os.SameFile(prior, target)) {
		return managedInconclusive, ReasonStateIO
	}
	if err := t.verifySource(source, identity, t.pending, len(change.next)); err != nil {
		return managedInconclusive, err
	}
	if err := probe.reach(managedRenameReady); err != nil {
		return managedInconclusive, err
	}
	if t.dir.Rename(t.pending, t.name) != nil {
		return managedInconclusive, ReasonStateIO
	}
	renamed = true
	if err := probe.reach(managedRenamed); err != nil {
		return managedInconclusive, err
	}
	if err := t.verifySource(source, identity, t.name, len(change.next)); err != nil {
		return managedInconclusive, err
	}
	if err := t.syncDirectory(); err != nil {
		return managedInconclusive, err
	}
	if err := probe.reach(managedDirectorySynced); err != nil {
		return managedInconclusive, err
	}
	if err := t.verifySource(source, identity, t.name, len(change.next)); err != nil {
		return managedInconclusive, err
	}
	return managedPublished, nil
}
