package update

import (
	"bytes"
	"encoding/json"
	"path"
	"strings"
	"unicode/utf8"
)

// DataMove names the two ends of a move in their fixed root and operation roles.
type DataMove struct{ From, To string }

// ManifestTuple contains the four measured values for eventual publication.
type ManifestTuple struct {
	PostgreSQLVersion         string `json:"postgresql_version"`
	ServerVersion             string `json:"server_version"`
	WorkerVersion             string `json:"worker_version"`
	LastVerifiedSchemaVersion int    `json:"last_verified_schema_version"`
}

// MoveSourceExact and MoveSourceDiffers describe the retained tree at issuance.
const (
	MoveSourceExact   = "exact"
	MoveSourceDiffers = "differs"
)

// MoveTicket binds the retained source and selected inventory to one operation.
type MoveTicket struct {
	Version, Generation                        int
	InstallationID, OperationID, Root, Lineage string
	OldMove, NewMove                           DataMove
	OldData, NewData, OldControl, OldState     string
	OldInventory                               string `json:",omitempty"`
	NewInventory                               string
	Witness                                    string
	Final                                      struct {
		Attempt string
		Digest  string
	}
	Target ManifestTuple
}

// Valid checks the ticket's format and requires distinguishable databases.
func (t MoveTicket) Valid() bool {
	if t.Version != 1 || !path.IsAbs(t.Root) || t.Root == "/" ||
		path.Clean(t.Root) != t.Root || strings.ContainsRune(t.Root, 0) || !utf8.ValidString(t.Root) ||
		t.OldMove != (DataMove{"pg", "source/pg"}) || t.NewMove != (DataMove{"copy/pg", "pg"}) ||
		t.OldData == t.NewData || !ValidDigest(t.OldControl) ||
		t.OldState == MoveSourceExact && (!ValidDigest(t.OldInventory) || t.OldInventory == t.NewInventory) ||
		t.OldState != MoveSourceExact && (t.OldState != MoveSourceDiffers || t.OldInventory != "") ||
		!ValidDigest(t.NewInventory) || !ValidDigest(t.Witness) ||
		!ValidAttemptIdentifier(t.Final.Attempt) || !ValidDigest(t.Final.Digest) || t.Target.LastVerifiedSchemaVersion < 0 {
		return false
	}
	for _, id := range [...]string{t.InstallationID, t.OperationID, t.Lineage, t.OldData, t.NewData} {
		if !ValidOperationIdentifier(id, uint64(t.Generation)) {
			return false
		}
	}
	for _, line := range [...]string{t.Target.PostgreSQLVersion, t.Target.ServerVersion, t.Target.WorkerVersion} {
		if line == "" || len(line) > 1024 || line != strings.TrimSpace(line) ||
			strings.ContainsAny(line, "\x00\r\n") || !utf8.ValidString(line) {
			return false
		}
	}
	return true
}

// Canonical returns a fresh copy of the ticket's immutable on-disk image.
func (t MoveTicket) Canonical() ([]byte, error) {
	if !t.Valid() {
		return nil, ErrMoveTicket
	}
	return json.Marshal(t)
}

// ReadMoveTicket accepts only the single canonical image of a valid ticket.
func ReadMoveTicket(data []byte) (MoveTicket, error) {
	var t MoveTicket
	decodeErr := json.Unmarshal(data, &t)
	canonical, err := t.Canonical()
	if decodeErr != nil || err != nil || !bytes.Equal(data, canonical) {
		return MoveTicket{}, ErrMoveTicket
	}
	return t, nil
}

// LandingPlace classifies a named directory by its witnessed inventory.
type LandingPlace uint8

// An unreadable name cannot establish either presence or absence.
const (
	LandUnreadable LandingPlace = iota
	LandAbsent
	LandOld
	LandNew
	LandOther
)

// LandingSync records which parent syncs have been proved in this run.
type LandingSync uint8

// Each bit identifies a parent whose current names were synced.
const (
	LandRootSynced LandingSync = 1 << iota
	LandSourceSynced
	LandCopySynced
)

// LandingObservation includes only parent syncs proven since the last change
// to each parent in this run.
type LandingObservation struct {
	Root, Source, Copy LandingPlace
	Synced             LandingSync
}

// LandingStep is the next action or final disposition of a landing.
type LandingStep uint8

// Landed recognizes the terminal placement with both sync proofs.
const (
	LandRefuse LandingStep = iota
	LandMoveFirst
	LandSyncFirst
	LandMoveSecond
	LandSyncSecond
	Landed
)

// LandingRefusal is a value-free reason landing cannot proceed.
type LandingRefusal string

// Refusals distinguish missing knowledge from contradictory observations.
const (
	ErrMoveTicket         LandingRefusal = "update_move_ticket"
	ErrLandingUnreadable  LandingRefusal = "update_landing_unreadable"
	ErrLandingArrangement LandingRefusal = "update_landing_arrangement"
	ErrLandingSyncProof   LandingRefusal = "update_landing_sync_proof"
)

func (r LandingRefusal) Error() string { return string(r) }

// DecideLanding selects the next effect or recognizes a durable landing.
func DecideLanding(t MoveTicket, o LandingObservation) (LandingStep, error) {
	places := [...]LandingPlace{o.Root, o.Source, o.Copy}
	switch {
	case !t.Valid():
		return LandRefuse, ErrMoveTicket
	case o.Synced & ^(LandRootSynced|LandSourceSynced|LandCopySynced) != 0:
		return LandRefuse, ErrLandingSyncProof
	case min(o.Root, o.Source, o.Copy) == LandUnreadable || max(o.Root, o.Source, o.Copy) > LandOther:
		return LandRefuse, ErrLandingUnreadable
	case places == [...]LandingPlace{LandOld, LandAbsent, LandNew}:
		return LandMoveFirst, nil
	case places == [...]LandingPlace{LandAbsent, LandOld, LandNew}:
		if o.Synced&(LandRootSynced|LandSourceSynced) == LandRootSynced|LandSourceSynced {
			return LandMoveSecond, nil
		}
		return LandSyncFirst, nil
	case places == [...]LandingPlace{LandNew, LandOld, LandAbsent}:
		if o.Synced&(LandRootSynced|LandCopySynced) == LandRootSynced|LandCopySynced {
			return Landed, nil
		}
		return LandSyncSecond, nil
	default:
		return LandRefuse, ErrLandingArrangement
	}
}
