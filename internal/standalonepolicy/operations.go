package standalonepolicy

import "time"

const maximumWindow = 24 * time.Hour

// Instant distinguishes an available time sample from an unavailable one.
type Instant struct {
	At        time.Time
	Available bool
}

// Window carries the original bounds, the authentication mark and permanent closure.
type Window struct {
	Admission           time.Time
	AuthorizationExpiry time.Time
	Deadline            time.Time
	HighWater           time.Time
	Closed              bool
}

func deadline(admission, expiry time.Time) time.Time {
	horizon := admission.Add(maximumWindow)
	if expiry.Before(horizon) {
		return expiry
	}
	return horizon
}

// GrantKind identifies an inert grant role.
type GrantKind uint8

// Grant roles distinguish the initial pair and any preexisting curator.
const (
	OperatorGrant GrantKind = iota + 1
	AgentGrant
	CuratorGrant
)

// GrantStatus records the lifetime state of an individual grant.
type GrantStatus uint8

// Grant status values include absence, use and terminal revocation.
const (
	NoGrant GrantStatus = iota
	LiveGrant
	RevokedGrant
)

// Grant carries decision state for one role.
type Grant struct {
	Status   GrantStatus
	Deadline time.Time
}

// GrantUse carries the caller's independent verification of a bound grant.
type GrantUse struct {
	Kind     GrantKind
	Verified bool
}

// Bootstrap is an inert label for comparing adoption decisions.
type Bootstrap uint8

// Bootstrap values distinguish absence and different adoptions.
const (
	NoBootstrap Bootstrap = iota
	InitialBootstrap
	OtherBootstrap
)

// Counts includes the seed in account and target-realm dimensions.
type Counts struct {
	Operators     int64
	Realms        int64
	AccountAgents int64
	RealmAgents   int64
}

// State is caller-owned. Preserve its returned window even when a write is refused.
type State struct {
	Binding           Identity
	Admitted          bool
	Window            Window
	Operator          Grant
	Agent             Grant
	Curator           Grant
	Bootstrap         Bootstrap
	BootstrapConsumed bool
	Delivered         bool
	Seed              Counts
	Fact              FactRecord
}

func initialCounts() Counts {
	return Counts{Operators: 1, Realms: 1, AccountAgents: 1, RealmAgents: 1}
}

func checkScope(state State, scope Scope) Reason {
	if reason := ValidateReceipt(scope); reason != Allowed {
		return reason
	}
	if (state.Admitted || state.Binding != (Identity{})) && state.Binding != scope.Expected.Identity {
		return IdentityMismatch
	}
	if state.Admitted && state.Seed != initialCounts() {
		return IncompleteSeed
	}
	return Allowed
}

// Restore verifies the current binding and reconstitutes the original window using wall time.
func Restore(state State, scope Scope) (State, Reason) {
	if reason := checkScope(state, scope); reason != Allowed {
		return state, reason
	}
	if !state.Admitted {
		return state, Allowed
	}
	window := state.Window
	if !window.AuthorizationExpiry.After(window.Admission) ||
		!window.Deadline.Equal(deadline(window.Admission, window.AuthorizationExpiry)) ||
		window.HighWater.Before(window.Admission) {
		return state, InvalidExpiry
	}
	state.Window = Window{
		Admission: window.Admission.Round(0), AuthorizationExpiry: window.AuthorizationExpiry.Round(0),
		Deadline: window.Deadline.Round(0), HighWater: window.HighWater.Round(0), Closed: window.Closed,
	}
	return state, Allowed
}

