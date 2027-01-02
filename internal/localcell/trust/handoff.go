package trust

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Handoff refusals are fixed codes; local state and paths never enter errors.
const (
	ReasonHandoffTransition             Reason = "handoff_transition_invalid"
	ReasonGenerationReferenced          Reason = "generation_referenced"
	ReasonProcessObservationUnavailable Reason = "process_observation_unavailable"
	// ReasonNothingToDiscard means that the journal has no pending activation.
	ReasonNothingToDiscard Reason = "nothing_to_discard"
	// ReasonActivationPendingRetry means that the pending activation did not pass
	// its check for a cause that can pass. The same command again completes it
	// then. If that keeps failing, the activation can be discarded.
	ReasonActivationPendingRetry Reason = "activation_pending_retry"
	// ReasonActivationPendingDiscard means that the pending activation did not
	// pass its check for a cause that stays. DiscardPendingActivation gives it up.
	ReasonActivationPendingDiscard Reason = "activation_pending_discard"
	// ReasonActivationPendingReinstall means that the pending activation would
	// replace no generation. Without it nothing is left to run, so it is never
	// discarded: the installation must be removed and installed again.
	ReasonActivationPendingReinstall Reason = "activation_pending_reinstall"
)

// HandoffRecord records lifecycle intent only, never package-manager success.
type HandoffRecord struct {
	State         string              `json:"state"`
	Receipt       *ActivationReceipt  `json:"receipt,omitempty"`
	Revision      uint64              `json:"-"` // the row's own activation revision
	Predecessor   *HandoffPredecessor `json:"-"` // nil is absent; a zero value is the empty pair
	UpdateBinding *string             `json:"-"` // nil is absent
	StagingAnchor HandoffAnchor       `json:"-"`
}

// HandoffPredecessor names the generation and activation revision that a row
// replaced. The journal on disk carries it through the version 2 codec. The
// member's JSON tag "-" keeps it out of the struct's own JSON form, which is
// not the form on disk.
type HandoffPredecessor struct {
	Generation string
	Revision   uint64
}

// HandoffAnchor holds the document and installed digests recorded at staging.
// The journal on disk carries it through the version 2 codec. The member's
// JSON tag "-" keeps it out of the struct's own JSON form, which is not the
// form on disk.
type HandoffAnchor struct {
	Document  string
	Installed string
}

// HandoffJournal is a bounded private journal protected by the installation session.
type HandoffJournal struct {
	Version     int                      `json:"version"`
	Revision    uint64                   `json:"revision"`
	Generations map[string]HandoffRecord `json:"generations"`
}

func privatePathComponents(name string) error {
	return checkPathComponents(name, ReasonStateIO)
}

func checkPathComponents(name string, invalid Reason) error {
	if name == "" || !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return invalid
	}
	for current := name; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return pathFailure(err, invalid, ReasonStateIO)
		}
		if err == nil && (!inventoryInfoSafe(info) || (current != name && !info.IsDir())) {
			return invalid
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	return nil
}

func privateReadDirectory(dir string) error {
	if runtime.GOOS == "windows" || privatePathComponents(dir) != nil {
		return ReasonStateIO
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || (info.Mode().Perm() != 0700 && info.Mode().Perm() != 0500) || !privateOwned(info) {
		return ReasonStateIO
	}
	return nil
}

func privateDirectory(dir string, create bool) error {
	if runtime.GOOS == "windows" || privatePathComponents(dir) != nil {
		return ReasonStateIO
	}
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return ReasonStateIO
		}
	}
	if privateReadDirectory(dir) != nil {
		return ReasonStateIO
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode().Perm() != 0700 {
		return ReasonStateIO
	}
	return nil
}

