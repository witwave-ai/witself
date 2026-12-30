package update

import (
	"slices"
	"strings"
)

type (
	// StageLocation names the two locations a claim can own.
	StageLocation uint8
	// StageObject describes what a fresh observer can prove.
	StageObject uint8
	// StageForm identifies a member of W or an object outside W.
	StageForm uint8
	// StageStep is the one action allowed by a classification.
	StageStep uint8
)

// StageBuilder and StageIntroduced are the private and final locations.
const (
	StageBuilder StageLocation = iota + 1
	StageIntroduced
)

// StageClaim binds one location to the operation that allocated it.
type StageClaim struct {
	Installation, Operation string
	Maintenance             uint64
	Generation, Document    string
	Location                StageLocation
}

// StageTicket takes custody of claims for one physical object. Its digest
// commits to the observed names, kinds, sizes and modes.
type StageTicket struct {
	Claims                []StageClaim
	ID, Operation, Digest string
}

// SweepPlace is the ticket's own name, relative to journal/updates.
// Callers must validate the ticket before opening that name.
func (t StageTicket) SweepPlace() string {
	return t.Operation + "/sweep/" + t.ID
}

// Valid checks the full identity and the generation name derived from it.
func (c StageClaim) Valid() bool {
	name, stable := strings.CutPrefix(c.Generation, "stable-")
	sequence, suffix, split := strings.Cut(name, "-")
	return ValidOperationIdentifier(c.Installation, c.Maintenance) && ValidOperationIdentifier(c.Operation, c.Maintenance) &&
		(c.Location == StageBuilder || c.Location == StageIntroduced) && ValidDigest(c.Document) &&
		stable && split && len(sequence) > 0 && len(sequence) <= 20 && sequence[0] != '0' &&
		strings.Trim(sequence, "0123456789") == "" && suffix == c.Document[:16]
}

// Object distinguishes operation-private paths from installation-wide paths.
func (c StageClaim) Object() string {
	if c.Location == StageBuilder {
		return c.Operation + "/" + c.Generation
	}
	return c.Generation
}

// Valid checks the issuer, exact object and transferred claims.
func (t StageTicket) Valid() bool {
	if !ValidOperationIdentifier(t.ID, 2) || !ValidOperationIdentifier(t.Operation, 2) ||
		!ValidDigest(t.Digest) || len(t.Claims) == 0 || len(t.Claims) > 8 {
		return false
	}
	first := t.Claims[0]
	for i, c := range t.Claims {
		if !c.Valid() || c.Object() != first.Object() || c.Installation != first.Installation ||
			c.Document != first.Document || c.Operation == t.Operation || slices.Contains(t.Claims[:i], c) {
			return false
		}
	}
	return true
}

// StageMember is the set of surviving records for one object.
type StageMember struct {
	Claims                     []StageClaim
	Ticket                     *StageTicket
	Absent, Consumed, Retiring bool
	Temporary, Invalid         bool
}

// Stage observations distinguish durable absence from an unconfirmed unlink.
const (
	StageUnknown StageObject = iota
	StageAbsent
	StageAbsentSynced
	StageWhole
	StagePartial
	StageForeign
)

// StageObservation also accounts for journal retention and other claim dependencies.
type StageObservation struct {
	Kind             StageObject
	Digest           string
	Retained, Needed bool
	AtTicket         bool // A directory at the ticket's place and none at its old name.
	PayloadTemporary bool // A recognized pending name in payload.
}

// Stage forms match the staging recovery table.
const (
	StageUnexplained StageForm = iota
	StageWB
	StageWR
	StageWT
	StageWX
	StageWA
	StageWS
	StageWC
	StageWP
	StageOutside
)

// Stage steps are ordered here only for representation.
const (
	StageRefuse StageStep = iota
	StageKeep
	StageIssue
	StageDelete
	StageSync
	StageConsume
	StageRetire
	StageSweep
)

// ClassifyStageClaim only grants actions on a positively explained observation.
func ClassifyStageClaim(m StageMember, o StageObservation, abort bool) (form StageForm, step StageStep) {
	defer func() {
		if abort && step != StageRefuse {
			step = StageKeep
		}
	}()
	absent := o.Kind == StageAbsent || o.Kind == StageAbsentSynced
	if m.Invalid || o.Kind < StageAbsent || o.Kind > StagePartial || o.AtTicket && (m.Ticket == nil || absent) {
		return StageUnexplained, StageRefuse
	}
	if o.PayloadTemporary && !m.Temporary {
		return StageUnexplained, StageRefuse
	}
	if t := m.Ticket; t != nil {
		retiring := m.Consumed || m.Retiring
		if !t.Valid() || m.Temporary || o.Retained || o.Needed || (m.Absent || retiring) && !absent ||
			retiring && len(m.Claims) != 0 || !m.Absent && !m.Retiring && len(m.Claims) != len(t.Claims) {
			return StageUnexplained, StageRefuse
		}
		for i, c := range m.Claims {
			if !slices.Contains(t.Claims, c) || slices.Contains(m.Claims[:i], c) {
				return StageUnexplained, StageRefuse
			}
		}
		switch {
		case retiring:
			return StageWC, StageRetire
		case m.Absent || o.Kind == StageAbsentSynced:
			return StageWS, StageConsume
		case absent:
			return StageWA, StageSync
		case o.AtTicket:
			return StageWX, StageDelete
		case o.Digest == t.Digest:
			return StageWT, StageDelete
		}
		return StageUnexplained, StageRefuse
	}
	switch {
	case m.Absent || m.Consumed || m.Retiring || len(m.Claims) > 1,
		len(m.Claims) == 1 && (!m.Claims[0].Valid() || m.Temporary):
	case o.Retained || o.Needed || absent && len(m.Claims) == 0 && !o.PayloadTemporary:
		return StageOutside, StageKeep
	case o.PayloadTemporary:
		switch o.Kind {
		case StageAbsent:
			return StageWP, StageSync
		case StageAbsentSynced:
			return StageWP, StageKeep
		case StageWhole:
			return StageWP, StageDelete
		}
	case m.Temporary:
		return StageWP, StageSweep
	case len(m.Claims) == 0:
	case o.Kind == StageAbsent:
		return StageOutside, StageSync
	case o.Kind == StageAbsentSynced:
		return StageOutside, StageConsume
	case !ValidDigest(o.Digest):
	case m.Claims[0].Location == StageBuilder:
		return StageWB, StageIssue
	case o.Kind == StageWhole:
		return StageWR, StageIssue
	}
	return StageUnexplained, StageRefuse
}
