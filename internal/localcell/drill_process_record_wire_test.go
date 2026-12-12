package localcell

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func drillProcessWireEdit(t *testing.T, data []byte, before, after string) []byte {
	t.Helper()
	drillAssert(t, bytes.Count(data, []byte(before)) == 1, "wire fixture edit needs one anchor")
	return bytes.Replace(data, []byte(before), []byte(after), 1)
}

func testDrillProcessWire(t *testing.T, armed, launched drillRecord) {
	wire := drillJSON(t, launched)
	windows := launched
	windows.LaunchEvidence.Platform = "windows"
	windows.LaunchEvidence.Incarnation, _, _ = strings.Cut(windows.LaunchEvidence.Incarnation, ":")
	winWire := drillJSON(t, windows)
	t.Run("wire_claim_round_trip", func(t *testing.T) {
		decoded, err := drillParseRecord(wire)
		drillAssert(t, err == nil && decoded == launched, "wire fixture did not encode a valid claim")
		decoded, err = drillParseRecord(winWire)
		drillAssert(t, err == nil && decoded == windows, "wire fixture did not encode a valid Windows claim")
	})
	for _, row := range []struct {
		name, before, after, failure string
		data                         []byte
		reason                       drillReason
	}{
		{"nested_duplicate", `"pid":4`, `"pid":4,"pid":4`, "nested duplicate accepted", wire, drillMalformed},
		{"nested_unknown", `"pid":4`, `"extra":1,"pid":4`, "nested unknown key accepted", wire, drillMalformed},
		{"partial_claim/missing_low", `"created_low":0,`, "", "partial claim accepted for missing_low", wire, drillLaunchEvidenceInvalid},
		{"partial_claim/missing_incarnation_value", `"incarnation":"0123456789abcdef"`, `"incarnation":""`,
			"partial claim accepted for missing_incarnation_value", winWire, drillLaunchEvidenceInvalid},
		{"partial_claim/zero_pid", `"pid":4`, `"pid":0`, "partial claim accepted for zero_pid", wire, drillLaunchEvidenceInvalid},
		{"state_contradiction/verified_claim", `"state":"launched"`, `"state":"verified"`,
			"verified record accepted child evidence", wire, drillLaunchEvidenceInvalid},
		{"state_contradiction/launched_intent", `"state":"armed"`, `"state":"launched"`,
			"launched record accepted intent only", drillJSON(t, armed), drillLaunchEvidenceInvalid},
		{"state_contradiction/probed_intent", `"state":"armed"`, `"state":"probed"`,
			"probed record accepted intent only", drillJSON(t, armed), drillLaunchEvidenceInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := drillParseRecord(drillProcessWireEdit(t, row.data, row.before, row.after))
			drillAssert(t, got == (drillRecord{}) && err == (drillError{row.reason}), row.failure)
		})
	}
	t.Run("record_limit", func(t *testing.T) {
		data := drillJSON(t, armed)
		drillAssert(t, len(data) < drillMaxBytes-1, "record limit fixture lacks room for padding")
		for _, size := range []int{drillMaxBytes - 1, drillMaxBytes, drillMaxBytes + 1, 2 * drillMaxBytes} {
			got, err := drillParseRecord(append(bytes.Clone(data), bytes.Repeat([]byte(" "), size-len(data))...))
			if size <= drillMaxBytes {
				drillAssert(t, got == armed && err == nil, "record limit boundary differed for record_limit")
			} else {
				drillAssert(t, got == (drillRecord{}) && err == (drillError{drillTooLarge}), "record limit boundary differed for record_limit")
			}
		}
	})
	t.Run("scanner_reason", func(t *testing.T) {
		var object map[string]json.RawMessage
		drillAssert(t, json.Unmarshal(wire, &object) == nil && object["binding"] != nil,
			"scanner fixture did not contain a binding")
		delete(object, "binding")
		evidence := drillProcessWireEdit(t, object["launch_evidence"], `"created_low":0,`, "")
		object["launch_evidence"] = drillProcessWireEdit(t, evidence, `"port":1024`, `"port":0`)
		data := drillJSON(t, object)
		for range 200 {
			got, err := drillParseRecord(data)
			drillAssert(t, got == (drillRecord{}) && err == (drillError{drillBindingInvalid}), "scanner binding reason lost precedence")
		}
	})
}