// Local records carry exact signed documents as base64, so they have a separate
// bounded JSON profile from the frozen signed-document profile.
func localJSONProfile(b []byte) error {
	if !utf8.Valid(b) || !validSurrogates(b) {
		return ReasonStateInvalid
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 64 {
			return ReasonStateInvalid
		}
		token, err := d.Token()
		if err != nil {
			return ReasonStateInvalid
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return ReasonStateInvalid
				}
				k, ok := key.(string)
				if !ok || seen[k] {
					return ReasonStateInvalid
				}
				seen[k] = true
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for d.More() {
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		default:
			return ReasonStateInvalid
		}
		_, err = d.Token()
		if err != nil {
			return ReasonStateInvalid
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return ReasonStateInvalid
	}
	return nil
}

func readPrivateJSON(dir, name string, out any) error {
	return withPrivateRecordBytes(dir, name, func(b []byte) error {
		return decodePrivateJSON(b, out)
	})
}

func withPrivateRecordBytes(dir, name string, consume func([]byte) error) error {
	if filepath.Base(name) != name || privateReadDirectory(dir) != nil {
		return ReasonStateIO
	}
	ops, err := newPrivateRecordOps(dir, true)
	if err != nil {
		return err
	}
	defer func() { _ = ops.close() }()
	b, err := readPrivateRecord(ops, name)
	if err != nil {
		return err
	}
	return consume(b)
}

func decodePrivateJSON(b []byte, out any) error {
	if err := localJSONProfile(b); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ReasonStateInvalid
	}
	return nil
}

func writeJSONRecord(dir, name, prefix string, value any, check func(string) error) error {
	return writeProducedRecord(dir, name, prefix, func() ([]byte, error) { return json.Marshal(value) }, check)
}

// writeJSONBytesRecord writes the caller's exact bytes in the steps of
// writeJSONRecord.
func writeJSONBytesRecord(dir, name, prefix string, data []byte, check func(string) error) error {
	return writeProducedRecord(dir, name, prefix, func() ([]byte, error) { return data, nil }, check)
}

// writeProducedRecord asks for the bytes only after the name and the directory
// have passed.
func writeProducedRecord(dir, name, prefix string, produce func() ([]byte, error), check func(string) error) error {
	if filepath.Base(name) != name || privateDirectory(dir, false) != nil {
		return ReasonStateIO
	}
	b, err := produce()
	if err != nil || len(b) > maxStateBytes {
		return ReasonStateInvalid
	}
	ops, err := newPrivateRecordOps(dir, true)
	if err != nil {
		return err
	}
	defer func() { _ = ops.close() }()
	if err := check("temporary " + name); err != nil {
		return err
	}
	// writePrivateRecord maps any callback failure to state_io. Preserve the
	// ownership refusal separately, including when it cannot remove its temp.
	var refusal error
	err = writePrivateRecord(ops, name, prefix, b, func() error {
		refusal = check("rename " + name)
		return refusal
	})
	if refusal != nil {
		return refusal
	}
	return err
}

func loadHandoff(root string) (HandoffJournal, error) {
	var j HandoffJournal
	err := withPrivateRecordBytes(filepath.Join(root, "payload"), "handoff.json", func(b []byte) error {
		var err error
		j, err = decodeInstalledHandoff(b)
		return err
	})
	if errors.Is(err, os.ErrNotExist) {
		return HandoffJournal{}, ReasonInstallationInvalid
	}
	if err != nil {
		return HandoffJournal{}, err
	}
	return j, nil
}

func decodeInstalledHandoff(b []byte) (HandoffJournal, error) {
	if handoffVersionProbe(b) {
		return HandoffJournal{}, ReasonInstallationOutdated
	}
	return decodeHandoffJournal(b)
}

func saveHandoff(ctx context.Context, s *writerSession, j *HandoffJournal) error {
	if j.Revision == ^uint64(0) {
		return ReasonStateInvalid
	}
	j.Revision++
	j.Version = 2
	if j.Generations == nil {
		j.Generations = map[string]HandoffRecord{}
	}
	data, err := encodeHandoffJournal(*j)
	if err != nil {
		return err
	}
	return s.writeRecordBytes(ctx, filepath.Join(s.root, "payload"), "handoff.json", data)
}

