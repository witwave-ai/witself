//go:build linux || darwin

package trust

import (
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"time"
)

// UpdateHandoffSizes gives the observed revision, staged row count and the
// encoded byte counts in S, I, C, X order.
type UpdateHandoffSizes struct {
	Revision, Rows uint64
	Images         [4]uint64
}

// MeasureUpdateHandoff builds the prospective images without publication.
func MeasureUpdateHandoff(observation UpdateObservation, member HandoffHostMember, anchor HandoffAnchor, binding string) (UpdateHandoffSizes, error) {
	if member.Size > MaxArchiveBytes || !ValidPath(member.Path) || !digestPattern.MatchString(member.Digest) {
		return UpdateHandoffSizes{}, ReasonPayloadIdentity
	}
	if !installationEntryShape(installationEntryText(member.Generation, member.Role+"/"+member.Path)) {
		return UpdateHandoffSizes{}, ReasonPayloadIdentity
	}
	prior, target := observation.Journal, member.Generation
	source := HandoffPredecessor{Generation: observation.Activated, Revision: prior.Generations[observation.Activated].Revision}
	staged := prior
	if row, exists := prior.Generations[target]; !exists {
		var err error
		staged, err = HandoffUpdateStage(prior, target, anchor)
		if err != nil {
			return UpdateHandoffSizes{}, err
		}
	} else if row.StagingAnchor != anchor {
		return UpdateHandoffSizes{}, ReasonHandoffTransition
	}
	intent, err := HandoffUpdateIntent(staged, source, target, binding)
	if err != nil {
		return UpdateHandoffSizes{}, err
	}
	// The new host's device and inode are not known yet. Use their longest
	// decimal representation and a maximum-width RFC3339Nano timestamp. The
	// signed size, digest and root-derived path have exact wire values.
	receipt := ActivationReceipt{
		Version: 1, Generation: target,
		Host:        filepath.Join(observation.Root, "payload", target, member.Role, filepath.FromSlash(member.Path)),
		Identity:    HostIdentity{Device: math.MaxUint64, Inode: math.MaxUint64, Size: int64(member.Size), Digest: member.Digest},
		ActivatedAt: time.Date(9999, time.December, 31, 23, 59, 59, 999_999_999, time.FixedZone("", 23*3600+59*60)),
	}
	commit, err := HandoffUpdateCommit(intent, source, target, binding, observation.Root, receipt, member)
	if err != nil {
		return UpdateHandoffSizes{}, err
	}
	fault, err := HandoffUpdateFault(intent, source, target, binding)
	if err != nil {
		return UpdateHandoffSizes{}, err
	}
	sizes := UpdateHandoffSizes{Revision: prior.Revision, Rows: uint64(len(staged.Generations))}
	for index, image := range [...]HandoffJournal{staged, intent, commit, fault} {
		encoded, err := HandoffCanonical(image)
		if err != nil {
			return UpdateHandoffSizes{}, err
		}
		sizes.Images[index] = uint64(len(encoded))
	}
	return sizes, nil
}

// MeasureUpdateTrust sizes the complete accepted state from the update session's
// isolated verifier. Refuse a projection that has lost retained authority.
func MeasureUpdateTrust(observation UpdateObservation, accepted StateSnapshot, roots []PublicKey, anchor HandoffAnchor) (uint64, error) {
	prior := observation.Trust
	verifier := Verifier{options: Options{Roots: roots}}
	if verifier.validateState(&prior) != nil || verifier.validateState(&accepted) != nil || !HandoffAnchorAdmitted(anchor, accepted) {
		return 0, ReasonStateInvalid
	}
	if len(accepted.RootHistory) < len(prior.RootHistory) ||
		!slices.Equal(accepted.RootHistory[:len(prior.RootHistory)], prior.RootHistory) ||
		accepted.DelegationSequence < prior.DelegationSequence ||
		(accepted.DelegationSequence == prior.DelegationSequence &&
			(accepted.DelegationDigest != prior.DelegationDigest || !reflect.DeepEqual(accepted.Delegation, prior.Delegation))) {
		return 0, ReasonStateInvalid
	}
	for channel, release := range prior.Releases {
		next := accepted.Releases[channel]
		if next.Sequence < release.Sequence || (next.Sequence == release.Sequence && !reflect.DeepEqual(next, release)) {
			return 0, ReasonStateInvalid
		}
	}
	for document, installed := range prior.Installed {
		if accepted.Installed[document] != installed {
			return 0, ReasonStateInvalid
		}
	}
	// The existing writer marshals the complete snapshot with encoding/json.
	encoded, err := json.Marshal(accepted)
	if err != nil || len(encoded) > maxStateBytes || StrictProfile(encoded) != nil {
		return 0, ReasonStateInvalid
	}
	return uint64(len(encoded)), nil
}
