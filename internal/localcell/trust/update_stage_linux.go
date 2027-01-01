package trust

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

// UpdateStageRequest supplies accepted material and the operation's claim store.
// Archives remain caller-owned. Record writers must settle and reread the exact
// record before returning success.
type UpdateStageRequest struct {
	Operation   string
	Maintenance uint64
	Set         VerifiedSet
	Components  []Component
	Verifier    *Verifier
	Archives    map[string]*os.File
	Budget      uint64
	ReadMembers func() (map[string]update.StageMember, error)
	WriteClaim  func(update.StageClaim) error
	StageRecord func(string, update.StageMember, update.StageObservation, update.StageStep) (update.StageMember, error)
}

type updateStagePublication struct {
	generation Generation
	claim      update.StageClaim
	budget     uint64
	seal       updateObservationSeal
}

func (s *updateSession) stageUpdate(r UpdateStageRequest) (Generation, error) {
	var g Generation
	var before UpdateObservation
	err := s.use(func() (err error) {
		if s.stageStarted || r.ReadMembers == nil || r.WriteClaim == nil || r.StageRecord == nil {
			return ReasonStateInvalid
		}
		s.stageStarted = true
		before, err = s.issueSwitchObservation()
		if err != nil {
			return err
		}
		if r.Verifier == nil || r.Verifier != s.input.verifier ||
			!bytes.Equal(r.Set.Document, s.input.set.Document) || !bytes.Equal(r.Set.Envelope, s.input.set.Envelope) {
			return ReasonNotInstalled
		}
		g, err = checkStage(&s.input.checker, &MemoryState{state: s.input.state}, r.Set, r.Components, s.writer.root)
		return err
	})
	if err != nil {
		return Generation{}, err
	}
	claim := update.StageClaim{Installation: before.InstallationID, Operation: r.Operation,
		Maintenance: r.Maintenance, Generation: g.Name, Document: g.ManifestDigest, Location: update.StageBuilder}
	if !claim.Valid() || before.Activating != "" {
		return Generation{}, ReasonStateInvalid
	}
	_, staged := before.Journal.Generations[g.Name]
	if err := s.sweepUpdateStage(r, staged); err != nil {
		return Generation{}, err
	}
	err = s.use(func() error {
		current, err := s.issueSwitchObservation()
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(before, current) {
			return ReasonStateInvalid
		}
		capacity, err := readGenerationCapacity(before.Root, g, r.Budget, before.Journal)
		if err != nil {
			return err
		}
		if !capacity.Fits {
			return ReasonPayloadBudget
		}
		if staged {
			if g, err = s.checkOrdinaryStaged(before, g); err != nil {
				return err
			}
			if g, err = s.checkOrdinaryStaged(before, g); err != nil {
				return err
			}
			return s.checkPublicationEffect()
		}
		if err := s.advanceStageTrust(before, g); err != nil {
			return err
		}
		before, err = s.issueSwitchObservation()
		return err
	})
	if err != nil {
		return Generation{}, err
	}
	if staged {
		return g, nil
	}
	build := path.Join("journal", "updates", r.Operation, "build")
	if err := s.proveStageClaim(r, claim); err != nil {
		return Generation{}, err
	}
	if err := s.use(func() error {
		if err := s.recheckStageAuthority(before); err != nil {
			return err
		}
		return s.buildUpdateStage(build, g, r.Archives)
	}); err != nil {
		return Generation{}, err
	}
	claim.Location = update.StageIntroduced
	if err := s.proveStageClaim(r, claim); err != nil {
		return Generation{}, err
	}
	if err := s.use(func() error {
		if err := s.recheckStageAuthority(before); err != nil {
			return err
		}
		sealed, err := s.introduceUpdateStage(build, g)
		if err == nil {
			s.stagePublication = &updateStagePublication{generation: sealed, claim: claim, budget: r.Budget, seal: *before.switchSeal}
		}
		return err
	}); err != nil {
		return Generation{}, err
	}
	return g, nil
}

