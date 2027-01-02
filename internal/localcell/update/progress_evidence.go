package update

import (
	"bytes"
	"encoding/json"
	"errors"
)

var errProgressEvidence = errors.New("update progress evidence invalid")

// ProgressEvidence holds the decoded claims of one progress proof. An
// acknowledgment is designated here and checked by its owner in localcell.
type ProgressEvidence struct {
	Acknowledgment bool
	Copy           *copyProgressEvidence
	Migration      *migrationProgressEvidence
	Programs       *programsProgressEvidence
	Health         *healthProgressEvidence
	Commit         *commitProgressEvidence
	Landing        *landingProgressEvidence
}

type (
	copyProgressEvidence struct {
		Version int    `json:"version"`
		Witness string `json:"witness"`
	}
	migrationProgressEvidence struct {
		Version    int    `json:"version"`
		Postmaster string `json:"postmaster"`
		Migrator   string `json:"migrator"`
		Measured   []byte `json:"measured"`
	}
	programsProgressEvidence struct {
		Version int    `json:"version"`
		Server  string `json:"server"`
		Worker  string `json:"worker"`
	}
	healthProgressEvidence struct {
		Version   int    `json:"version"`
		SQLTarget string `json:"sql_target"`
		Live      []byte `json:"live"`
	}
	commitProgressEvidence struct {
		Version         int    `json:"version"`
		JournalRevision uint64 `json:"journal_revision"`
		Binding         string `json:"binding"`
		Receipt         string `json:"receipt"`
	}
	landingProgressEvidence struct {
		Version int    `json:"version"`
		Ticket  string `json:"ticket"`
	}
)

var progressEvidenceV1 = [...]struct {
	kind   string
	decode func([]byte, *ProgressEvidence) bool
}{
	{"prepare", nil},
	{"prepared", nil},
	{"maintenance-request", nil},
	{"maintenance-requested", nil},
	{"absence-check", nil},
	{"host-absence", func(_ []byte, result *ProgressEvidence) bool {
		result.Acknowledgment = true
		return true
	}},
	{"source-check", nil},
	{"source-quiet", nil},
	{"copy-and-stage", nil},
	{"copy-witness", func(raw []byte, result *ProgressEvidence) bool {
		result.Copy = new(copyProgressEvidence)
		return decodeProgressEvidenceBody(raw, result.Copy) && result.Copy.Version == 1 && ValidDigest(result.Copy.Witness)
	}},
	{"migration-start", nil},
	{"migration-measured", func(raw []byte, result *ProgressEvidence) bool {
		result.Migration = new(migrationProgressEvidence)
		return decodeProgressEvidenceBody(raw, result.Migration) && result.Migration.Version == 1 &&
			ValidAttemptIdentifier(result.Migration.Postmaster) && ValidAttemptIdentifier(result.Migration.Migrator) && len(result.Migration.Measured) != 0
	}},
	{"programs-start", nil},
	{"programs-permitted", func(raw []byte, result *ProgressEvidence) bool {
		result.Programs = new(programsProgressEvidence)
		return decodeProgressEvidenceBody(raw, result.Programs) && result.Programs.Version == 1 &&
			ValidAttemptIdentifier(result.Programs.Server) && ValidAttemptIdentifier(result.Programs.Worker) && result.Programs.Server != result.Programs.Worker
	}},
	{"health-start", nil},
	{"health-evidence", func(raw []byte, result *ProgressEvidence) bool {
		result.Health = new(healthProgressEvidence)
		return decodeProgressEvidenceBody(raw, result.Health) && result.Health.Version == 1 &&
			ValidDigest(result.Health.SQLTarget) && len(result.Health.Live) >= 1 && len(result.Health.Live) <= 16*1024
	}},
	{"commit-verified", func(raw []byte, result *ProgressEvidence) bool {
		result.Commit = new(commitProgressEvidence)
		return decodeProgressEvidenceBody(raw, result.Commit) && result.Commit.Version == 1 &&
			result.Commit.JournalRevision > 0 && ValidDigest(result.Commit.Binding) && ValidDigest(result.Commit.Receipt)
	}},
	{"data-landed", func(raw []byte, result *ProgressEvidence) bool {
		result.Landing = new(landingProgressEvidence)
		return decodeProgressEvidenceBody(raw, result.Landing) && result.Landing.Version == 1 && ValidDigest(result.Landing.Ticket)
	}},
}

// ProgressEvidenceKind returns the kind word for a version 1 event number.
func ProgressEvidenceKind(number int) string {
	if number < 1 || number > len(progressEvidenceV1) {
		return ""
	}
	return progressEvidenceV1[number-1].kind
}

// DecodeProgressEvidence checks body form, leaving acknowledgment validation to the caller.
func DecodeProgressEvidence(number int, kind string, body []byte) (ProgressEvidence, bool) {
	if want := ProgressEvidenceKind(number); want == "" || kind != want {
		return ProgressEvidence{}, false
	}
	if decode := progressEvidenceV1[number-1].decode; decode != nil {
		var result ProgressEvidence
		if decode(body, &result) {
			return result, true
		}
		return ProgressEvidence{}, false
	}
	return ProgressEvidence{}, body == nil
}

// MigratedProgress returns the canonical proof body for a measured migration.
func MigratedProgress(postmaster, migrator string, measured []byte) (kind string, body []byte, err error) {
	return encodeProgressEvidence(12, migrationProgressEvidence{
		Version: 1, Postmaster: postmaster, Migrator: migrator, Measured: measured,
	})
}

// ProgramsProgress returns the canonical proof body for the permitted programs.
func ProgramsProgress(server, worker string) (kind string, body []byte, err error) {
	return encodeProgressEvidence(14, programsProgressEvidence{Version: 1, Server: server, Worker: worker})
}

// HealthProgress returns the canonical proof body for the target SQL and live evidence.
func HealthProgress(sqlTarget string, live []byte) (kind string, body []byte, err error) {
	return encodeProgressEvidence(16, healthProgressEvidence{Version: 1, SQLTarget: sqlTarget, Live: live})
}

// CommitProgress returns the canonical proof body for a verified commit.
func CommitProgress(revision uint64, binding, receipt string) (kind string, body []byte, err error) {
	return encodeProgressEvidence(17, commitProgressEvidence{
		Version: 1, JournalRevision: revision, Binding: binding, Receipt: receipt,
	})
}

// LandedProgress returns the canonical proof body for a finished landing.
func LandedProgress(ticket string) (kind string, body []byte, err error) {
	return encodeProgressEvidence(18, landingProgressEvidence{Version: 1, Ticket: ticket})
}

// CopyProgress returns the canonical proof body for the finished copy and stage.
func CopyProgress(witness string) (kind string, body []byte, err error) {
	return encodeProgressEvidence(10, copyProgressEvidence{Version: 1, Witness: witness})
}

func encodeProgressEvidence(number int, evidence any) (string, []byte, error) {
	kind := ProgressEvidenceKind(number)
	body, err := json.Marshal(evidence)
	if err != nil {
		return "", nil, errProgressEvidence
	}
	if _, ok := DecodeProgressEvidence(number, kind, body); !ok {
		return "", nil, errProgressEvidence
	}
	return kind, body, nil
}

func decodeProgressEvidenceBody(raw []byte, evidence any) bool {
	if json.Unmarshal(raw, evidence) != nil {
		return false
	}
	canonical, err := json.Marshal(evidence)
	return err == nil && bytes.Equal(canonical, raw)
}