// Persist the caller's accepted authority separately from each generation's
// historical receipt. A first activation must consult this current high-water
// state, including revocations accepted after its generation was staged.
func persistGenerationTrust(ctx context.Context, s *writerSession, g Generation) error {
	state := sessionState{ctx, s}
	return state.Update(func(current *StateSnapshot) error {
		snapshot := cloneState(g.Trust)
		v := generationVerifier(g, Clock{})
		if err := v.validateState(&snapshot); err != nil {
			return err
		}
		if current.RootSequence == 0 {
			*current = snapshot
			return nil
		}
		if err := v.validateState(current); err != nil {
			return err
		}
		if snapshot.InitialRootID != current.InitialRootID {
			return ReasonStateInvalid
		}
		// A stale caller cannot rewind authority. Equal sequences cannot replace
		// the root/delegation document already committed by another operation.
		if snapshot.RootSequence < current.RootSequence || snapshot.DelegationSequence < current.DelegationSequence {
			return ReasonReplay
		}
		for i, id := range current.RootHistory {
			if i >= len(snapshot.RootHistory) || snapshot.RootHistory[i] != id {
				return ReasonStateInvalid
			}
		}
		if snapshot.DelegationSequence == current.DelegationSequence && snapshot.DelegationDigest != current.DelegationDigest {
			return ReasonSequence
		}
		for channel, prior := range current.Releases {
			next, ok := snapshot.Releases[channel]
			if !ok || next.Sequence < prior.Sequence {
				snapshot.Releases[channel] = prior
			} else if next.Sequence == prior.Sequence && (next.Digest != prior.Digest || next.Tag != prior.Tag) {
				return ReasonSequence
			}
		}
		for digest, record := range current.Installed {
			if other, ok := snapshot.Installed[digest]; ok && other != record {
				return ReasonStateInvalid
			}
			snapshot.Installed[digest] = record
		}
		if err := v.validateState(&snapshot); err != nil {
			return err
		}
		*current = snapshot
		return nil
	})
}

func stageHandoff(ctx context.Context, s *writerSession, g Generation) error {
	root := s.root
	j, err := loadHandoff(root)
	if err != nil {
		return err
	}
	if _, ok := j.Generations[g.Name]; ok {
		return ReasonHandoffTransition
	}
	if len(j.Generations) >= 1024 {
		return ReasonStateInvalid
	}
	// Read the installed record for this document through the writer session's
	// current state, in the same session, so that the anchor commits to the
	// authority that was accepted immediately before the row is built.
	snapshot, err := (sessionState{ctx, s}).Load()
	if err != nil {
		return err
	}
	installed := snapshot.Installed[digestBytes(g.Document)]
	var zero InstalledRecord
	if installed == zero {
		return ReasonStateInvalid
	}
	j.Generations[g.Name] = HandoffRecord{
		State: "staged",
		StagingAnchor: HandoffAnchor{
			Document:  digestBytes(g.Document),
			Installed: installedCommitment(installed),
		},
	}
	return saveHandoff(ctx, s, &j)
}

func handoffTransition(j *HandoffJournal, name, next string) error {
	r, ok := j.Generations[name]
	if !ok {
		return ReasonHandoffTransition
	}
	legal := r.State == "activating" && next == "faulted" || r.State == "staged" && next == "activating" || r.State == "activating" && next == "activated" || r.State == "activated" && next == "superseded" || r.State == "superseded" && next == "retired"
	if !legal || r.State == next {
		return ReasonHandoffTransition
	}
	r.State = next
	j.Generations[name] = r
	return nil
}

// reconcileHandoff settles a pending activation. It has two outcomes: the check
// passes and the activation completes, or the row stays pending, nothing is
// written to the journal and the caller ends with one of the three reasons that
// name the way out. It never gives an activation up: only a discard does that.
//
// The check's own error is neither returned nor recorded. A lost installation
// and a cancelled context keep their own reasons, because neither says anything
// about the pending generation.
func reconcileHandoff(ctx context.Context, s *writerSession, j *HandoffJournal, clock Clock) error {
	for name, r := range j.Generations {
		if r.State != "activating" {
			continue
		}
		// (a) A row with an update binding is not settled here. The guard is
		// closed from the first reader of version 2 on; no writer on main
		// produces such a row yet.
		if r.UpdateBinding != nil {
			return ReasonHandoffTransition
		}
		// (b) The pair-match claim. The empty pair matches only a journal
		// without an activated row. A non-empty pair matches only when the
		// named row exists, is activated and has exactly that own revision.
		// The codec guarantees r.Predecessor is non-nil for an activating row.
		claim := r.Predecessor
		if claim == nil {
			return ReasonHandoffTransition
		}
		empty := claim.Generation == "" && claim.Revision == 0
		var active *HandoffRecord
		var activeName string
		for other, record := range j.Generations {
			if record.State == "activated" {
				rec := record
				active = &rec
				activeName = other
				break
			}
		}
		if empty {
			if active != nil {
				return ReasonHandoffTransition
			}
		} else {
			if active == nil || activeName != claim.Generation || active.Revision != claim.Revision {
				return ReasonHandoffTransition
			}
		}
		_, receipt, err := checkActivation(ctx, s, name, clock, false)
		if err == ReasonInstallationInvalid {
			return err
		}
		if ctx.Err() != nil {
			return ReasonStateIO
		}
		if err != nil {
			// The check reads by path, so it can meet another installation, or
			// none, and answer for that. Then no way out is named.
			if lost := s.revalidate(context.WithoutCancel(ctx)); lost != nil {
				return lost
			}
			// The empty pair is a first activation. There is nothing to fall
			// back to, and no command resumes an interrupted installation, so
			// the way out is the same whatever the error.
			if empty {
				return ReasonActivationPendingReinstall
			}
			switch err {
			case ReasonStateIO, ExtractFilesystem, ReasonUnknownClock, ReasonNotYetValid, ReasonExpired, ReasonOwnershipOverlap:
				return ReasonActivationPendingRetry
			default:
				return ReasonActivationPendingDiscard
			}
		}
		completeActivation(j, name, receipt)
		if err := saveHandoff(ctx, s, j); err != nil {
			return err
		}
	}
	return nil
}

