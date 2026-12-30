package update

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

const bindingDomain = "witself.localcell.update.binding.v1"
const entryDomain = "witself.localcell.update.entry.v1"

// Binding is the protected evidence committed to by the target's handoff row.
type Binding struct {
	Intent, Installation, Operation, HealthLink, HealthProof, CandidateData string
	Generation, HealthRevision                                              uint64
}

// BindingCommitment encodes the admitted binding in tuple order.
func BindingCommitment(binding Binding) string {
	return commitMembers(bindingDomain, binding.Intent, binding.Installation, binding.Operation, numberMember(binding.Generation),
		binding.HealthLink, numberMember(binding.HealthRevision), binding.HealthProof, binding.CandidateData)
}

// EntryIdentity commits to the signed host member before materialization.
// path is the relative path in the signed component's inventory.
func EntryIdentity(generation, document, path, role string, size uint64, digest string) string {
	return commitMembers(entryDomain, generation, document, path, role, numberMember(size), digest)
}

// Each member, including the domain, is preceded by its big-endian uint64 byte
// length. Text is unchanged. Unsigned integers take eight big-endian bytes.
func commitMembers(members ...string) string {
	var preimage []byte
	for _, member := range members {
		preimage = append(binary.BigEndian.AppendUint64(preimage, uint64(len(member))), member...)
	}
	return Digest(preimage)
}

func numberMember(number uint64) string {
	return string(binary.BigEndian.AppendUint64(nil, number))
}

// Digest encodes the SHA-256 of a preimage in lowercase hexadecimal.
func Digest(preimage []byte) string {
	digest := sha256.Sum256(preimage)
	return hex.EncodeToString(digest[:])
}
