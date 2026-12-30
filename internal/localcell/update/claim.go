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
	TicketDurable              bool // The current holder synced and reread the ticket.
	Absent, Consumed, Retiring bool
	Temporary, Invalid         bool
}

// Stage objects describe a name independently of its parent's sync.
const (
	StageUnknown StageObject = iota
	StageAbsent
	StageWhole
	StagePartial
	StageUnsealed // A complete tree introduced at its final name in mode 0700.
	StageForeign
)

// StageObservation names one object and, when issued, its ticket. Kind and
// TicketKind describe the two places. Digest describes the measured tree.
type StageObservation struct {
	Kind, TicketKind              StageObject
	Object, StageTicketID, Digest string
	Actor                         string // The operation whose abort is being settled.
	OriginalSynced, TicketSynced  bool
	Retained, Needed              bool
	PayloadTemporary              bool // A recognized pending name in payload.
}

// StageAbsence reports durable absence at both places for the named object.
func (o StageObservation) StageAbsence(object, ticket string) bool {
	return o.Object == object && o.StageTicketID == ticket && o.Kind == StageAbsent && o.TicketKind == StageAbsent &&
		o.OriginalSynced && o.TicketSynced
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
	StageSettle
	StageMove
)

// ClassifyStageClaim only grants actions on a positively explained observation.
func ClassifyStageClaim(m StageMember, o StageObservation, abort bool) (form StageForm, step StageStep) {
	defer func() {
		ownEmpty := step == StageConsume && m.Ticket == nil && len(m.Claims) == 1 &&
			m.Claims[0].Location == StageIntroduced && m.Claims[0].Operation == o.Actor
		if abort && step != StageRefuse && !ownEmpty {
			step = StageKeep
		}
	}()
	if m.Invalid || o.Kind < StageAbsent || o.Kind > StageUnsealed || o.PayloadTemporary && !m.Temporary {
		return StageUnexplained, StageRefuse
	}
	if t := m.Ticket; t != nil {
		absent := o.Kind == StageAbsent && o.TicketKind == StageAbsent
		retiring := m.Consumed || m.Retiring
		if !t.Valid() || o.StageTicketID != t.ID || o.Object != t.Claims[0].Object() ||
			o.TicketKind < StageAbsent || o.TicketKind > StagePartial || m.Temporary || o.Retained || o.Needed ||
			(m.Absent || retiring) && !absent || retiring && len(m.Claims) != 0 ||
			!m.Absent && !m.Retiring && len(m.Claims) != len(t.Claims) {
			return StageUnexplained, StageRefuse
		}
		for i, c := range m.Claims {
			if !slices.Contains(t.Claims, c) || slices.Contains(m.Claims[:i], c) {
				return StageUnexplained, StageRefuse
			}
		}
		synced := o.OriginalSynced && o.TicketSynced
		durableAbsence := o.StageAbsence(t.Claims[0].Object(), t.ID)
		movable := o.Kind == StageWhole || o.Kind == StagePartial && t.Claims[0].Location == StageBuilder ||
			o.Kind == StageUnsealed && t.Claims[0].Location == StageIntroduced
		switch {
		case durableAbsence && retiring:
			form, step = StageWC, StageRetire
		case durableAbsence:
			form, step = StageWS, StageConsume
		case absent:
			form, step = StageWA, StageSync
		case o.Kind == StageAbsent && synced:
			form, step = StageWX, StageDelete
		case o.Kind == StageAbsent:
			form, step = StageWX, StageSync
		case movable && o.TicketKind == StageAbsent && o.Digest == t.Digest:
			form, step = StageWT, StageMove
		default:
			return StageUnexplained, StageRefuse
		}
		if !m.TicketDurable {
			return form, StageSettle
		}
		return form, step
	}
	absent := o.Kind == StageAbsent
	switch {
	case m.Absent || m.Consumed || m.Retiring || m.TicketDurable || o.StageTicketID != "" || len(m.Claims) > 1,
		len(m.Claims) == 1 && (!m.Claims[0].Valid() || m.Temporary || o.Object != m.Claims[0].Object() || o.TicketKind != StageAbsent):
	case o.Retained || o.Needed || absent && len(m.Claims) == 0 && !o.PayloadTemporary:
		return StageOutside, StageKeep
	case o.PayloadTemporary:
		switch {
		case absent && o.OriginalSynced:
			return StageWP, StageKeep
		case absent:
			return StageWP, StageSync
		case o.Kind == StageWhole:
			return StageWP, StageDelete
		}
	case m.Temporary:
		return StageWP, StageSweep
	case len(m.Claims) == 0:
	case o.StageAbsence(m.Claims[0].Object(), ""):
		return StageOutside, StageConsume
	case absent:
		return StageOutside, StageSync
	case !ValidDigest(o.Digest):
	case m.Claims[0].Location == StageBuilder && (o.Kind == StageWhole || o.Kind == StagePartial):
		return StageWB, StageIssue
	case m.Claims[0].Location == StageIntroduced && (o.Kind == StageWhole || o.Kind == StageUnsealed):
		return StageWR, StageIssue
	}
	return StageUnexplained, StageRefuse
}