func (s *updateSession) publishStage(expected UpdateObservation, anchor HandoffAnchor, read func() (map[string]update.StageMember, error)) (UpdateSwitchResult, error) {
	var stage *updateStagePublication
	if err := s.use(func() error { stage = s.stagePublication; return nil }); err != nil {
		s.switchBlocked.Store(true)
		var result UpdateSwitchResult
		result.Publication.Record = UpdatePublicationHandoff
		result.Publication.FirstError = err
		return result, err
	}
	var claimErr error
	if stage != nil && read != nil {
		claimErr = checkStageClaim(read, stage.claim)
	}
	result, secondErr := s.publishHandoff(expected, nil, nil, func(before UpdateObservation) (string, string, error) {
		if stage == nil || s.stagePublication != stage {
			return "", "", ReasonHandoffTransition
		}
		if claimErr != nil {
			return "", "", claimErr
		}
		if read == nil || stage.seal != *before.switchSeal {
			return "", "", ReasonStateInvalid
		}
		g := stage.generation
		if anchor.Document != g.ManifestDigest || !HandoffAnchorAdmitted(anchor, before.Trust) {
			return "", "", ReasonPayloadIdentity
		}
		journal, err := HandoffUpdateStage(before.Journal, g.Name, anchor)
		if err != nil {
			return "", "", err
		}
		image, err := HandoffCanonical(journal)
		if err != nil {
			return "", "", err
		}
		capacity, err := readGenerationCapacity(before.Root, g, stage.budget, journal)
		if err != nil {
			return "", "", err
		}
		if !capacity.Staged || !capacity.Fits {
			return "", "", ReasonPayloadBudget
		}
		s.stagePublication = nil
		return image, "", nil
	}, func(after UpdateObservation) error {
		_, err := s.checkOrdinaryStaged(after, stage.generation)
		holdErr := s.checkPublicationEffect()
		if err != nil {
			return err
		}
		return holdErr
	})
	if result.Outcome == UpdateSwitchUnproved {
		s.switchBlocked.Store(true)
	}
	if claimErr != nil {
		result.Publication.FirstError = claimErr
	}
	if result.Publication.FirstError != nil {
		return result, result.Publication.FirstError
	}
	if secondErr != nil || result.Outcome == UpdateSwitchReplaced {
		return result, secondErr
	}
	return result, ReasonStateIO
}

func (s *updateSession) recheckStageAuthority(expected UpdateObservation) error {
	actual, err := s.issueSwitchObservation()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(expected, actual) {
		return ReasonStateInvalid
	}
	return nil
}

func (s *updateSession) advanceStageTrust(before UpdateObservation, g Generation) error {
	prior, next := before.Trust, g.Trust
	if next.InitialRootID != prior.InitialRootID || len(next.RootHistory) < len(prior.RootHistory) ||
		!slices.Equal(next.RootHistory[:len(prior.RootHistory)], prior.RootHistory) ||
		next.DelegationSequence < prior.DelegationSequence ||
		next.DelegationSequence == prior.DelegationSequence && next.DelegationDigest != prior.DelegationDigest {
		return ReasonReplay
	}
	for name, old := range prior.Releases {
		record := next.Releases[name]
		if record.Sequence < old.Sequence || record.Sequence == old.Sequence && (record.Digest != old.Digest || record.Tag != old.Tag) {
			return ReasonReplay
		}
	}
	for digest, record := range prior.Installed {
		if next.Installed[digest] != record {
			return ReasonStateInvalid
		}
	}
	if reflect.DeepEqual(prior, next) {
		return nil
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return ReasonStateInvalid
	}
	id := before.trustRecord.identity
	evidence := s.publishUpdateRecordWith(func(work func() error) error { return work() }, UpdatePublicationTrustState,
		[]byte(before.trustRecord.bytes), raw, managedPublicationProbe{priorIdentity: &[2]uint64{id.Device, id.Inode}})
	if completeUpdateReplacement(evidence) {
		return nil
	}
	s.settledHandoff = nil
	s.switchBlocked.Store(true)
	if evidence.Attempt != 0 {
		s.pair.MarkPublicationUnproved()
	}
	if evidence.FirstError != nil {
		return evidence.FirstError
	}
	return ReasonStateIO
}

func (s *updateSession) proveStageClaim(r UpdateStageRequest, claim update.StageClaim) error {
	if err := s.use(func() error { return s.stageBefore("write stage claim") }); err != nil {
		return err
	}
	if err := r.WriteClaim(claim); err != nil {
		return err
	}
	if err := checkStageClaim(r.ReadMembers, claim); err != nil {
		return err
	}
	return s.use(s.checkPublicationEffect)
}

func checkStageClaim(read func() (map[string]update.StageMember, error), claim update.StageClaim) error {
	members, err := read()
	if err != nil {
		return err
	}
	m := members[claim.Object()]
	if m.Invalid || m.Ticket != nil || m.Temporary || len(m.Claims) != 1 || m.Claims[0] != claim {
		return ReasonStateInvalid
	}
	return nil
}

