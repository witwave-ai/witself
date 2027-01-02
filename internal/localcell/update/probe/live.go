package probe

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const liveEvidenceLimit = 16 * 1024

// AddressFingerprint encodes the observed address for the proof line. Build
// the judge's plan with this function applied to the expected address.
func AddressFingerprint(address string) string {
	digest := sha256.Sum256([]byte(address))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func validProofFingerprint(value string) bool {
	digest, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(digest) == sha256.Size && base64.RawURLEncoding.EncodeToString(digest) == value
}

// LiveRole describes one admitted launch and the address its session must have.
// The program opens the session after the grant, so only its answer names the
// backend.
type LiveRole struct {
	Image, Instance, Attempt string
	Peer                     Peer
}

// LivePlan describes one health step. PostmasterStart is measured at candidate
// startup. The caller supplies receipt times and serializes judge calls.
type LivePlan struct {
	Installation, Operation        string
	Generation                     uint64
	Candidate                      Candidate
	Core, Sync                     int
	PostmasterStart                int64
	Server, Worker                 LiveRole
	DeliveryDeadline, HoldDeadline time.Time
	SampleLimit                    time.Duration
}

// LiveReason is a value-free disposition. Failures latch the first reason.
type LiveReason uint8

// LiveOK and the other reason codes describe the judgement or its evidence.
const (
	LiveOK LiveReason = iota
	LiveInvalidPlan
	LiveChallengeFailed
	LiveRepeatedChallenge
	LiveWrongRole
	LiveDuplicateAnswer
	LiveLateAnswer
	LiveWrongAnswer
	LiveMissingAnswer
	LiveHoldExpired
	LiveTimeOrder
	LiveMomentOrder
	LiveUnexpectedSample
	LiveDuplicateSample
	LiveLateSample
	LiveWrongSequence
	LiveWrongSession
	LiveLostSample
	LivePending
	LiveHistorical
	LiveInvalidEvidence
)

// LiveMoment identifies the round to which a sample applies.
type LiveMoment uint8

// BeforeIntent and BeforeCommit are the only permitted sampling moments.
const (
	BeforeIntent LiveMoment = iota + 1
	BeforeCommit
)

// LiveStatus reports liveness as of the last receipt in a completed round.
type LiveStatus struct {
	Moment LiveMoment
	AsOf   time.Time
	Held   bool
	Reason LiveReason
}

// LiveJudge owns one answer and one sample per role for each round. Copies
// refer to the same judgement.
type LiveJudge struct{ *liveJudgement }

type liveJudgement struct {
	want                                   [2]Answer
	answered, sampled                      [2]bool
	delivery, hold, last, until, sampledAt time.Time
	limit                                  time.Duration
	moment                                 LiveMoment
	random                                 io.Reader
	round                                  string
	reason                                 LiveReason
	switchClaimed                          bool
	record                                 liveRecord
}

// NewLiveJudge produces both bindings together. Challenges use unpadded
// base64url to carry arbitrary random bytes in the binding's string field.
func NewLiveJudge(plan LivePlan, random io.Reader) (*LiveJudge, LiveReason) {
	p := &liveJudgement{delivery: plan.DeliveryDeadline, hold: plan.HoldDeadline, limit: plan.SampleLimit, random: random}
	c := plan.Candidate
	p.record = liveRecord{Version: Version, Installation: plan.Installation, Operation: plan.Operation,
		Generation: plan.Generation, Candidate: c.Identity, Database: c.Database, Marker: c.Marker,
		DefaultAccount: c.DefaultAccount, Core: plan.Core, Sync: plan.Sync, PostmasterStart: plan.PostmasterStart}
	if random == nil || p.delivery.IsZero() || !p.delivery.Before(p.hold) ||
		p.limit <= 0 || p.limit > updateProbeTimeout || c.Role == "" {
		return nil, LiveInvalidPlan
	}
	var randomBytes [2 * sha256.Size]byte
	if _, err := io.ReadFull(random, randomBytes[:]); err != nil {
		return nil, LiveChallengeFailed
	}
	if bytes.Equal(randomBytes[:sha256.Size], randomBytes[sha256.Size:]) {
		return nil, LiveRepeatedChallenge
	}
	for i, role := range [...]LiveRole{plan.Server, plan.Worker} {
		if role.Peer.Network == "" || !validProofFingerprint(role.Peer.Address) {
			return nil, LiveInvalidPlan
		}
		name := [2]string{ServerRole, WorkerRole}[i]
		challenge := base64.RawURLEncoding.EncodeToString(randomBytes[i*sha256.Size : (i+1)*sha256.Size])
		// Hash the exact transmitted challenge text.
		digest := sha256.Sum256([]byte(challenge))
		process := Process{Role: name, Image: role.Image, Instance: role.Instance}
		p.want[i] = Answer{Version: Version, Process: process,
			Binding: Binding{Installation: plan.Installation, Operation: plan.Operation, Generation: plan.Generation,
				Attempt: role.Attempt, Challenge: challenge, Candidate: c, Process: process},
			Proof: Proof{Candidate: c.Identity, Marker: c.Marker, Peer: role.Peer, Database: c.Database,
				Role: c.Role, SessionRole: c.Role, ReadOnly: true,
				PostmasterStart: plan.PostmasterStart, Core: plan.Core, Sync: plan.Sync, DefaultAccount: c.DefaultAccount}}
		p.record.Roles[i] = liveRoleRecord{Role: name, Image: role.Image, Instance: role.Instance, Attempt: role.Attempt,
			ChallengeSHA256: base64.RawURLEncoding.EncodeToString(digest[:])}
	}
	// Every backend that an answer can name must leave a valid, bounded record.
	widest := p.record
	widest.Roles[0].BackendPID, widest.Roles[1].BackendPID = math.MaxInt32, math.MaxInt32-1
	raw := widest.canonical()
	if !widest.valid() || len(raw) > liveEvidenceLimit ||
		bytes.Contains(raw, []byte(p.want[0].Binding.Challenge)) || bytes.Contains(raw, []byte(p.want[1].Binding.Challenge)) {
		return nil, LiveInvalidPlan
	}
	return &LiveJudge{p}, LiveOK
}

func liveRoleIndex(role string) int {
	switch role {
	case ServerRole:
		return 0
	case WorkerRole:
		return 1
	default:
		return -1
	}
}

// Grant returns the binding and delivery deadline for an admitted role.
func (p *liveJudgement) Grant(role string) (Grant, bool) {
	if i := liveRoleIndex(role); i >= 0 {
		return Grant{Binding: p.want[i].Binding, Expires: p.delivery}, true
	}
	return Grant{}, false
}

func (p *liveJudgement) fail(reason LiveReason) LiveReason {
	if p.reason == LiveOK {
		p.reason = reason
	}
	return p.reason
}

func (p *liveJudgement) checkTime(now time.Time) LiveReason {
	if now.IsZero() || now.Before(p.last) {
		return p.fail(LiveTimeOrder)
	}
	p.last = now
	return p.reason
}

// AcceptAnswer consumes one authenticated channel's answer before delivery ends.
func (p *liveJudgement) AcceptAnswer(role string, answer Answer, now time.Time) LiveReason {
	if p.checkTime(now) != LiveOK {
		return p.reason
	}
	i := liveRoleIndex(role)
	switch {
	case i < 0 || answer.Process.Role != role || answer.Binding.Process.Role != role:
		return p.fail(LiveWrongRole)
	case p.answered[i]:
		return p.fail(LiveDuplicateAnswer)
	case !now.Before(p.delivery):
		return p.fail(LiveLateAnswer)
	}
	want, backend := p.want[i], answer.Proof.BackendPID
	want.Proof.BackendPID = backend
	if answer != want || !update.ValidProcessNumber(backend) || p.answered[1-i] && backend == p.want[1-i].Proof.BackendPID {
		return p.fail(LiveWrongAnswer)
	}
	p.want[i], p.record.Roles[i].BackendPID, p.answered[i] = want, backend, true
	return LiveOK
}

// Ask issues one RequestSample for delivery to both roles in the same round.
func (p *liveJudgement) Ask(moment LiveMoment, now time.Time) (HoldRequest, LiveReason) {
	if p.switchClaimed {
		return HoldRequest{}, p.fail(LiveMomentOrder)
	}
	return p.ask(moment, now, func(dst []byte) (int, error) { return io.ReadFull(p.random, dst) })
}

func (p *liveJudgement) ask(moment LiveMoment, now time.Time, draw func([]byte) (int, error)) (HoldRequest, LiveReason) {
	status := p.Status(now)
	if status.Reason != LivePending && status.Reason != LiveOK {
		return HoldRequest{}, status.Reason
	}
	if !p.bothAnswered() {
		return HoldRequest{}, p.fail(LiveMissingAnswer)
	}
	if moment > BeforeCommit || moment != p.moment+1 || p.moment != 0 && (!p.sampled[0] || !p.sampled[1]) {
		return HoldRequest{}, p.fail(LiveMomentOrder)
	}
	var randomBytes [sha256.Size]byte
	if n, err := draw(randomBytes[:]); err != nil || n != len(randomBytes) {
		return HoldRequest{}, p.fail(LiveChallengeFailed)
	}
	round := base64.RawURLEncoding.EncodeToString(randomBytes[:])
	if round == p.round || round == p.want[0].Binding.Challenge || round == p.want[1].Binding.Challenge {
		return HoldRequest{}, p.fail(LiveRepeatedChallenge)
	}
	p.round = round
	p.moment, p.until, p.sampled = moment, now.Add(p.limit), [2]bool{}
	return HoldRequest{Kind: RequestSample, Round: round}, LiveOK
}

// AcceptSample compares the next observation with the exact answer on the
// same channel. The round's upper bound is exclusive.
func (p *liveJudgement) AcceptSample(role string, sample Sample, now time.Time) LiveReason {
	if p.checkTime(now) != LiveOK {
		return p.reason
	}
	i := liveRoleIndex(role)
	switch {
	case i < 0 || sample.Binding.Process.Role != role:
		return p.fail(LiveWrongRole)
	case p.moment == 0:
		return p.fail(LiveUnexpectedSample)
	case p.sampled[i]:
		return p.fail(LiveDuplicateSample)
	case !now.Before(p.hold):
		return p.fail(LiveHoldExpired)
	case !now.Before(p.until):
		return p.fail(LiveLateSample)
	case sample.Sequence != uint64(p.moment):
		return p.fail(LiveWrongSequence)
	}
	answer := p.want[i]
	proof := answer.Proof
	want := Sample{Version: answer.Version, Binding: answer.Binding, Sequence: uint64(p.moment), Round: p.round,
		BackendPID: proof.BackendPID, PostmasterStart: proof.PostmasterStart, Marker: proof.Marker,
		Database: proof.Database, Role: proof.Role, SessionRole: proof.SessionRole, ReadOnly: proof.ReadOnly}
	if sample != want {
		return p.fail(LiveWrongSession)
	}
	p.sampled[i], p.sampledAt = true, now
	return LiveOK
}

// Lose records the loss of a channel or retained session even between rounds.
func (p *liveJudgement) Lose(now time.Time) LiveReason {
	p.checkTime(now)
	return p.fail(LiveLostSample)
}

func (p *liveJudgement) bothAnswered() bool { return p.answered[0] && p.answered[1] }

// Status observes current judgement and expires an unanswered question.
func (p *liveJudgement) Status(now time.Time) LiveStatus {
	p.checkTime(now)
	status := LiveStatus{Moment: p.moment}
	switch {
	case p.reason != LiveOK:
		status.Reason = p.reason
	case !p.bothAnswered() && !now.Before(p.delivery):
		status.Reason = p.fail(LiveMissingAnswer)
	case !now.Before(p.hold):
		status.Reason = p.fail(LiveHoldExpired)
	case p.moment == 0:
		status.Reason = LivePending
	case p.sampled[0] && p.sampled[1]:
		status.Held, status.AsOf = true, p.sampledAt
	case !now.Before(p.until):
		status.Reason = p.fail(LiveLostSample)
	default:
		status.Reason = LivePending
	}
	return status
}

// LiveEvidence is the opaque proof of two answers. Only the original judge's
// value can report later live samples. The zero value contains no evidence.
type LiveEvidence struct {
	record liveRecord
	judge  *liveJudgement
}

// Evidence returns the event 16 observation once both answers were accepted.
func (p *liveJudgement) Evidence() LiveEvidence {
	if !p.bothAnswered() {
		return LiveEvidence{}
	}
	return LiveEvidence{record: p.record, judge: p}
}

// Status reports liveness from the original channels at the named moment.
func (e LiveEvidence) Status(now time.Time) LiveStatus {
	if e.judge != nil {
		return e.judge.Status(now)
	}
	if e.record.Version == 0 {
		return LiveStatus{Reason: LiveInvalidEvidence}
	}
	return LiveStatus{Reason: LiveHistorical}
}

// Bytes returns a fresh copy of the canonical event 16 evidence text.
func (e LiveEvidence) Bytes() []byte {
	if e.record.Version == 0 {
		return nil
	}
	return e.record.canonical()
}

type liveRecord struct {
	Version         uint16            `json:"version"`
	Installation    string            `json:"installation"`
	Operation       string            `json:"operation"`
	Generation      uint64            `json:"generation"`
	Candidate       string            `json:"candidate"`
	Database        string            `json:"database"`
	Marker          Marker            `json:"marker"`
	DefaultAccount  string            `json:"default_account"`
	Core            int               `json:"core"`
	Sync            int               `json:"sync"`
	PostmasterStart int64             `json:"postmaster_start"`
	Roles           [2]liveRoleRecord `json:"roles"`
}

type liveRoleRecord struct {
	Role            string `json:"role"`
	Image           string `json:"image"`
	Instance        string `json:"instance"`
	Attempt         string `json:"attempt"`
	BackendPID      int64  `json:"backend_pid"`
	ChallengeSHA256 string `json:"challenge_sha256"`
}

func (r liveRecord) canonical() []byte {
	raw, _ := json.Marshal(r) // All members are scalars or fixed-size arrays of scalars.
	return append(raw, '\n')
}

func (r liveRecord) valid() bool {
	s, w := r.Roles[0], r.Roles[1]
	if r.Version != Version || !update.ValidOperationIdentifier(r.Operation, r.Generation) ||
		!r.Marker.valid() || r.Core <= 0 || r.Sync <= 0 ||
		r.PostmasterStart <= 0 || s.Instance == w.Instance || s.Attempt == w.Attempt ||
		s.BackendPID == w.BackendPID || s.ChallengeSHA256 == w.ChallengeSHA256 {
		return false
	}
	for _, member := range [...]string{r.Installation, r.Candidate, r.Database, r.DefaultAccount,
		s.Image, w.Image, s.Instance, w.Instance} {
		if !liveRecordMember(member) {
			return false
		}
	}
	for i, role := range r.Roles {
		if role.Role != [2]string{ServerRole, WorkerRole}[i] || !update.ValidProcessNumber(role.BackendPID) ||
			!update.ValidAttemptIdentifier(role.Attempt) || !validProofFingerprint(role.ChallengeSHA256) {
			return false
		}
	}
	return true
}

func liveRecordMember(member string) bool {
	for _, ch := range member {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '-' || ch == '_' || ch == '.' || ch == ':':
		default:
			return false
		}
	}
	return member != ""
}

// ReadLiveEvidence accepts only canonical versioned event 16 text. The result
// records that the proof held once, with no reference to a live judgement.
func ReadLiveEvidence(raw []byte) (LiveEvidence, LiveReason) {
	var record liveRecord
	if len(raw) > liveEvidenceLimit || json.Unmarshal(raw, &record) != nil ||
		!record.valid() || !bytes.Equal(raw, record.canonical()) {
		return LiveEvidence{}, LiveInvalidEvidence
	}
	return LiveEvidence{record: record}, LiveOK
}