// InspectHandoff settles a pending activation before observing state. Beside the
// reason of one that stays pending it still returns the journal.
func InspectHandoff(ctx context.Context, root string) (HandoffJournal, error) {
	var j HandoffJournal
	err := withWriterSession(ctx, root, func(s *writerSession) error {
		if err := admitWriterSession(ctx, s); err != nil {
			return err
		}
		var err error
		j, err = inspectHandoff(ctx, s)
		return err
	})
	return j, err
}

func inspectHandoff(ctx context.Context, s *writerSession) (HandoffJournal, error) {
	if ctx.Err() != nil {
		return HandoffJournal{}, ReasonStateIO
	}
	j, err := loadHandoff(s.root)
	if err != nil {
		return j, err
	}
	err = reconcileHandoff(ctx, s, &j, Clock{Now: time.Now().UTC(), Trusted: true})
	return j, err
}

// DiscardPendingActivation gives up a pending activation: its row becomes
// faulted, and the generation that was activated before it stays activated. The
// caller states what it consents to lose. generation names the pending row, and
// claim is the pair that the row would replace, so consent to one activation
// never discards another.
//
// The pending generation is not checked, because one that fails its check is
// what a discard is for. A declared package path does not stop it either, nor a
// claim that no longer matches the activated row: both keep an activation from
// completing, and this is the way out.
//
// Only the journal is written. The discarded generation keeps its directory,
// which still counts against the capacity, and its name stays taken.
func DiscardPendingActivation(ctx context.Context, root, generation string, claim HandoffPredecessor) error {
	return withWriterSession(ctx, root, func(s *writerSession) error {
		if err := admitWriterSession(ctx, s); err != nil {
			return err
		}
		return discardPendingActivation(ctx, s, generation, claim)
	})
}

func discardPendingActivation(ctx context.Context, s *writerSession, generation string, claim HandoffPredecessor) error {
	if ctx.Err() != nil {
		return ReasonStateIO
	}
	j, err := loadHandoff(s.root)
	if err != nil {
		return err
	}
	// The codec admits at most one pending row, and none without its claim.
	var pending string
	for name, record := range j.Generations {
		if record.State == "activating" {
			pending = name
		}
	}
	if pending == "" {
		return ReasonNothingToDiscard
	}
	// A row with an update binding needs the consent of that update's operation,
	// which this entry does not take.
	r := j.Generations[pending]
	if pending != generation || *r.Predecessor != claim || r.UpdateBinding != nil {
		return ReasonHandoffTransition
	}
	if claim == (HandoffPredecessor{}) {
		return ReasonActivationPendingReinstall
	}
	if err := handoffTransition(&j, generation, "faulted"); err != nil {
		return err
	}
	return saveHandoff(ctx, s, &j)
}

// Retire removes only an unreferenced superseded generation. Unknown process
// visibility refuses retirement; it never claims that a failed probe found none.
// Another generation's activation that stays pending refuses it too.
func Retire(ctx context.Context, root, generation string) error {
	return withWriterSession(ctx, root, func(s *writerSession) error {
		if err := checkPayloadOwnership(s.root); err != nil {
			return err
		}
		if err := admitWriterSession(ctx, s); err != nil {
			return err
		}
		return retireGeneration(ctx, s, generation, nil)
	})
}

