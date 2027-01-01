package trust

// The version 2 bridge converts between HandoffJournal and the codec's types.
// Every structural rule is the codec's. The mapping, in both directions:
//
//   - journal: Version (int) <-> version (uint64); Revision (uint64) <->
//     revision (uint64); Generations (map) <-> generations (map), name by name.
//   - row: State <-> state; Receipt (*ActivationReceipt) <-> receipt
//     (*ActivationReceipt) (the same pointer value, no copy); Revision (uint64)
//     <-> revision (uint64); Predecessor (*HandoffPredecessor) <-> predecessor
//     (*handoffV2Predecessor) (nil <-> nil, {Generation, Revision} <->
//     {generation, revision}); UpdateBinding (*string) <-> binding (*string)
//     (nil <-> nil); StagingAnchor.Document <-> anchor.document;
//     StagingAnchor.Installed <-> anchor.installed.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
)

// encodeHandoffJournal returns the codec's bytes for a version 2 journal.
func encodeHandoffJournal(j HandoffJournal) ([]byte, error) {
	if j.Version != 2 {
		return nil, ReasonStateInvalid
	}
	wire := handoffV2Journal{version: 2, revision: j.Revision}
	// The codec refuses a nil map, so an absent map must stay nil.
	if j.Generations != nil {
		wire.generations = make(map[string]handoffV2Row, len(j.Generations))
	}
	for name, record := range j.Generations {
		row := handoffV2Row{
			state:    record.State,
			receipt:  record.Receipt,
			revision: record.Revision,
			binding:  record.UpdateBinding,
			anchor: handoffV2Anchor{
				document:  record.StagingAnchor.Document,
				installed: record.StagingAnchor.Installed,
			},
		}
		if p := record.Predecessor; p != nil {
			row.predecessor = &handoffV2Predecessor{generation: p.Generation, revision: p.Revision}
		}
		wire.generations[name] = row
	}
	return encodeHandoffV2(wire)
}

// decodeHandoffJournal returns the journal that the codec reads from data. Its
// Generations is never nil on success.
func decodeHandoffJournal(data []byte) (HandoffJournal, error) {
	wire, err := decodeHandoffV2(data)
	if err != nil {
		return HandoffJournal{}, err
	}
	j := HandoffJournal{
		Version:     2,
		Revision:    wire.revision,
		Generations: make(map[string]HandoffRecord, len(wire.generations)),
	}
	for name, row := range wire.generations {
		record := HandoffRecord{
			State:         row.state,
			Receipt:       row.receipt,
			Revision:      row.revision,
			UpdateBinding: row.binding,
			StagingAnchor: HandoffAnchor{
				Document:  row.anchor.document,
				Installed: row.anchor.installed,
			},
		}
		if p := row.predecessor; p != nil {
			record.Predecessor = &HandoffPredecessor{Generation: p.generation, Revision: p.revision}
		}
		j.Generations[name] = record
	}
	return j, nil
}

// handoffVersionProbe reports whether data is a well-formed object whose
// version is written exactly as 1. It judges no other member.
func handoffVersionProbe(data []byte) bool {
	if localJSONProfile(data) != nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return false
	}
	version, present := fields["version"]
	return present && string(bytes.Trim(version, " \t\n\r")) == "1"
}

// HandoffAnchorPresent applies the v2 grammar to both staging anchors.
func HandoffAnchorPresent(anchor HandoffAnchor) bool {
	return handoffV2Opaque(anchor.Document) && handoffV2Opaque(anchor.Installed)
}

// HandoffAnchorAdmitted checks the anchor against independently loaded trust
// values. It is the one rule for the writer, the complete reader and the bridge.
func HandoffAnchorAdmitted(anchor HandoffAnchor, state StateSnapshot) bool {
	record, ok := state.Installed[anchor.Document]
	return ok && installedCommitment(record) == anchor.Installed &&
		state.RootSequence >= record.RootSequence && state.DelegationSequence >= record.DelegationSequence
}

// prospectiveHandoffAnchor derives the staging anchor from accepted trust.
//
//nolint:unused // The held update selection caller is Linux-only.
func prospectiveHandoffAnchor(document []byte, state StateSnapshot) (HandoffAnchor, error) {
	digest := digestBytes(document)
	record := state.Installed[digest]
	if record == (InstalledRecord{}) {
		return HandoffAnchor{}, ReasonStateInvalid
	}
	anchor := HandoffAnchor{Document: digest, Installed: installedCommitment(record)}
	if !HandoffAnchorAdmitted(anchor, state) {
		return HandoffAnchor{}, ReasonInstallationRegressed
	}
	return anchor, nil
}

// HandoffCanonical validates the decoded image and returns immutable v2 bytes.
func HandoffCanonical(j HandoffJournal) (string, error) {
	b, err := encodeHandoffJournal(j)
	return string(b), err
}

// DecodeSavedHandoff reads the exact canonical v2 image saved by an update.
func DecodeSavedHandoff(saved string) (HandoffJournal, error) {
	journal, err := decodeHandoffJournal([]byte(saved))
	if err != nil {
		return HandoffJournal{}, err
	}
	canonical, err := HandoffCanonical(journal)
	if err != nil || canonical != saved {
		return HandoffJournal{}, ReasonStateInvalid
	}
	return journal, nil
}

// HandoffRemaining returns the ordered rows outside the participating generations
// from a complete image encoded by HandoffCanonical.
func HandoffRemaining(canonical, source, target string) (string, error) {
	var wire struct {
		Generations map[string]json.RawMessage `json:"generations"`
	}
	if json.Unmarshal([]byte(canonical), &wire) != nil || wire.Generations == nil {
		return "", ReasonStateInvalid
	}
	delete(wire.Generations, source)
	delete(wire.Generations, target)
	rows, err := json.Marshal(wire.Generations)
	return string(rows), err
}

// HandoffHostMember identifies the executable within its signed inventory.
type HandoffHostMember struct {
	Generation, Document, Path, Role, Digest string
	Size                                     uint64
}

// HandoffSignedHost derives the entry from authenticated generation metadata,
// which is available before materialization through SetBundle.GenerationMetadata.
func HandoffSignedHost(g Generation) (HandoffHostMember, error) {
	member, ok := hostStartMember(g)
	if !ok {
		return HandoffHostMember{}, ReasonGenerationInvalid
	}
	return HandoffHostMember{
		Generation: g.Name, Document: g.ManifestDigest, Path: member.Path, Role: "service_host", Digest: member.SHA256, Size: member.Size,
	}, nil
}

// HandoffReceiptMatches checks the executable declaration against a receipt
// without observing the installed path.
func HandoffReceiptMatches(root string, receipt *ActivationReceipt, member HandoffHostMember) bool {
	return receipt != nil && receipt.Version == 1 && receipt.Generation == member.Generation && handoverReceipt(root, receipt) &&
		receipt.Host == filepath.Join(root, "payload", receipt.Generation, member.Role, filepath.FromSlash(member.Path)) &&
		receipt.Identity.Size >= 0 && uint64(receipt.Identity.Size) == member.Size && receipt.Identity.Digest == member.Digest
}

// HandoffReceiptIdentity returns the selection identity of a receipt.
func HandoffReceiptIdentity(receipt *ActivationReceipt) string {
	if encoded, err := json.Marshal(receipt); receipt != nil && err == nil {
		digest := sha256.Sum256(encoded)
		return hex.EncodeToString(digest[:])
	}
	return ""
}
