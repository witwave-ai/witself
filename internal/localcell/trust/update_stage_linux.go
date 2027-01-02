package trust

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

// UpdateStageRequest supplies accepted material and the operation's claim store.
// Archives remain caller-owned. Record writers must settle and reread the exact
// record before returning success. CheckRoom asks WORK before checking space.
type UpdateStageRequest struct {
	Operation   string
	Maintenance uint64
	Set         VerifiedSet
	Components  []Component
	Verifier    *Verifier
	Archives    map[string]*os.File
	Budget      uint64
	CheckRoom   func() error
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

func (s *updateSession) checkStageInput(verifier *Verifier, set VerifiedSet, components []Component) (Generation, error) {
	if verifier == nil || verifier != s.input.verifier ||
		!bytes.Equal(set.Document, s.input.set.Document) || !bytes.Equal(set.Envelope, s.input.set.Envelope) {
		return Generation{}, ReasonNotInstalled
	}
	return checkStage(&s.input.checker, &MemoryState{state: s.input.state}, set, components, s.writer.root)
}

// UpdateStageMeasurementRequest supplies the accepted input and the complete
// claims reading acquired before entering the session. A successful empty
// reading is a non-nil empty map. Operation may be empty before the spend.
type UpdateStageMeasurementRequest struct {
	Operation  string
	Unit       uint64 // bytes per allocation block
	Set        VerifiedSet
	Components []Component
	Verifier   *Verifier
	Host       HandoffHostMember
	Anchor     HandoffAnchor
	Binding    string // full-width commitment for the prospective handoff images
	Budget     uint64
	Members    map[string]update.StageMember
	MembersErr error
}

// UpdateStageMeasurement sizes the prospective records and new tree.
// PayloadCapacity counts the retained inventory before adding a new target.
// TreeBlocks uses the requested allocation unit, independently of inventory bytes.
type UpdateStageMeasurement struct {
	PayloadCapacity
	Handoff                        UpdateHandoffSizes
	TrustBytes                     uint64
	BindingBasis, BindingMovements uint64
	NewInventoryBytes              uint64
	TreeBlocks, TreeInodes         uint64
}

func (s *updateSession) measureUpdateStage(work context.Context, expected UpdateObservation, r UpdateStageMeasurementRequest) (out UpdateStageMeasurement, err error) {
	err = s.use(func() error {
		compare := func() error {
			actual, err := s.issueSwitchObservation()
			if err != nil {
				s.failed = err
				return err
			}
			if !sameUpdateSelectionObservation(expected, actual) {
				return ReasonStateInvalid
			}
			return nil
		}
		if err := work.Err(); err != nil {
			return err
		}
		if err := compare(); err != nil {
			return err
		}
		out, err = s.measureStageCensus(work, expected, r)
		if endErr := compare(); endErr != nil {
			return endErr
		}
		if workErr := work.Err(); workErr != nil {
			return workErr
		}
		return err
	})
	if err != nil {
		return UpdateStageMeasurement{}, err
	}
	return out, nil
}

func (s *updateSession) measureStageCensus(work context.Context, before UpdateObservation, r UpdateStageMeasurementRequest) (out UpdateStageMeasurement, err error) {
	if err := work.Err(); err != nil {
		return out, err
	}
	if r.MembersErr != nil || r.Members == nil || r.Unit == 0 || r.Operation != "" && !stageOperation(r.Operation) {
		return out, ReasonStateInvalid
	}
	g, err := s.checkStageInput(r.Verifier, r.Set, r.Components)
	if err != nil {
		return out, err
	}
	if host, err := HandoffSignedHost(g); err != nil || host != r.Host {
		return out, ReasonPayloadIdentity
	}
	journal := before.Journal
	names, err := s.readIdleNames(journal)
	if err != nil {
		return out, err
	}
	descriptor, err := s.stageDescriptor(names)
	if err != nil {
		return out, err
	}
	retained := func(name string) bool {
		_, row := journal.Generations[name]
		return row || name == descriptor
	}
	row, staged := journal.Generations[g.Name]
	verify := g.Name
	if !staged {
		verify = ""
	} else if !stagedUpdateRow(row, r.Anchor, g) {
		return out, stageObjectError(s.writer.root, g.Name, ReasonHandoffTransition)
	}
	observed, object, err := s.stageCensus(work, nil, r.Members, retained, verify)
	if err != nil {
		return out, stageObjectError(s.writer.root, object, err)
	}
	if _, _, err := examineStageCensus(work, s.writer.root, r.Operation, staged, r.Members, observed, nil); err != nil {
		return out, err
	}
	for _, name := range slices.Sorted(maps.Keys(observed)) {
		if err := work.Err(); err != nil {
			return out, err
		}
		obs := observed[name]
		if !validGenerationName(name) || !obs.Retained || obs.Kind == update.StageAbsent {
			continue
		}
		inventory := names.inventoryBytes
		if name != names.active {
			loaded, err := LoadGeneration(s.writer.root, name)
			if err != nil {
				return out, stageObjectError(s.writer.root, name, err)
			}
			if staged && name == g.Name {
				if !sameStagedUpdateGeneration(loaded, g, r.Anchor) {
					return out, stageObjectError(s.writer.root, name, ReasonPayloadIdentity)
				}
				out.Staged = true
			}
			inventory = loaded.InventoryBytes
		}
		out.Generations++
		out.InventoryBytes += inventory // The census and each authenticated inventory are bounded.
	}
	if observed[names.active].Kind <= update.StageAbsent {
		return out, stageObjectError(s.writer.root, names.active, ReasonGenerationInvalid)
	}
	if staged && !out.Staged {
		return out, stageObjectError(s.writer.root, g.Name, ReasonPayloadIdentity)
	}
	out.BindingBasis, out.BindingMovements = names.binding.stageRevisions()
	target := observed[g.Name]
	occupied := target.Retained && target.Kind > update.StageAbsent
	if !occupied {
		needParent := true
		if r.Operation != "" {
			parent, exists, err := openStageParent(s.writer.dir, path.Join("journal/updates", r.Operation, "build"))
			if err != nil {
				return out, err
			}
			_ = parent.Close()
			needParent = !exists
		}
		out.NewInventoryBytes = g.InventoryBytes
		out.TreeBlocks, out.TreeInodes, err = measureUpdateStageTree(work, r.Unit, needParent, g)
		if err != nil {
			return out, err
		}
	}
	if out.InventoryBytes <= r.Budget {
		out.Fits = out.Staged && out.Generations <= MaxPayloadGenerations ||
			!occupied && out.Generations < MaxPayloadGenerations && g.InventoryBytes <= r.Budget-out.InventoryBytes
	}
	out.Handoff, err = MeasureUpdateHandoff(before, r.Host, r.Anchor, r.Binding)
	if err != nil {
		return out, err
	}
	out.TrustBytes, err = MeasureUpdateTrust(before, g.Trust, g.Roots, r.Anchor)
	if err != nil {
		return out, err
	}
	return out, nil
}

func measureUpdateStageTree(work context.Context, unit uint64, builderParent bool, g Generation) (uint64, uint64, error) {
	if unit == 0 {
		return 0, 0, ReasonStateInvalid
	}
	if err := work.Err(); err != nil {
		return 0, 0, err
	}
	raw, err := encodeStageMetadata(g)
	if err != nil {
		return 0, 0, err
	}
	blocks, nodes := uint64(1), uint64(1) // generation directory
	add := func(size uint64) error {
		if nodes == stageEntryLimit || size > math.MaxUint64-blocks {
			return ReasonGenerationInvalid
		}
		blocks += size
		nodes++
		return nil
	}
	rounded := func(size uint64) uint64 {
		return size/unit + min(1, size%unit)
	}
	if err := add(rounded(uint64(len(raw)))); err != nil {
		return 0, 0, err
	}
	dirs := make(map[string]bool)
	for _, c := range g.Components {
		if dirs[c.Directory] {
			return 0, 0, ReasonGenerationInvalid
		}
		for _, file := range c.Component.Inventory {
			if err := work.Err(); err != nil {
				return 0, 0, err
			}
			name := c.Directory + "/" + file.Path
			if !ValidPath(name) || strings.Count(name, "/") >= stageDepthLimit {
				return 0, 0, ReasonGenerationInvalid
			}
			for parent := path.Dir(name); parent != "." && !dirs[parent]; parent = path.Dir(parent) {
				if err := add(1); err != nil {
					return 0, 0, err
				}
				dirs[parent] = true
			}
			if err := add(rounded(file.Size)); err != nil {
				return 0, 0, err
			}
		}
	}
	if builderParent {
		if blocks == math.MaxUint64 {
			return 0, 0, ReasonGenerationInvalid
		}
		blocks++
		nodes++ // The tree walker starts below the builder parent.
	}
	return blocks, nodes, nil
}

func (s *updateSession) stageUpdate(r UpdateStageRequest) (Generation, error) {
	var g Generation
	var before UpdateObservation
	err := s.use(func() (err error) {
		if s.stageStarted || r.CheckRoom == nil || r.ReadMembers == nil || r.WriteClaim == nil || r.StageRecord == nil {
			return ReasonStateInvalid
		}
		s.stageStarted = true
		before, err = s.issueSwitchObservation()
		if err != nil {
			return err
		}
		g, err = s.checkStageInput(r.Verifier, r.Set, r.Components)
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
	if err := r.CheckRoom(); err != nil {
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

// UpdateStageLeftover names one entry that nothing recorded by this installation
// explains. Any other refusal of the census may also name a location in its
// text, but the entry there can be the installation's own.
type UpdateStageLeftover struct{ Object string }

func (e UpdateStageLeftover) Error() string {
	return fmt.Sprintf("%v: %q", ReasonStateInvalid, e.Object)
}

// Unwrap returns the reason that every refusal of the census has.
func (UpdateStageLeftover) Unwrap() error { return ReasonStateInvalid }

// stageObjectError only reports an installation-relative location.
func stageObjectError(root, object string, err error) error {
	name, valid := stageObjectPath(root, object)
	if !valid {
		name = "journal/updates"
	}
	return fmt.Errorf("%w: %q", err, name)
}

func stageObjectPath(root, object string) (string, bool) {
	name, private := strings.CutPrefix(object, root+"/")
	if !private {
		if dir, leaf, valid := stageObjectName(object); valid {
			name = path.Join(dir, leaf)
		} else if !strings.Contains(object, "/") && ValidPath(object) {
			name = "payload/" + object
		} else if operation, leaf, _ := strings.Cut(object, "/"); stageOperation(operation) {
			name = "journal/updates/" + operation + "/build/" + leaf
		} else if strings.HasPrefix(object, "journal/updates/") || strings.HasPrefix(object, "trust/") {
			name = object
		}
	}
	return name, ValidPath(name)
}

func examineStageCensus(work context.Context, root, operation string, staged bool, members map[string]update.StageMember, observed map[string]update.StageObservation, syncedPending map[string]bool) (name string, step update.StageStep, err error) {
	for _, key := range slices.Sorted(maps.Keys(members)) {
		if err := work.Err(); err != nil {
			return "", update.StageRefuse, err
		}
		if _, ok := observed[key]; !ok {
			return "", update.StageRefuse, stageObjectError(root, key, ReasonStateInvalid)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(observed)) {
		if err := work.Err(); err != nil {
			return "", update.StageRefuse, err
		}
		m, o := members[key], observed[key]
		if o.Kind == update.StageAbsent {
			o.OriginalSynced = syncedPending[key]
		}
		m.Temporary = m.Temporary || o.PayloadTemporary
		_, action := update.ClassifyStageClaim(m, o, false)
		if o.Kind == update.StagePartial && validGenerationName(key) || action == update.StageRefuse || operation != "" && !staged && slices.ContainsFunc(m.Claims, func(c update.StageClaim) bool {
			return c.Operation == operation
		}) {
			object := cmp.Or(o.Object, key)
			_, recorded := members[key]
			if leftover, valid := stageObjectPath(root, object); valid && !recorded && !o.Retained && !o.PayloadTemporary && o.Kind > update.StageAbsent {
				return "", update.StageRefuse, UpdateStageLeftover{leftover}
			}
			return "", update.StageRefuse, stageObjectError(root, object, ReasonStateInvalid)
		}
		if name == "" && action != update.StageKeep {
			name, step = key, action
		}
	}
	return name, step, nil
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
		name, step, err := examineStageCensus(s.ctx, s.writer.root, r.Operation, staged, members, observed, syncedPending)
		if err != nil {
			return ReasonStateInvalid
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
		if step == update.StageIssue && m.Claims[0].Location == update.StageBuilder {
			if err := s.syncStageBuilder(name, o.Digest); err != nil {
				return err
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
	_, err = verifyUpdateStageTree(s.ctx, dir, g, 0700)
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

func encodeStageMetadata(g Generation) ([]byte, error) {
	raw, err := json.Marshal(g)
	if err != nil || len(raw) > maxStateBytes {
		return nil, ReasonStateInvalid
	}
	return raw, nil
}

func (s *updateSession) writeStageMetadata(dir *os.File, g Generation) (result error) {
	raw, err := encodeStageMetadata(g)
	if err != nil {
		return err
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

func verifyUpdateStageTree(ctx context.Context, dir *os.File, g Generation, mode uint32) (Generation, error) {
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
	_, nodes, err := stageTree(ctx, dir, stageNode{name: g.Name, stat: st}, "")
	if err != nil {
		return Generation{}, ReasonGenerationInvalid
	}
	complete, err := checkStageInventory(ctx, dir, nodes, g)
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
	if _, err := verifyUpdateStageTree(s.ctx, dir, g, 0700); err != nil {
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
	sealed, err := verifyUpdateStageTree(s.ctx, final, g, 0500)
	if err != nil {
		return Generation{}, err
	}
	return sealed, s.stageEffect(payload, g.Name, &node, func() error { return nil })
}