func retireGeneration(ctx context.Context, s *writerSession, generation string, probe func(context.Context, string) (bool, error)) error {
	if ctx.Err() != nil {
		return ReasonStateIO
	}
	root := s.root
	if err := checkPayloadOwnership(root); err != nil {
		return err
	}
	j, err := loadHandoff(root)
	if err != nil {
		return err
	}
	if err = reconcileHandoff(ctx, s, &j, Clock{Now: time.Now().UTC(), Trusted: true}); err != nil {
		return err
	}
	r, ok := j.Generations[generation]
	if !ok {
		return ReasonHandoffTransition
	}
	if r.State == "activated" {
		return ReasonGenerationReferenced
	}
	if r.State != "superseded" && r.State != "retired" {
		return ReasonHandoffTransition
	}
	path := filepath.Join(root, "payload", generation)
	if r.State == "retired" {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	var g Generation
	if r.State == "retired" {
		// A crash after the durable retirement but before removal may have
		// changed the owned container back to 0700. Revalidate its receipt
		// and references before resuming only that generation's cleanup.
		err = readPrivateJSON(path, "generation.json", &g)
		if err == nil {
			err = validateGeneration(g)
		}
		if err == nil && g.Name != generation {
			err = ReasonGenerationInvalid
		}
	} else {
		g, err = LoadGeneration(root, generation)
	}
	if err != nil {
		return activationFailure(err)
	}
	if err = descriptorReferences(root, generation); err != nil {
		return err
	}
	if err = serviceBindingReferences(root, generation); err != nil {
		return err
	}
	if err = installationEntryReferences(s, generation); err != nil {
		return err
	}
	receipt := r.Receipt
	if receipt == nil {
		return ReasonStateInvalid
	}
	if receipt.Version != 1 || !validGenerationName(generation) || generation != receipt.Generation || !slices.Equal(g.Args, receipt.Args) {
		return ReasonPayloadIdentity
	}
	host := filepath.Join(path, filepath.FromSlash(g.Host))
	identity, err := readHostIdentity(host)
	// A restart or restore can change the stored device and inode numbers.
	if err != nil || !recordedHost(receipt, host, identity) {
		return ReasonPayloadIdentity
	}
	var referenced bool
	if probe == nil {
		referenced, err = generationProcessReferenced(ctx, host, receipt.Identity)
	} else {
		referenced, err = probe(ctx, host)
	}
	if err != nil {
		return err
	}
	if referenced {
		return ReasonGenerationReferenced
	}
	if r.State != "retired" {
		if err = handoffTransition(&j, generation, "retired"); err != nil {
			return err
		}
		if err = saveHandoff(ctx, s, &j); err != nil {
			return err
		}
	}
	return removeGeneration(ctx, s, path)
}

func removeGeneration(ctx context.Context, s *writerSession, path string) error {
	if err := s.before(ctx, "unseal generation"); err != nil {
		return err
	}
	if os.Chmod(path, 0700) != nil {
		return ReasonStateIO
	}
	if err := s.before(ctx, "remove generation"); err != nil {
		return err
	}
	if os.RemoveAll(path) != nil {
		return ReasonStateIO
	}
	return nil
}

// serviceDescriptor holds the members of service/descriptor.json that this
// package looks at. Adapter is empty when the member is missing or is no text.
type serviceDescriptor struct {
	Adapter string
	Payload struct {
		Generation string   `json:"generation"`
		Host       string   `json:"host"`
		Args       []string `json:"args"`
	}
}

// readServiceDescriptor answers os.ErrNotExist when the folder or the file is
// absent. A payload that does not decode or names no generation is refused, an
// adapter never.
func readServiceDescriptor(root string) (serviceDescriptor, error) {
	var descriptor serviceDescriptor
	dir := filepath.Join(root, "service")
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return descriptor, os.ErrNotExist
	}
	// Keep trust standard-library-only: inspect the stable descriptor JSON seam.
	var fields map[string]json.RawMessage
	if err := readPrivateJSON(dir, "descriptor.json", &fields); err != nil {
		return descriptor, err
	}
	if json.Unmarshal(fields["payload"], &descriptor.Payload) != nil || strings.TrimSpace(descriptor.Payload.Generation) == "" {
		return serviceDescriptor{}, ReasonStateInvalid
	}
	_ = json.Unmarshal(fields["adapter"], &descriptor.Adapter)
	return descriptor, nil
}

// descriptorReferences conservatively retains even a stopped descriptor's
// referenced generation.
func descriptorReferences(root, generation string) error {
	descriptor, err := readServiceDescriptor(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if descriptor.Payload.Generation == generation {
		return ReasonGenerationReferenced
	}
	return nil
}