// Admit grants the initial pair once, with the same bound for both roles.
func Admit(state State, scope Scope, sample, ownerExpiry Instant, seed Counts) (State, Reason) {
	if reason := checkScope(state, scope); reason != Allowed {
		return state, reason
	}
	if state.Admitted {
		return state, AlreadyAdmitted
	}
	if state.Operator.Status == LiveGrant || state.Agent.Status == LiveGrant || state.Curator.Status == LiveGrant {
		return state, LiveGrantExists
	}
	if seed != initialCounts() {
		return state, IncompleteSeed
	}
	if !sample.Available {
		return state, Unavailable
	}
	admission := sample.At.Round(0)
	if !ownerExpiry.Available || !ownerExpiry.At.After(admission) {
		return state, InvalidExpiry
	}
	expiry := ownerExpiry.At.Round(0)
	bound := deadline(admission, expiry)
	grant := Grant{Status: LiveGrant, Deadline: bound}
	state.Binding = scope.Expected.Identity
	state.Admitted = true
	state.Window = Window{Admission: admission, AuthorizationExpiry: expiry, Deadline: bound, HighWater: admission}
	state.Operator, state.Agent = grant, grant
	state.BootstrapConsumed = state.Bootstrap != NoBootstrap
	state.Seed = seed
	return state, Allowed
}

// AdoptBootstrap compares inert adoption labels and binds the first adoption.
func AdoptBootstrap(state State, scope Scope, adoption Bootstrap) (State, Reason) {
	if reason := checkScope(state, scope); reason != Allowed {
		return state, reason
	}
	if adoption != InitialBootstrap && adoption != OtherBootstrap {
		return state, Unsupported
	}
	if state.Bootstrap == adoption {
		return state, Allowed
	}
	if state.Admitted || state.Bootstrap != NoBootstrap {
		return state, Conflict
	}
	state.Binding = scope.Expected.Identity
	state.Bootstrap = adoption
	return state, Allowed
}

// Login refuses the bootstrap exchange for this profile.
func Login(state State, scope Scope) Reason {
	if reason := checkScope(state, scope); reason != Allowed {
		return reason
	}
	return Unsupported
}

// Mint refuses all later grant kinds.
func Mint(state State, scope Scope, _ GrantKind) Reason {
	if reason := checkScope(state, scope); reason != Allowed {
		return reason
	}
	return Unsupported
}

// Deliver allows the installer one delivery after independently confirmed completion.
func Deliver(state State, scope Scope, completed bool) (State, Reason) {
	if reason := checkScope(state, scope); reason != Allowed {
		return state, reason
	}
	if !state.Admitted || !completed || state.Delivered {
		return state, Unavailable
	}
	state.Delivered = true
	return state, Allowed
}

// Readback returns status alone.
func Readback(state State, scope Scope) Reason {
	if reason := checkScope(state, scope); reason != Allowed {
		return reason
	}
	if !state.Admitted {
		return Unavailable
	}
	return Allowed
}

// Revoke remains available independently of the authentication window.
func Revoke(state State, scope Scope, kind GrantKind, authorized bool) (State, Reason) {
	if reason := checkScope(state, scope); reason != Allowed {
		return state, reason
	}
	if !authorized {
		return state, Unauthorized
	}
	switch kind {
	case OperatorGrant:
		reason := revokeGrant(&state.Operator)
		return state, reason
	case AgentGrant:
		reason := revokeGrant(&state.Agent)
		return state, reason
	default:
		return state, Unsupported
	}
}

func revokeGrant(grant *Grant) Reason {
	switch grant.Status {
	case LiveGrant:
		grant.Status = RevokedGrant
		return Allowed
	case RevokedGrant:
		return Revoked
	default:
		return Unavailable
	}
}

func checkGrant(state State, use GrantUse) Reason {
	if !state.Admitted || !use.Verified {
		return Unauthorized
	}
	var grant Grant
	switch use.Kind {
	case OperatorGrant:
		grant = state.Operator
	case AgentGrant:
		grant = state.Agent
	default:
		return Unauthorized
	}
	if grant.Status == RevokedGrant {
		return Revoked
	}
	if grant.Status != LiveGrant || !grant.Deadline.Equal(state.Window.Deadline) {
		return Unauthorized
	}
	return Allowed
}

// Authenticate checks the receipt and grant before sampling the window. Any
// available sample reaching that stage can advance the high-water mark.
func Authenticate(state State, scope Scope, use GrantUse, sample Instant) (State, Reason) {
	return checkWindow(state, scope, use, sample, true)
}

// RecheckWrite checks the same fences without advancing the authentication mark.
// The caller must retain any returned closure independently of write success.
func RecheckWrite(state State, scope Scope, use GrantUse, sample Instant) (State, Reason) {
	return checkWindow(state, scope, use, sample, false)
}

