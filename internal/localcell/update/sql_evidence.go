package update

import (
	"bytes"
	"encoding/json"
	"errors"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

const sqlEvidenceLimit = 16 << 10

var errSQLEvidence = errors.New("update SQL evidence invalid")

// SQLStart identifies one permitted PostgreSQL launch.
type SQLStart struct {
	Attempt, Birth string
	PID            int
	Started        int64 // SQL start time in microseconds.
}

// SQLReading holds the observations from one bootstrap session snapshot.
type SQLReading struct {
	Version, Backend, OtherSessions    int
	System, Marker, Directory, Account string
	Schemas                            Schemas
	Principals                         [8]int
	Settings                           [5]int
	ProofOID                           uint32
}

// SQLEvidence links a candidate observation to its predecessor and approved migration.
type SQLEvidence struct {
	Version                                   int
	Operation, Candidate, Migration, Previous string
	Generation                                uint64
	Start                                     SQLStart
	Reading                                   SQLReading
	From                                      Schemas
	Final                                     bool
}

// Bytes returns the canonical versioned record.
func (e SQLEvidence) Bytes() ([]byte, error) {
	r, start := e.Reading, e.Start
	boot, _, _ := strings.Cut(strings.TrimPrefix(start.Birth, "linux:"), ":")
	_, birthOK := PreparationWitnessFromLinuxLease("linux:"+boot, start.Birth, start.PID)
	system, err := strconv.ParseUint(r.System, 10, 64)
	const markerPrefix = "update-"
	attrs := 0
	for _, principal := range r.Principals {
		attrs |= principal
	}
	valid := e.Version == 1 && ValidOperationIdentifier(e.Operation, e.Generation) &&
		ValidOperationIdentifier(e.Candidate, 2) && ValidOperationIdentifier(r.Account, 2) &&
		ValidAttemptIdentifier(start.Attempt) && birthOK && start.PID > 1 && ValidProcessNumber(int64(start.PID)) && start.Started > 0 &&
		ValidProcessNumber(int64(r.Backend)) && r.Backend > 1 && r.Backend != start.PID &&
		r.Version/10000 == 16 && err == nil && system > 0 && strconv.FormatUint(system, 10) == r.System &&
		len(r.Marker) == len(markerPrefix)+26 && strings.HasPrefix(r.Marker, markerPrefix) &&
		strings.Trim(r.Marker[len(markerPrefix):], "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == "" &&
		path.IsAbs(r.Directory) && path.Clean(r.Directory) == r.Directory && utf8.ValidString(r.Directory) && !strings.ContainsRune(r.Directory, 0) &&
		e.From.Core >= 0 && e.From.Sync >= 0 && r.Schemas.Core > 0 && r.Schemas.Sync > 0 &&
		r.Schemas.Core >= e.From.Core && r.Schemas.Sync >= e.From.Sync &&
		(ValidDigest(e.Migration) || e.Migration == "" && e.From == r.Schemas) && ValidDigest(e.Previous) &&
		attrs >= 0 && attrs <= 127 && r.OtherSessions >= 0 && (e.Final && r.ProofOID == 0 && r.OtherSessions == 0 || !e.Final && r.ProofOID != 0)
	if valid {
		raw, _ := json.Marshal(e) // The record contains only strings, integers, booleans and fixed arrays.
		if len(raw) <= sqlEvidenceLimit {
			return raw, nil
		}
	}
	return nil, errSQLEvidence
}

// ReadSQLEvidence accepts only the canonical form of a valid record.
func ReadSQLEvidence(raw []byte) (SQLEvidence, error) {
	var e SQLEvidence
	if len(raw) <= sqlEvidenceLimit && json.Unmarshal(raw, &e) == nil {
		if canonical, err := e.Bytes(); err == nil && bytes.Equal(raw, canonical) {
			return e, nil
		}
	}
	return SQLEvidence{}, errSQLEvidence
}

// Follows checks the final observation against its exact target record.
func (e SQLEvidence) Follows(target SQLEvidence) bool {
	raw, targetErr := target.Bytes()
	_, finalErr := e.Bytes()
	sameProcess := e.Start.PID == target.Start.PID && e.Start.Birth == target.Start.Birth
	if targetErr != nil || finalErr != nil || target.Final || e.Previous != Digest(raw) ||
		(e.Start.Attempt == target.Start.Attempt && e.Start != target.Start) || (e.Start.Attempt != target.Start.Attempt && sameProcess) {
		return false
	}
	target.Final, target.Previous, target.Start = true, e.Previous, e.Start
	target.Reading.Backend, target.Reading.ProofOID, target.Reading.OtherSessions = e.Reading.Backend, 0, 0
	return e == target
}