func testDrillProcessShape(t *testing.T, armed, launched drillRecord) {
	for _, row := range []struct {
		name, alphabet string
		width          int
		set            func(*drillLaunchEvidence, string)
	}{
		{"marker", "a", 26, func(e *drillLaunchEvidence, s string) { e.Marker = "drill-" + s }},
		{"digest", "a", 64, func(e *drillLaunchEvidence, s string) { e.ImageGeneration = s }},
		{"boot", "b", 64, func(e *drillLaunchEvidence, s string) { e.BootID = s }},
		{"ticks", "a", 16, func(e *drillLaunchEvidence, s string) { e.Incarnation = s + ":12345678" }},
		{"suffix", "a", 8, func(e *drillLaunchEvidence, s string) { e.Incarnation = "0123456789abcdef:" + s }},
	} {
		t.Run("shape/"+row.name+"_width", func(t *testing.T) {
			for _, width := range []int{0, 1, row.width - 1, row.width, row.width + 1, row.width * 4} {
				r := launched
				row.set(&r.LaunchEvidence, strings.Repeat(row.alphabet, width))
				drillProcessShapeCheck(t, r, width == row.width || row.name == "boot" && width > 0 && width < row.width,
					"launch width differed for "+row.name)
			}
		})
		t.Run("shape/"+row.name+"_alphabet", func(t *testing.T) {
			for _, letter := range []string{row.alphabet, "A", "!", "é"} {
				r := launched
				row.set(&r.LaunchEvidence, strings.Repeat(row.alphabet, row.width-1)+letter)
				drillProcessShapeCheck(t, r, letter == row.alphabet, "launch alphabet differed for "+row.name)
			}
		})
	}
	t.Run("shape/incarnation_platform", func(t *testing.T) {
		for _, platform := range []string{"linux", "windows", "darwin", ""} {
			for _, suffix := range []string{"", ":12345678", ":123456789abcdef0"} {
				r := launched
				r.LaunchEvidence.Platform, r.LaunchEvidence.Incarnation = platform, "0123456789abcdef"+suffix
				drillProcessShapeCheck(t, r, platform == "linux" && suffix == ":12345678" || platform == "windows" && suffix == "",
					"incarnation platform differed")
			}
		}
	})
	t.Run("shape/port", func(t *testing.T) {
		data := drillJSON(t, armed)
		for _, port := range []string{"-1", "0", "1", "2", "65534", "65535", "65536", "1000000000", "4294967296"} {
			got, err := drillParseRecord(drillProcessWireEdit(t, data, `"port":1024`, `"port":`+port))
			switch port {
			case "1", "2", "65534", "65535":
				drillAssert(t, err == nil && got.State == "armed", "port wire width differed")
			case "0":
				drillAssert(t, got == (drillRecord{}) && err == (drillError{drillLaunchEvidenceInvalid}), "port wire width differed")
			default:
				drillAssert(t, got == (drillRecord{}) && err == (drillError{drillMalformed}), "port wire width differed")
			}
		}
	})
}