func checkWindow(state State, scope Scope, use GrantUse, sample Instant, authenticate bool) (State, Reason) {
	if reason := checkScope(state, scope); reason != Allowed {
		return state, reason
	}
	if reason := checkGrant(state, use); reason != Allowed {
		return state, reason
	}
	if !sample.Available {
		return state, Unavailable
	}
	at := sample.At.Round(0)
	window := &state.Window
	regressed := at.Before(window.Admission) || at.Before(window.HighWater)
	if authenticate && at.After(window.HighWater) {
		window.HighWater = at
	}
	if regressed {
		window.Closed = true
		return state, Regression
	}
	if window.Closed {
		return state, Closed
	}
	if !at.Before(window.Deadline) {
		if !authenticate {
			window.Closed = true
		}
		return state, Expired
	}
	return state, Allowed
}

// Operation identifies the surface before any quota or provider work.
type Operation uint8

// Operation values enumerate local, disabled and unsupported surfaces.
const (
	NoOperation Operation = iota
	SetFact
	ReadFact
	AliasFact
	SupersedeFact
	DeleteFact
	RecreateFact
	TrimFacts
	CreateOperator
	CreateRealm
	CreateAgent
	Memory
	Vault
	Messaging
	Requests
	AgentEmailSend
	AgentEmailReceive
	Collaboration
	Transcript
	Capture
	Curation
	Avatar
	Preference
	Support
	Sync
	Billing
	Subscription
	ManagedSupport
	DirectoryForward
	Reporting
	PolicyUpload
	Jobs
)

// Dimension identifies an evaluated or blocking quota dimension.
type Dimension uint8

// Dimensions identify independent quota checks.
const (
	OperatorSeats Dimension = 1 << iota
	Realms
	AccountAgents
	RealmAgents
	StoredFacts
)

// Capacity gives the evaluated dimensions and the subset that blocks.
type Capacity struct {
	Probed  Dimension
	Blocked Dimension
}

func membershipCapacity(operation Operation, counts Counts) Capacity {
	switch operation {
	case CreateOperator:
		return Capacity{Probed: OperatorSeats, Blocked: full(counts.Operators, OperatorSeats)}
	case CreateRealm:
		return Capacity{Probed: Realms, Blocked: full(counts.Realms, Realms)}
	case CreateAgent:
		return Capacity{
			Probed:  AccountAgents | RealmAgents,
			Blocked: full(counts.AccountAgents, AccountAgents) | full(counts.RealmAgents, RealmAgents),
		}
	default:
		return Capacity{}
	}
}

func full(count int64, dimension Dimension) Dimension {
	if count >= 1 {
		return dimension
	}
	return 0
}

// FactAddress is an exact resolved subject and predicate.
type FactAddress struct {
	Subject   string
	Predicate string
}

func (address FactAddress) complete() bool {
	return address.Subject != "" && address.Predicate != ""
}

// FactInput describes an exact nonsensitive fact operation.
type FactInput struct {
	Address        FactAddress
	Resolved       bool
	Nonsensitive   bool
	Value          string
	IdempotencyKey string
}

// FactHead holds the selected address and value.
type FactHead struct {
	Address FactAddress
	Value   string
}

// FactRecord holds one head and the original assertion request.
type FactRecord struct {
	Present   bool
	Head      FactHead
	Assertion FactInput
}

// Usage contains counts from the caller's current observation.
type Usage struct {
	Memberships Counts
	Stored      int64
}

// Request provides all observations needed for an operation and its write recheck.
type Request struct {
	Operation   Operation
	Scope       Scope
	Grant       GrantUse
	ReadAt      Instant
	WriteScope  Scope
	WriteAt     Instant
	Usage       Usage
	TargetRealm string
	Fact        FactInput
}

// Decision records quota evaluation, any fact outcome and state to retain.
// HostedDispatch is empty for this profile.
type Decision struct {
	State               State
	Reason              Reason
	AuthenticatedWindow Window
	Capacity            Capacity
	Fact                FactRecord
	FactWritten         bool
	HostedDispatch      Operation
}

