package trust

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

const handoffV2MaxRows = 1024

type handoffV2Journal struct {
	version     uint64
	revision    uint64
	generations map[string]handoffV2Row
}

type handoffV2Row struct {
	state       string
	receipt     *ActivationReceipt
	revision    uint64
	predecessor *handoffV2Predecessor
	binding     *string
	anchor      handoffV2Anchor
}

type handoffV2Predecessor struct {
	generation string
	revision   uint64
}

type handoffV2Anchor struct {
	document  string
	installed string
}

func handoffV2Opaque(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func handoffV2Valid(j handoffV2Journal) bool {
	if j.version != 2 || j.generations == nil || len(j.generations) > handoffV2MaxRows ||
		(j.revision == 0 && len(j.generations) != 0) {
		return false
	}
	var activating, activated int
	var activeRevision, otherRevision uint64
	for name, row := range j.generations {
		if !validGenerationName(name) || !handoffV2Opaque(row.anchor.document) ||
			!handoffV2Opaque(row.anchor.installed) || (row.binding != nil && !handoffV2Opaque(*row.binding)) {
			return false
		}
		p := row.predecessor
		if p != nil {
			empty := p.generation == "" && p.revision == 0
			if !empty && (p.generation == name || !validGenerationName(p.generation) || p.revision == 0) {
				return false
			}
		}
		switch row.state {
		case "staged":
			if row.receipt != nil || row.revision != 0 || p != nil || row.binding != nil {
				return false
			}
		case "activating":
			if row.receipt != nil || row.revision != 0 || p == nil || p.revision >= j.revision {
				return false
			}
			if j.revision == ^uint64(0) {
				return false
			}
			activating++
		case "faulted":
			// The fault is a later replacement than the activating write that
			// recorded the pair, so the pair is at most j.revision-2. A journal
			// with rows has a nonzero revision, so the subtraction cannot wrap.
			if row.receipt != nil || row.revision != 0 || p == nil || p.revision >= j.revision-1 {
				return false
			}
		case "activated", "superseded", "retired":
			if row.receipt == nil || row.receipt.Version != 1 || row.receipt.Generation != name ||
				row.revision == 0 || row.revision > j.revision || p == nil || p.revision >= row.revision {
				return false
			}
			if _, err := json.Marshal(row.receipt.ActivatedAt); err != nil {
				return false
			}
			if row.state == "activated" {
				activated++
				activeRevision = row.revision
			} else {
				otherRevision = max(otherRevision, row.revision)
			}
		default:
			return false
		}
	}
	return activating <= 1 && activated <= 1 && (otherRevision == 0 || activeRevision > otherRevision)
}

func handoffV2Members(fields map[string]json.RawMessage, names ...string) bool {
	if len(fields) != len(names) {
		return false
	}
	for _, name := range names {
		if _, present := fields[name]; !present {
			return false
		}
	}
	return true
}

func handoffV2Value(raw json.RawMessage, value any) bool {
	return !bytes.Equal(raw, []byte("null")) && json.Unmarshal(raw, value) == nil
}

func handoffV2ReadReceipt(raw json.RawMessage, receipt **ActivationReceipt) bool {
	if bytes.Equal(raw, []byte("null")) {
		return true
	}
	var fields, identity map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil ||
		!handoffV2Members(fields, "version", "generation", "host", "args", "identity", "activated_at") ||
		!handoffV2Value(fields["identity"], &identity) ||
		!handoffV2Members(identity, "device", "inode", "size", "digest") {
		return false
	}
	for name, value := range fields {
		if name != "args" && bytes.Equal(value, []byte("null")) {
			return false
		}
	}
	for _, value := range identity {
		if bytes.Equal(value, []byte("null")) {
			return false
		}
	}
	var args []*string
	if json.Unmarshal(fields["args"], &args) != nil {
		return false
	}
	for _, arg := range args {
		if arg == nil {
			return false
		}
	}
	return json.Unmarshal(raw, receipt) == nil
}

func handoffV2ReadRow(raw json.RawMessage, row *handoffV2Row) bool {
	var fields, anchor map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil ||
		!handoffV2Members(fields, "state", "receipt", "activation_revision", "predecessor", "update_binding", "staging_anchor") ||
		!handoffV2Value(fields["state"], &row.state) ||
		!handoffV2Value(fields["activation_revision"], &row.revision) ||
		json.Unmarshal(fields["update_binding"], &row.binding) != nil ||
		!handoffV2Value(fields["staging_anchor"], &anchor) ||
		!handoffV2Members(anchor, "document", "installed") ||
		!handoffV2Value(anchor["document"], &row.anchor.document) ||
		!handoffV2Value(anchor["installed"], &row.anchor.installed) ||
		!handoffV2ReadReceipt(fields["receipt"], &row.receipt) {
		return false
	}
	if !bytes.Equal(fields["predecessor"], []byte("null")) {
		var pred map[string]json.RawMessage
		row.predecessor = &handoffV2Predecessor{}
		if json.Unmarshal(fields["predecessor"], &pred) != nil ||
			!handoffV2Members(pred, "generation", "activation_revision") ||
			!handoffV2Value(pred["generation"], &row.predecessor.generation) ||
			!handoffV2Value(pred["activation_revision"], &row.predecessor.revision) {
			return false
		}
	}
	return true
}

func decodeHandoffV2(data []byte) (handoffV2Journal, error) {
	if len(data) > maxStateBytes || localJSONProfile(data) != nil {
		return handoffV2Journal{}, ReasonStateInvalid
	}
	var fields, rows map[string]json.RawMessage
	var j handoffV2Journal
	if json.Unmarshal(data, &fields) != nil || !handoffV2Members(fields, "version", "revision", "generations") ||
		!handoffV2Value(fields["version"], &j.version) || !handoffV2Value(fields["revision"], &j.revision) ||
		!handoffV2Value(fields["generations"], &rows) || len(rows) > handoffV2MaxRows {
		return handoffV2Journal{}, ReasonStateInvalid
	}
	j.generations = make(map[string]handoffV2Row, len(rows))
	for name, raw := range rows {
		var row handoffV2Row
		if !handoffV2ReadRow(raw, &row) {
			return handoffV2Journal{}, ReasonStateInvalid
		}
		j.generations[name] = row
	}
	if !handoffV2Valid(j) {
		return handoffV2Journal{}, ReasonStateInvalid
	}
	return j, nil
}

// handoffV2ChargeString charges bytes inside the quotes as encoding/json writes
// them, including its default HTML escapes. The caller has counted the quotes.
func handoffV2ChargeString(s string, budget *int) bool {
	if len(s) > *budget || !utf8.ValidString(s) {
		return false
	}
	*budget -= len(s)
	for i := range len(s) {
		switch c := s[i]; c {
		case '\\', '"', '\b', '\f', '\n', '\r', '\t':
			(*budget)--
		case '<', '>', '&':
			*budget -= 5
		default:
			if c < 0x20 {
				*budget -= 5
			}
			if c == 0xe2 && len(s)-i >= 3 && s[i+1] == 0x80 && (s[i+2] == 0xa8 || s[i+2] == 0xa9) {
				*budget -= 3
			}
		}
	}
	return *budget >= 0
}

func handoffV2WireRow(row handoffV2Row, budget *int) (map[string]any, bool) {
	var predecessor any
	if p := row.predecessor; p != nil {
		predecessor = map[string]any{"generation": p.generation, "activation_revision": p.revision}
	}
	wire := map[string]any{
		"state": row.state, "receipt": row.receipt, "activation_revision": row.revision,
		"predecessor": predecessor, "update_binding": row.binding,
		"staging_anchor": map[string]string{"document": row.anchor.document, "installed": row.anchor.installed},
	}
	// Only receipt strings and the argument count can grow without a schema
	// bound. Measure the fixed part before marshaling any of them.
	if r := row.receipt; r != nil {
		fixed := *r
		fixed.Host, fixed.Identity.Digest, fixed.Args = "", "", nil
		wire["receipt"] = &fixed
	}
	fixed, err := json.Marshal(wire)
	if err != nil {
		return nil, false
	}
	*budget -= len(fixed)
	if r := row.receipt; r != nil {
		if r.Args != nil {
			*budget += 2 // The fixed encoding counted null in place of the brackets.
			if len(r.Args) > 0 {
				if len(r.Args) > (*budget+1)/3 {
					return nil, false
				}
				*budget -= 3*len(r.Args) - 1 // Quotes and commas.
			}
		}
		if !handoffV2ChargeString(r.Host, budget) || !handoffV2ChargeString(r.Identity.Digest, budget) {
			return nil, false
		}
		for _, arg := range r.Args {
			if !handoffV2ChargeString(arg, budget) {
				return nil, false
			}
		}
		wire["receipt"] = r
	}
	return wire, *budget >= 0
}

func encodeHandoffV2(j handoffV2Journal) ([]byte, error) {
	if !handoffV2Valid(j) {
		return nil, ReasonStateInvalid
	}
	rows := make(map[string]map[string]any, len(j.generations))
	wire := map[string]any{"version": j.version, "revision": j.revision, "generations": rows}
	empty, err := json.Marshal(wire)
	if err != nil {
		return nil, ReasonStateInvalid
	}
	budget := maxStateBytes - len(empty)
	for name, row := range j.generations {
		if len(rows) > 0 {
			budget-- // Comma between generation entries.
		}
		budget -= len(name) + 3 // Valid generation names are ASCII and need no escaping.
		encoded, ok := handoffV2WireRow(row, &budget)
		if !ok {
			return nil, ReasonStateInvalid
		}
		rows[name] = encoded
	}
	data, err := json.Marshal(wire)
	if err != nil || len(data) > maxStateBytes {
		return nil, ReasonStateInvalid
	}
	return data, nil
}
