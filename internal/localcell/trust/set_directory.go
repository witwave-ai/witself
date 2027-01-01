package trust

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ReadPublicKeyInput applies the document reader's bounds to an explicit
// public key supplied by a caller.
func ReadPublicKeyInput(path string) ([]byte, error) { return readTrustInput(path, MaxAuthorityBytes) }

// readTrustInput bounds memory use and rejects nonregular/symlink inputs before
// parsing. Error text deliberately omits paths, document bytes and key values.
func readTrustInput(path string, limit int64) ([]byte, error) {
	// Resolve the Windows pathname identity before the open can see a replacement.
	info, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, info) || !info.Mode().IsRegular() || !trustInputSafe(info) || info.Size() > limit {
		return nil, errors.New("input_unavailable")
	}
	f, err := openTrustInput(path)
	if err != nil {
		return nil, errors.New("input_unavailable")
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	after, afterErr := os.Lstat(path)
	if err != nil || afterErr != nil || !opened.Mode().IsRegular() || !trustInputSafe(opened) || !trustInputSafe(after) || !os.SameFile(info, opened) || !os.SameFile(after, opened) {
		return nil, errors.New("input_unavailable")
	}
	return readBoundedTrustInput(f, limit)
}

func readBoundedTrustInput(f *os.File, limit int64) ([]byte, error) {
	value, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(value)) > limit {
		return nil, errors.New("input_bound")
	}
	return value, nil
}

type setDirectoryInput struct {
	directory     string
	read          func(string, int64) ([]byte, error)
	lstat         func(string) error
	rotationNames func() error
}

func (input setDirectoryInput) readPair(name string, limit int64) ([]byte, []byte, error) {
	doc, err := input.read(name, limit)
	if err != nil {
		return nil, nil, err
	}
	envelope, err := input.read(name+".sig.json", MaxEnvelopeBytes)
	return doc, envelope, err
}

// SetBundle holds the selection and exact signed bytes from one directory read.
type SetBundle struct {
	Verifier *Verifier
	State    *MemoryState
	Set      VerifiedSet
	Manifest ComponentSet
	Platform Platform
	Archives map[string]string
}

// ReadSetDirectory verifies a signed directory with explicit roots and clock.
// An empty installation root starts with fresh memory. For an existing
// installation use a private snapshot, never the live writer state.
// An expected tag refuses the set of every other release, and an empty one accepts any.
func ReadSetDirectory(directory, installationRoot string, roots []PublicKey, clock Clock, expectedTag, targetOS, arch string, acquire bool) (SetBundle, error) {
	input := setDirectoryInput{
		directory: directory,
		read: func(name string, limit int64) ([]byte, error) {
			return readTrustInput(filepath.Join(directory, name), limit)
		},
		lstat:         func(name string) error { _, err := os.Lstat(filepath.Join(directory, name)); return err },
		rotationNames: func() error { return validateRotationNames(directory) },
	}
	opts := Options{Roots: roots, Clock: clock, ExpectedTag: expectedTag, OS: targetOS, Arch: arch}
	return readSetDirectory(input, opts, acquire, func() (*MemoryState, error) {
		state := NewMemoryState()
		if installationRoot != "" {
			snapshot, err := ReadInstallationTrust(installationRoot)
			if err != nil {
				return nil, err
			}
			if err := state.Update(func(s *StateSnapshot) error { *s = snapshot; return nil }); err != nil {
				return nil, err
			}
		}
		return state, nil
	})
}

func readSetDirectory(input setDirectoryInput, opts Options, acquire bool, loadState func() (*MemoryState, error)) (SetBundle, error) {
	var bundle SetBundle
	doc, envelope, err := input.readPair("component-set.json", MaxComponentSetBytes)
	if err != nil {
		return bundle, err
	}
	manifest, err := ParseComponentSet(doc)
	if err != nil {
		return bundle, err
	}
	for _, platform := range manifest.Platforms {
		if platform.OS == opts.OS && platform.Arch == opts.Arch {
			bundle.Platform = platform
		}
	}
	if len(bundle.Platform.Components) == 0 {
		return bundle, ReasonWrongPlatform
	}
	state, err := loadState()
	if err != nil {
		return bundle, err
	}
	return verifySetDirectory(input, opts, acquire, state, bundle, manifest, VerifiedSet{Document: doc, Envelope: envelope})
}