func (s *updateSession) sweepUpdateStage(r UpdateStageRequest, staged bool) error {
	syncedPending := map[string]bool{".handoff.json.pending": false, "trust/.trust-state.json.pending": false}
	for range 4096 {
		members, err := r.ReadMembers()
		if err != nil {
			return err
		}
		observed, err := s.observeStages(nil, members)
		if err != nil {
			return err
		}
		for name := range members {
			if _, ok := observed[name]; !ok {
				return ReasonStateInvalid
			}
		}
		var name string
		var step update.StageStep
		for _, key := range slices.Sorted(maps.Keys(observed)) {
			m, o := members[key], observed[key]
			if o.Kind == update.StageAbsent {
				o.OriginalSynced = syncedPending[key]
			}
			m.Temporary = m.Temporary || o.PayloadTemporary
			_, action := update.ClassifyStageClaim(m, o, false)
			if o.Kind == update.StagePartial && validGenerationName(key) || action == update.StageRefuse || !staged && slices.ContainsFunc(m.Claims, func(c update.StageClaim) bool {
				return c.Operation == r.Operation
			}) {
				return ReasonStateInvalid
			}
			if name == "" && action != update.StageKeep {
				name, step = key, action
			}
		}
		if name == "" {
			return nil
		}
		m, o := members[name], observed[name]
		if step != update.StageIssue && step != update.StageSweep {
			settle := func() (update.StageMember, error) {
				if m.Ticket == nil {
					return m, nil
				}
				m, err = r.StageRecord(name, m, o, update.StageSettle)
				return m, err
			}
			_, _, o, err = s.sweepStage(name, settle, false)
			if err != nil {
				return err
			}
			m.Temporary = m.Temporary || o.PayloadTemporary
			_, step = update.ClassifyStageClaim(m, o, false)
			if step == update.StageKeep {
				if _, pending := syncedPending[name]; pending && o.OriginalSynced {
					syncedPending[name] = true
				}
				continue
			}
			if step != update.StageConsume && step != update.StageRetire {
				return ReasonStateInvalid
			}
		}
		if err := s.use(s.checkPublicationEffect); err != nil {
			return err
		}
		if _, err := r.StageRecord(name, m, o, step); err != nil {
			return err
		}
	}
	return ReasonStateInvalid
}

func (s *updateSession) stageBefore(step string) error {
	if s.stageProbe != nil {
		if err := s.stageProbe(step); err != nil {
			return err
		}
	}
	return s.checkPublicationEffect()
}

func (s *updateSession) buildUpdateStage(build string, g Generation, archives map[string]*os.File) error {
	op, err := s.openStageIssuer(path.Dir(build))
	if err != nil {
		return err
	}
	defer func() { _ = op.Close() }()
	if err := s.stageBefore("create build parent"); err != nil {
		return err
	}
	if err := unix.Mkdirat(int(op.Fd()), "build", 0700); err != nil && !errors.Is(err, unix.EEXIST) {
		return ReasonStateIO
	}
	parent, err := s.openStageIssuer(build)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	if err := s.stageMutation("create builder", func() error { return unix.Mkdirat(int(parent.Fd()), g.Name, 0700) }); err != nil {
		return err
	}
	dir, _, err := openStageName(parent, g.Name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return ReasonStateIO
	}
	defer func() { _ = dir.Close() }()
	for _, c := range g.Components {
		if err := s.extractUpdateStage(dir, c, archives[c.Directory]); err != nil {
			return err
		}
	}
	if err := s.writeStageMetadata(dir, g); err != nil {
		return err
	}
	if err := syncGenerationDirectories(dir.Name(), func(name string) error {
		relative, err := filepath.Rel(s.writer.dir.Name(), name)
		if err != nil {
			return ReasonStateIO
		}
		fd, err := s.openStageIssuer(relative)
		if err != nil {
			return err
		}
		defer func() { _ = fd.Close() }()
		return s.stageMutation("sync builder directory", func() error { return s.stageSync(fd) })
	}); err != nil {
		return err
	}
	if err := s.stageMutation("sync operation directory", func() error { return s.stageSync(op) }); err != nil {
		return err
	}
	_, err = verifyUpdateStageTree(dir, g, 0700)
	return err
}

func (s *updateSession) extractUpdateStage(dir *os.File, c GenerationComponent, archive *os.File) error {
	if archive == nil {
		return ExtractMissing
	}
	if _, err := archive.Seek(0, 0); err != nil {
		return ExtractFilesystem
	}
	if err := s.stageMutation("create component", func() error { return unix.Mkdirat(int(dir.Fd()), c.Directory, 0700) }); err != nil {
		return err
	}
	component, _, err := openStageName(dir, c.Directory, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return ExtractFilesystem
	}
	defer func() { _ = component.Close() }()
	root, err := os.OpenRoot("/proc/self/fd/" + strconv.FormatUint(uint64(component.Fd()), 10))
	if err != nil {
		return ExtractFilesystem
	}
	defer func() { _ = root.Close() }()
	entries, size, err := inventoryMap(c.Component)
	if err != nil {
		return err
	}
	return extractArchive(s.ctx, archive, c.Component.Archive, entries, size, root, func(step, name string) error {
		if err := s.stageBefore(step); err != nil {
			return err
		}
		if err := s.checkStageParent(component); err != nil {
			return err
		}
		parent, full, err := openStageParent(component, path.Dir(name))
		if parent != nil {
			_ = parent.Close()
		}
		if err != nil || !full {
			return ReasonStateIO
		}
		return nil
	})
}

