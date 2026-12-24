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
	"encoding/json"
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