func verifySetDirectory(input setDirectoryInput, opts Options, acquire bool, state *MemoryState, bundle SetBundle, manifest ComponentSet, set VerifiedSet) (SetBundle, error) {
	opts.State = state
	doc, envelope := set.Document, set.Envelope
	v := NewVerifier(opts)
	if !acquire {
		outcome := v.AcceptForOfflineStart(doc, envelope)
		if outcome.Accepted {
			bundle.Verifier, bundle.State, bundle.Manifest = v, state, manifest
			bundle.Set = set
			return bundle, nil
		}
		if outcome.Reason != ReasonNotInstalled {
			return bundle, outcome.Reason
		}
	}
	if err := verifyBundleAuthorities(v, state, input, opts.Roots, opts.Clock); err != nil {
		return bundle, err
	}
	var outcome Outcome
	if acquire {
		outcome = v.AcceptSet(doc, envelope, bundle.Platform.Components)
	} else {
		outcome = v.VerifyComponentSet(doc, envelope)
	}
	if !outcome.Accepted {
		return bundle, outcome.Reason
	}
	bundle.Verifier, bundle.State, bundle.Manifest = v, state, manifest
	bundle.Set = set
	bundle.Archives = make(map[string]string, len(bundle.Platform.Components))
	for _, component := range bundle.Platform.Components {
		bundle.Archives[component.Role] = filepath.Join(input.directory, component.Archive.Name)
	}
	return bundle, nil
}

func verifyBundleAuthorities(verifier *Verifier, state TrustState, input setDirectoryInput, roots []PublicKey, clock Clock) error {
	if err := input.rotationNames(); err != nil {
		return err
	}
	snapshot, err := state.Load()
	if err != nil {
		return err
	}
	rotationState := &MemoryState{}
	rotationVerifier := NewVerifier(Options{Roots: roots, State: rotationState, Clock: clock})
	// Numbered rotations are bounded and consecutive. Even an unexpected later
	// pair refuses rather than silently being ignored after a gap.
	for index, missing := 1, false; index <= 33; index++ {
		name := fmt.Sprintf("root-rotation-%d.json", index)
		docErr := input.lstat(name)
		envelopeErr := input.lstat(name + ".sig.json")
		if errors.Is(docErr, os.ErrNotExist) && errors.Is(envelopeErr, os.ErrNotExist) {
			missing = true
			continue
		}
		if missing || index > 32 {
			return ReasonInvalidDocument
		}
		if docErr != nil || envelopeErr != nil {
			// Keep the command's existing diagnostic for an incomplete pair.
			// No verifier ran, so this is a read error, not a verifier Reason.
			return errors.New(ReasonInvalidDocument.Error())
		}
		doc, envelope, err := input.readPair(name, MaxAuthorityBytes)
		if err != nil {
			return err
		}
		outcome := rotationVerifier.VerifyRotation(doc, envelope)
		if !outcome.Accepted {
			return outcome.Reason
		}
		if outcome.RootSequence <= snapshot.RootSequence {
			rotationSnapshot, err := rotationState.Load()
			if err != nil || outcome.RootSequence > uint64(len(snapshot.RootHistory)) || snapshot.InitialRootID != rotationSnapshot.InitialRootID || snapshot.RootHistory[outcome.RootSequence-1] != rotationSnapshot.Root.KeyID {
				return ReasonStateInvalid
			}
			continue
		}
		if outcome := verifier.VerifyRotation(doc, envelope); !outcome.Accepted {
			return outcome.Reason
		}
	}
	doc, envelope, err := input.readPair("delegation.json", MaxAuthorityBytes)
	if err != nil {
		return err
	}
	if outcome := verifier.VerifyDelegation(doc, envelope); !outcome.Accepted {
		return outcome.Reason
	}
	return nil
}

func validateRotationNames(directory string) error {
	dir, err := os.Open(directory)
	if err != nil {
		return errors.New("input_unavailable")
	}
	defer func() { _ = dir.Close() }()
	return checkRotationNames(dir)
}

func checkRotationNames(dir *os.File) error {
	for count := 0; ; {
		names, err := dir.Readdirnames(128)
		count += len(names)
		if count > 4096 {
			return errors.New("input_bound")
		}
		for _, name := range names {
			if !strings.HasPrefix(name, "root-rotation-") {
				continue
			}
			stem := strings.TrimSuffix(strings.TrimSuffix(name, ".sig.json"), ".json")
			index, parseErr := strconv.Atoi(strings.TrimPrefix(stem, "root-rotation-"))
			if parseErr != nil || index < 1 || index > 32 || (name != fmt.Sprintf("root-rotation-%d.json", index) && name != fmt.Sprintf("root-rotation-%d.json.sig.json", index)) {
				return ReasonInvalidDocument
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errors.New("input_unavailable")
		}
	}
}