func (s *updateSession) stageMutation(step string, effect func() error) error {
	if err := s.stageBefore(step); err != nil {
		return err
	}
	if effect() != nil {
		return ReasonStateIO
	}
	return nil
}

func (s *updateSession) writeStageMetadata(dir *os.File, g Generation) (result error) {
	raw, err := json.Marshal(g)
	if err != nil || len(raw) > maxStateBytes {
		return ReasonStateInvalid
	}
	if err := s.stageBefore("create metadata"); err != nil {
		return err
	}
	fd, err := unix.Openat(int(dir.Fd()), "generation.json", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return ReasonStateIO
	}
	file := os.NewFile(uintptr(fd), "generation.json")
	defer func() {
		if file.Close() != nil && result == nil {
			result = ReasonStateIO
		}
	}()
	if err := s.stageMutation("write metadata", func() error { _, err := file.Write(raw); return err }); err != nil {
		return err
	}
	return s.stageMutation("sync metadata", file.Sync)
}

func verifyUpdateStageTree(dir *os.File, g Generation, mode uint32) (Generation, error) {
	var st unix.Stat_t
	if unix.Fstat(int(dir.Fd()), &st) != nil || st.Mode != unix.S_IFDIR|mode {
		return Generation{}, ReasonGenerationInvalid
	}
	stored, err := stageMetadata(dir, g.Name)
	if err != nil {
		return Generation{}, ReasonGenerationInvalid
	}
	want, _ := json.Marshal(g)
	got, _ := json.Marshal(stored)
	if !bytes.Equal(want, got) {
		return Generation{}, ReasonGenerationInvalid
	}
	_, nodes, err := stageTree(dir, stageNode{name: g.Name, stat: st}, "")
	if err != nil {
		return Generation{}, ReasonGenerationInvalid
	}
	complete, err := checkStageInventory(dir, nodes, g)
	if err != nil || !complete {
		return Generation{}, ReasonGenerationInvalid
	}
	return stored, nil
}

func (s *updateSession) introduceUpdateStage(build string, g Generation) (Generation, error) {
	source, err := s.openStageIssuer(build)
	if err != nil {
		return Generation{}, err
	}
	defer func() { _ = source.Close() }()
	payload, err := s.openStageIssuer("payload")
	if err != nil {
		return Generation{}, err
	}
	defer func() { _ = payload.Close() }()
	dir, st, err := openStageName(source, g.Name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return Generation{}, ReasonStateIO
	}
	defer func() { _ = dir.Close() }()
	if _, err := verifyUpdateStageTree(dir, g, 0700); err != nil {
		return Generation{}, err
	}
	node := stageNode{name: g.Name, stat: st}
	if err := s.stageBefore("introduce generation"); err != nil {
		return Generation{}, err
	}
	if err := s.stageEffect(source, g.Name, &node, func() error {
		if err := s.checkStageParent(payload); err != nil {
			return err
		}
		return unix.Renameat2(int(source.Fd()), g.Name, int(payload.Fd()), g.Name, unix.RENAME_NOREPLACE)
	}); err != nil {
		return Generation{}, err
	}
	for _, parent := range []*os.File{source, payload} {
		if err := s.stageMutation("sync introduction parent", func() error { return s.stageSync(parent) }); err != nil {
			return Generation{}, err
		}
	}
	if err := s.stageBefore("seal generation"); err != nil {
		return Generation{}, err
	}
	if err := s.stageEffect(payload, g.Name, &node, func() error { return dir.Chmod(0500) }); err != nil {
		return Generation{}, err
	}
	node.stat.Mode = unix.S_IFDIR | 0500
	if err := s.stageMutation("sync sealed generation", func() error { return s.stageEffect(payload, g.Name, &node, dir.Sync) }); err != nil {
		return Generation{}, err
	}
	if err := s.stageMutation("sync sealed parent", func() error { return s.stageSync(payload) }); err != nil {
		return Generation{}, err
	}
	final, finalStat, err := openStageName(payload, g.Name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return Generation{}, ReasonStateIO
	}
	defer func() { _ = final.Close() }()
	if st.Dev != finalStat.Dev || st.Ino != finalStat.Ino {
		return Generation{}, ReasonGenerationInvalid
	}
	sealed, err := verifyUpdateStageTree(final, g, 0500)
	if err != nil {
		return Generation{}, err
	}
	return sealed, s.stageEffect(payload, g.Name, &node, func() error { return nil })
}
