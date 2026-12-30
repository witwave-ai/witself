package update

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

const bindingDomain = "witself.localcell.update.binding.v1"
const entryDomain = "witself.localcell.update.entry.v1"
const lineageDomain = "witself.localcell.update.lineage.v1"
const firstDataDomain = "witself.localcell.update.first-data.v1"
const custodyDomain = "witself.localcell.update.custody.v1"

// Binding is the protected evidence committed to by the target's handoff row.
type Binding struct {
	Intent, Installation, Operation, HealthLink, HealthProof, CandidateData string
	Generation, HealthRevision                                              uint64
}

// ValidHealth reports whether the binding ties distinct evidence to event 16.
func (b Binding) ValidHealth() bool {
	return b.HealthRevision == 16 && ValidDigest(b.HealthProof) &&
		b.Intent != b.HealthLink && b.Intent != b.HealthProof && b.HealthLink != b.HealthProof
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

// HostMember is the service host's signed inventory member.
type HostMember struct {
	Path   string `json:"path"`
	Role   string `json:"role"`
	Size   uint64 `json:"size"`
	Digest string `json:"digest"`
}

// EntryIdentity commits this signed member to its generation and document.
func (m HostMember) EntryIdentity(generation, document string) string {
	return EntryIdentity(generation, document, m.Path, m.Role, m.Size, m.Digest)
}

// EntryText returns the installation entry's exact relative link text.
func (m HostMember) EntryText(generation string) string {
	return "payload/" + generation + "/" + m.Role + "/" + m.Path
}

// CustodyIdentifier names the cold copy that an operation will keep before that
// copy exists: whose it is and the digest of the stopped source it must come
// from. What the finished copy holds stands in the copy's own witness.
func CustodyIdentifier(installation, operation string, generation uint64, source string) string {
	return commitMembers(custodyDomain, installation, operation, numberMember(generation), source)
}

// FirstReference names the lineage and the data of an installation whose
// selected generation no update has selected.
func FirstReference(installation, generation, receipt string) (lineage, data string) {
	return commitMembers(lineageDomain, installation, generation, receipt), commitMembers(firstDataDomain, installation, generation, receipt)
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
