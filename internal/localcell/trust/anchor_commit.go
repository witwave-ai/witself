package trust

// This file holds the staging anchor's commitment to an installed record, the
// value a version 2 journal row carries as staging_anchor.installed.
//
// The pre-image is exactly S(domain), then S(EnvelopeDigest), S(KeyID),
// N(RootSequence), N(DelegationSequence), N(ReleaseSequence), S(ReleaseTag),
// S(OS), S(Arch), S(IssuedAt), S(ExpiresAt), where S(x) is the count of x's
// bytes as 8 bytes big-endian followed by those bytes exactly as stored (no
// trimming, no case change, no Unicode normalization, no validation), and N(n)
// is n as 8 bytes big-endian. The commitment is the SHA-256 of the pre-image as
// 64 lowercase hexadecimal characters.
//
// stageHandoff records the value in the row it writes, and admitWriterSession
// compares it with the live record at the start of a later writer session.
//
// A change of the member list, the order, a type or the encoding needs a new
// domain version and new vectors (testdata/anchor-commit).

import "encoding/binary"

const installedCommitmentDomain = "witself.localcell.staging_anchor.installed.v1"

// installedCommitmentPreimage returns the exact bytes that the commitment hashes.
func installedCommitmentPreimage(r InstalledRecord) []byte {
	var preimage []byte
	number := func(n uint64) { preimage = binary.BigEndian.AppendUint64(preimage, n) }
	text := func(x string) {
		number(uint64(len(x)))
		preimage = append(preimage, x...)
	}
	text(installedCommitmentDomain)
	text(r.EnvelopeDigest)
	text(r.KeyID)
	number(r.RootSequence)
	number(r.DelegationSequence)
	number(r.ReleaseSequence)
	text(r.ReleaseTag)
	text(r.OS)
	text(r.Arch)
	text(r.IssuedAt)
	text(r.ExpiresAt)
	return preimage
}

// installedCommitment commits to every member of an installed record.
func installedCommitment(r InstalledRecord) string {
	return digestBytes(installedCommitmentPreimage(r))
}