func drillProcessShapeCheck(t *testing.T, r drillRecord, valid bool, message string) {
	t.Helper()
	got, err := drillParseRecord(drillJSON(t, r))
	if valid {
		drillAssert(t, err == nil && got == r, message)
	} else {
		drillAssert(t, got == (drillRecord{}) && err == (drillError{drillLaunchEvidenceInvalid}), message)
	}
}
func testDrillProcessScanner(t *testing.T, armed, launched drillRecord) {
	data := drillJSON(t, armed)
	legacy := armed
	legacy.State, legacy.LaunchEvidence = "verified", drillLaunchEvidence{}
	legacyWire := drillJSON(t, legacy)
	var object map[string]json.RawMessage
	drillAssert(t, json.Unmarshal(data, &object) == nil && object["binding"] != nil,
		"scanner fixture needs a complete binding")
	var fields map[string]json.RawMessage
	drillAssert(t, json.Unmarshal(object["binding"], &fields) == nil && fields["layout_version"] != nil,
		"scanner fixture could not locate the layout field")
	delete(fields, "layout_version")
	binding := drillJSON(t, fields)
	object["launch_evidence"] = drillProcessWireEdit(t, object["launch_evidence"], `"port":1024`, `"port":0`)
	// Exercise both orders of the same incomplete objects.
	object["binding"] = binding
	bindingFirst := drillJSON(t, object)
	delete(object, "binding")
	bindingLast := drillJSON(t, object)
	bindingLast = append(bindingLast[:len(bindingLast)-1], []byte(`,"binding":`)...)
	bindingLast = append(bindingLast, binding...)
	bindingLast = append(bindingLast, '}')
	receipt := drillJSON(t, drillReceipt{Format: armed.Format, DrillID: armed.DrillID, Binding: armed.Binding, Outcome: "passed"})
	receiptField := func(field string) []byte {
		return drillProcessWireEdit(t, receipt, `,"cleanup_due":false`, field+`,"cleanup_due":false`)
	}
	for _, row := range []struct {
		name, object string
		data         []byte
		reason       drillReason
		admitted     bool
	}{
		{"optional", "record", legacyWire, "", true},
		{"receipt_operation", "receipt", receiptField(`,"operation_id":"original"`), "", false},
		{"receipt_state", "receipt", receiptField(`,"state":"stopped"`), "", false},
		{"receipt_evidence", "receipt", receiptField(`,"launch_evidence":{}`), "", false},
		{"binding_selector", "binding", drillJSON(t, armed.Binding), "", true},
		{"evidence_selector", "launch_evidence", drillJSON(t, armed.LaunchEvidence), "", true},
		{"scalar_at_entry", "record", append([]byte(`{"prefix":0,`), data[1:]...), "", false},
		{"empty_at_entry", "record", nil, "", false},
		{"key_read_error", "record", []byte(`{"format":1,tru`), "", false},
		{"duplicate_key", "record", drillProcessWireEdit(t, data, `"format":1`, `"format":1,"format":1`), "", false},
		{"unknown_key", "record", drillProcessWireEdit(t, data, `"format":1`, `"format":1,"unexpected":0`), "", false},
		{"nested_refusal", "record", drillProcessWireEdit(t, data, `"incarnation":""`, `"incarnation":false`), "", false},
		{"value_read_error", "record", []byte(`{"format":`), "", false},
		{"wrong_string_type", "record", drillProcessWireEdit(t, data, `"state":"armed"`, `"state":false`), "", false},
		{"wrong_bool_type", "record", drillProcessWireEdit(t, data, `"cleanup_due":true`, `"cleanup_due":0`), "", false},
		{"wrong_number_type", "record", drillProcessWireEdit(t, data, `"format":1`, `"format":"1"`), "", false},
		{"noninteger_number", "record", drillProcessWireEdit(t, data, `"format":1`, `"format":1.5`), "", false},
		{"truncated_close", "record", data[:len(data)-1], "", false},
		{"mismatched_close", "record", append(bytes.Clone(data[:len(data)-1]), ']'), "", false},
		{"missing_scalar", "record", drillProcessWireEdit(t, data, `"cleanup_due":true,`, ""), "", false},
		{"zero_port", "record", drillProcessWireEdit(t, data, `"port":1024`, `"port":0`), drillLaunchEvidenceInvalid, true},
		{"valid_port", "record", drillProcessWireEdit(t, drillJSON(t, launched), `"port":1024`, `"port":1025`), "", true},
		{"binding_last", "record", bindingLast, drillBindingInvalid, true},
		{"binding_first", "record", bindingFirst, drillBindingInvalid, true},
	} {
		t.Run("scanner/"+row.name, func(t *testing.T) {
			d := json.NewDecoder(bytes.NewReader(row.data))
			d.UseNumber()
			if row.name == "scalar_at_entry" {
				opening, openErr := d.Token()
				key, keyErr := d.Token()
				drillAssert(t, openErr == nil && keyErr == nil && opening == json.Delim('{') && key == "prefix", "scanner fixture did not reach the scalar")
			}
			reason, admitted := drillScanObject(d, row.object)
			drillAssert(t, reason == row.reason && admitted == row.admitted, "scanner decision differed for "+row.name)
		})
	}
}

func testDrillProcessDecode(t *testing.T, armed drillRecord) {
	data := drillJSON(t, armed)
	for _, row := range []struct {
		name, before, after string
		reason              drillReason
	}{
		{"required_scalar", `"cleanup_due":true,`, "", drillMalformed},
		{"port_width", `"port":1024`, `"port":65536`, drillMalformed},
		{"format_before_incomplete", `"format":1,`, `"format":2,`, drillUnknownVersion},
		{"format_before_incomplete_lower", `"format":1,`, `"format":0,`, drillUnknownVersion},
		{"format_before_incomplete_far", `"format":1,`, `"format":99,`, drillUnknownVersion},
		{"trailing_value", "", "", drillMalformed},
	} {
		t.Run("decode/"+row.name, func(t *testing.T) {
			wire := data
			switch row.name {
			case "trailing_value":
				wire = append(bytes.Clone(data), []byte(" null")...)
			case "format_before_incomplete":
				wire = drillProcessWireEdit(t, data, `"created_low":0,`, "")
				wire = drillProcessWireEdit(t, wire, row.before, row.after)
			case "format_before_incomplete_lower", "format_before_incomplete_far":
				wire = drillProcessWireEdit(t, data, `"created_low":0,`, "")
				var supported drillRecord
				drillAssert(t, drillDecode(wire, false, &supported) == (drillError{drillLaunchEvidenceInvalid}),
					"supported format did not report incomplete for "+row.name)
				wire = drillProcessWireEdit(t, wire, row.before, row.after)
			default:
				wire = drillProcessWireEdit(t, wire, row.before, row.after)
			}
			var dst drillRecord
			err := drillDecode(wire, false, &dst)
			drillAssert(t, err == (drillError{row.reason}), "decode reason differed for "+row.name)
		})
	}
}