// Decide selects the operation before quota work and rechecks before a first fact write.
func Decide(state State, request Request) Decision {
	result := Decision{State: state}
	if reason := checkScope(state, request.Scope); reason != Allowed {
		result.Reason = reason
		return result
	}
	switch request.Operation {
	case Memory, Vault, Messaging, Requests, AgentEmailSend, AgentEmailReceive, Collaboration,
		Transcript, Capture, Curation, Avatar, Preference, Support, Sync:
		result.Reason = Disabled
		return result
	case SetFact, ReadFact, CreateOperator, CreateRealm, CreateAgent:
	default:
		result.Reason = Unsupported
		return result
	}

	result.State, result.Reason = Authenticate(state, request.Scope, request.Grant, request.ReadAt)
	result.AuthenticatedWindow = result.State.Window
	if result.Reason != Allowed {
		return result
	}
	switch request.Operation {
	case SetFact:
		return decideFactSet(result, request)
	case ReadFact:
		return decideFactRead(result, request)
	default:
		return decideMembership(result, request)
	}
}

func decideMembership(result Decision, request Request) Decision {
	if request.Grant.Kind != OperatorGrant {
		result.Reason = Unauthorized
		return result
	}
	if request.Operation == CreateOperator {
		result.Reason = Unsupported
		return result
	}
	counts := request.Usage.Memberships
	seed := result.State.Seed
	counts.Realms = max(counts.Realms, seed.Realms)
	counts.AccountAgents = max(counts.AccountAgents, seed.AccountAgents)
	if request.TargetRealm == result.State.Binding.Realm {
		counts.RealmAgents = max(counts.RealmAgents, seed.RealmAgents)
	}
	result.Capacity = membershipCapacity(request.Operation, counts)
	result.Reason = Quota
	return result
}

func decideFactRead(result Decision, request Request) Decision {
	if request.Grant.Kind != AgentGrant {
		result.Reason = Unauthorized
		return result
	}
	if !request.Fact.Resolved || !request.Fact.Address.complete() {
		result.Reason = InvalidFact
		return result
	}
	if !result.State.Fact.Present || result.State.Fact.Head.Address != request.Fact.Address {
		result.Reason = FactAbsent
		return result
	}
	result.Fact = result.State.Fact
	return result
}

func decideFactSet(result Decision, request Request) Decision {
	if request.Grant.Kind != AgentGrant {
		result.Reason = Unauthorized
		return result
	}
	input := request.Fact
	if !input.Resolved || !input.Nonsensitive || !input.Address.complete() || input.IdempotencyKey == "" {
		result.Reason = InvalidFact
		return result
	}
	existing := result.State.Fact
	if existing.Present {
		switch {
		case existing.Assertion == input:
			result.Fact = existing
			return result
		case existing.Assertion.IdempotencyKey == input.IdempotencyKey, existing.Head.Address == input.Address:
			result.Reason = Conflict
			return result
		}
	}
	result.Capacity.Probed = StoredFacts
	result.Capacity.Blocked = full(request.Usage.Stored, StoredFacts)
	if existing.Present {
		result.Capacity.Blocked = StoredFacts
	}
	if result.Capacity.Blocked != 0 {
		result.Reason = Quota
		return result
	}
	result.State, result.Reason = RecheckWrite(result.State, request.WriteScope, request.Grant, request.WriteAt)
	if result.Reason != Allowed {
		return result
	}
	result.Fact = FactRecord{
		Present: true, Head: FactHead{Address: input.Address, Value: input.Value}, Assertion: input,
	}
	result.State.Fact = result.Fact
	result.FactWritten = true
	return result
}

// SelfStatus is the effective feature projection and any local retention activity.
type SelfStatus struct {
	Facts             Reason
	Transcript        Reason
	Messaging         Reason
	AgentEmail        Reason
	RetentionEnforced bool
	PruningEligible   bool
}

// Self projects feature status after checking the current binding, grant and window.
func Self(state State, scope Scope, use GrantUse, sample Instant) (State, SelfStatus) {
	state, facts := Authenticate(state, scope, use, sample)
	if facts == Allowed && use.Kind != AgentGrant {
		facts = Unauthorized
	}
	return state, SelfStatus{Facts: facts, Transcript: Disabled, Messaging: Disabled, AgentEmail: Disabled}
}
