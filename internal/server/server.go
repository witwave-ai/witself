// Package server runs the witself-server backend listeners, including the API,
// Kubernetes-compatible health probes, and privacy-bounded Prometheus metrics.
package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/witwave-ai/witself/internal/envconfig"
	"github.com/witwave-ai/witself/internal/listenerdiagnostic"
	"github.com/witwave-ai/witself/internal/placement"
	"github.com/witwave-ai/witself/internal/plans"
	"github.com/witwave-ai/witself/internal/store"
	"github.com/witwave-ai/witself/internal/version"
)

// Config holds the listen addresses for the three witself-server listeners.
type Config struct {
	// LocalRuntimeReady is the optional local child's post-initialization phase
	// fence. Hosted callers leave it nil. It observes Run's cancellation context.
	LocalRuntimeReady func(context.Context) error
	// LocalRuntime selects the standalone local runtime configuration.
	LocalRuntime bool
	// SpoolDir is the private local archive directory; empty preserves hosted temp behavior.
	SpoolDir string
	// SpoolRoot pins the validated local directory until the server stops.
	SpoolRoot *os.Root
	// AppliedSchemaVersion reads the connected database's applied migration version.
	AppliedSchemaVersion func(context.Context) (int, error)

	AccountRequestBudget    AccountRequestBudgetConfig
	accountRequestBudgetNow func() time.Time

	// BeginAccountImport acquires exclusive cross-replica import ownership.
	BeginAccountImport func(context.Context, string, string) (AccountImportLease, error)
	// AccountImportStatus reads durable receipts and advisory lock state only.
	AccountImportStatus func(context.Context, string, string) (ImportSummary, AccountImportState, error)
	// AccountImportJobTimeout bounds download and import; zero defaults to 3h.
	AccountImportJobTimeout time.Duration
	// AccountImportJobConcurrency bounds per-replica jobs; zero defaults to one.
	AccountImportJobConcurrency int
	// ReportAccountImportJob emits value-free start and completion diagnostics.
	ReportAccountImportJob func(accountID, evacuationID, outcome string, duration time.Duration)
	accountImportJobs      *accountImportJobs

	// BeginBackupValidation pins one database session holding the account's
	// backup-validation advisory lock for the job and its retained result.
	BeginBackupValidation func(ctx context.Context, accountID, backupID string) (BackupValidationLease, error)
	// BackupValidationInProgress reports whether any session holds the account's
	// backup-validation lock (pg_locks); it never takes the lock.
	BackupValidationInProgress func(ctx context.Context, accountID string) (bool, error)
	// ReportBackupValidationJob emits value-free start (outcome "") and finish diagnostics.
	ReportBackupValidationJob func(accountID, validationID, outcome string, download, total time.Duration)
	// BackupValidationJobTimeout bounds download plus validation; zero defaults to 60m.
	BackupValidationJobTimeout time.Duration
	// BackupValidationResultRetention bounds how long a finished result and its
	// session are kept for status reads; zero defaults to 30m.
	BackupValidationResultRetention time.Duration
	// BackupValidationJobConcurrency bounds running validations per replica and,
	// separately, retained results per replica; zero defaults to one.
	BackupValidationJobConcurrency int
	backupValidationJobs           *backupValidationJobs

	CellName    string // startup cell identity used by backup and export handlers
	APIAddr     string // public /v1 API
	HealthAddr  string // Kubernetes liveness/readiness/startup probes
	MetricsAddr string // Prometheus metrics

	metrics *runtimeMetrics // installed by instrumentConfig for handler-level observations

	// ReadAgentEmailCellStorageMetrics supplies one value-free schema-91
	// cell-storage snapshot per Prometheus scrape. It is never called by API or
	// health traffic; nil omits this database-backed metric family.
	ReadAgentEmailCellStorageMetrics func(context.Context) (AgentEmailCellStorageMetrics, error)
	// ReadSupportSLOMetrics supplies the value-free support first-response
	// posture for /metrics; nil skips the gauges entirely.
	ReadSupportSLOMetrics func(context.Context) (SupportSLOMetrics, error)
	// ReadSealedPlanePostureMetrics supplies cell-wide, value-free sealed-plane
	// posture for /metrics; nil omits the gauges.
	ReadSealedPlanePostureMetrics func(context.Context) (SealedPlanePostureMetrics, error)
	// Curation counters are process-local; the queue reader observes the cell.
	ReadMemoryCurationCounters     func() MemoryCurationCounters
	ReadMemoryCurationQueueMetrics func(context.Context) (MemoryCurationQueueMetrics, error)
	// These readers expose value-free cell aggregates through independent 2 s
	// sequential reads on /metrics. Nil readers omit their metric families.
	ReadIdentityCapacityMetrics  func(context.Context) (IdentityCapacityMetrics, error)
	ReadAuditAppendMetrics       func(context.Context) (AuditAppendMetrics, error)
	ReadActivityMeteringFailures func() uint64

	// Ready, when set, gates /readyz: it returns 200 only when Ready returns
	// nil, else 503. nil means always-ready. Liveness/startup never gate on it.
	Ready func(context.Context) error
	// SyncSchemaReady installs /sync-readyz only for a selected local runtime.
	// It never changes the existing /readyz dependency or response.
	SyncSchemaReady func(context.Context) error

	// AccountID, when set, is surfaced as the account block in /v1/capabilities
	// (the seeded default account on single-account backends).
	AccountID string

	// Login, when set, enables POST /v1/auth/bootstrap to exchange a bootstrap
	// token for an operator token.
	Login LoginFunc

	// Authenticate, when set, enables bearer-token auth (e.g. GET /v1/whoami):
	// it resolves an operator token to its principal.
	Authenticate AuthFunc
	// GetOperatorAccountRole enriches authenticated /v1/whoami responses with
	// the caller's account role. It is never used to authenticate a token; the
	// returned role lets a remote control plane enforce account-level scopes
	// without treating mere account membership as billing authority.
	GetOperatorAccountRole func(ctx context.Context, accountID, operatorID string) (string, error)

	// AuthenticatePrincipal accepts either an operator or agent token for
	// domain surfaces that intentionally support both. Transcript writes still
	// require an agent principal; operators receive read-only account-wide
	// visibility. Keeping this separate from Authenticate prevents agent tokens
	// from widening any existing operator-only route.
	AuthenticatePrincipal PrincipalAuthFunc

	// CreateRealm / ListRealms, when set (with Authenticate), enable the
	// operator-authenticated /v1/realms endpoints, scoped to the caller's account.
	CreateRealm func(ctx context.Context, accountID, name string) (Realm, error)
	ListRealms  func(ctx context.Context, accountID string) ([]Realm, error)
	DeleteRealm func(ctx context.Context, accountID, realmID string) error

	// CreateAgent / ListAgents, when set, enable POST/GET /v1/realms/{realm}/agents.
	CreateAgent func(ctx context.Context, accountID, realmID string, in CreateAgentRequest) (Agent, error)
	ListAgents  func(ctx context.Context, accountID, realmID string) ([]Agent, error)
	DeleteAgent func(ctx context.Context, accountID, realmID, agentID string) error

	// CreateAgentToken, when set, enables POST /v1/agents/{agent}/tokens to mint a
	// durable agent token (returned once, with the agent's name for client-side
	// file naming).
	CreateAgentToken func(ctx context.Context, accountID, actorOperatorID, agentID string) (token, tokenID, agentName string, err error)

	// CreateCuratorToken, when set, enables an operator to mint a short-lived,
	// server-restricted agent credential for a client-side memory curator. The
	// access profile is immutable for the life of the token.
	CreateCuratorToken func(ctx context.Context, accountID, actorOperatorID, agentID, accessProfile, displayName string, ttl time.Duration) (token, tokenID, agentName string, expiresAt time.Time, err error)

	// CreateOperatorToken, when set, enables POST /v1/operators/self/tokens to mint
	// an additional operator token for the authenticated operator (returned once).
	CreateOperatorToken func(ctx context.Context, accountID, operatorID, displayName string, ttl *time.Duration) (token string, tokenID string, expiresAt *time.Time, err error)

	// Operator lifecycle endpoints manage named operator principals.
	ListOperators  func(ctx context.Context, accountID string) ([]Operator, error)
	CreateOperator func(ctx context.Context, accountID, actorOperatorID, displayName, tokenDisplayName string, ttl *time.Duration) (Operator, string, *time.Time, error)
	DeleteOperator func(ctx context.Context, accountID, actorOperatorID, targetOperatorID string) error

	// RevokeToken, when set, enables POST /v1/tokens/{token}:revoke.
	RevokeToken func(ctx context.Context, accountID, actorOperatorID, tokenID string) error

	// CloseAccount, when set, enables POST /v1/account:close — the permanent,
	// owner-only tombstone of the authenticated operator's account.
	// ownerBearer is forwarded only to the configured billing coordinator before
	// closing; it must never be logged or retained.
	CloseAccount func(ctx context.Context, accountID, operatorID, reason, ownerBearer string) error
	// CheckAccountClose exposes an owner-only, status-independent eligibility
	// read for the control plane's billing-close authorization.
	CheckAccountClose func(ctx context.Context, accountID, operatorID string) error

	// GetAccount, when set, enables GET /v1/account — the authenticated
	// operator's account lifecycle record. Reachable at any status: a pending
	// account checks here whether its activation gates have passed.
	GetAccount func(ctx context.Context, accountID string) (AccountRecord, error)

	// RenameAccount, when set, enables POST /v1/account:rename — the
	// owner-only change of the account's server-side display name.
	RenameAccount func(ctx context.Context, accountID, operatorID, displayName string) error

	// Placement policy is the account owner's preference/pinning source of
	// truth for future cell placement. This only stores policy; movement is
	// still driven by the control plane.
	GetPlacementPolicy func(ctx context.Context, accountID, operatorID string) (placement.Policy, error)
	SetPlacementPolicy func(ctx context.Context, accountID, operatorID string, policy placement.Policy) (placement.Policy, error)

	// ProvisionToken + ProvisionAccountExact enable the rollout-safe
	// POST /v1/accounts:provision-exact control-plane -> cell trust link. The
	// distinct route is intentional: an old replica knows only /v1/accounts
	// and returns 404 before mutation instead of ignoring a new provision_id.
	// Self-hosted cells mount neither route. The consent versions are the
	// optional dark ToS/privacy capture: both-or-neither, bound into the
	// durable provision fingerprint when present, byte-identical behavior
	// when absent.
	ProvisionToken        string
	ProvisionAccountExact func(
		ctx context.Context,
		provisionID, email, displayName string,
		consentTermsVersion, consentPrivacyVersion string,
	) (ProvisionedAccount, error)
	// ProvisionAccount is the legacy non-idempotent callback retained only to
	// represent mixed-version routing and old deployments. New server wiring
	// must leave it nil.
	ProvisionAccount func(
		ctx context.Context,
		email, displayName string,
	) (ProvisionedAccount, error)

	// ReapAccount, when set (with the provisioning pair), enables POST
	// /v1/accounts/{id}:reap — the control plane's expiry sweep closing an
	// account that never activated. Same trust link and same cloud-only gating
	// as provisioning; the only-if-pending guard lives in the implementation,
	// which returns ErrConflict for an activated account.
	ReapAccount func(ctx context.Context, accountID string) (reaped bool, err error)

	// ActivateAccount, when set (with the provisioning pair), enables POST
	// /v1/accounts/{id}:activate — the control plane flipping a pending
	// account to active after its verification gate passes. The mirror of
	// ReapAccount: only-if-pending, idempotent when already active
	// (activated=false), ErrConflict when the account is closed or otherwise
	// ineligible.
	ActivateAccount func(ctx context.Context, accountID string) (activated bool, err error)

	// AccountContact, when set (with the provisioning pair), enables POST
	// /v1/accounts/{id}:contact — the control plane reading an account's
	// contact email when no operator token exists (the recovery request).
	// Read-only, machine-authorized.
	AccountContact func(ctx context.Context, accountID string) (AccountRecord, error)

	// GetPlacementPolicySystem, when set (with the provisioning pair), enables
	// GET /v1/accounts/{id}/placement-policy — the control plane reading the
	// account-owned placement policy during evacuation, without an owner token.
	GetPlacementPolicySystem func(ctx context.Context, accountID string) (placement.Policy, error)
	// PATCH /v1/accounts/{id}/placement-policy — the control plane restoring an
	// operator-rescued policy after importing an archived account. Unlike the
	// owner route, this is allowed while the account is evacuation-suspended.
	SetPlacementPolicySystem func(ctx context.Context, accountID, evacuationID string, policy placement.Policy) (placement.Policy, error)

	// RecoverAccount, when set (with the provisioning pair), enables POST
	// /v1/accounts/{id}:recover — after the control plane verifies inbox
	// control, the cell rotates the root operator's credentials: all live
	// root tokens die and a fresh one-shot bootstrap token is returned.
	// Only-if-active; ErrConflict otherwise.
	RecoverAccount func(ctx context.Context, accountID string) (ProvisionedAccount, error)

	// UpdateAccountEmail, when set (with the provisioning pair), enables POST
	// /v1/accounts/{id}:update-email — the control plane committing an email
	// change after proving the new inbox can receive. The acting operator id
	// travels in the body; the store enforces owner-only and active-only.
	// ErrNotAccountOwner -> 403, ErrConflict -> 409. Also serves the undo
	// variant ({undo:true, expected_current, new_email}) — the control plane
	// applies it after the 48-hour undo link is clicked.
	UpdateAccountEmail func(ctx context.Context, accountID, operatorID, expectedCurrent, newEmail string) error
	UndoAccountEmail   func(ctx context.Context, accountID, expectedCurrent, newEmail string) error

	// SuspendAccountOwner, when set, enables POST /v1/account:suspend — the
	// owner freezing every write on the account (reads and status still
	// work). ErrConflict when the account is not active.
	SuspendAccountOwner func(ctx context.Context, accountID, operatorID, reason string) error

	// SuspendAccountSystem, when set (with the provisioning pair), enables
	// POST /v1/accounts/{id}:suspend — machine-initiated suspension with a
	// category. This is the legacy compatibility route and does not install an
	// exact move epoch. New evacuation orchestration must use the distinct
	// :begin-evacuation route so an old replica returns 404 without mutating.
	SuspendAccountSystem func(ctx context.Context, accountID, category, reason string) error
	// BeginAccountEvacuation installs one exact source-side move epoch.
	BeginAccountEvacuation func(ctx context.Context, accountID, category, reason, evacuationID string) (AccountEvacuationRecord, error)
	// AbortAccountEvacuation removes an exact source-side move fence only
	// before a verified archive becomes authoritative.
	AbortAccountEvacuation func(ctx context.Context, accountID, evacuationID string) (AccountEvacuationRecord, error)
	// FinalizeAccountEvacuation removes one exact source copy only after the
	// control plane has durably routed the account to its restored target.
	// Its cell-local receipt makes a lost response retryable without exposing
	// a later incarnation of the same account id to deletion.
	FinalizeAccountEvacuation func(ctx context.Context, accountID, evacuationID string) (AccountEvacuationFinalizationRecord, error)

	// StreamAccountExport, when set (with the provisioning pair), enables
	// POST /v1/accounts/{id}:export-evacuation — streaming the account's complete
	// logical archive. Refuses unless the account is suspended or closed
	// (ErrConflict): the write freeze is what makes the snapshot consistent.
	// Errors after the first byte can only be signaled in-stream; the
	// archive's trailing checksums entry is the truncation detector.
	StreamAccountExport func(ctx context.Context, accountID, evacuationID string, w io.Writer, flush func() error) error
	// ReportAccountExportFailure observes an unexpected stream failure after
	// the export response has switched to archive delivery. The handler cannot
	// safely append a JSON error at that point, so this callback is the
	// server-side diagnostic boundary. Implementations must not write to w or
	// include archive content; accountID and the exact export error are the
	// complete input.
	ReportAccountExportFailure func(ctx context.Context, accountID string, err error)
	// ExportWriteStallTimeout is a test override; zero uses 150 seconds.
	ExportWriteStallTimeout time.Duration
	// ReportAccountBackupValidationFailure observes a rollback-only validation
	// that could not acknowledge: a failed archive download or a classified
	// import error. The handler answers the control plane with a value-free
	// error either way; this hook is the only place the cause is logged.
	ReportAccountBackupValidationFailure func(ctx context.Context, accountID string, err error)

	// ReportAccountImportFailure observes import and archive download failures.
	ReportAccountImportFailure func(ctx context.Context, accountID string, err error)

	// BackupToken is a dedicated control-plane -> cell credential for the
	// backup protocol. It is intentionally distinct from ProvisionToken so
	// routine snapshots and validation cannot exercise lifecycle authority.
	BackupToken string

	// StreamAccountBackup enables the backup-token-authorized
	// POST /v1/accounts/{id}:export-backup path. It streams a read-only
	// point-in-time archive and never changes account lifecycle or placement.
	// The callback flushes compressed chunks through the supplied transport hook.
	// cellName is the control plane's registered source name, or the configured
	// cell name when an older control plane omits AccountBackupCellHeader.
	StreamAccountBackup func(
		ctx context.Context,
		accountID, backupID, cellName string,
		w io.Writer,
		flush func() error,
	) error

	// StreamAccountSelf enables the customer-facing GET /v1/export route.
	// The route is authorized with the cell's account-scoped operator token,
	// not a realm-scoped agent token, and exports the authenticated account.
	// Implementations stream a read-only point-in-time archive without changing
	// account lifecycle or placement.
	StreamAccountSelf func(ctx context.Context, accountID string, w io.Writer) error

	// BackupValidationEnabled is an explicit safety gate for the
	// POST /v1/accounts/{id}:validate-backup route. Validation exercises a
	// complete semantic import in a transaction that is deliberately rolled
	// back; it never exposes a routine committed restore API.
	// ValidateAccountBackup must additionally be set for the route to exist.
	BackupValidationEnabled bool
	// BackupValidationArchiveOrigin is the exact HTTPS origin allowed for both
	// backup validation and evacuation import pulls.
	BackupValidationArchiveOrigin string
	ValidateAccountBackup         func(
		ctx context.Context,
		accountID, backupID string,
		body io.Reader,
	) (ImportSummary, error)

	// ResumeAccountOwner, when set, enables POST /v1/account:resume — the
	// owner un-freezing a self-suspended account. Refuses to un-suspend a
	// fleet-admin/migration/etc. suspension (ErrCannotSelfResume -> 403); a
	// not-suspended account gets ErrConflict.
	ResumeAccountOwner func(ctx context.Context, accountID, operatorID string) error

	// ListAccountEvents, when set, enables GET /v1/account/events — the
	// owner's audit trail for their own account. Non-owner operators are
	// refused with ErrNotAccountOwner (-> 403). Paginated with an opaque
	// cursor, filterable by since/until/verb.
	ListAccountEvents func(ctx context.Context, accountID, operatorID string, filter EventFilter) (EventPage, error)

	// LogAccountEvent, when set (with the provisioning pair), enables
	// POST /v1/accounts/{id}:events — the Worker records events on the
	// tenant's cell for actions that have no store mutation of their
	// own (email dispatched, recovery form submitted). Provision-token
	// authorized. verb, actor_kind, and metadata are validated by the
	// store's verb registry before the row lands.
	LogAccountEvent func(ctx context.Context, accountID, verb, actorKind string, metadata map[string]any) error

	// ImportAccountArchive, when set (with the provisioning pair), enables
	// POST /v1/accounts/{id}:import — the restore half of the archive story:
	// the request body streams a logical archive (the :export format), and
	// the account lands in its exported state, suspended or closed. Refusals:
	// ErrConflict when the account already exists here, ErrArchiveTooNew when
	// the archive's schema outruns this cell, ErrBadArchive for anything
	// structurally wrong (corrupt, truncated, or naming a different account).
	ImportAccountArchive func(ctx context.Context, accountID, evacuationID string, body io.Reader) (ImportSummary, error)

	// ResumeAccountSystem, when set (with the provisioning pair), enables
	// POST /v1/accounts/{id}:resume — machine-initiated resume scoped by
	// category, the mirror of SuspendAccountSystem: only the authority that
	// suspended may resume. ErrResumeWrongCategory when the categories
	// disagree, ErrAccountNotSuspended when there is nothing to lift.
	ResumeAccountSystem func(ctx context.Context, accountID, category, evacuationID string) (AccountEvacuationRecord, error)

	// SetAccountPlan, when set (with the provisioning pair), enables
	// POST /v1/accounts/{id}:plan — the control plane applying a plan
	// SNAPSHOT (plan label + resolved account-wide limits + feature list) to
	// the account. The cell stores and enforces the snapshot exactly as
	// computed — it never consults a plan catalog, so comped and
	// custom-limit accounts need nothing special here. A missing limits key
	// means unlimited. ErrNotFound for unknown accounts.
	SetAccountPlan func(
		ctx context.Context,
		accountID string,
		revision int64,
		snapshotHash, plan string,
		limits, policies map[string]int64,
		features []string,
	) (PlanSnapshotRecord, error)
	// GetAccountPlan is the provision-token read side of the snapshot
	// protocol. It proves account existence and returns the cell's exact
	// persisted revision/hash acknowledgement.
	GetAccountPlan func(ctx context.Context, accountID string) (PlanSnapshotRecord, error)
	// CheckAccountPlanFit is the provision-token-gated, read-only downgrade
	// preflight. The control plane supplies the complete resolved target
	// snapshot; the cell returns only aggregate, value-free violations.
	CheckAccountPlanFit func(
		ctx context.Context,
		accountID string,
		target PlanFitTargetRecord,
	) (PlanFitReport, error)
	// ApplyAccountPlanIfFits is the provision-token-gated atomic downgrade
	// boundary. The cell locks the account, rechecks durable usage, and either
	// applies the exact fenced target or returns a bounded refusal plus the
	// current persisted snapshot from that same transaction.
	ApplyAccountPlanIfFits func(
		ctx context.Context,
		accountID string,
		target PlanFitApplyTargetRecord,
	) (PlanFitApplyResult, error)
	// ApplyAgentEmailRealmAlias / GetAgentEmailRealmAlias are the
	// provision-token-authorized cell side of the globally authoritative alias
	// projection protocol. The control plane owns availability and reserved-name
	// decisions; the cell enforces immutable claim/label binding, revision
	// fencing, terminal retirement, and delivery routing.
	ApplyAgentEmailRealmAlias func(
		ctx context.Context,
		accountID string,
		in AgentEmailRealmAliasApplyRequest,
	) (AgentEmailRealmAlias, error)
	GetAgentEmailRealmAlias func(
		ctx context.Context,
		accountID, claimID string,
	) (AgentEmailRealmAlias, error)
	GetAgentEmailRealmAliasTarget func(
		ctx context.Context,
		accountID, realmID string,
	) (AgentEmailRealmAliasTarget, error)
	ListAgentEmailRealmAliases func(
		ctx context.Context,
		accountID string,
	) ([]AgentEmailRealmAlias, error)
	ApplyAgentEmailCustomDomainRoute func(
		ctx context.Context,
		accountID string,
		in AgentEmailCustomDomainRouteApplyRequest,
	) (AgentEmailCustomDomainRoute, error)
	GetAgentEmailCustomDomainRoute func(
		ctx context.Context,
		accountID, domainRequestID, realmAliasClaimID string,
	) (AgentEmailCustomDomainRoute, error)
	GetRealmEmailRouteLifecycle func(
		ctx context.Context,
		accountID, realmID string,
	) (RealmEmailRouteLifecycle, error)
	ListRealmEmailRouteLifecycles func(
		ctx context.Context,
		accountID, cursor string,
		limit int,
	) (RealmEmailRouteLifecyclePage, error)
	PrepareRealmEmailRouteRetirement func(
		ctx context.Context,
		accountID string,
		in RealmEmailRouteRetirementRequest,
	) (RealmEmailRouteLifecycle, error)
	CommitRealmEmailRouteRetirement func(
		ctx context.Context,
		accountID string,
		in RealmEmailRouteRetirementRequest,
	) (RealmEmailRouteLifecycle, error)

	// PlanInfo, when set, surfaces the deployment account's applied plan in
	// GET /v1/capabilities: the plan label on the account block, the limits
	// snapshot in "limits", and the feature list. Single-account backends
	// wire this to the default account's record; without it capabilities
	// reports no plan (self-host default).
	PlanInfo func(ctx context.Context) (plan string, limits, policies map[string]int64, features []string, err error)

	// OpenSupportTicket / ListSupportTickets / GetSupportTicket /
	// ReplySupportTicket / ChangeSupportTicketState, when set (with
	// Authenticate), enable /v1/support/tickets. Any operator on the
	// account may open, list, read, reply, and transition; the account
	// owner's audit trail (via ListAccountEvents) shows who did what.
	// ErrSupportDisabled -> 409, ErrSupportRateLimited -> 429, ErrTicketNotFound -> 404,
	// ErrTicketStateInvalid -> 409, ErrTicketInputInvalid -> 400.
	OpenSupportTicket        func(ctx context.Context, in OpenTicketRequest) (SupportTicket, SupportTicketMessage, error)
	ListSupportTickets       func(ctx context.Context, accountID, operatorID string) ([]SupportTicket, error)
	GetSupportTicket         func(ctx context.Context, accountID, operatorID, ticketID string) (SupportTicket, []SupportTicketMessage, error)
	ReplySupportTicket       func(ctx context.Context, accountID, operatorID, ticketID, body string) (SupportTicketMessage, error)
	ChangeSupportTicketState func(ctx context.Context, in ChangeTicketStateRequest) (SupportTicket, error)

	// ListAdminTickets / GetAdminTicket / ReplyAdminTicket /
	// RetriageAdminTicket / ChangeAdminTicketState / ListAdminTicketsAll /
	// MatchSupportContact / OpenEmailTicket / ReplyEmailTicket,
	// when set (with the provisioning pair), enable the admin-side
	// counterparts of the support-ticket endpoints. Provision-token
	// authorized: the caller is the control plane. Human-admin operations
	// carry a shape-validated admin_handle; email-intake operations instead
	// carry the authenticated sender address for transactional re-validation.
	//
	// The account-scoped operations hang off
	// /v1/accounts/{id}/admin:{action}. ListAdminTicketsAll and
	// MatchSupportContact are cell-wide fan-out sources under /v1/support.
	ListAdminTickets       func(ctx context.Context, accountID string) ([]SupportTicket, error)
	GetAdminTicket         func(ctx context.Context, accountID, ticketID string) (SupportTicket, []SupportTicketMessage, error)
	ReplyAdminTicket       func(ctx context.Context, in ReplyAdminTicketRequest) (SupportTicketMessage, error)
	RetriageAdminTicket    func(ctx context.Context, in RetriageAdminTicketRequest) (SupportTicket, error)
	ChangeAdminTicketState func(ctx context.Context, in ChangeAdminTicketStateRequest) (SupportTicket, error)
	ListAdminTicketsAll    func(ctx context.Context, in ListAdminTicketsAllRequest) (ListAdminTicketsAllResult, error)
	MatchSupportContact    func(ctx context.Context, email string) ([]SupportContactMatch, error)
	OpenEmailTicket        func(ctx context.Context, in OpenEmailTicketRequest) (SupportTicket, SupportTicketMessage, error)
	ReplyEmailTicket       func(ctx context.Context, in ReplyEmailTicketRequest) (SupportTicketMessage, error)

	// GetAdminSupportPolicy / SetAdminSupportPolicy, when set (with
	// the provisioning pair), enable admin-side reads and writes of
	// the account's support_policy. This is what the CP calls when a
	// fleet admin runs `witself-admin account support-policy [--set]`.
	// SetAdminSupportPolicy emits VerbAccountSupportPolicyChanged on
	// a genuine transition; idempotent no-op when the target policy
	// equals the current one.
	GetAdminSupportPolicy func(ctx context.Context, accountID string) (string, error)
	SetAdminSupportPolicy func(ctx context.Context, in SetAdminSupportPolicyRequest) (SetAdminSupportPolicyResult, error)

	// ListAdminEventsAll, when set (with the provisioning pair),
	// enables POST /v1/events/admin:list — the cell-wide audit-event
	// tail (every account, newest first, cursor-paginated) behind the
	// fleet dashboard's events pane and `witself-admin events`. Same
	// filter + cursor semantics as the owner's per-account view; the
	// fleet-wide scope is exactly the point.
	ListAdminEventsAll func(ctx context.Context, filter EventFilter) (EventPage, error)

	// Transcript ledger: append-only except owner-authorized redaction. Agent tokens
	// create/append their own transcripts. Agents read their own; operators read
	// the whole account. Bodies and payloads are never copied into audit events.
	CreateTranscript               func(ctx context.Context, p DomainPrincipal, in CreateTranscriptRequest) (Transcript, error)
	AppendTranscriptEntry          func(ctx context.Context, p DomainPrincipal, transcriptID string, in AppendTranscriptEntryRequest) (TranscriptEntry, error)
	AppendTranscriptEntries        func(ctx context.Context, p DomainPrincipal, transcriptID string, in []AppendTranscriptEntryRequest) ([]TranscriptEntry, error)
	RedactTranscriptEntries        func(ctx context.Context, p DomainPrincipal, in RedactTranscriptEntriesRequest) (TranscriptRedactionReceipt, error)
	ListTranscripts                func(ctx context.Context, p DomainPrincipal) ([]Transcript, error)
	GetTranscript                  func(ctx context.Context, p DomainPrincipal, transcriptID string) (Transcript, []TranscriptEntry, error)
	GetTranscriptPage              func(ctx context.Context, p DomainPrincipal, transcriptID string, opts TranscriptPageOptions) (TranscriptPage, error)
	GetTranscriptPageObservational func(ctx context.Context, p DomainPrincipal, transcriptID string, opts TranscriptPageOptions) (TranscriptPage, error)
	GetActivity                    func(ctx context.Context, p DomainPrincipal, query ActivityQuery) (ActivityReport, error)
	GetUsage                       func(ctx context.Context, p DomainPrincipal, query UsageQuery) (UsageReport, error)
	SetFact                        func(ctx context.Context, p DomainPrincipal, in SetFactRequest) (Fact, error)
	GetFactLimitStatus             func(ctx context.Context, p DomainPrincipal) (FactLimitStatus, error)
	DeleteFact                     func(ctx context.Context, p DomainPrincipal, in DeleteFactRequest) (FactDeletionReceipt, error)
	GetFact                        func(ctx context.Context, p DomainPrincipal, subject, predicate string) (Fact, error)
	GetFactObservational           func(ctx context.Context, p DomainPrincipal, subject, predicate string) (Fact, error)
	ListFacts                      func(ctx context.Context, p DomainPrincipal, opts FactListOptions) ([]Fact, error)
	ListFactsObservational         func(ctx context.Context, p DomainPrincipal, opts FactListOptions) ([]Fact, error)
	GetFactHistory                 func(ctx context.Context, p DomainPrincipal, factID string) ([]FactAssertion, error)
	ProposeFact                    func(ctx context.Context, p DomainPrincipal, in ProposeFactRequest) (FactCandidate, error)
	GetFactCandidate               func(ctx context.Context, p DomainPrincipal, candidateID string) (FactCandidate, error)
	ListFactCandidates             func(ctx context.Context, p DomainPrincipal, opts FactCandidateListOptions) ([]FactCandidate, error)
	ConfirmFactCandidate           func(ctx context.Context, p DomainPrincipal, candidateID, idempotencyKey string) (Fact, error)
	RejectFactCandidate            func(ctx context.Context, p DomainPrincipal, candidateID, idempotencyKey string) (FactCandidate, error)
	GetSelfFacts                   func(ctx context.Context, p DomainPrincipal, limit int, includeCount bool) ([]SelfFact, int, error)
	GetSelfFactsObservational      func(ctx context.Context, p DomainPrincipal, limit int, includeCount bool) ([]SelfFact, int, error)
	CountSelfFacts                 func(ctx context.Context, p DomainPrincipal) (int, error)
	GetSelfMemories                func(ctx context.Context, p DomainPrincipal, limit int, includeCount bool) ([]SelfMemory, int, error)
	CountSelfMemories              func(ctx context.Context, p DomainPrincipal) (int, error)
	GetSelfMemoryCheckpoint        func(ctx context.Context, p DomainPrincipal) (*SelfMemoryCheckpoint, error)
	GetSelfMessageCheckpoint       func(ctx context.Context, p DomainPrincipal) (*SelfMessageCheckpoint, error)
	GetSelfAvatarCheckpoint        func(ctx context.Context, p DomainPrincipal) (*SelfAvatarCheckpoint, error)
	// GetSelfPlanEntitlements projects only the exact account snapshot already
	// accepted and enforced by this cell. It must never consult a plan catalog,
	// billing provider, control plane, or caller-supplied account selector.
	GetSelfPlanEntitlements func(ctx context.Context, p DomainPrincipal) (*SelfAgentEntitlements, error)

	// Per-agent dashboard UI preferences: the local dashboard's single write
	// surface. Both callbacks receive only the exact bearer-token-derived
	// agent principal; the row is namespaced UI state, never agent content.
	GetDashboardPreferences func(ctx context.Context, p DomainPrincipal) (*DashboardPreferences, error)
	PutDashboardPreferences func(ctx context.Context, p DomainPrincipal, in PutDashboardPreferencesRequest) (DashboardPreferences, error)

	// Client-custodied agent secrets. Every callback receives only the exact
	// bearer-token-derived agent principal. The backend stores public metadata,
	// ciphertext, and wrapped DEKs; it never receives an AVK or plaintext
	// sensitive value.
	GetCurrentVaultKey        func(ctx context.Context, p DomainPrincipal) (*VaultKeyBinding, error)
	RegisterVaultKey          func(ctx context.Context, p DomainPrincipal, in RegisterVaultKeyRequest) (VaultKeyMutationResult, error)
	CreateVaultKeyEnrollment  func(ctx context.Context, p DomainPrincipal, in CreateVaultKeyEnrollmentRequest) (VaultKeyEnrollment, error)
	ListVaultKeyEnrollments   func(ctx context.Context, p DomainPrincipal, opts VaultKeyEnrollmentListOptions) ([]VaultKeyEnrollment, error)
	GetVaultKeyEnrollment     func(ctx context.Context, p DomainPrincipal, enrollmentID string) (VaultKeyEnrollment, error)
	ApproveVaultKeyEnrollment func(ctx context.Context, p DomainPrincipal, enrollmentID string, in ApproveVaultKeyEnrollmentRequest) (VaultKeyEnrollment, error)
	ReceiveVaultKeyEnrollment func(ctx context.Context, p DomainPrincipal, enrollmentID, targetLocationID string) (VaultKeyEnrollmentTransfer, error)
	ConsumeVaultKeyEnrollment func(ctx context.Context, p DomainPrincipal, enrollmentID string, in ConsumeVaultKeyEnrollmentRequest) (VaultKeyEnrollment, error)
	CancelVaultKeyEnrollment  func(ctx context.Context, p DomainPrincipal, enrollmentID string, in CancelVaultKeyEnrollmentRequest) (VaultKeyEnrollment, error)
	StartVaultKeyRotation     func(ctx context.Context, p DomainPrincipal, in StartVaultKeyRotationRequest) (VaultKeyRotationMutationResult, error)
	GetOpenVaultKeyRotation   func(ctx context.Context, p DomainPrincipal) (*VaultKeyRotation, error)
	GetVaultKeyRotation       func(ctx context.Context, p DomainPrincipal, rotationID string) (VaultKeyRotation, error)
	ListVaultKeyRotationItems func(ctx context.Context, p DomainPrincipal, rotationID string, opts VaultKeyRotationItemListOptions) (VaultKeyRotationItemPage, error)
	StageVaultKeyRotation     func(ctx context.Context, p DomainPrincipal, rotationID string, in StageVaultKeyRotationRequest) (VaultKeyRotationMutationResult, error)
	CommitVaultKeyRotation    func(ctx context.Context, p DomainPrincipal, rotationID string, in CommitVaultKeyRotationRequest) (VaultKeyRotationMutationResult, error)
	CancelVaultKeyRotation    func(ctx context.Context, p DomainPrincipal, rotationID string, in CancelVaultKeyRotationRequest) (VaultKeyRotationMutationResult, error)
	CreateSecret              func(ctx context.Context, p DomainPrincipal, in CreateSecretRequest) (SecretMutationResult, error)
	GetSecretLimitStatus      func(ctx context.Context, p DomainPrincipal) (SecretLimitStatus, error)
	ListSecrets               func(ctx context.Context, p DomainPrincipal, opts SecretListOptions) (SecretPage, error)
	GetSecret                 func(ctx context.Context, p DomainPrincipal, secretID string) (Secret, error)
	ArchiveSecret             func(ctx context.Context, p DomainPrincipal, secretID string, in SecretLifecycleRequest) (SecretMutationResult, error)
	RestoreSecret             func(ctx context.Context, p DomainPrincipal, secretID string, in SecretLifecycleRequest) (SecretMutationResult, error)
	DeleteSecret              func(ctx context.Context, p DomainPrincipal, secretID string, in SecretLifecycleRequest) (SecretMutationResult, error)
	AccessSecretField         func(ctx context.Context, p DomainPrincipal, secretID, fieldID string, in AccessSecretFieldRequest) (SecretMaterial, error)

	// Agent avatars are generated by active AI clients and persisted as
	// immutable sanitized versions. Self callbacks always receive the exact
	// token-derived agent principal; callers cannot select account, realm, or
	// agent identity through JSON or query parameters.
	GetSelfAvatar                     func(ctx context.Context, p DomainPrincipal) (AvatarView, error)
	GetSelfAvatarHistory              func(ctx context.Context, p DomainPrincipal, opts AvatarHistoryOptions) (AvatarHistoryPage, error)
	GetSelfAvatarVersion              func(ctx context.Context, p DomainPrincipal, version int64) (AvatarVersion, error)
	GetSelfAvatarStyle                func(ctx context.Context, p DomainPrincipal) (AvatarStyleView, error)
	ProposeSelfAvatar                 func(ctx context.Context, p DomainPrincipal, in ProposeAvatarRequest) (AvatarMutationResult, error)
	ActivateSelfAvatar                func(ctx context.Context, p DomainPrincipal, in ActivateAvatarRequest) (AvatarMutationResult, error)
	RollbackSelfAvatar                func(ctx context.Context, p DomainPrincipal, in RollbackAvatarRequest) (AvatarMutationResult, error)
	ResetSelfAvatar                   func(ctx context.Context, p DomainPrincipal, in ResetAvatarRequest) (AvatarMutationResult, error)
	ReportSelfAvatarGenerationFailure func(ctx context.Context, p DomainPrincipal, in AvatarGenerationFailureRequest) (AvatarMutationResult, error)

	// Operator avatar callbacks receive account and operator identity derived
	// from Authenticate. Agent and realm path values are account-scoped targets,
	// never alternate authority supplied by the request body.
	GetAgentAvatar                func(ctx context.Context, accountID, operatorID, agentID string) (AvatarView, error)
	GetAgentAvatarHistory         func(ctx context.Context, accountID, operatorID, agentID string, opts AvatarHistoryOptions) (AvatarHistoryPage, error)
	GetAgentAvatarVersion         func(ctx context.Context, accountID, operatorID, agentID string, version int64) (AvatarVersion, error)
	ProposeAgentAvatar            func(ctx context.Context, accountID, operatorID, agentID string, in ProposeAvatarRequest) (AvatarMutationResult, error)
	ActivateAgentAvatar           func(ctx context.Context, accountID, operatorID, agentID string, in ActivateAvatarRequest) (AvatarMutationResult, error)
	RejectAgentAvatar             func(ctx context.Context, accountID, operatorID, agentID string, in RejectAvatarRequest) (AvatarMutationResult, error)
	RollbackAgentAvatar           func(ctx context.Context, accountID, operatorID, agentID string, in RollbackAvatarRequest) (AvatarMutationResult, error)
	ResetAgentAvatar              func(ctx context.Context, accountID, operatorID, agentID string, in ResetAvatarRequest) (AvatarMutationResult, error)
	UpdateAgentAvatarPolicy       func(ctx context.Context, accountID, operatorID, agentID string, in UpdateAvatarPolicyRequest) (AvatarMutationResult, error)
	UpdateAgentAvatarQuota        func(ctx context.Context, accountID, operatorID, agentID string, in UpdateAvatarQuotaRequest) (AvatarMutationResult, error)
	GetRealmAvatarStyle           func(ctx context.Context, accountID, operatorID, realmID string) (AvatarStyleView, error)
	CreateRealmAvatarStyleVersion func(ctx context.Context, accountID, operatorID, realmID string, in CreateAvatarStyleVersionRequest) (AvatarStyleMutationResult, error)
	ListSelfPeers                 func(ctx context.Context, p DomainPrincipal) ([]SelfPeer, error)
	TouchAgentActivity            func(ctx context.Context, p DomainPrincipal, in AgentActivityRequest) (AgentActivity, error)
	UpcomingFacts                 func(ctx context.Context, p DomainPrincipal, opts UpcomingFactOptions) ([]FactOccurrence, error)
	UpcomingFactsObservational    func(ctx context.Context, p DomainPrincipal, opts UpcomingFactOptions) ([]FactOccurrence, error)
	UpsertFactSubject             func(ctx context.Context, p DomainPrincipal, canonicalKey string, in UpsertFactSubjectRequest) (FactSubject, error)
	AddFactSubjectAlias           func(ctx context.Context, p DomainPrincipal, canonicalKey, alias string) (FactSubject, error)
	ListFactSubjects              func(ctx context.Context, p DomainPrincipal) ([]FactSubject, error)

	// Narrative memory is agent-owned in the first vertical slice. The server
	// authenticates the principal and validates the HTTP contract; callbacks
	// enforce tenant/owner isolation, optimistic concurrency, and idempotency.
	CaptureMemory             func(ctx context.Context, p DomainPrincipal, in CaptureMemoryRequest) (MemoryMutationResult, error)
	GetMemoryLimitStatus      func(ctx context.Context, p DomainPrincipal) (MemoryLimitStatus, error)
	GetMemory                 func(ctx context.Context, p DomainPrincipal, memoryID string) (Memory, error)
	ListMemories              func(ctx context.Context, p DomainPrincipal, opts MemoryListOptions) (MemoryPage, error)
	RecallMemories            func(ctx context.Context, p DomainPrincipal, in MemoryRecallRequest) (MemoryRecallPage, error)
	GetMemoryHistory          func(ctx context.Context, p DomainPrincipal, memoryID string, opts MemoryHistoryOptions) (MemoryHistoryPage, error)
	AdjustMemory              func(ctx context.Context, p DomainPrincipal, memoryID string, in AdjustMemoryRequest) (MemoryMutationResult, error)
	SupersedeMemory           func(ctx context.Context, p DomainPrincipal, memoryID string, in SupersedeMemoryRequest) (SupersedeMemoryResult, error)
	ForgetMemory              func(ctx context.Context, p DomainPrincipal, memoryID string, in MemoryLifecycleRequest) (MemoryMutationResult, error)
	RestoreMemory             func(ctx context.Context, p DomainPrincipal, memoryID string, in MemoryLifecycleRequest) (MemoryMutationResult, error)
	ReactivateMemory          func(ctx context.Context, p DomainPrincipal, memoryID string, in MemoryLifecycleRequest) (MemoryMutationResult, error)
	ResolveMemoryEvidence     func(ctx context.Context, p DomainPrincipal, evidenceID string, in ResolveMemoryEvidenceRequest) (MemoryEvidence, error)
	DeleteMemory              func(ctx context.Context, p DomainPrincipal, in DeleteMemoryRequest) (MemoryDeletionReceipt, error)
	CreateMemoryVectorProfile func(ctx context.Context, p DomainPrincipal, in CreateMemoryVectorProfileRequest) (MemoryVectorProfile, error)
	ListMemoryVectorProfiles  func(ctx context.Context, p DomainPrincipal) ([]MemoryVectorProfile, error)
	PutMemoryVector           func(ctx context.Context, p DomainPrincipal, in PutMemoryVectorRequest) (MemoryVectorReceipt, error)

	// Memory curation is a client-inference work queue. The HTTP boundary owns
	// authentication, bounded strict JSON, seconds-on-the-wire conversion, and
	// retry headers; implementations own the fenced transactional state machine.
	RequestMemoryCuration      func(ctx context.Context, p DomainPrincipal, in RequestMemoryCurationRequest) (any, error)
	ListMemoryCurationRequests func(ctx context.Context, p DomainPrincipal, opts MemoryCurationRequestListOptions) (any, error)
	GetMemoryCurationRequest   func(ctx context.Context, p DomainPrincipal, requestID string) (any, error)
	StartMemoryCuration        func(ctx context.Context, p DomainPrincipal, in StartMemoryCurationRequest) (any, error)
	GetMemoryCurationRun       func(ctx context.Context, p DomainPrincipal, runID string) (any, error)
	GetMemoryCurationRunInputs func(ctx context.Context, p DomainPrincipal, runID string, opts MemoryCurationRunInputOptions) (any, error)
	GetMemoryCurationPlan      func(ctx context.Context, p DomainPrincipal, runID string, fencingGeneration int64) (any, error)
	RenewMemoryCuration        func(ctx context.Context, p DomainPrincipal, runID string, in RenewMemoryCurationRequest) (any, error)
	PlanMemoryCuration         func(ctx context.Context, p DomainPrincipal, runID string, in PlanMemoryCurationRequest) (any, error)
	ApplyMemoryCuration        func(ctx context.Context, p DomainPrincipal, runID string, in ApplyMemoryCurationRequest) (any, error)
	CancelMemoryCuration       func(ctx context.Context, p DomainPrincipal, runID string, in FinishMemoryCurationRequest) (any, error)
	AbandonMemoryCuration      func(ctx context.Context, p DomainPrincipal, runID string, in FinishMemoryCurationRequest) (any, error)
	RollbackMemoryCuration     func(ctx context.Context, p DomainPrincipal, runID string, in RollbackMemoryCurationRequest) (any, error)
	GetMemoryCurationStatus    func(ctx context.Context, p DomainPrincipal, runID string) (any, error)

	// Realm-local direct messaging. All hooks require an agent principal; the
	// store derives sender/account/realm from that principal and never from the
	// request body. List is metadata-only; Read and observational Peek return
	// recipient content, with only Read advancing the delivery's read state.
	SendMessage  func(ctx context.Context, p DomainPrincipal, in SendMessageRequest) (Message, error)
	ReplyMessage func(ctx context.Context, p DomainPrincipal, parentMessageID string, in ReplyMessageRequest) (Message, error)
	ListMessages func(ctx context.Context, p DomainPrincipal, opts MessageListOptions) (MessagePage, error)
	ReadMessage  func(ctx context.Context, p DomainPrincipal, messageID string) (Message, error)
	PeekMessage  func(ctx context.Context, p DomainPrincipal, messageID string) (Message, error)
	AckMessage   func(ctx context.Context, p DomainPrincipal, messageID string) (Message, error)

	// Message processing is a recipient-only fenced lease. The claim id and
	// generation returned by ClaimMessage must be presented by every later
	// transition; implementations atomically fence stale workers.
	ClaimMessage        func(ctx context.Context, p DomainPrincipal, messageID string, in ClaimMessageRequest) (MessageProcessing, error)
	RenewMessageClaim   func(ctx context.Context, p DomainPrincipal, messageID string, in RenewMessageClaimRequest) (MessageProcessing, error)
	ReleaseMessageClaim func(ctx context.Context, p DomainPrincipal, messageID string, in MessageClaimRequest) (MessageProcessing, error)
	CompleteMessage     func(ctx context.Context, p DomainPrincipal, messageID string, in CompleteMessageRequest) (CompleteMessageResult, error)

	// Agent email receive is default-off. Production mode is process-scoped to
	// an exact account cohort while the compatibility pilot remains scoped to
	// one realm plus 5-10 agents. IngestAgentEmailPilot is the historical name
	// of the cell-local signed-relay hook; every other callback receives the
	// exact bearer-token-derived owner agent. List/checkpoint/listen are
	// value-free, while ReadAgentEmail is the explicit untrusted-content boundary.
	AgentEmailReceive AgentEmailReceiveConfig
	// AgentEmailPilot is the legacy configuration field. apiMux uses it only
	// when AgentEmailReceive is disabled so older embeddings remain compatible.
	AgentEmailPilot              AgentEmailPilotConfig
	IngestAgentEmailPilot        AgentEmailIngestFunc
	RequireAgentEmailEntitlement func(ctx context.Context, p DomainPrincipal) error
	GetAgentEmailAddress         func(ctx context.Context, p DomainPrincipal) (AgentEmailAddress, error)
	GetAgentEmailStorageStatus   func(ctx context.Context, p DomainPrincipal) (AgentEmailStorageStatus, error)
	ListAgentEmails              func(ctx context.Context, p DomainPrincipal, opts AgentEmailListOptions) (AgentEmailPage, error)
	ReadAgentEmail               func(ctx context.Context, p DomainPrincipal, messageID string) (AgentEmailMessage, error)
	AckAgentEmail                func(ctx context.Context, p DomainPrincipal, messageID string) (AgentEmailMessage, error)
	MarkAgentEmailCodeConsumed   func(ctx context.Context, p DomainPrincipal, messageID string) (AgentEmailMessage, error)
	GetSelfAgentEmailCheckpoint  func(ctx context.Context, p DomainPrincipal) (AgentEmailCheckpoint, error)
	ArmAgentEmailRetryCanary     func(ctx context.Context, p DomainPrincipal, challenge string) (AgentEmailRetryCanaryCheckpoint, error)
	GetAgentEmailRetryCanary     func(ctx context.Context, p DomainPrincipal, challenge string) (AgentEmailRetryCanaryCheckpoint, error)
	ClaimAgentEmail              func(ctx context.Context, p DomainPrincipal, messageID string, in ClaimAgentEmailRequest) (AgentEmailProcessing, error)
	RenewAgentEmailClaim         func(ctx context.Context, p DomainPrincipal, messageID string, in RenewAgentEmailClaimRequest) (AgentEmailProcessing, error)
	ReleaseAgentEmailClaim       func(ctx context.Context, p DomainPrincipal, messageID string, in ReleaseAgentEmailClaimRequest) (AgentEmailProcessing, error)
	CompleteAgentEmail           func(ctx context.Context, p DomainPrincipal, messageID string, in CompleteAgentEmailRequest) (AgentEmailProcessing, error)
	GetAgentEmailReceiveControl  func(ctx context.Context, accountID, operatorID, agentID string) (AgentEmailReceiveControl, error)
	SetAgentEmailReceiveControl  func(ctx context.Context, accountID, operatorID, agentID, receiveState string) (AgentEmailReceiveControl, error)
	GetRealmEmailReceiveControl  func(ctx context.Context, accountID, operatorID, realmID string) (AgentEmailRealmReceiveControl, error)
	SetRealmEmailReceiveControl  func(ctx context.Context, accountID, operatorID, realmID, receiveState string) (AgentEmailRealmReceiveControl, error)

	// Outbound agent email is independent of receive enrollment. Routes remain
	// installed whenever the callbacks exist; RequireAgentEmailSendEntitlement
	// returns the stable feature_not_enabled refusal for ineligible accounts.
	// From and reply recipients are always derived by the implementation.
	RequireAgentEmailSendEntitlement func(ctx context.Context, p DomainPrincipal) error
	QueueAgentEmail                  func(ctx context.Context, p DomainPrincipal, in SendAgentEmailRequest, idempotencyKey string) (AgentEmailOutboundMessage, error)
	ReplyAgentEmail                  func(ctx context.Context, p DomainPrincipal, inboundMessageID string, in ReplyAgentEmailRequest, idempotencyKey string) (AgentEmailOutboundMessage, error)
	ListAgentEmailOutbox             func(ctx context.Context, p DomainPrincipal, opts AgentEmailOutboundListOptions) (AgentEmailOutboundPage, error)
	GetAgentEmailOutbound            func(ctx context.Context, p DomainPrincipal, messageID string) (AgentEmailOutboundMessage, error)
	GetAgentEmailSendControl         func(ctx context.Context, accountID, operatorID, agentID string) (AgentEmailSendControl, error)
	SetAgentEmailSendControl         func(ctx context.Context, accountID, operatorID, agentID, sendState string, expectedRowVersion int64) (AgentEmailSendControl, error)
	GetRealmEmailSendControl         func(ctx context.Context, accountID, operatorID, realmID string) (AgentEmailRealmSendControl, error)
	SetRealmEmailSendControl         func(ctx context.Context, accountID, operatorID, realmID, sendState string, expectedRowVersion int64) (AgentEmailRealmSendControl, error)
	// Provider delivery events use a dedicated, least-privilege bearer trust
	// secret, never an account/operator/agent token or the provisioning token.
	// The adapter has already normalized the provider webhook into the closed
	// event vocabulary before crossing this boundary.
	AgentEmailProviderEventToken         string
	ApplyAgentEmailOutboundProviderEvent func(ctx context.Context, event AgentEmailOutboundProviderEvent) error

	// Open message requests are realm-local, message-backed delegations. The
	// backend persists candidate snapshots, offers, coordinator selections, and
	// fenced claims, but it never invokes a model or ranks an offer. Every hook
	// derives account, realm, and actor identity from the agent principal.
	CreateMessageRequest   func(ctx context.Context, p DomainPrincipal, in CreateMessageRequestRequest) (CreateMessageRequestResult, error)
	ListMessageRequests    func(ctx context.Context, p DomainPrincipal, opts MessageRequestListOptions) (MessageRequestPage, error)
	GetMessageRequest      func(ctx context.Context, p DomainPrincipal, requestID string) (MessageRequestDetail, error)
	OfferMessageRequest    func(ctx context.Context, p DomainPrincipal, requestID string, in OfferMessageRequestRequest) (OfferMessageRequestResult, error)
	DeclineMessageRequest  func(ctx context.Context, p DomainPrincipal, requestID string, in DeclineMessageRequestRequest) (MessageRequest, error)
	SelectMessageRequest   func(ctx context.Context, p DomainPrincipal, requestID string, in SelectMessageRequestRequest) (SelectMessageRequestResult, error)
	CancelMessageRequest   func(ctx context.Context, p DomainPrincipal, requestID string) (MessageRequest, error)
	ClaimMessageRequest    func(ctx context.Context, p DomainPrincipal, requestID string, in ClaimMessageRequestRequest) (MessageRequestClaim, error)
	RenewMessageRequest    func(ctx context.Context, p DomainPrincipal, requestID string, in RenewMessageRequestRequest) (MessageRequestClaim, error)
	ReleaseMessageRequest  func(ctx context.Context, p DomainPrincipal, requestID string, in ReleaseMessageRequestRequest) (MessageRequestClaim, error)
	CompleteMessageRequest func(ctx context.Context, p DomainPrincipal, requestID string, in CompleteMessageRequestRequest) (CompleteMessageRequestResult, error)
}

// SetAdminSupportPolicyRequest is the payload for the admin
// support-policy write hook.
type SetAdminSupportPolicyRequest struct {
	AccountID   string
	AdminHandle string
	NewPolicy   string
}

// SetAdminSupportPolicyResult reports the transition.
type SetAdminSupportPolicyResult struct {
	AccountID  string
	PolicyFrom string
	PolicyTo   string
}

// SupportContactMatch is one active account matched by contact email for the
// control plane's support-email intake fan-out.
type SupportContactMatch struct {
	AccountID string `json:"account_id"`
	Status    string `json:"status"`
}

// OpenEmailTicketRequest is the payload for the provision-token-authorized
// support-email ticket-opening hook.
type OpenEmailTicketRequest struct {
	AccountID      string
	Email          string
	Subject        string
	Body           string
	EmailMessageID string
}

// ReplyEmailTicketRequest is the payload for the provision-token-authorized
// support-email ticket-reply hook.
type ReplyEmailTicketRequest struct {
	AccountID      string
	Email          string
	TicketID       string
	Body           string
	EmailMessageID string
}

// ReplyAdminTicketRequest is the payload for the admin reply hook.
type ReplyAdminTicketRequest struct {
	AccountID   string
	AdminHandle string
	TicketID    string
	Body        string
	AsAssistant bool `json:"as_assistant"`
}

// RetriageAdminTicketRequest is the payload for the admin retriage hook.
type RetriageAdminTicketRequest struct {
	AccountID   string
	AdminHandle string
	TicketID    string
	Category    string
	Priority    string
}

// ChangeAdminTicketStateRequest is the payload for the admin state hook.
type ChangeAdminTicketStateRequest struct {
	AccountID   string
	AdminHandle string
	TicketID    string
	NewState    string
}

// ListAdminTicketsAllRequest constrains the cell-wide admin list. All
// fields optional. Limit is clamped to [1, 500] at the store.
type ListAdminTicketsAllRequest struct {
	States    []string
	Since     *time.Time
	Limit     int
	PageToken string
}

// ListAdminTicketsAllResult carries a page of tickets + the opaque
// continuation cursor.
type ListAdminTicketsAllResult struct {
	Tickets       []SupportTicket
	NextPageToken string
}

// OpenTicketRequest is the input to the OpenSupportTicket Config hook.
type OpenTicketRequest struct {
	AccountID  string
	OperatorID string
	Subject    string
	Category   string
	Priority   string
	Body       string
}

// ChangeTicketStateRequest is the input to the ChangeSupportTicketState hook.
type ChangeTicketStateRequest struct {
	AccountID  string
	OperatorID string
	TicketID   string
	NewState   string
}

// SupportTicket is the API view of one support ticket. Shape mirrors the
// store row so wiring is a straight-through copy.
type SupportTicket struct {
	ID              string          `json:"id"`
	AccountID       string          `json:"account_id"`
	OpenedAt        time.Time       `json:"opened_at"`
	OpenedByKind    string          `json:"opened_by_kind"`
	OpenedByID      string          `json:"opened_by_id"`
	Subject         string          `json:"subject"`
	Category        string          `json:"category"`
	State           string          `json:"state"`
	Priority        string          `json:"priority"`
	FirstResponseAt *time.Time      `json:"first_response_at,omitempty"`
	ResolvedAt      *time.Time      `json:"resolved_at,omitempty"`
	ClosedAt        *time.Time      `json:"closed_at,omitempty"`
	LastActivityAt  time.Time       `json:"last_activity_at"`
	LastMessageID   string          `json:"last_message_id,omitempty"`
	Correlation     json.RawMessage `json:"correlation"`
	Metadata        json.RawMessage `json:"metadata"`
}

// SupportTicketMessage is the API view of one support_ticket_messages row.
type SupportTicketMessage struct {
	ID          string          `json:"id"`
	TicketID    string          `json:"ticket_id"`
	AccountID   string          `json:"account_id"`
	PostedAt    time.Time       `json:"posted_at"`
	AuthorKind  string          `json:"author_kind"`
	AuthorID    string          `json:"author_id,omitempty"`
	Body        string          `json:"body"`
	Attachments json.RawMessage `json:"attachments"`
	Metadata    json.RawMessage `json:"metadata"`
}

// ImportSummary is the API view of a completed archive restore.
type ImportSummary struct {
	AccountID           string `json:"account_id"`
	Status              string `json:"status"`
	SchemaVersion       int    `json:"schema_version"` // the ARCHIVE's schema coordinate
	BackupID            string `json:"backup_id,omitempty"`
	EvacuationID        string `json:"evacuation_id"`
	EvacuationRole      string `json:"evacuation_role"`
	AlreadyImported     bool   `json:"already_imported,omitempty"`
	EvacuationCompleted bool   `json:"evacuation_completed,omitempty"`
}

// AccountEvacuationRecord is the cell's durable acknowledgement of beginning
// or completing one exact control-plane move epoch.
type AccountEvacuationRecord struct {
	AccountID    string     `json:"account_id"`
	EvacuationID string     `json:"evacuation_id"`
	Role         string     `json:"evacuation_role"`
	Status       string     `json:"status"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	Completed    bool       `json:"completed,omitempty"`
	Aborted      bool       `json:"aborted,omitempty"`
}

// AccountEvacuationFinalizationRecord is the source cell's durable
// acknowledgement that one exact frozen copy was removed.
type AccountEvacuationFinalizationRecord struct {
	AccountID        string    `json:"account_id"`
	EvacuationID     string    `json:"evacuation_id"`
	SourceStatus     string    `json:"source_status"`
	FinalizedAt      time.Time `json:"finalized_at"`
	Finalized        bool      `json:"finalized"`
	AlreadyFinalized bool      `json:"already_finalized"`
}

// Event is the server-visible shape of one account_events row. Same
// wire fields as the store's row, JSON-serialized straight through.
type Event struct {
	ID         string          `json:"id"`
	AccountID  string          `json:"account_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	ActorKind  string          `json:"actor_kind"`
	ActorID    string          `json:"actor_id,omitempty"`
	Verb       string          `json:"verb"`
	Metadata   json.RawMessage `json:"metadata"`
}

// EventFilter constrains ListAccountEvents queries. All fields optional.
// Limit is clamped to [1, 500] in the store.
type EventFilter struct {
	Since  *time.Time
	Until  *time.Time
	Verb   string
	Limit  int
	Cursor string
}

// EventPage is one page of ListAccountEvents results plus an opaque
// NextCursor. Empty cursor means the last page.
type EventPage struct {
	Events     []Event `json:"events"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

// AccountRecord is the API view of an account's lifecycle record.
type AccountRecord struct {
	ID              string     `json:"id"`
	Email           string     `json:"email,omitempty"`
	DisplayName     string     `json:"display_name,omitempty"`
	Status          string     `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	ClosedAt        *time.Time `json:"closed_at,omitempty"`
	ClosedReason    string     `json:"closed_reason,omitempty"`
	SuspendedAt     *time.Time `json:"suspended_at,omitempty"`
	SuspendedFor    string     `json:"suspended_for,omitempty"`
	SuspendedReason string     `json:"suspended_reason,omitempty"`
	SupportPolicy   string     `json:"support_policy,omitempty"`
	// Plan snapshot as applied by the control plane (empty = never applied:
	// the self-host / pre-provisioning default, unlimited).
	Plan                 string           `json:"plan,omitempty"`
	PlanLimits           map[string]int64 `json:"plan_limits,omitempty"`
	PlanPolicies         map[string]int64 `json:"plan_policies,omitempty"`
	PlanFeatures         []string         `json:"plan_features,omitempty"`
	PlanAppliedAt        *time.Time       `json:"plan_applied_at,omitempty"`
	PlanSnapshotRevision int64            `json:"plan_snapshot_revision"`
	PlanSnapshotHash     string           `json:"plan_snapshot_hash,omitempty"`

	PlacementPolicy placement.Policy `json:"placement_policy,omitempty"`
}

// PlanSnapshotRecord is the provision-token wire shape for a cell's exact
// applied plan snapshot.
type PlanSnapshotRecord struct {
	AccountID    string           `json:"account_id"`
	Revision     int64            `json:"revision"`
	SnapshotHash string           `json:"snapshot_hash"`
	Plan         string           `json:"plan"`
	Limits       map[string]int64 `json:"limits"`
	Policies     map[string]int64 `json:"policies"`
	Features     []string         `json:"features"`
	AppliedAt    *time.Time       `json:"applied_at"`
}

// PlanFitTargetRecord is a complete resolved snapshot that has not
// necessarily been applied yet. SnapshotHash proves the behavioral payload is
// exact and prevents an omitted limits/features field from reading as an
// accidental unlimited target.
type PlanFitTargetRecord struct {
	Plan         string           `json:"plan"`
	SnapshotHash string           `json:"snapshot_hash"`
	Limits       map[string]int64 `json:"limits"`
	Policies     map[string]int64 `json:"policies"`
	Features     []string         `json:"features"`
}

// PlanFitViolation is one bounded, value-free target-cap refusal.
type PlanFitViolation struct {
	Code         string `json:"code"`
	Dimension    string `json:"dimension"`
	Scope        string `json:"scope"`
	Used         int64  `json:"used"`
	Max          int64  `json:"max"`
	SubjectCount int64  `json:"subject_count"`
}

// PlanFitReport is the provision-token response for a read-only fit check.
type PlanFitReport struct {
	SchemaVersion      string             `json:"schema_version"`
	AccountID          string             `json:"account_id"`
	TargetPlan         string             `json:"target_plan"`
	TargetSnapshotHash string             `json:"target_snapshot_hash"`
	Violations         []PlanFitViolation `json:"violations"`
}

// Plan-fit apply states are the closed provision-token response values.
const (
	PlanFitApplyStateApplied = "applied"
	PlanFitApplyStateBlocked = "blocked"
)

// PlanFitApplyTargetRecord is the complete resolved target plus its positive
// monotonic revision fence.
type PlanFitApplyTargetRecord struct {
	Revision     int64            `json:"revision"`
	Plan         string           `json:"plan"`
	SnapshotHash string           `json:"snapshot_hash"`
	Limits       map[string]int64 `json:"limits"`
	Policies     map[string]int64 `json:"policies"`
	Features     []string         `json:"features"`
}

// PlanFitApplyResult is deliberately mutually exclusive: applied carries an
// applied snapshot and no violations/current snapshot; blocked carries at
// least one violation and the exact current snapshot but no applied snapshot.
type PlanFitApplyResult struct {
	SchemaVersion      string              `json:"schema_version"`
	State              string              `json:"state"`
	AccountID          string              `json:"account_id"`
	TargetRevision     int64               `json:"target_revision"`
	TargetPlan         string              `json:"target_plan"`
	TargetSnapshotHash string              `json:"target_snapshot_hash"`
	Violations         []PlanFitViolation  `json:"violations"`
	CurrentSnapshot    *PlanSnapshotRecord `json:"current_snapshot,omitempty"`
	AppliedSnapshot    *PlanSnapshotRecord `json:"applied_snapshot,omitempty"`
}

func validPlanFitTargetRecord(target PlanFitTargetRecord) bool {
	if target.Plan == "" || target.Plan != strings.TrimSpace(target.Plan) ||
		target.SnapshotHash == "" || target.Limits == nil ||
		target.Policies == nil || target.Features == nil {
		return false
	}
	if err := plans.ValidateLimits(target.Limits); err != nil {
		return false
	}
	if err := plans.ValidatePolicies(target.Policies); err != nil {
		return false
	}
	if err := plans.ValidateFeatures(target.Features); err != nil {
		return false
	}
	expected, err := plans.SnapshotHash(
		target.Plan, target.Limits, target.Policies, target.Features,
	)
	return err == nil && target.SnapshotHash == expected
}

func validPlanFitApplyTargetRecord(target PlanFitApplyTargetRecord) bool {
	return target.Revision > 0 && validPlanFitTargetRecord(PlanFitTargetRecord{
		Plan: target.Plan, SnapshotHash: target.SnapshotHash,
		Limits: target.Limits, Policies: target.Policies, Features: target.Features,
	})
}

func validPlanFitApplyResult(
	accountID string,
	target PlanFitApplyTargetRecord,
	result PlanFitApplyResult,
) bool {
	if result.AccountID != accountID || result.TargetRevision != target.Revision ||
		result.TargetPlan != target.Plan ||
		result.TargetSnapshotHash != target.SnapshotHash ||
		result.Violations == nil {
		return false
	}
	switch result.State {
	case PlanFitApplyStateApplied:
		return len(result.Violations) == 0 && result.CurrentSnapshot == nil &&
			result.AppliedSnapshot != nil &&
			planSnapshotMatchesFitApplyTarget(*result.AppliedSnapshot, accountID, target)
	case PlanFitApplyStateBlocked:
		if len(result.Violations) == 0 || result.CurrentSnapshot == nil ||
			result.AppliedSnapshot != nil ||
			result.CurrentSnapshot.Revision >= target.Revision ||
			!validPlanSnapshotRecord(*result.CurrentSnapshot, accountID) {
			return false
		}
		return validPlanFitViolations(target.Limits, result.Violations)
	default:
		return false
	}
}

func planSnapshotMatchesFitApplyTarget(
	snapshot PlanSnapshotRecord,
	accountID string,
	target PlanFitApplyTargetRecord,
) bool {
	wantFeatures := append([]string{}, target.Features...)
	slices.Sort(wantFeatures)
	return snapshot.AccountID == accountID && snapshot.Revision == target.Revision &&
		snapshot.SnapshotHash == target.SnapshotHash && snapshot.Plan == target.Plan &&
		maps.Equal(snapshot.Limits, target.Limits) &&
		maps.Equal(snapshot.Policies, target.Policies) &&
		slices.Equal(snapshot.Features, wantFeatures) && snapshot.AppliedAt != nil
}

func validPlanSnapshotRecord(snapshot PlanSnapshotRecord, accountID string) bool {
	if snapshot.AccountID != accountID || snapshot.Revision < 0 ||
		snapshot.Plan == "" || snapshot.Plan != strings.TrimSpace(snapshot.Plan) ||
		snapshot.Limits == nil ||
		snapshot.Policies == nil || snapshot.Features == nil {
		return false
	}
	if err := plans.ValidateLimits(snapshot.Limits); err != nil {
		return false
	}
	if err := plans.ValidatePolicies(snapshot.Policies); err != nil {
		return false
	}
	if err := plans.ValidateFeatures(snapshot.Features); err != nil {
		return false
	}
	if snapshot.Revision == 0 {
		_, governed := snapshot.Policies[plans.CollaborationEntitlementVersionPolicy]
		return snapshot.SnapshotHash == "" && !governed
	}
	expected, err := plans.SnapshotHash(
		snapshot.Plan, snapshot.Limits, snapshot.Policies, snapshot.Features,
	)
	return err == nil && snapshot.SnapshotHash == expected && snapshot.AppliedAt != nil
}

func validPlanFitViolations(
	limits map[string]int64,
	violations []PlanFitViolation,
) bool {
	seen := make(map[string]struct{}, len(violations))
	for _, violation := range violations {
		maximum, finite := limits[violation.Dimension]
		if !finite || maximum != violation.Max || violation.Code != "limit_exceeded" ||
			violation.Used <= violation.Max || violation.SubjectCount < 1 {
			return false
		}
		expectedScope, ok := planFitScopeForDimension(violation.Dimension)
		if !ok || violation.Scope != expectedScope {
			return false
		}
		if expectedScope == "account" && violation.SubjectCount != 1 {
			return false
		}
		if _, duplicate := seen[violation.Dimension]; duplicate {
			return false
		}
		seen[violation.Dimension] = struct{}{}
	}
	return true
}

func planFitScopeForDimension(dimension string) (string, bool) {
	switch dimension {
	case plans.RealmLimit, plans.AgentLimit,
		plans.AgentEmailAttachmentStorageBytesLimit,
		plans.AgentEmailCustomDomainsPerAccountLimit:
		return "account", true
	case plans.AgentPerRealmLimit, plans.AgentEmailRealmAliasesPerRealmLimit:
		return "realm", true
	case plans.StoredMemoryLimit, plans.StoredFactLimit, plans.StoredSecretLimit:
		return "agent", true
	default:
		return "", false
	}
}

// ProvisionedAccount is the API view of a freshly provisioned account. The
// bootstrap token is returned exactly once; the new owner exchanges it for an
// operator token via the ordinary POST /v1/auth/bootstrap.
type ProvisionedAccount struct {
	AccountID                     string  `json:"account_id"`
	OperatorID                    string  `json:"operator_id"`
	Email                         string  `json:"email"`
	Status                        string  `json:"status"`
	BootstrapToken                string  `json:"bootstrap_token"`
	ProvisionID                   string  `json:"-"`
	Replayed                      bool    `json:"-"`
	RecordedConsentTermsVersion   *string `json:"-"`
	RecordedConsentPrivacyVersion *string `json:"-"`
}

// LoginFunc exchanges a bootstrap token for an operator token. ok is false when
// the token is invalid or already used (-> 401); a non-nil error is a server
// fault (-> 500).
type LoginFunc func(ctx context.Context, bootstrapToken string) (operatorToken, operatorID string, ok bool, err error)

// AuthFunc resolves a bearer token to its operator principal, including the
// account's lifecycle status ("pending"/"active"/"closed") — status is part of
// the principal so handlers can gate on it without a second lookup. ok is
// false when the token is missing/invalid (-> 401); a non-nil error is a
// server fault.
type AuthFunc func(ctx context.Context, token string) (operatorID, accountID, accountStatus string, ok bool, err error)

// PrincipalKind values distinguish operator and agent bearer credentials.
const (
	PrincipalKindOperator = "operator"
	PrincipalKindAgent    = "agent"

	// AccountEvacuationProtocolVersion is advertised by /v1/version. A fleet
	// protocol 3 supports asynchronous, resumable pull import; protocol 2 is
	// synchronous pull, and protocol 1 supports bounded legacy push.
	AccountEvacuationProtocolVersion = 3

	// BackupValidationProtocolVersion is advertised by /v1/version. Protocol 1
	// supports synchronous :validate-backup only; protocol 2 adds
	// :start-validate-backup and :validate-backup-status.
	BackupValidationProtocolVersion = 2

	// AccountEvacuationIDHeader carries the opaque Durable Object move epoch
	// on streaming export/import and restore-maintenance requests.
	AccountEvacuationIDHeader = "X-Witself-Evacuation-ID"
	// AccountBackupIDHeader binds an export/restore request to one exact
	// periodic backup object without overloading the evacuation epoch.
	AccountBackupIDHeader = "X-Witself-Backup-ID"
	// BackupValidationIDHeader binds an asynchronous validation to one drill.
	BackupValidationIDHeader = "X-Witself-Validation-ID"
	// AccountBackupCellHeader carries the control plane's registered source
	// cell name for the archive manifest and its exact export acknowledgement.
	AccountBackupCellHeader = "X-Witself-Backup-Cell"

	// AccountProvisionProtocolVersion advertises required caller-stable
	// provision ids and durable cell-side replay receipts.
	AccountProvisionProtocolVersion = 1

	// Access profiles are immutable properties of a bearer token. Full is the
	// existing operator/agent credential behavior. Curator profiles are
	// deliberately narrow and are admitted only by the memory-curation
	// handlers that name an allowed operation.
	AccessProfileFull           = "full"
	AccessProfileCuratorPreview = "curator-preview"
	AccessProfileCuratorApply   = "curator-apply"
)

// DomainPrincipal is a bearer-token-derived identity. RealmID is populated for
// agents and empty for operators.
type DomainPrincipal struct {
	Kind           string
	ID             string
	AccountID      string
	RealmID        string
	AgentName      string
	RealmName      string
	AccountStatus  string
	TokenID        string
	AccessProfile  string
	TokenExpiresAt *time.Time
}

// PrincipalAuthFunc resolves either an operator or agent bearer token.
type PrincipalAuthFunc func(ctx context.Context, token string) (DomainPrincipal, bool, error)

// SelfDigest is the bounded, token-derived agent identity and open-plane
// session-start view returned by GET /v1/self. Facts, memories, checkpoints,
// and the closed cell-applied plan projection are independently selectable.
type SelfDigest struct {
	SchemaVersion     string                 `json:"schema_version"`
	Identity          SelfIdentity           `json:"identity"`
	PrimaryFacts      []SelfFact             `json:"primary_facts"`
	SalientMemories   []SelfMemory           `json:"salient_memories"`
	FactCapacity      *FactLimitStatus       `json:"fact_capacity,omitempty"`
	MemoryCapacity    *MemoryLimitStatus     `json:"memory_capacity,omitempty"`
	MemoryCheckpoint  *SelfMemoryCheckpoint  `json:"memory_checkpoint,omitempty"`
	MessageCheckpoint *SelfMessageCheckpoint `json:"message_checkpoint,omitempty"`
	EmailCheckpoint   *AgentEmailCheckpoint  `json:"email_checkpoint,omitempty"`
	AvatarCheckpoint  *SelfAvatarCheckpoint  `json:"avatar_checkpoint,omitempty"`
	PlanEntitlements  *SelfAgentEntitlements `json:"plan_entitlements,omitempty"`
	Index             SelfIndex              `json:"index"`
	Elided            bool                   `json:"elided"`
}

const (
	// SelfAgentEntitlementsSchema identifies the closed projection wire version.
	SelfAgentEntitlementsSchema = "witself.agent-entitlements.v1"
	// SelfAgentEntitlementsSource identifies the cell-applied snapshot authority.
	SelfAgentEntitlementsSource = "cell_applied_snapshot"

	// SelfAgentEntitlementsApplied marks an available applied projection.
	SelfAgentEntitlementsApplied = "applied"
	// SelfAgentEntitlementsUnmanaged marks a cell without a managed plan snapshot.
	SelfAgentEntitlementsUnmanaged = "unmanaged"
	// SelfAgentEntitlementsUnavailable marks a projection that cannot be safely reported.
	SelfAgentEntitlementsUnavailable = "unavailable"

	maxSelfEnforcedPlanIDBytes = 64
)

var selfEnforcedPlanIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// SelfAgentEntitlements is the closed, value-free agent-domain projection of
// the account plan snapshot this cell actually enforces. The applied shape is
// intentionally narrower than the stored snapshot: it contains no limits,
// revisions, hashes, provider state, billing state, URLs, pending transition,
// account administration, or cross-agent usage.
type SelfAgentEntitlements struct {
	SchemaVersion  string                        `json:"schema_version"`
	State          string                        `json:"state"`
	Source         string                        `json:"source"`
	EnforcedPlanID string                        `json:"enforced_plan_id,omitempty"`
	Features       *SelfAgentEntitlementFeatures `json:"features,omitempty"`
	RetentionDays  *SelfAgentRetentionDays       `json:"retention_days,omitempty"`
}

// SelfAgentEntitlementFeatures is a closed enforced-behavior vocabulary.
// Unknown stored features never cross the self-digest boundary; rollout-marker
// compatibility is resolved before these booleans reach the handler.
type SelfAgentEntitlementFeatures struct {
	Memory            bool `json:"memory"`
	Facts             bool `json:"facts"`
	Secrets           bool `json:"secrets"`
	Messaging         bool `json:"messaging"`
	Collaboration     bool `json:"collaboration"`
	AgentEmailReceive bool `json:"agent_email_receive"`
	AgentEmailSend    bool `json:"agent_email_send"`
}

// SelfAgentRetentionDays carries only the three agent-domain retention
// policies. A nil value is encoded as JSON null and means indefinite.
type SelfAgentRetentionDays struct {
	TranscriptRetentionDays *int64 `json:"transcript_retention_days"`
	MessageRetentionDays    *int64 `json:"message_retention_days"`
	AgentEmailRetentionDays *int64 `json:"agent_email_retention_days"`
}

func unavailableSelfAgentEntitlements() *SelfAgentEntitlements {
	return &SelfAgentEntitlements{
		SchemaVersion: SelfAgentEntitlementsSchema,
		State:         SelfAgentEntitlementsUnavailable,
		Source:        SelfAgentEntitlementsSource,
	}
}

// normalizeSelfAgentEntitlements makes the HTTP boundary authoritative for
// this closed schema even when an embedder supplies a malformed callback
// result. Unmanaged and unavailable states never retain plan-specific fields;
// malformed applied state degrades to unavailable rather than reflecting an
// unbounded identifier or implying entitlements the cell cannot prove.
func normalizeSelfAgentEntitlements(in *SelfAgentEntitlements) *SelfAgentEntitlements {
	switch in.State {
	case SelfAgentEntitlementsUnmanaged:
		return &SelfAgentEntitlements{
			SchemaVersion: SelfAgentEntitlementsSchema,
			State:         SelfAgentEntitlementsUnmanaged,
			Source:        SelfAgentEntitlementsSource,
		}
	case SelfAgentEntitlementsUnavailable:
		return unavailableSelfAgentEntitlements()
	case SelfAgentEntitlementsApplied:
	default:
		return unavailableSelfAgentEntitlements()
	}
	if len(in.EnforcedPlanID) == 0 || len(in.EnforcedPlanID) > maxSelfEnforcedPlanIDBytes ||
		!selfEnforcedPlanIDPattern.MatchString(in.EnforcedPlanID) ||
		in.Features == nil || in.RetentionDays == nil ||
		!validSelfRetentionDays(in.RetentionDays.TranscriptRetentionDays, plans.MaxTranscriptRetentionDays) ||
		!validSelfRetentionDays(in.RetentionDays.MessageRetentionDays, plans.MaxMessageRetentionDays) ||
		!validSelfRetentionDays(in.RetentionDays.AgentEmailRetentionDays, plans.MaxAgentEmailRetentionDays) {
		return unavailableSelfAgentEntitlements()
	}
	return &SelfAgentEntitlements{
		SchemaVersion:  SelfAgentEntitlementsSchema,
		State:          SelfAgentEntitlementsApplied,
		Source:         SelfAgentEntitlementsSource,
		EnforcedPlanID: in.EnforcedPlanID,
		Features: &SelfAgentEntitlementFeatures{
			Memory:            in.Features.Memory,
			Facts:             in.Features.Facts,
			Secrets:           in.Features.Secrets,
			Messaging:         in.Features.Messaging,
			Collaboration:     in.Features.Collaboration,
			AgentEmailReceive: in.Features.AgentEmailReceive,
			AgentEmailSend:    in.Features.AgentEmailSend,
		},
		RetentionDays: &SelfAgentRetentionDays{
			TranscriptRetentionDays: cloneInt64(in.RetentionDays.TranscriptRetentionDays),
			MessageRetentionDays:    cloneInt64(in.RetentionDays.MessageRetentionDays),
			AgentEmailRetentionDays: cloneInt64(in.RetentionDays.AgentEmailRetentionDays),
		},
	}
}

func validSelfRetentionDays(value *int64, maximum int64) bool {
	return value == nil || (*value >= 1 && *value <= maximum)
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

// SelfMemoryCheckpoint is an authenticated, value-free pointer to unfinished
// client-side curation. It deliberately carries no source content or semantic
// instruction from the database.
type SelfMemoryCheckpoint struct {
	Pending           bool       `json:"pending"`
	Unavailable       bool       `json:"unavailable,omitempty"`
	RequestID         string     `json:"request_id"`
	RequestGeneration int64      `json:"request_generation"`
	DueAt             *time.Time `json:"due_at,omitempty"`
	RunID             string     `json:"run_id,omitempty"`
	RunState          string     `json:"run_state,omitempty"`
	FencingGeneration int64      `json:"fencing_generation,omitempty"`
	LeaseExpiresAt    *time.Time `json:"lease_expires_at,omitempty"`
}

// SelfMessageCheckpoint is an authenticated, content-free projection of
// durable messaging work and the explicit account feature switch. It is
// advisory discovery state, never a processing fence or authority grant.
type SelfMessageCheckpoint struct {
	Enabled                     *bool `json:"enabled,omitempty"`
	Pending                     bool  `json:"pending"`
	Unavailable                 bool  `json:"unavailable,omitempty"`
	MailboxPending              bool  `json:"mailbox_pending,omitempty"`
	CandidateOfferPending       bool  `json:"candidate_offer_pending,omitempty"`
	CoordinatorSelectionPending bool  `json:"coordinator_selection_pending,omitempty"`
	CandidateAssignmentPending  bool  `json:"candidate_assignment_pending,omitempty"`
}

// SelfAvatarCheckpoint is authenticated, value-free lifecycle state for an
// avatar that needs one bounded foreground action from an active AI client.
// It never carries SVG, prompts, descriptions, or visual specifications.
type SelfAvatarCheckpoint struct {
	Pending           bool       `json:"pending"`
	Unavailable       bool       `json:"unavailable,omitempty"`
	Status            string     `json:"status,omitempty"`
	Reason            string     `json:"reason,omitempty"`
	ProfileRevision   int64      `json:"profile_revision,omitempty"`
	LineageGeneration int64      `json:"lineage_generation,omitempty"`
	StylePackID       string     `json:"style_pack_id,omitempty"`
	StylePackVersion  int64      `json:"style_pack_version,omitempty"`
	ActiveVersion     int64      `json:"active_version,omitempty"`
	ProposedVersion   int64      `json:"proposed_version,omitempty"`
	AttemptCount      int        `json:"attempt_count,omitempty"`
	RetryAfter        *time.Time `json:"retry_after,omitempty"`
}

// SelfIdentity is the account, realm, and agent identity derived from the
// bearer token used to request a self digest.
type SelfIdentity struct {
	AccountID string `json:"account_id"`
	AgentID   string `json:"agent_id"`
	AgentName string `json:"agent_name"`
	RealmID   string `json:"realm_id"`
	RealmName string `json:"realm_name"`
}

// SelfFact is the bounded primary-fact representation included in a self
// digest once the fact store is implemented.
type SelfFact struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Value     any    `json:"value"`
	Primary   bool   `json:"primary"`
	Sensitive bool   `json:"sensitive,omitempty"`
	Redacted  bool   `json:"redacted,omitempty"`
	Source    string `json:"source,omitempty"`
}

// SelfMemory is the bounded salient-memory representation included in a self
// digest once the memory store is implemented.
type SelfMemory struct {
	ID              string   `json:"id"`
	Snippet         string   `json:"snippet"`
	ContentEncoding string   `json:"content_encoding,omitempty"`
	Kind            string   `json:"kind"`
	Tags            []string `json:"tags,omitempty"`
	Salience        float64  `json:"salience"`
	Sensitive       bool     `json:"sensitive,omitempty"`
	Redacted        bool     `json:"redacted,omitempty"`
	Source          string   `json:"source,omitempty"`
}

// SelfIndex summarizes the kinds, tags, and open-plane record counts available
// to the authenticated agent.
type SelfIndex struct {
	Kinds  []string       `json:"kinds"`
	Tags   []string       `json:"tags"`
	Counts map[string]int `json:"counts"`
}

// Transcript is the API view of one visible interaction thread.
type Transcript struct {
	ID           string          `json:"id"`
	AccountID    string          `json:"account_id"`
	RealmID      string          `json:"realm_id"`
	OwnerAgentID string          `json:"owner_agent_id"`
	ExternalID   string          `json:"external_id,omitempty"`
	Title        string          `json:"title,omitempty"`
	Metadata     json.RawMessage `json:"metadata"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

// TranscriptEntry is one visible turn or explicit system/tool trace, immutable
// except owner-authorized redaction, which replaces body, payload and artifacts
// with a value-free marker and keeps id and sequence.
type TranscriptEntry struct {
	ID                string                    `json:"id"`
	AccountID         string                    `json:"account_id"`
	TranscriptID      string                    `json:"transcript_id"`
	RealmID           string                    `json:"realm_id"`
	RecordedByAgentID string                    `json:"recorded_by_agent_id"`
	Sequence          int64                     `json:"sequence"`
	ExternalID        string                    `json:"external_id,omitempty"`
	Role              string                    `json:"role"`
	Body              string                    `json:"body,omitempty"`
	Payload           json.RawMessage           `json:"payload,omitempty"`
	Model             string                    `json:"model,omitempty"`
	ReplyToEntryID    string                    `json:"reply_to_entry_id,omitempty"`
	Artifacts         json.RawMessage           `json:"artifacts"`
	CreatedAt         time.Time                 `json:"created_at"`
	Redaction         *TranscriptEntryRedaction `json:"redaction,omitempty"`
}

// TranscriptEntryRedaction is the read-only view of an entry's redaction marker.
type TranscriptEntryRedaction struct {
	ReceiptID  string    `json:"receipt_id"`
	RedactedAt time.Time `json:"redacted_at"`
	ReasonCode string    `json:"reason_code"`
}

// CreateTranscriptRequest is the POST /v1/transcripts body.
type CreateTranscriptRequest struct {
	ExternalID string          `json:"external_id,omitempty"`
	Title      string          `json:"title,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

// AppendTranscriptEntryRequest is the transcript entry append body.
type AppendTranscriptEntryRequest struct {
	ExternalID        string          `json:"external_id,omitempty"`
	Role              string          `json:"role"`
	Body              string          `json:"body,omitempty"`
	Payload           json.RawMessage `json:"payload,omitempty"`
	Model             string          `json:"model,omitempty"`
	ReplyToEntryID    string          `json:"reply_to_entry_id,omitempty"`
	ReplyToExternalID string          `json:"reply_to_external_id,omitempty"`
	Artifacts         json.RawMessage `json:"artifacts,omitempty"`
}

// TranscriptPageOptions selects one bounded transcript read.
type TranscriptPageOptions struct {
	AfterSequence int64
	Limit         int
	Tail          bool
}

// TranscriptPage is the API-neutral result of a bounded transcript read.
type TranscriptPage struct {
	Transcript        Transcript
	Entries           []TranscriptEntry
	NextAfterSequence int64
}

// UsageQuery selects the authenticated agent's hourly or daily usage rollups.
type UsageQuery struct {
	Since           time.Time
	Until           time.Time
	Bucket          string
	Dimensions      []string
	AllowTruncation bool
}

// UsageQueryTooLargeError refuses an unnegotiated partial usage report.
// Matched rows are not counted: the store reads only MaxRows+1 rows.
type UsageQueryTooLargeError struct {
	MaxRows int
}

func (e *UsageQueryTooLargeError) Error() string {
	return fmt.Sprintf("usage query exceeds the %d-row cap; narrow --since/--until, use a coarser --group-by, or opt in with --allow-truncation (allow_truncation=1)", e.MaxRows)
}

// UsagePoint is one dimension total in a UTC time bucket.
type UsagePoint struct {
	Dimension   string    `json:"dimension"`
	Unit        string    `json:"unit"`
	BucketStart time.Time `json:"bucket_start"`
	Quantity    int64     `json:"quantity"`
	EventCount  int64     `json:"event_count"`
}

// UsageTotal is a dimension total across returned points; it is partial when
// UsageReport.Truncated is true.
type UsageTotal struct {
	Dimension  string `json:"dimension"`
	Unit       string `json:"unit"`
	Quantity   int64  `json:"quantity"`
	EventCount int64  `json:"event_count"`
}

// UsageReport is the token-derived per-agent usage view.
type UsageReport struct {
	AccountID string       `json:"account_id"`
	RealmID   string       `json:"realm_id"`
	RealmName string       `json:"realm_name,omitempty"`
	AgentID   string       `json:"agent_id"`
	AgentName string       `json:"agent_name,omitempty"`
	Since     time.Time    `json:"since"`
	Until     time.Time    `json:"until"`
	Bucket    string       `json:"bucket"`
	Points    []UsagePoint `json:"points"`
	Totals    []UsageTotal `json:"totals"`
	Truncated bool         `json:"truncated"`
}

// Message is one durable realm-local direct message and the recipient's
// delivery/read state. Body and Payload are omitted from list responses.
type Message struct {
	ID               string            `json:"id"`
	AccountID        string            `json:"account_id"`
	RealmID          string            `json:"realm_id"`
	From             MessageAgent      `json:"from"`
	To               MessageRecipient  `json:"to"`
	Subject          string            `json:"subject,omitempty"`
	Kind             string            `json:"kind"`
	Body             string            `json:"body,omitempty"`
	Payload          json.RawMessage   `json:"payload,omitempty"`
	ThreadID         string            `json:"thread_id"`
	ReplyToMessageID string            `json:"reply_to_message_id,omitempty"`
	CausalDepth      int64             `json:"causal_depth"`
	CreatedAt        time.Time         `json:"created_at"`
	Delivery         MessageDelivery   `json:"delivery"`
	ReadState        MessageReadState  `json:"read_state"`
	Processing       MessageProcessing `json:"processing"`
}

// MessageAgent identifies the token-derived sender in the wire shape.
type MessageAgent struct {
	Kind      string `json:"kind"`
	AgentID   string `json:"agent_id"`
	AgentName string `json:"agent_name"`
}

// MessageRecipient identifies the resolved direct recipient in the wire shape.
type MessageRecipient struct {
	Kind      string `json:"kind"`
	AgentID   string `json:"agent_id,omitempty"`
	AgentName string `json:"agent_name,omitempty"`
	Count     int    `json:"count,omitempty"`
}

// MessageDelivery is the recipient delivery state in the wire shape.
type MessageDelivery struct {
	State       string     `json:"state"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
}

// MessageReadState is the recipient's unread/read/acked state.
type MessageReadState struct {
	State   string     `json:"state"`
	ReadAt  *time.Time `json:"read_at,omitempty"`
	AckedAt *time.Time `json:"acked_at,omitempty"`
}

// MessageRecipientRequest selects a direct recipient by name or id.
type MessageRecipientRequest struct {
	Kind      string          `json:"kind"`
	ID        string          `json:"id,omitempty"`
	IDs       []string        `json:"ids,omitempty"`
	Realm     json.RawMessage `json:"realm,omitempty"`
	RealmID   json.RawMessage `json:"realm_id,omitempty"`
	AccountID json.RawMessage `json:"account_id,omitempty"`
}

// SendMessageRequest intentionally includes rejected actor fields so a caller
// cannot rely on permissive JSON decoding to smuggle or spoof identity.
type SendMessageRequest struct {
	To             MessageRecipientRequest `json:"to"`
	Subject        string                  `json:"subject,omitempty"`
	Kind           string                  `json:"kind,omitempty"`
	Body           string                  `json:"body"`
	Payload        json.RawMessage         `json:"payload,omitempty"`
	ThreadID       string                  `json:"thread_id,omitempty"`
	IdempotencyKey string                  `json:"-"`
	DryRun         bool                    `json:"dry_run,omitempty"`
	From           json.RawMessage         `json:"from,omitempty"`
	Sender         json.RawMessage         `json:"sender,omitempty"`
	Actor          json.RawMessage         `json:"actor,omitempty"`
	Account        json.RawMessage         `json:"account,omitempty"`
	AccountID      json.RawMessage         `json:"account_id,omitempty"`
	Realm          json.RawMessage         `json:"realm,omitempty"`
	RealmID        json.RawMessage         `json:"realm_id,omitempty"`
	CausalDepth    json.RawMessage         `json:"causal_depth,omitempty"`
}

// ReplyMessageRequest carries only content. Routing and causality fields are
// represented solely so permissive JSON decoding cannot silently accept them;
// the handler rejects every non-empty caller-supplied identity/routing field.
type ReplyMessageRequest struct {
	Subject          string          `json:"subject,omitempty"`
	Kind             string          `json:"kind,omitempty"`
	Body             string          `json:"body"`
	Payload          json.RawMessage `json:"payload,omitempty"`
	IdempotencyKey   string          `json:"-"`
	To               json.RawMessage `json:"to,omitempty"`
	ThreadID         json.RawMessage `json:"thread_id,omitempty"`
	ReplyToMessageID json.RawMessage `json:"reply_to_message_id,omitempty"`
	From             json.RawMessage `json:"from,omitempty"`
	Sender           json.RawMessage `json:"sender,omitempty"`
	Actor            json.RawMessage `json:"actor,omitempty"`
	Account          json.RawMessage `json:"account,omitempty"`
	AccountID        json.RawMessage `json:"account_id,omitempty"`
	Realm            json.RawMessage `json:"realm,omitempty"`
	RealmID          json.RawMessage `json:"realm_id,omitempty"`
	CausalDepth      json.RawMessage `json:"causal_depth,omitempty"`
}

// MessageListenRequest is a bounded, inbound-only, metadata-only waitable list.
// A pointer distinguishes omitted wait_seconds (server default) from an
// explicit zero-second non-blocking check.
type MessageListenRequest struct {
	WaitSeconds *int   `json:"wait_seconds,omitempty"`
	ThreadID    string `json:"thread_id,omitempty"`
	FromAgent   string `json:"from_agent,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}

// MessageListOptions selects one bounded inbox or outbox page.
type MessageListOptions struct {
	Direction   string
	Unread      bool
	Unacked     bool
	OldestFirst bool
	From        string
	ThreadID    string
	Kind        string
	Limit       int
	Cursor      string
}

// MessagePage is the API-neutral mailbox page returned by the store adapter.
type MessagePage struct {
	Messages   []Message
	NextCursor string
}

// MessageListenResult reports a waitable metadata-only mailbox page.
type MessageListenResult struct {
	Messages []Message `json:"messages"`
	TimedOut bool      `json:"timed_out"`
}

// MessageProcessing is the fenced processing state for one inbound message.
// A claim id is an opaque capability and generation is its monotonic fence.
type MessageProcessing struct {
	State           string     `json:"state"`
	ClaimID         string     `json:"claim_id,omitempty"`
	Generation      int64      `json:"generation"`
	FailureCount    int64      `json:"failure_count"`
	LeaseExpiresAt  *time.Time `json:"lease_expires_at,omitempty"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
	ResultMessageID string     `json:"result_message_id,omitempty"`
}

// ClaimMessageRequest starts or idempotently resumes one processing claim.
type ClaimMessageRequest struct {
	LeaseSeconds   int    `json:"lease_seconds"`
	IdempotencyKey string `json:"-"`
}

// MessageClaimRequest identifies one exact processing lease generation.
type MessageClaimRequest struct {
	ClaimID              string `json:"claim_id"`
	Generation           int64  `json:"generation"`
	DeterministicFailure bool   `json:"deterministic_failure"`
}

// RenewMessageClaimRequest extends one exact processing lease generation.
type RenewMessageClaimRequest struct {
	ClaimID      string `json:"claim_id"`
	Generation   int64  `json:"generation"`
	LeaseSeconds int    `json:"lease_seconds"`
}

// CompleteMessageRequest atomically completes one exact processing claim and
// creates its recipient-only result reply. Routing and identity fields are
// represented so the handler can reject attempts to spoof derived values.
type CompleteMessageRequest struct {
	ClaimID          string          `json:"claim_id"`
	Generation       int64           `json:"generation"`
	Subject          string          `json:"subject,omitempty"`
	Kind             string          `json:"kind,omitempty"`
	Body             string          `json:"body"`
	Payload          json.RawMessage `json:"payload,omitempty"`
	IdempotencyKey   string          `json:"-"`
	To               json.RawMessage `json:"to,omitempty"`
	ThreadID         json.RawMessage `json:"thread_id,omitempty"`
	ReplyToMessageID json.RawMessage `json:"reply_to_message_id,omitempty"`
	From             json.RawMessage `json:"from,omitempty"`
	Sender           json.RawMessage `json:"sender,omitempty"`
	Actor            json.RawMessage `json:"actor,omitempty"`
	Account          json.RawMessage `json:"account,omitempty"`
	AccountID        json.RawMessage `json:"account_id,omitempty"`
	Realm            json.RawMessage `json:"realm,omitempty"`
	RealmID          json.RawMessage `json:"realm_id,omitempty"`
	CausalDepth      json.RawMessage `json:"causal_depth,omitempty"`
}

// CompleteMessageResult is the atomic processing transition and durable reply.
type CompleteMessageResult struct {
	Processing MessageProcessing `json:"processing"`
	Message    Message           `json:"message"`
}

// MessageRequest is one durable realm-wide delegation. State is the stored
// terminal/open state; Phase is a recoverable view of an open request
// (collecting_offers, awaiting_selection, or assigned).
type MessageRequest struct {
	ID                  string       `json:"id"`
	AccountID           string       `json:"account_id"`
	RealmID             string       `json:"realm_id"`
	OpeningMessageID    string       `json:"opening_message_id"`
	Coordinator         MessageAgent `json:"coordinator"`
	SelectionPolicy     string       `json:"selection_policy"`
	State               string       `json:"state"`
	Phase               string       `json:"phase,omitempty"`
	MaxAssignees        int          `json:"max_assignees"`
	CandidateCount      int          `json:"candidate_count"`
	OfferCount          int          `json:"offer_count"`
	DeclineCount        int          `json:"decline_count"`
	SelectedAgentIDs    []string     `json:"selected_agent_ids"`
	SelectionGeneration int64        `json:"selection_generation"`
	OfferDeadline       time.Time    `json:"offer_deadline"`
	ExpiresAt           time.Time    `json:"expires_at"`
	CreatedAt           time.Time    `json:"created_at"`
	UpdatedAt           time.Time    `json:"updated_at"`
	CompletedAt         *time.Time   `json:"completed_at,omitempty"`
	CancelledAt         *time.Time   `json:"cancelled_at,omitempty"`
	ExpiredAt           *time.Time   `json:"expired_at,omitempty"`
}

// MessageRequestCandidate is one member of the immutable send-time realm
// snapshot. It records only protocol response state, not an inferred skill.
type MessageRequestCandidate struct {
	Agent          MessageAgent `json:"agent"`
	ResponseState  string       `json:"response_state"`
	OfferMessageID string       `json:"offer_message_id,omitempty"`
	RespondedAt    *time.Time   `json:"responded_at,omitempty"`
	CreatedAt      time.Time    `json:"created_at"`
}

// MessageRequestOffer links one candidate's ordinary kind=offer message to
// the coordination record. Its content remains untrusted client input.
type MessageRequestOffer struct {
	Agent     MessageAgent `json:"agent"`
	Message   Message      `json:"message"`
	OfferedAt time.Time    `json:"offered_at"`
}

// MessageRequestSelection is one immutable client-ranked coordinator choice.
type MessageRequestSelection struct {
	ID               string       `json:"id"`
	Generation       int64        `json:"generation"`
	Coordinator      MessageAgent `json:"coordinator"`
	SelectedAgentIDs []string     `json:"selected_agent_ids"`
	CreatedAt        time.Time    `json:"created_at"`
}

// MessageRequestClaim is one selected work slot. ClaimID plus Generation is
// the exact fence that must be presented to renew, release, or complete.
type MessageRequestClaim struct {
	ClaimID         string       `json:"claim_id"`
	RequestID       string       `json:"request_id"`
	SelectionID     string       `json:"selection_id"`
	Agent           MessageAgent `json:"agent"`
	State           string       `json:"state"`
	Generation      int64        `json:"generation"`
	FailureCount    int64        `json:"failure_count"`
	LeaseExpiresAt  *time.Time   `json:"lease_expires_at,omitempty"`
	ResultMessageID string       `json:"result_message_id,omitempty"`
	SelectedAt      time.Time    `json:"selected_at"`
	ClaimedAt       *time.Time   `json:"claimed_at,omitempty"`
	ReleasedAt      *time.Time   `json:"released_at,omitempty"`
	CompletedAt     *time.Time   `json:"completed_at,omitempty"`
	CancelledAt     *time.Time   `json:"cancelled_at,omitempty"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

// MessageRequestDetail is the complete authorized view used by GET. Store
// implementations decide which candidate/claim fence details the principal
// may see; the HTTP layer never widens realm membership.
type MessageRequestDetail struct {
	Request        MessageRequest            `json:"request"`
	OpeningMessage Message                   `json:"opening_message"`
	Candidates     []MessageRequestCandidate `json:"candidates"`
	Offers         []MessageRequestOffer     `json:"offers"`
	Selections     []MessageRequestSelection `json:"selections"`
	Claims         []MessageRequestClaim     `json:"claims"`
}

// MessageRequestListOptions selects one bounded metadata page visible to the
// authenticated agent. Role is candidate or coordinator when provided.
type MessageRequestListOptions struct {
	State  string
	Phase  string
	Role   string
	Limit  int
	Cursor string
}

// MessageRequestPage is one bounded page of request metadata.
type MessageRequestPage struct {
	Requests   []MessageRequest
	NextCursor string
}

// MessageRequestDerivedFields are caller-forbidden routing/identity fields.
// They are represented explicitly so permissive JSON decoding cannot silently
// accept a spoofing attempt.
type MessageRequestDerivedFields struct {
	To               json.RawMessage `json:"to,omitempty"`
	From             json.RawMessage `json:"from,omitempty"`
	Sender           json.RawMessage `json:"sender,omitempty"`
	Actor            json.RawMessage `json:"actor,omitempty"`
	Account          json.RawMessage `json:"account,omitempty"`
	AccountID        json.RawMessage `json:"account_id,omitempty"`
	Realm            json.RawMessage `json:"realm,omitempty"`
	RealmID          json.RawMessage `json:"realm_id,omitempty"`
	Coordinator      json.RawMessage `json:"coordinator,omitempty"`
	CoordinatorID    json.RawMessage `json:"coordinator_agent_id,omitempty"`
	OpeningMessageID json.RawMessage `json:"opening_message_id,omitempty"`
	ThreadID         json.RawMessage `json:"thread_id,omitempty"`
	ReplyToMessageID json.RawMessage `json:"reply_to_message_id,omitempty"`
	CausalDepth      json.RawMessage `json:"causal_depth,omitempty"`
}

// CreateMessageRequestRequest creates a realm-snapshot open delegation. The
// only supported selection policy is client_ranked; omission selects it.
type CreateMessageRequestRequest struct {
	Subject            string          `json:"subject,omitempty"`
	Body               string          `json:"body"`
	Payload            json.RawMessage `json:"payload,omitempty"`
	SelectionPolicy    string          `json:"selection_policy,omitempty"`
	MaxAssignees       int             `json:"max_assignees,omitempty"`
	OfferWindowSeconds int             `json:"offer_window_seconds,omitempty"`
	ExpiresInSeconds   int             `json:"expires_in_seconds,omitempty"`
	IdempotencyKey     string          `json:"-"`
	DryRun             bool            `json:"dry_run,omitempty"`
	MessageRequestDerivedFields
}

// CreateMessageRequestResult couples a request with its durable opening message.
type CreateMessageRequestResult struct {
	Request        MessageRequest `json:"request"`
	OpeningMessage Message        `json:"opening_message"`
}

// OfferMessageRequestRequest creates one ordinary offer reply for the
// candidate. Routing, kind, parent, thread, and identity are all derived.
type OfferMessageRequestRequest struct {
	Subject        string          `json:"subject,omitempty"`
	Body           string          `json:"body"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	IdempotencyKey string          `json:"-"`
	Kind           json.RawMessage `json:"kind,omitempty"`
	MessageRequestDerivedFields
}

// OfferMessageRequestResult couples a request with one candidate's durable offer.
type OfferMessageRequestResult struct {
	Request MessageRequest      `json:"request"`
	Offer   MessageRequestOffer `json:"offer"`
}

// DeclineMessageRequestRequest records one candidate's decision not to offer.
type DeclineMessageRequestRequest struct {
	IdempotencyKey string `json:"-"`
	MessageRequestDerivedFields
}

// SelectMessageRequestRequest identifies the coordinator's ranked assignees.
type SelectMessageRequestRequest struct {
	SelectedAgentIDs   []string `json:"selected_agent_ids"`
	ReservationSeconds int      `json:"reservation_seconds,omitempty"`
	IdempotencyKey     string   `json:"-"`
	MessageRequestDerivedFields
}

// SelectMessageRequestResult reports the selection and its reserved work slots.
type SelectMessageRequestResult struct {
	Request   MessageRequest          `json:"request"`
	Selection MessageRequestSelection `json:"selection"`
	Claims    []MessageRequestClaim   `json:"claims"`
}

// ClaimMessageRequestRequest starts or idempotently resumes selected work.
type ClaimMessageRequestRequest struct {
	LeaseSeconds   int    `json:"lease_seconds"`
	IdempotencyKey string `json:"-"`
	MessageRequestDerivedFields
}

// RenewMessageRequestRequest extends one exact request-claim fence.
type RenewMessageRequestRequest struct {
	ClaimID      string `json:"claim_id"`
	Generation   int64  `json:"generation"`
	LeaseSeconds int    `json:"lease_seconds"`
	MessageRequestDerivedFields
}

// ReleaseMessageRequestRequest releases one exact request-claim fence.
type ReleaseMessageRequestRequest struct {
	ClaimID              string `json:"claim_id"`
	Generation           int64  `json:"generation"`
	DeterministicFailure bool   `json:"deterministic_failure"`
	MessageRequestDerivedFields
}

// CompleteMessageRequestRequest atomically closes one exact claim fence and
// creates its server-routed result message.
type CompleteMessageRequestRequest struct {
	ClaimID        string          `json:"claim_id"`
	Generation     int64           `json:"generation"`
	Subject        string          `json:"subject,omitempty"`
	Body           string          `json:"body"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	IdempotencyKey string          `json:"-"`
	Kind           json.RawMessage `json:"kind,omitempty"`
	MessageRequestDerivedFields
}

// CompleteMessageRequestResult reports the completed claim and routed result message.
type CompleteMessageRequestResult struct {
	Request MessageRequest      `json:"request"`
	Claim   MessageRequestClaim `json:"claim"`
	Message Message             `json:"message"`
}

// Realm is the API view of a realm.
type Realm struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ErrConflict signals a uniqueness conflict (-> 409). The wiring layer returns
// it (e.g. for a duplicate realm name) without coupling the server to the store.
var ErrConflict = errors.New("conflict")

// ErrAgentEmailAddressConflict distinguishes a canonical mailbox-address
// reservation from an agent-name conflict. Handlers return a stable,
// value-free 409 that tells the operator to choose another explicit segment.
var ErrAgentEmailAddressConflict = errors.New("agent email address conflict")

// ErrRealmEmailRouteRetirementRequired means an ordinary operator DELETE hit
// a managed realm.  The control plane must first remove the external route and
// commit its exact cell fence.
var ErrRealmEmailRouteRetirementRequired = errors.New("realm email route retirement is required")

// ErrAccountPending distinguishes the only reap-eligible suspend refusal from
// an exact-epoch lifecycle conflict. The Worker must never interpret a
// mismatched evacuation id as permission to reap.
var ErrAccountPending = errors.New("account pending")

// ErrAccountEvacuationOutboundInFlight means a retryable account move was
// fenced until one outbound provider call finishes its exact-replay window.
var ErrAccountEvacuationOutboundInFlight = errors.New("outbound email delivery is still in flight")

// ErrInvalidPlanSnapshot is returned by the cell store when a provision-token
// request's revision/hash envelope does not match its payload.
var ErrInvalidPlanSnapshot = errors.New("invalid plan snapshot")

// ErrBusy signals an active lease held by another processing worker (-> 409).
var ErrBusy = errors.New("busy")

// ErrIdempotencyConflict signals reuse of one retry key for a different
// logical mutation. Handlers return a stable 409 without echoing request data.
var ErrIdempotencyConflict = errors.New("idempotency conflict")

// ErrFactDeleted signals a request against a fact tombstone (-> 410). Keeping
// this distinct from not-found lets clients explain that recreation must be
// explicitly authorized without exposing the former fact value.
var ErrFactDeleted = errors.New("fact deleted")

// ErrMemoryDeleted signals a request against a permanently deleted narrative
// memory tombstone (-> 410).
var ErrMemoryDeleted = errors.New("memory deleted")

// ErrTranscriptEntriesRedacted signals a range whose entries are all redacted (-> 410).
var ErrTranscriptEntriesRedacted = errors.New("transcript entries already redacted")

// ErrMemoryDependency signals that permanent deletion would silently alter a
// distinct live memory or active lineage edge (-> 409).
var ErrMemoryDependency = errors.New("memory has live dependencies")

// ErrNotFound signals a missing resource (-> 404), e.g. a realm not in the account.
var ErrNotFound = errors.New("not found")

// ErrNotAccountOwner signals an owner-only action attempted by a non-owner (-> 403).
var ErrNotAccountOwner = errors.New("only the account owner may do this")

// ErrEmailChangedSinceUndo signals a stale undo link — the current email no
// longer matches what the undo token snapshotted (a subsequent legitimate
// change ran first) so the revert must not roll back the newer state.
var ErrEmailChangedSinceUndo = errors.New("email has changed since this undo was issued")

// ErrEmailChangedSinceRequest signals that a forward email change lost a
// compare-and-swap: the account's current email no longer matches the address
// the control plane expected when it armed the change, so the commit is refused
// with 409 and the caller must request a fresh confirmation code.
var ErrEmailChangedSinceRequest = errors.New("email has changed since this change was requested")

// ErrAccountNotSuspended signals a resume attempt against an account that is
// not currently suspended.
var ErrAccountNotSuspended = errors.New("account is not suspended")

// ErrCannotSelfResume signals the owner trying to un-suspend a suspension
// they did not initiate (fleet-admin, migration, etc.).
var ErrCannotSelfResume = errors.New("this suspension is not owner-resumable")

// ErrAccountNotActive signals a store-level refusal to mint credentials for a
// non-active account (-> 403). requireOperator normally refuses first; this
// surfaces the race where a close commits while the request is in flight.
var ErrAccountNotActive = errors.New("account is not active")

// ErrArchiveTooNew signals an import whose archive was written at a schema
// version newer than this cell understands (-> 409): upgrade the cell, don't
// downgrade the data.
var ErrArchiveTooNew = errors.New("archive schema is newer than this cell")

// ErrBadArchive signals a structurally unusable import stream — corrupt,
// truncated, or naming a different account than the request (-> 400).
var ErrBadArchive = errors.New("invalid archive")

// ErrResumeWrongCategory signals a system resume whose category does not
// match what the account is suspended for (-> 409).
var ErrResumeWrongCategory = errors.New("suspension category does not match")

// ErrBadInput signals a client-side input error the caller can fix
// (malformed pagination cursor, out-of-range parameter, unparseable
// filter). Maps to 400.
var ErrBadInput = errors.New("bad input")

// badInputMessage keeps a lane's generic 400 message while surfacing the
// specific validation detail an ErrBadInput chain carries, so a caller can
// repair the request without guessing. Details are bounded validation
// messages that at most echo the caller's own input, never stored content.
func badInputMessage(generic string, err error) string {
	detail := strings.TrimPrefix(err.Error(), ErrBadInput.Error())
	detail = strings.TrimSpace(strings.TrimPrefix(detail, ":"))
	if detail == "" {
		return generic
	}
	return generic + ": " + detail
}

// ErrForbidden signals an authenticated principal crossing a resource's
// authorization boundary (-> 403).
var ErrForbidden = errors.New("forbidden")

// ErrFeatureNotEnabled signals a non-retryable account-plan feature refusal
// (-> 403). The HTTP response uses a stable machine code and closed feature
// key so installed clients can stop polling without changing their tool set.
var ErrFeatureNotEnabled = errors.New("feature not enabled")

// FeatureNotEnabledError preserves the closed plan feature key across the
// store/server boundary without carrying tenant identifiers or content.
type FeatureNotEnabledError struct {
	Feature string
}

func (e *FeatureNotEnabledError) Error() string {
	if e == nil || strings.TrimSpace(e.Feature) == "" {
		return ErrFeatureNotEnabled.Error()
	}
	return fmt.Sprintf("%s: %s", ErrFeatureNotEnabled, e.Feature)
}

func (e *FeatureNotEnabledError) Unwrap() error { return ErrFeatureNotEnabled }

// ErrMessageRateLimited signals a refusal from the shared, account-scoped
// messaging rate budget. MessageRateLimitError.Retryable distinguishes an
// exhausted-but-fit debit (-> 429) from a structurally impossible debit
// (-> 403). It is separate from the process-local concurrent-listen guard.
var ErrMessageRateLimited = errors.New("message rate limit reached")

// MessageRateLimitError preserves the value-free throttle decision across the
// store/server boundary. Dimension and scope are normalized again at the HTTP
// and metrics boundaries before they are exposed as wire values or labels.
type MessageRateLimitError struct {
	Dimension     string
	Scope         string
	Limit         int64
	Used          int64
	Attempted     int64
	WindowSeconds int64
	RetryAfter    time.Duration
	ResetAt       time.Time
	Source        string
	Retryable     bool
}

func (e *MessageRateLimitError) Error() string { return ErrMessageRateLimited.Error() }

func (e *MessageRateLimitError) Unwrap() error { return ErrMessageRateLimited }

// ErrCannotCloseDefault signals an attempt to close the deployment's seeded
// default account (-> 403).
var ErrCannotCloseDefault = errors.New("the default account cannot be closed")

// ErrSupportNotIncluded signals that the account's applied plan does not
// carry the support feature. Maps to 403: an entitlement boundary, resolved
// by upgrading, not by retrying.
var ErrSupportNotIncluded = errors.New("support is not included in this plan")

// ErrSupportDisabled signals that the account's support_policy blocks new
// ticket creation (-> 409). Existing threads remain readable.
var ErrSupportDisabled = errors.New("support is not enabled for this account")

// ErrSupportSenderMismatch signals that the support-email sender does not
// match the account contact email inside the store transaction (-> 403).
var ErrSupportSenderMismatch = errors.New("support sender email does not match account contact email")

// ErrTicketNotFound signals a ticket read/mutate against an id that does
// not exist on the caller's account (-> 404).
var ErrTicketNotFound = errors.New("ticket not found")

// ErrTicketStateInvalid signals a rejected state transition or a reply
// against a closed ticket (-> 409).
var ErrTicketStateInvalid = errors.New("invalid ticket state transition")

// ErrTicketInputInvalid signals a caller-side input violation (empty
// subject, oversized body, unknown category, etc.) (-> 400).
var ErrTicketInputInvalid = errors.New("invalid support ticket input")

// ErrPlanLimit signals that creating a resource would exceed the account's
// plan-limit snapshot (-> 403). The wrapped message carries the detail
// ("plan limit reached: agents per realm 10/10 on the free plan") and is surfaced
// verbatim so the refusal explains itself and names the upgrade path.
var ErrPlanLimit = errors.New("plan limit reached")

// PlanLimitError preserves the bounded dimension and quantities across the
// store/server boundary for observability. It contains no tenant identifiers.
type PlanLimitError struct {
	Dimension string
	Used      int64
	Max       int64
	Plan      string
}

func (e *PlanLimitError) Error() string {
	return fmt.Sprintf("%s: %s %d/%d on the %s plan",
		ErrPlanLimit,
		strings.ReplaceAll(e.Dimension, "_", " "),
		e.Used,
		e.Max,
		e.Plan,
	)
}

func (e *PlanLimitError) Unwrap() error { return ErrPlanLimit }

// Agent is the API view of an agent.
type Agent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CreateAgentRequest is the internal dispatch shape shared by the legacy
// ordinary-create route and the v0.0.241 explicit-email-segment route. Only the
// latter may populate EmailAgentSegment.
type CreateAgentRequest struct {
	Name              string `json:"name"`
	EmailAgentSegment string `json:"email_agent_segment,omitempty"`
}

type createAgentBody struct {
	Name string `json:"name"`
}

type createAgentWithEmailSegmentBody struct {
	Name              string  `json:"name"`
	EmailAgentSegment *string `json:"email_agent_segment"`
}

// OperatorToken is safe token metadata shown in operator listings.
type OperatorToken struct {
	ID          string     `json:"id"`
	DisplayName string     `json:"display_name"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

// Operator is the API view of a human/admin operator principal.
type Operator struct {
	ID          string          `json:"id"`
	DisplayName string          `json:"display_name"`
	Role        string          `json:"role"`
	IsRoot      bool            `json:"is_root"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Tokens      []OperatorToken `json:"tokens"`
}

var (
	// ErrLastOperator signals a rejected delete that would leave the account
	// without any live operator.
	ErrLastOperator = errors.New("last operator")
	// ErrCannotDeleteSelf signals a rejected self-delete.
	ErrCannotDeleteSelf = errors.New("cannot delete self")
	// ErrCannotDeleteRoot signals a rejected root operator delete.
	ErrCannotDeleteRoot = errors.New("cannot delete root operator")
)

// ConfigFromEnv builds a Config from WITSELF_* env vars, defaulting to the
// canonical ports :8080 (api), :8081 (health), and :9090 (metrics).
func ConfigFromEnv() Config {
	return Config{
		APIAddr:     envconfig.RawOr(os.LookupEnv, "WITSELF_API_ADDR", ":8080"),
		HealthAddr:  envconfig.RawOr(os.LookupEnv, "WITSELF_HEALTH_ADDR", ":8081"),
		MetricsAddr: envconfig.RawOr(os.LookupEnv, "WITSELF_METRICS_ADDR", ":9090"),
	}
}

// Run binds the three listeners, serves until ctx is cancelled (or a listener
// fails), then shuts them down gracefully.
func Run(ctx context.Context, cfg Config) error {
	if err := cfg.AccountRequestBudget.Validate(); err != nil {
		return fmt.Errorf("account request budget: %w", err)
	}
	if cfg.AccountRequestBudget.Enabled && len(cfg.AccountRequestBudget.Plans) != 0 && cfg.GetAccountPlan == nil {
		return fmt.Errorf("account request budget: per-plan budgets need the account plan reader")
	}
	metrics := newRuntimeMetrics()
	instrumentedConfig := metrics.instrumentConfig(cfg)
	jobs := newAccountImportJobs(ctx, cfg.AccountImportJobConcurrency)
	defer jobs.cancel()
	instrumentedConfig.accountImportJobs = jobs
	validationJobs := newBackupValidationJobs(ctx, cfg.BackupValidationJobConcurrency, cfg.BackupValidationResultRetention)
	defer validationJobs.cancel()
	instrumentedConfig.backupValidationJobs = validationJobs
	defs := []struct {
		name, addr string
		handler    http.Handler
	}{
		{"api", cfg.APIAddr, metrics.instrument(apiMux(instrumentedConfig))},
		{"health", cfg.HealthAddr, runtimeHealthMux(cfg)},
		{"metrics", cfg.MetricsAddr, metricsMuxFor(
			metrics, cfg.ReadAgentEmailCellStorageMetrics, cfg.ReadSupportSLOMetrics,
			cfg.ReadIdentityCapacityMetrics, cfg.ReadAuditAppendMetrics, cfg.ReadSealedPlanePostureMetrics, cfg.ReadMemoryCurationCounters, cfg.ReadMemoryCurationQueueMetrics, cfg.ReadActivityMeteringFailures)},
	}

	type running struct {
		name string
		srv  *http.Server
		ln   net.Listener
	}
	var servers []running
	for _, d := range defs {
		ln, err := net.Listen("tcp", d.addr)
		if err != nil {
			listenerdiagnostic.Write(os.Stderr, "server", err)
			for _, r := range servers {
				_ = r.ln.Close()
			}
			return fmt.Errorf("%s listener %s: %w", d.name, d.addr, err)
		}
		servers = append(servers, running{
			name: d.name,
			srv:  &http.Server{Handler: d.handler, ReadHeaderTimeout: 5 * time.Second},
			ln:   ln,
		})
	}

	if cfg.LocalRuntimeReady != nil {
		if err := cfg.LocalRuntimeReady(ctx); err != nil {
			for _, running := range servers {
				_ = running.ln.Close()
			}
			return err
		}
	}
	errc := make(chan error, len(servers))
	for _, r := range servers {
		fmt.Fprintf(os.Stderr, "witself-server: %s listening on %s\n", r.name, r.ln.Addr())
		go func() {
			if err := r.srv.Serve(r.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("%s: %w", r.name, err)
			}
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	jobs.cancel()
	validationJobs.cancel()
	for _, r := range servers {
		_ = r.srv.Shutdown(shutCtx)
	}
	jobs.wait(shutCtx)
	validationJobs.wait(shutCtx)
	return runErr
}

const (
	strictTransportSecurityHeaderName  = "Strict-Transport-Security"
	strictTransportSecurityHeaderValue = "max-age=31536000; includeSubDomains"
	contentTypeOptionsHeaderName       = "X-Content-Type-Options"
	contentTypeOptionsHeaderValue      = "nosniff"
	referrerPolicyHeaderName           = "Referrer-Policy"
	referrerPolicyHeaderValue          = "no-referrer"
	cacheControlHeaderName             = "Cache-Control"
	authenticatedCacheControlValue     = "no-store"
)

// securityResponseHeaders applies the API's transport and content-handling
// policy without wrapping ResponseWriter, so streaming, flushing, and optional
// response-writer interfaces remain untouched.
func securityResponseHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(strictTransportSecurityHeaderName, strictTransportSecurityHeaderValue)
		w.Header().Set(contentTypeOptionsHeaderName, contentTypeOptionsHeaderValue)
		w.Header().Set(referrerPolicyHeaderName, referrerPolicyHeaderValue)
		next.ServeHTTP(w, r)
	})
}

// setAuthenticatedNoStoreDefault supplies the authenticated-response default.
// It deliberately runs before the route handler so an endpoint that sets an
// explicit Cache-Control policy later keeps that value.
func setAuthenticatedNoStoreDefault(w http.ResponseWriter) {
	if _, exists := w.Header()[http.CanonicalHeaderKey(cacheControlHeaderName)]; !exists {
		w.Header().Set(cacheControlHeaderName, authenticatedCacheControlValue)
	}
}

func apiMux(cfg Config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/version", func(w http.ResponseWriter, r *http.Request) {
		schemaVersion := store.SchemaVersion()
		if cfg.LocalRuntime {
			if cfg.AppliedSchemaVersion == nil {
				writeJSONError(w, http.StatusServiceUnavailable, "database schema version unavailable")
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			var err error
			schemaVersion, err = cfg.AppliedSchemaVersion(ctx)
			if err != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "database schema version unavailable")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(
			w,
			"{\"schema_version\":\"witself.v0\",\"version\":%q,\"commit\":%q,\"date\":%q,\"account_evacuation_protocol\":%d,\"account_provision_protocol\":%d,\"store_schema_version\":%d,\"backup_validation_protocol\":%d}\n",
			version.Version, version.Commit, version.Date,
			AccountEvacuationProtocolVersion,
			AccountProvisionProtocolVersion, schemaVersion,
			BackupValidationProtocolVersion,
		)
	})
	agentEmailReceive := cfg.AgentEmailReceive
	if !agentEmailReceive.Enabled {
		agentEmailReceive = cfg.AgentEmailPilot
	}
	agentEmailPilotSupported := agentEmailReceive.Enabled &&
		ValidateAgentEmailReceiveConfig(agentEmailReceive) == nil
	if agentEmailPilotSupported && cfg.IngestAgentEmailPilot != nil {
		// This route intentionally does not share bearer authentication with the
		// public API. Its sole authority is the verified Ed25519 relay envelope.
		mux.HandleFunc("POST /v1/internal/agent-email:ingest",
			agentEmailIngestHandler(agentEmailReceive, cfg.IngestAgentEmailPilot))
	}
	if validAgentEmailProviderEventToken(cfg.AgentEmailProviderEventToken) && cfg.ApplyAgentEmailOutboundProviderEvent != nil {
		registerAgentEmailOutboundProviderEventRoute(
			mux, cfg.AgentEmailProviderEventToken,
			cfg.ApplyAgentEmailOutboundProviderEvent,
		)
	}
	memoryCurationSupported := cfg.AuthenticatePrincipal != nil &&
		cfg.RequestMemoryCuration != nil && cfg.ListMemoryCurationRequests != nil &&
		cfg.GetMemoryCurationRequest != nil && cfg.StartMemoryCuration != nil &&
		cfg.GetMemoryCurationRun != nil && cfg.GetMemoryCurationRunInputs != nil &&
		cfg.GetMemoryCurationPlan != nil &&
		cfg.RenewMemoryCuration != nil && cfg.PlanMemoryCuration != nil &&
		cfg.ApplyMemoryCuration != nil && cfg.CancelMemoryCuration != nil &&
		cfg.AbandonMemoryCuration != nil && cfg.RollbackMemoryCuration != nil &&
		cfg.GetMemoryCurationStatus != nil
	mux.HandleFunc("/v1/capabilities", capabilitiesHandler(cfg))
	if cfg.Login != nil {
		mux.HandleFunc("POST /v1/auth/bootstrap", bootstrapLoginHandler(cfg.Login))
	}
	hasProvisioning := cfg.ProvisionAccountExact != nil ||
		cfg.ProvisionAccount != nil
	if cfg.ProvisionToken != "" && hasProvisioning {
		if cfg.ProvisionAccountExact != nil {
			mux.HandleFunc(
				"POST /v1/accounts:provision-exact",
				provisionAccountHandler(
					cfg.ProvisionToken, cfg.ProvisionAccountExact,
				),
			)
		}
		if cfg.ProvisionAccount != nil {
			mux.HandleFunc(
				"POST /v1/accounts",
				legacyProvisionAccountHandler(
					cfg.ProvisionToken, cfg.ProvisionAccount,
				),
			)
		}
		if cfg.GetPlacementPolicySystem != nil || cfg.GetAccountPlan != nil ||
			cfg.GetAgentEmailRealmAlias != nil || cfg.GetAgentEmailRealmAliasTarget != nil ||
			cfg.ListAgentEmailRealmAliases != nil ||
			cfg.GetAgentEmailCustomDomainRoute != nil ||
			cfg.GetRealmEmailRouteLifecycle != nil ||
			cfg.ListRealmEmailRouteLifecycles != nil {
			mux.HandleFunc("GET /v1/accounts/", accountSystemGetHandler(cfg))
		}
		if cfg.SetPlacementPolicySystem != nil {
			mux.HandleFunc("PATCH /v1/accounts/", accountPlacementPolicySystemSetHandler(cfg.ProvisionToken, cfg.SetPlacementPolicySystem))
		}
	}
	hasAccountLifecycle := cfg.ProvisionToken != "" && hasProvisioning &&
		(cfg.ReapAccount != nil || cfg.ActivateAccount != nil ||
			cfg.AccountContact != nil || cfg.RecoverAccount != nil ||
			cfg.UpdateAccountEmail != nil || cfg.SuspendAccountSystem != nil ||
			cfg.BeginAccountEvacuation != nil ||
			cfg.AbortAccountEvacuation != nil ||
			cfg.FinalizeAccountEvacuation != nil ||
			cfg.StreamAccountExport != nil ||
			cfg.ImportAccountArchive != nil ||
			cfg.ResumeAccountSystem != nil || cfg.LogAccountEvent != nil ||
			cfg.SetAccountPlan != nil || cfg.CheckAccountPlanFit != nil ||
			cfg.ApplyAccountPlanIfFits != nil ||
			cfg.OpenEmailTicket != nil || cfg.ReplyEmailTicket != nil ||
			cfg.ApplyAgentEmailRealmAlias != nil ||
			cfg.ApplyAgentEmailCustomDomainRoute != nil ||
			cfg.PrepareRealmEmailRouteRetirement != nil ||
			cfg.CommitRealmEmailRouteRetirement != nil)
	hasAccountBackup := cfg.BackupToken != "" &&
		(cfg.StreamAccountBackup != nil ||
			(cfg.BackupValidationEnabled &&
				cfg.ValidateAccountBackup != nil))
	if hasAccountLifecycle || hasAccountBackup {
		lifecycleHandler := accountLifecycleHandler(cfg)
		backupHandler := accountBackupHandler(cfg)
		mux.HandleFunc("POST /v1/accounts/", func(
			w http.ResponseWriter,
			r *http.Request,
		) {
			_, exportBackup := pathActionID(
				r.URL.Path, "/v1/accounts/", "export-backup",
			)
			_, validateBackup := pathActionID(
				r.URL.Path, "/v1/accounts/", "validate-backup",
			)
			_, restoreBackup := pathActionID(
				r.URL.Path, "/v1/accounts/", "restore-backup",
			)
			_, startValidation := pathActionID(
				r.URL.Path, "/v1/accounts/", "start-validate-backup",
			)
			_, validationStatus := pathActionID(
				r.URL.Path, "/v1/accounts/", "validate-backup-status",
			)
			if exportBackup || validateBackup || restoreBackup || startValidation || validationStatus {
				// Always send backup-shaped paths through the backup handler.
				// It returns 404 before authentication when a route is gated
				// off, and never lets ProvisionToken authorize backup work.
				backupHandler(w, r)
				return
			}
			if !hasAccountLifecycle {
				http.NotFound(w, r)
				return
			}
			lifecycleHandler(w, r)
		})
	}
	if cfg.Authenticate != nil {
		if cfg.StreamAccountSelf != nil {
			mux.HandleFunc("GET /v1/export", accountSelfExportHandler(
				cfg.Authenticate,
				cfg.StreamAccountSelf,
				cfg.ReportAccountExportFailure,
				cfg,
			))
		}
		whoami := whoamiHandler(cfg.Authenticate, cfg.GetOperatorAccountRole)
		mux.HandleFunc("GET /v1/whoami", whoami)
		mux.HandleFunc("GET /v1/auth/whoami", whoami)
		if cfg.CreateRealm != nil {
			mux.HandleFunc("POST /v1/realms", createRealmHandler(cfg.Authenticate, cfg.CreateRealm))
		}
		if cfg.ListRealms != nil {
			mux.HandleFunc("GET /v1/realms", listRealmsHandler(cfg.Authenticate, cfg.ListRealms))
		}
		if cfg.DeleteRealm != nil {
			mux.HandleFunc("DELETE /v1/realms/{realm}", deleteRealmHandler(cfg.Authenticate, cfg.DeleteRealm))
		}
		if cfg.CreateAgent != nil {
			mux.HandleFunc("POST /v1/realms/{realm}/agents", createAgentHandler(cfg.Authenticate, cfg.CreateAgent))
			mux.HandleFunc(
				"POST /v1/realms/{realm}/agents:with-email-segment",
				createAgentWithEmailSegmentHandler(cfg.Authenticate, cfg.CreateAgent),
			)
		}
		if cfg.ListAgents != nil {
			mux.HandleFunc("GET /v1/realms/{realm}/agents", listAgentsHandler(cfg.Authenticate, cfg.ListAgents))
		}
		if cfg.DeleteAgent != nil {
			mux.HandleFunc("DELETE /v1/realms/{realm}/agents/{agent}", deleteAgentHandler(cfg.Authenticate, cfg.DeleteAgent))
		}
		if cfg.CreateAgentToken != nil {
			mux.HandleFunc("POST /v1/agents/{agent}/tokens", createAgentTokenHandler(cfg.Authenticate, cfg.CreateAgentToken))
		}
		if cfg.CreateCuratorToken != nil {
			mux.HandleFunc("POST /v1/agents/{agent}/curator-tokens", createCuratorTokenHandler(cfg.Authenticate, cfg.CreateCuratorToken))
		}
		if cfg.CreateOperatorToken != nil {
			mux.HandleFunc("POST /v1/operators/self/tokens", createOperatorTokenHandler(cfg.Authenticate, cfg.CreateOperatorToken))
		}
		if cfg.ListAccountEvents != nil {
			mux.HandleFunc("GET /v1/account/events", listAccountEventsHandler(cfg.Authenticate, cfg.ListAccountEvents))
		}
		if cfg.ListOperators != nil {
			mux.HandleFunc("GET /v1/operators", listOperatorsHandler(cfg.Authenticate, cfg.ListOperators))
		}
		if cfg.CreateOperator != nil {
			mux.HandleFunc("POST /v1/operators", createOperatorHandler(cfg.Authenticate, cfg.CreateOperator))
		}
		if cfg.DeleteOperator != nil {
			mux.HandleFunc("DELETE /v1/operators/{operator}", deleteOperatorHandler(cfg.Authenticate, cfg.DeleteOperator))
		}
		if cfg.RevokeToken != nil {
			mux.HandleFunc("POST /v1/tokens/", revokeTokenHandler(cfg.Authenticate, cfg.RevokeToken))
		}
		if cfg.CloseAccount != nil {
			mux.HandleFunc("POST /v1/account:close", closeAccountHandler(cfg.Authenticate, cfg.CloseAccount))
		}
		if cfg.CheckAccountClose != nil {
			mux.HandleFunc("GET /v1/account/close-eligibility", accountCloseEligibilityHandler(cfg.Authenticate, cfg.CheckAccountClose))
		}
		if cfg.GetAccount != nil {
			mux.HandleFunc("GET /v1/account", getAccountHandler(cfg.Authenticate, cfg.GetAccount))
		}
		if cfg.RenameAccount != nil {
			mux.HandleFunc("POST /v1/account:rename", renameAccountHandler(cfg.Authenticate, cfg.RenameAccount))
		}
		if cfg.GetPlacementPolicy != nil {
			mux.HandleFunc("GET /v1/account/placement-policy", getPlacementPolicyHandler(cfg.Authenticate, cfg.GetPlacementPolicy))
		}
		if cfg.SetPlacementPolicy != nil {
			mux.HandleFunc("PATCH /v1/account/placement-policy", setPlacementPolicyHandler(cfg.Authenticate, cfg.SetPlacementPolicy))
		}
		if cfg.SuspendAccountOwner != nil {
			mux.HandleFunc("POST /v1/account:suspend", suspendAccountHandler(cfg.Authenticate, cfg.SuspendAccountOwner))
		}
		if cfg.ResumeAccountOwner != nil {
			mux.HandleFunc("POST /v1/account:resume", resumeAccountHandler(cfg.Authenticate, cfg.ResumeAccountOwner))
		}
		if cfg.OpenSupportTicket != nil {
			mux.HandleFunc("POST /v1/support/tickets", openSupportTicketHandler(cfg.Authenticate, cfg.OpenSupportTicket))
		}
		if cfg.ListSupportTickets != nil {
			mux.HandleFunc("GET /v1/support/tickets", listSupportTicketsHandler(cfg.Authenticate, cfg.ListSupportTickets))
		}
		if cfg.GetSupportTicket != nil {
			mux.HandleFunc("GET /v1/support/tickets/{ticket}", getSupportTicketHandler(cfg.Authenticate, cfg.GetSupportTicket))
		}
		if cfg.ReplySupportTicket != nil {
			mux.HandleFunc("POST /v1/support/tickets/{ticket}/messages", replySupportTicketHandler(cfg.Authenticate, cfg.ReplySupportTicket))
		}
		if cfg.ChangeSupportTicketState != nil {
			mux.HandleFunc("PATCH /v1/support/tickets/{ticket}/state", changeSupportTicketStateHandler(cfg.Authenticate, cfg.ChangeSupportTicketState))
		}
		if cfg.GetAgentAvatar != nil {
			mux.HandleFunc("GET /v1/agents/{agent}/avatar", getAgentAvatarHandler(cfg.Authenticate, cfg.GetAgentAvatar))
		}
		if cfg.GetAgentAvatarHistory != nil {
			mux.HandleFunc("GET /v1/agents/{agent}/avatar/history", getAgentAvatarHistoryHandler(cfg.Authenticate, cfg.GetAgentAvatarHistory))
		}
		if cfg.GetAgentAvatarVersion != nil {
			mux.HandleFunc("GET /v1/agents/{agent}/avatar/versions/{version}", getAgentAvatarVersionHandler(cfg.Authenticate, cfg.GetAgentAvatarVersion))
		}
		if cfg.ProposeAgentAvatar != nil {
			mux.HandleFunc("POST /v1/agents/{agent}/avatar/proposals", proposeAgentAvatarHandler(cfg.Authenticate, cfg.ProposeAgentAvatar))
		}
		if cfg.ActivateAgentAvatar != nil {
			mux.HandleFunc("POST /v1/agents/{agent}/avatar:activate", activateAgentAvatarHandler(cfg.Authenticate, cfg.ActivateAgentAvatar))
		}
		if cfg.RejectAgentAvatar != nil {
			mux.HandleFunc("POST /v1/agents/{agent}/avatar:reject", rejectAgentAvatarHandler(cfg.Authenticate, cfg.RejectAgentAvatar))
		}
		if cfg.RollbackAgentAvatar != nil {
			mux.HandleFunc("POST /v1/agents/{agent}/avatar:rollback", rollbackAgentAvatarHandler(cfg.Authenticate, cfg.RollbackAgentAvatar))
		}
		if cfg.ResetAgentAvatar != nil {
			mux.HandleFunc("POST /v1/agents/{agent}/avatar:reset", resetAgentAvatarHandler(cfg.Authenticate, cfg.ResetAgentAvatar))
		}
		if cfg.UpdateAgentAvatarPolicy != nil {
			mux.HandleFunc("PATCH /v1/agents/{agent}/avatar-policy", updateAgentAvatarPolicyHandler(cfg.Authenticate, cfg.UpdateAgentAvatarPolicy))
		}
		if cfg.UpdateAgentAvatarQuota != nil {
			mux.HandleFunc("PATCH /v1/agents/{agent}/avatar-quota", updateAgentAvatarQuotaHandler(cfg.Authenticate, cfg.UpdateAgentAvatarQuota))
		}
		if cfg.GetRealmAvatarStyle != nil {
			mux.HandleFunc("GET /v1/realms/{realm}/avatar-style", getRealmAvatarStyleHandler(cfg.Authenticate, cfg.GetRealmAvatarStyle))
		}
		if cfg.CreateRealmAvatarStyleVersion != nil {
			mux.HandleFunc("POST /v1/realms/{realm}/avatar-style/versions", createRealmAvatarStyleVersionHandler(cfg.Authenticate, cfg.CreateRealmAvatarStyleVersion))
		}
		if agentEmailPilotSupported {
			if cfg.GetAgentEmailReceiveControl != nil {
				mux.HandleFunc("GET /v1/agents/{agent}/email-receive", getAgentEmailReceiveControlHandler(
					cfg.Authenticate, cfg.GetAgentEmailReceiveControl))
			}
			if cfg.SetAgentEmailReceiveControl != nil {
				mux.HandleFunc("PATCH /v1/agents/{agent}/email-receive", setAgentEmailReceiveControlHandler(
					cfg.Authenticate, cfg.SetAgentEmailReceiveControl))
			}
			if cfg.GetRealmEmailReceiveControl != nil {
				mux.HandleFunc("GET /v1/realms/{realm}/email-receive", getRealmAgentEmailReceiveControlHandler(
					cfg.Authenticate, cfg.GetRealmEmailReceiveControl))
			}
			if cfg.SetRealmEmailReceiveControl != nil {
				mux.HandleFunc("PATCH /v1/realms/{realm}/email-receive", setRealmAgentEmailReceiveControlHandler(
					cfg.Authenticate, cfg.SetRealmEmailReceiveControl))
			}
		}
		if cfg.GetAgentEmailSendControl != nil {
			mux.HandleFunc("GET /v1/agents/{agent}/email-send", getAgentEmailSendControlHandler(
				cfg.Authenticate, cfg.GetAgentEmailSendControl))
		}
		if cfg.SetAgentEmailSendControl != nil {
			mux.HandleFunc("PATCH /v1/agents/{agent}/email-send", setAgentEmailSendControlHandler(
				cfg.Authenticate, cfg.SetAgentEmailSendControl))
		}
		if cfg.GetRealmEmailSendControl != nil {
			mux.HandleFunc("GET /v1/realms/{realm}/email-send", getRealmAgentEmailSendControlHandler(
				cfg.Authenticate, cfg.GetRealmEmailSendControl))
		}
		if cfg.SetRealmEmailSendControl != nil {
			mux.HandleFunc("PATCH /v1/realms/{realm}/email-send", setRealmAgentEmailSendControlHandler(
				cfg.Authenticate, cfg.SetRealmEmailSendControl))
		}
	}
	if cfg.AuthenticatePrincipal != nil {
		mux.HandleFunc("GET /v1/self", selfHandler(
			cfg.AuthenticatePrincipal,
			cfg.GetSelfFacts,
			cfg.GetSelfFactsObservational,
			cfg.CountSelfFacts,
			cfg.GetFactLimitStatus,
			cfg.GetSelfMemories,
			cfg.CountSelfMemories,
			cfg.GetMemoryLimitStatus,
			cfg.GetSelfMemoryCheckpoint,
			cfg.GetSelfMessageCheckpoint,
			agentEmailReceive,
			cfg.RequireAgentEmailEntitlement,
			cfg.GetSelfAgentEmailCheckpoint,
			cfg.GetSelfAvatarCheckpoint,
			cfg.GetSelfPlanEntitlements,
			cfg.metrics,
		))
		if cfg.ListSelfPeers != nil {
			mux.HandleFunc("GET /v1/self/peers", selfPeersHandler(cfg.AuthenticatePrincipal, cfg.ListSelfPeers))
		}
		if cfg.TouchAgentActivity != nil {
			mux.HandleFunc("POST /v1/self/activity", touchAgentActivityHandler(cfg.AuthenticatePrincipal, cfg.TouchAgentActivity))
		}
		if cfg.GetDashboardPreferences != nil {
			mux.HandleFunc("GET /v1/self/dashboard-preferences", getDashboardPreferencesHandler(cfg.AuthenticatePrincipal, cfg.GetDashboardPreferences))
		}
		if cfg.PutDashboardPreferences != nil {
			mux.HandleFunc("PUT /v1/self/dashboard-preferences", putDashboardPreferencesHandler(cfg.AuthenticatePrincipal, cfg.PutDashboardPreferences))
		}
		if cfg.RegisterVaultKey != nil {
			mux.HandleFunc("POST /v1/vault/key-epochs", registerVaultKeyHandler(cfg.AuthenticatePrincipal, cfg.RegisterVaultKey))
		}
		if cfg.GetCurrentVaultKey != nil {
			mux.HandleFunc("GET /v1/vault/key-epochs/current", getCurrentVaultKeyHandler(cfg.AuthenticatePrincipal, cfg.GetCurrentVaultKey))
		}
		if cfg.CreateVaultKeyEnrollment != nil {
			mux.HandleFunc("POST /v1/vault/enrollments", createVaultKeyEnrollmentHandler(cfg.AuthenticatePrincipal, cfg.CreateVaultKeyEnrollment))
		}
		if cfg.ListVaultKeyEnrollments != nil {
			mux.HandleFunc("GET /v1/vault/enrollments", listVaultKeyEnrollmentsHandler(cfg.AuthenticatePrincipal, cfg.ListVaultKeyEnrollments))
		}
		if cfg.GetVaultKeyEnrollment != nil {
			mux.HandleFunc("GET /v1/vault/enrollments/{enrollment}", getVaultKeyEnrollmentHandler(cfg.AuthenticatePrincipal, cfg.GetVaultKeyEnrollment))
		}
		if cfg.ApproveVaultKeyEnrollment != nil || cfg.ReceiveVaultKeyEnrollment != nil ||
			cfg.ConsumeVaultKeyEnrollment != nil || cfg.CancelVaultKeyEnrollment != nil {
			mux.HandleFunc("POST /v1/vault/enrollments/{action}", vaultKeyEnrollmentActionHandler(
				cfg.AuthenticatePrincipal, cfg.ApproveVaultKeyEnrollment, cfg.ReceiveVaultKeyEnrollment,
				cfg.ConsumeVaultKeyEnrollment, cfg.CancelVaultKeyEnrollment))
		}
		if cfg.StartVaultKeyRotation != nil {
			mux.HandleFunc("POST /v1/vault/rotations", startVaultKeyRotationHandler(
				cfg.AuthenticatePrincipal, cfg.StartVaultKeyRotation))
		}
		if cfg.GetOpenVaultKeyRotation != nil {
			mux.HandleFunc("GET /v1/vault/rotations/open", getOpenVaultKeyRotationHandler(
				cfg.AuthenticatePrincipal, cfg.GetOpenVaultKeyRotation))
		}
		if cfg.GetVaultKeyRotation != nil {
			mux.HandleFunc("GET /v1/vault/rotations/{rotation}", getVaultKeyRotationHandler(
				cfg.AuthenticatePrincipal, cfg.GetVaultKeyRotation))
		}
		if cfg.ListVaultKeyRotationItems != nil {
			mux.HandleFunc("GET /v1/vault/rotations/{rotation}/items", listVaultKeyRotationItemsHandler(
				cfg.AuthenticatePrincipal, cfg.ListVaultKeyRotationItems))
		}
		if cfg.StageVaultKeyRotation != nil || cfg.CommitVaultKeyRotation != nil || cfg.CancelVaultKeyRotation != nil {
			mux.HandleFunc("POST /v1/vault/rotations/{action}", vaultKeyRotationActionHandler(
				cfg.AuthenticatePrincipal, cfg.StageVaultKeyRotation,
				cfg.CommitVaultKeyRotation, cfg.CancelVaultKeyRotation))
		}
		if cfg.CreateSecret != nil {
			mux.HandleFunc("POST /v1/secrets", createSecretHandler(cfg.AuthenticatePrincipal, cfg.CreateSecret))
		}
		if cfg.GetSecretLimitStatus != nil {
			mux.HandleFunc("GET /v1/secrets:status", secretLimitStatusHandler(
				cfg.AuthenticatePrincipal, cfg.GetSecretLimitStatus))
		}
		if cfg.ListSecrets != nil {
			mux.HandleFunc("GET /v1/secrets", listSecretsHandler(cfg.AuthenticatePrincipal, cfg.ListSecrets))
		}
		if cfg.GetSecret != nil {
			mux.HandleFunc("GET /v1/secrets/{secret}", getSecretHandler(cfg.AuthenticatePrincipal, cfg.GetSecret))
		}
		if cfg.ArchiveSecret != nil || cfg.RestoreSecret != nil || cfg.DeleteSecret != nil {
			mux.HandleFunc("POST /v1/secrets/{action}", secretLifecycleHandler(
				cfg.AuthenticatePrincipal, cfg.ArchiveSecret, cfg.RestoreSecret,
				cfg.DeleteSecret))
		}
		if cfg.AccessSecretField != nil {
			mux.HandleFunc("POST /v1/secrets/{secret}/fields/{action}", accessSecretFieldHandler(cfg.AuthenticatePrincipal, cfg.AccessSecretField))
		}
		if cfg.GetSelfAvatar != nil {
			mux.HandleFunc("GET /v1/self/avatar", getSelfAvatarHandler(cfg.AuthenticatePrincipal, cfg.GetSelfAvatar))
		}
		if cfg.GetSelfAvatarHistory != nil {
			mux.HandleFunc("GET /v1/self/avatar/history", getSelfAvatarHistoryHandler(cfg.AuthenticatePrincipal, cfg.GetSelfAvatarHistory))
		}
		if cfg.GetSelfAvatarVersion != nil {
			mux.HandleFunc("GET /v1/self/avatar/versions/{version}", getSelfAvatarVersionHandler(cfg.AuthenticatePrincipal, cfg.GetSelfAvatarVersion))
		}
		if cfg.GetSelfAvatarStyle != nil {
			mux.HandleFunc("GET /v1/self/avatar/style", getSelfAvatarStyleHandler(cfg.AuthenticatePrincipal, cfg.GetSelfAvatarStyle))
		}
		if cfg.ProposeSelfAvatar != nil {
			mux.HandleFunc("POST /v1/self/avatar/proposals", proposeSelfAvatarHandler(cfg.AuthenticatePrincipal, cfg.ProposeSelfAvatar))
		}
		if cfg.ActivateSelfAvatar != nil {
			mux.HandleFunc("POST /v1/self/avatar:activate", activateSelfAvatarHandler(cfg.AuthenticatePrincipal, cfg.ActivateSelfAvatar))
		}
		if cfg.RollbackSelfAvatar != nil {
			mux.HandleFunc("POST /v1/self/avatar:rollback", rollbackSelfAvatarHandler(cfg.AuthenticatePrincipal, cfg.RollbackSelfAvatar))
		}
		if cfg.ResetSelfAvatar != nil {
			mux.HandleFunc("POST /v1/self/avatar:reset", resetSelfAvatarHandler(cfg.AuthenticatePrincipal, cfg.ResetSelfAvatar))
		}
		if cfg.ReportSelfAvatarGenerationFailure != nil {
			mux.HandleFunc("POST /v1/self/avatar:generation-failed", avatarGenerationFailureHandler(cfg.AuthenticatePrincipal, cfg.ReportSelfAvatarGenerationFailure))
		}
		if memoryCurationSupported {
			mux.HandleFunc("GET /v1/memory-curation-preflight", getMemoryCurationPreflightHandler(
				cfg.AuthenticatePrincipal, cfg.GetMemoryLimitStatus))
		}
		if cfg.CaptureMemory != nil {
			mux.HandleFunc("POST /v1/memories", captureMemoryHandler(cfg.AuthenticatePrincipal, cfg.CaptureMemory))
		}
		if cfg.ListMemories != nil {
			mux.HandleFunc("GET /v1/memories", listMemoriesHandler(cfg.AuthenticatePrincipal, cfg.ListMemories))
		}
		if cfg.RecallMemories != nil {
			mux.HandleFunc("POST /v1/memories:recall", recallMemoriesHandler(cfg.AuthenticatePrincipal, cfg.RecallMemories))
		}
		if cfg.GetMemoryLimitStatus != nil {
			mux.HandleFunc("GET /v1/memories:status", memoryLimitStatusHandler(cfg.AuthenticatePrincipal, cfg.GetMemoryLimitStatus))
		}
		if cfg.GetFactLimitStatus != nil {
			mux.HandleFunc("GET /v1/facts:status", factLimitStatusHandler(cfg.AuthenticatePrincipal, cfg.GetFactLimitStatus))
		}
		if cfg.GetMemory != nil {
			mux.HandleFunc("GET /v1/memories/{memory}", getMemoryHandler(cfg.AuthenticatePrincipal, cfg.GetMemory))
		}
		if cfg.GetMemoryHistory != nil {
			mux.HandleFunc("GET /v1/memories/{memory}/history", memoryHistoryHandler(cfg.AuthenticatePrincipal, cfg.GetMemoryHistory))
		}
		if cfg.AdjustMemory != nil {
			mux.HandleFunc("PATCH /v1/memories/{memory}", adjustMemoryHandler(cfg.AuthenticatePrincipal, cfg.AdjustMemory))
		}
		if cfg.SupersedeMemory != nil {
			mux.HandleFunc("POST /v1/memories/{memory}/supersede", supersedeMemoryHandler(cfg.AuthenticatePrincipal, cfg.SupersedeMemory))
		}
		if cfg.ForgetMemory != nil || cfg.RestoreMemory != nil || cfg.ReactivateMemory != nil {
			mux.HandleFunc("POST /v1/memories/{action}", memoryLifecycleHandler(cfg.AuthenticatePrincipal,
				cfg.ForgetMemory, cfg.RestoreMemory, cfg.ReactivateMemory))
		}
		if cfg.ResolveMemoryEvidence != nil {
			mux.HandleFunc("POST /v1/memory-evidence/{evidence}/resolution", resolveMemoryEvidenceHandler(cfg.AuthenticatePrincipal, cfg.ResolveMemoryEvidence))
		}
		if cfg.DeleteMemory != nil {
			mux.HandleFunc("DELETE /v1/memories/{memory}", deleteMemoryHandler(cfg.AuthenticatePrincipal, cfg.DeleteMemory))
		}
		if cfg.CreateMemoryVectorProfile != nil {
			mux.HandleFunc("POST /v1/memory-vector-profiles", createMemoryVectorProfileHandler(cfg.AuthenticatePrincipal, cfg.CreateMemoryVectorProfile))
		}
		if cfg.ListMemoryVectorProfiles != nil {
			mux.HandleFunc("GET /v1/memory-vector-profiles", listMemoryVectorProfilesHandler(cfg.AuthenticatePrincipal, cfg.ListMemoryVectorProfiles))
		}
		if cfg.PutMemoryVector != nil {
			mux.HandleFunc("POST /v1/memory-vectors", putMemoryVectorHandler(cfg.AuthenticatePrincipal, cfg.PutMemoryVector))
		}
		if cfg.RequestMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-requests", requestMemoryCurationHandler(cfg.AuthenticatePrincipal, cfg.RequestMemoryCuration))
		}
		if cfg.ListMemoryCurationRequests != nil {
			mux.HandleFunc("GET /v1/memory-curation-requests", listMemoryCurationRequestsHandler(cfg.AuthenticatePrincipal, cfg.ListMemoryCurationRequests))
		}
		if cfg.GetMemoryCurationRequest != nil {
			mux.HandleFunc("GET /v1/memory-curation-requests/{request}", getMemoryCurationRequestHandler(cfg.AuthenticatePrincipal, cfg.GetMemoryCurationRequest))
		}
		if cfg.StartMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-requests/{request}/start", startMemoryCurationHandler(cfg.AuthenticatePrincipal, cfg.StartMemoryCuration))
		}
		if cfg.GetMemoryCurationRun != nil {
			mux.HandleFunc("GET /v1/memory-curation-runs/{run}", getMemoryCurationRunHandler(cfg.AuthenticatePrincipal, cfg.GetMemoryCurationRun))
		}
		if cfg.GetMemoryCurationRunInputs != nil {
			mux.HandleFunc("GET /v1/memory-curation-runs/{run}/inputs", getMemoryCurationRunInputsHandler(cfg.AuthenticatePrincipal, cfg.GetMemoryCurationRunInputs))
		}
		if cfg.GetMemoryCurationPlan != nil {
			mux.HandleFunc("GET /v1/memory-curation-runs/{run}/plan", getMemoryCurationPlanHandler(cfg.AuthenticatePrincipal, cfg.GetMemoryCurationPlan))
		}
		if cfg.RenewMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-runs/{run}/renew", renewMemoryCurationHandler(cfg.AuthenticatePrincipal, cfg.RenewMemoryCuration))
		}
		if cfg.PlanMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-runs/{run}/plan", planMemoryCurationHandler(cfg.AuthenticatePrincipal, cfg.PlanMemoryCuration))
		}
		if cfg.ApplyMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-runs/{run}/apply", applyMemoryCurationHandler(cfg.AuthenticatePrincipal, cfg.ApplyMemoryCuration))
		}
		if cfg.CancelMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-runs/{run}/cancel", finishMemoryCurationHandler(cfg.AuthenticatePrincipal, memoryCurationPermissionCancel, cfg.CancelMemoryCuration))
		}
		if cfg.AbandonMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-runs/{run}/abandon", finishMemoryCurationHandler(cfg.AuthenticatePrincipal, memoryCurationPermissionAbandon, cfg.AbandonMemoryCuration))
		}
		if cfg.RollbackMemoryCuration != nil {
			mux.HandleFunc("POST /v1/memory-curation-runs/{run}/rollback", rollbackMemoryCurationHandler(cfg.AuthenticatePrincipal, cfg.RollbackMemoryCuration))
		}
		if cfg.GetMemoryCurationStatus != nil {
			mux.HandleFunc("GET /v1/memory-curation-status", getMemoryCurationStatusHandler(cfg.AuthenticatePrincipal, cfg.GetMemoryCurationStatus))
		}
		if cfg.SetFact != nil {
			mux.HandleFunc("POST /v1/facts", setFactHandler(cfg.AuthenticatePrincipal, cfg.SetFact))
		}
		if cfg.DeleteFact != nil {
			mux.HandleFunc("DELETE /v1/facts", deleteFactHandler(cfg.AuthenticatePrincipal, cfg.DeleteFact))
			mux.HandleFunc("DELETE /v1/facts/{fact}", deleteFactHandler(cfg.AuthenticatePrincipal, cfg.DeleteFact))
		}
		if cfg.GetFact != nil && cfg.ListFacts != nil {
			mux.HandleFunc("GET /v1/facts", factsReadHandler(
				cfg.AuthenticatePrincipal,
				cfg.GetFact,
				cfg.GetFactObservational,
				cfg.ListFacts,
				cfg.ListFactsObservational,
			))
		}
		if cfg.GetFactHistory != nil {
			mux.HandleFunc("GET /v1/facts/{fact}/history", factHistoryHandler(cfg.AuthenticatePrincipal, cfg.GetFactHistory))
		}
		if cfg.UpcomingFacts != nil {
			mux.HandleFunc("GET /v1/fact-occurrences", upcomingFactsHandler(
				cfg.AuthenticatePrincipal,
				cfg.UpcomingFacts,
				cfg.UpcomingFactsObservational,
			))
		}
		if cfg.ProposeFact != nil {
			mux.HandleFunc("POST /v1/fact-candidates", proposeFactHandler(cfg.AuthenticatePrincipal, cfg.ProposeFact))
		}
		if cfg.ListFactCandidates != nil {
			mux.HandleFunc("GET /v1/fact-candidates", listFactCandidatesHandler(cfg.AuthenticatePrincipal, cfg.ListFactCandidates))
		}
		if cfg.GetFactCandidate != nil {
			mux.HandleFunc("GET /v1/fact-candidates/{candidate}", getFactCandidateHandler(cfg.AuthenticatePrincipal, cfg.GetFactCandidate))
		}
		if cfg.ConfirmFactCandidate != nil && cfg.RejectFactCandidate != nil {
			mux.HandleFunc("POST /v1/fact-candidates/{action}", factCandidateActionHandler(cfg.AuthenticatePrincipal, cfg.ConfirmFactCandidate, cfg.RejectFactCandidate))
		}
		if cfg.UpsertFactSubject != nil {
			mux.HandleFunc("PUT /v1/fact-subjects/{subject}", upsertFactSubjectHandler(cfg.AuthenticatePrincipal, cfg.UpsertFactSubject))
		}
		if cfg.AddFactSubjectAlias != nil {
			mux.HandleFunc("POST /v1/fact-subjects/{subject}/aliases", addFactSubjectAliasHandler(cfg.AuthenticatePrincipal, cfg.AddFactSubjectAlias))
		}
		if cfg.ListFactSubjects != nil {
			mux.HandleFunc("GET /v1/fact-subjects", listFactSubjectsHandler(cfg.AuthenticatePrincipal, cfg.ListFactSubjects))
		}
		if cfg.GetActivity != nil {
			mux.HandleFunc("GET /v1/activity", activityHandler(cfg.AuthenticatePrincipal, cfg.GetActivity))
		}
		if cfg.GetUsage != nil {
			mux.HandleFunc("GET /v1/usage", usageHandler(cfg.AuthenticatePrincipal, cfg.GetUsage))
		}
		if cfg.CreateTranscript != nil {
			mux.HandleFunc("POST /v1/transcripts", createTranscriptHandler(cfg.AuthenticatePrincipal, cfg.CreateTranscript))
		}
		if cfg.ListTranscripts != nil {
			mux.HandleFunc("GET /v1/transcripts", listTranscriptsHandler(cfg.AuthenticatePrincipal, cfg.ListTranscripts))
		}
		if cfg.GetTranscriptPage != nil {
			mux.HandleFunc("GET /v1/transcripts/{transcript}", getTranscriptPageHandler(
				cfg.AuthenticatePrincipal,
				cfg.GetTranscriptPage,
				cfg.GetTranscriptPageObservational,
			))
		} else if cfg.GetTranscript != nil {
			mux.HandleFunc("GET /v1/transcripts/{transcript}", getTranscriptHandler(cfg.AuthenticatePrincipal, cfg.GetTranscript))
		}
		if cfg.AppendTranscriptEntry != nil {
			mux.HandleFunc("POST /v1/transcripts/{transcript}/entries", appendTranscriptEntryHandler(cfg.AuthenticatePrincipal, cfg.AppendTranscriptEntry))
		}
		if cfg.AppendTranscriptEntries != nil {
			mux.HandleFunc("POST /v1/transcripts/{transcript}/entries:batch", appendTranscriptEntriesHandler(cfg.AuthenticatePrincipal, cfg.AppendTranscriptEntries, os.Stderr))
		}
		if cfg.RedactTranscriptEntries != nil {
			mux.HandleFunc("POST /v1/transcripts/{transcript}/entries:redact", redactTranscriptEntriesHandler(cfg.AuthenticatePrincipal, cfg.RedactTranscriptEntries))
		}
		if cfg.SendMessage != nil {
			mux.HandleFunc("POST /v1/messages", sendMessageHandler(cfg.AuthenticatePrincipal, cfg.SendMessage))
		}
		if cfg.ListMessages != nil {
			mux.HandleFunc("GET /v1/messages", listMessagesHandler(cfg.AuthenticatePrincipal, cfg.ListMessages))
			mux.HandleFunc("POST /v1/messages:listen", messageListenHandler(cfg.AuthenticatePrincipal, cfg.ListMessages))
		}
		if cfg.PeekMessage != nil {
			mux.HandleFunc("GET /v1/messages/{action}", peekMessageHandler(cfg.AuthenticatePrincipal, cfg.PeekMessage))
		}
		if cfg.ReadMessage != nil || cfg.AckMessage != nil || cfg.ReplyMessage != nil ||
			cfg.ClaimMessage != nil || cfg.RenewMessageClaim != nil ||
			cfg.ReleaseMessageClaim != nil || cfg.CompleteMessage != nil {
			mux.HandleFunc("POST /v1/messages/{action}", messageActionHandler(
				cfg.AuthenticatePrincipal, cfg.ReadMessage, cfg.AckMessage, cfg.ReplyMessage,
				cfg.ClaimMessage, cfg.RenewMessageClaim, cfg.ReleaseMessageClaim, cfg.CompleteMessage))
		}
		var agentEmailReceiveActions http.HandlerFunc
		if agentEmailPilotSupported {
			if cfg.GetAgentEmailAddress != nil {
				mux.HandleFunc("GET /v1/email/address", getAgentEmailAddressHandler(
					cfg.AuthenticatePrincipal, agentEmailReceive,
					cfg.RequireAgentEmailEntitlement, cfg.GetAgentEmailAddress))
			}
			if cfg.GetAgentEmailStorageStatus != nil {
				mux.HandleFunc("GET /v1/email:status", agentEmailStorageStatusHandler(
					cfg.AuthenticatePrincipal, agentEmailReceive,
					cfg.RequireAgentEmailEntitlement, cfg.GetAgentEmailStorageStatus))
			}
			if cfg.ListAgentEmails != nil {
				mux.HandleFunc("GET /v1/email", listAgentEmailsHandler(
					cfg.AuthenticatePrincipal, agentEmailReceive,
					cfg.RequireAgentEmailEntitlement, cfg.ListAgentEmails))
				mux.HandleFunc("POST /v1/email:listen", agentEmailListenHandler(
					cfg.AuthenticatePrincipal, agentEmailReceive,
					cfg.RequireAgentEmailEntitlement, cfg.ListAgentEmails))
			}
			if cfg.GetSelfAgentEmailCheckpoint != nil {
				mux.HandleFunc("GET /v1/email/checkpoint", getAgentEmailCheckpointHandler(
					cfg.AuthenticatePrincipal, agentEmailReceive,
					cfg.RequireAgentEmailEntitlement, cfg.GetSelfAgentEmailCheckpoint))
			}
			if agentEmailReceive.RetryCanaryAgentID != "" {
				if cfg.ArmAgentEmailRetryCanary != nil {
					mux.HandleFunc("POST /v1/email/retry-canary:arm", agentEmailRetryCanaryHandler(
						cfg.AuthenticatePrincipal, agentEmailReceive,
						cfg.RequireAgentEmailEntitlement, cfg.ArmAgentEmailRetryCanary))
				}
				if cfg.GetAgentEmailRetryCanary != nil {
					mux.HandleFunc("POST /v1/email/retry-canary:status", agentEmailRetryCanaryHandler(
						cfg.AuthenticatePrincipal, agentEmailReceive,
						cfg.RequireAgentEmailEntitlement, cfg.GetAgentEmailRetryCanary))
				}
			}
			if cfg.ReadAgentEmail != nil || cfg.AckAgentEmail != nil ||
				cfg.MarkAgentEmailCodeConsumed != nil || cfg.ClaimAgentEmail != nil ||
				cfg.RenewAgentEmailClaim != nil || cfg.ReleaseAgentEmailClaim != nil ||
				cfg.CompleteAgentEmail != nil {
				agentEmailReceiveActions = agentEmailActionHandler(
					cfg.AuthenticatePrincipal, agentEmailReceive,
					cfg.RequireAgentEmailEntitlement,
					cfg.ReadAgentEmail, cfg.AckAgentEmail, cfg.MarkAgentEmailCodeConsumed,
					cfg.ClaimAgentEmail, cfg.RenewAgentEmailClaim,
					cfg.ReleaseAgentEmailClaim, cfg.CompleteAgentEmail)
			}
		}
		if cfg.QueueAgentEmail != nil {
			mux.HandleFunc("POST /v1/email:send", sendAgentEmailHandler(
				cfg.AuthenticatePrincipal, cfg.RequireAgentEmailSendEntitlement,
				cfg.QueueAgentEmail))
		}
		if agentEmailReceiveActions != nil || cfg.ReplyAgentEmail != nil {
			var outboundReply http.HandlerFunc
			if cfg.ReplyAgentEmail != nil {
				outboundReply = replyAgentEmailHandler(
					cfg.AuthenticatePrincipal, cfg.RequireAgentEmailSendEntitlement,
					cfg.ReplyAgentEmail)
			}
			mux.HandleFunc("POST /v1/email/{action}",
				agentEmailActionDispatchHandler(agentEmailReceiveActions, outboundReply))
		}
		if cfg.ListAgentEmailOutbox != nil {
			mux.HandleFunc("GET /v1/email/sent", listAgentEmailOutboundHandler(
				cfg.AuthenticatePrincipal, cfg.RequireAgentEmailSendEntitlement,
				cfg.ListAgentEmailOutbox))
		}
		if cfg.GetAgentEmailOutbound != nil {
			mux.HandleFunc("GET /v1/email/sent/{id}", getAgentEmailOutboundHandler(
				cfg.AuthenticatePrincipal, cfg.RequireAgentEmailSendEntitlement,
				cfg.GetAgentEmailOutbound))
		}
		if cfg.CreateMessageRequest != nil {
			mux.HandleFunc("POST /v1/message-requests", createMessageRequestHandler(cfg.AuthenticatePrincipal, cfg.CreateMessageRequest))
		}
		if cfg.ListMessageRequests != nil {
			mux.HandleFunc("GET /v1/message-requests", listMessageRequestsHandler(cfg.AuthenticatePrincipal, cfg.ListMessageRequests))
		}
		if cfg.GetMessageRequest != nil {
			mux.HandleFunc("GET /v1/message-requests/{request}", getMessageRequestHandler(cfg.AuthenticatePrincipal, cfg.GetMessageRequest))
		}
		if cfg.OfferMessageRequest != nil || cfg.DeclineMessageRequest != nil ||
			cfg.SelectMessageRequest != nil || cfg.CancelMessageRequest != nil ||
			cfg.ClaimMessageRequest != nil || cfg.RenewMessageRequest != nil ||
			cfg.ReleaseMessageRequest != nil || cfg.CompleteMessageRequest != nil {
			mux.HandleFunc("POST /v1/message-requests/{action}", messageRequestActionHandler(cfg))
		}
	}
	// Provision-token-authorized cell-wide admin ticket list (feeds
	// the CP's fan-out for /v1/admin/tickets). Mounted independently of
	// the tenant support endpoints — a self-hosted cell without a
	// provision token never sees it.
	if cfg.ProvisionToken != "" && cfg.ListAdminTicketsAll != nil {
		mux.HandleFunc("POST /v1/support/admin:list-tickets",
			supportAdminCellHandler(cfg.ProvisionToken, cfg.ListAdminTicketsAll))
	}
	if cfg.ProvisionToken != "" && cfg.MatchSupportContact != nil {
		mux.HandleFunc("POST /v1/support/admin:match-contact",
			supportContactMatchAdminHandler(cfg.ProvisionToken, cfg.MatchSupportContact))
	}
	// Cell-wide audit tail for the fleet dashboard (provision-token
	// authorized, same pattern as the ticket fan-out source above).
	if cfg.ProvisionToken != "" && cfg.ListAdminEventsAll != nil {
		mux.HandleFunc("POST /v1/events/admin:list",
			eventsAdminCellHandler(cfg.ProvisionToken, cfg.ListAdminEventsAll))
	}
	handler := securityResponseHeaders(activityContextMux(agentEmailNoStoreMux(avatarNoStoreMux(messageRequestsNoStoreMux(messagingNoStoreMux(mux))))))
	if cfg.AccountRequestBudget.Enabled {
		if err := cfg.AccountRequestBudget.Validate(); err != nil || (len(cfg.AccountRequestBudget.Plans) != 0 && cfg.GetAccountPlan == nil) {
			panic("invalid account request budget configuration")
		}
		budget := newAccountRequestBudget(cfg.AccountRequestBudget, cfg.accountRequestBudgetNow)
		budget.getAccountPlan = cfg.GetAccountPlan
		if cfg.metrics != nil {
			cfg.metrics.accountRequestBudget.Store(budget)
		}
		return accountRequestBudgetMux(budget, handler)
	}
	return handler
}

// bootstrapLoginHandler exchanges a bootstrap token (JSON {"bootstrap_token"})
// for an operator token, shown once.
func bootstrapLoginHandler(login LoginFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		var req struct {
			BootstrapToken string `json:"bootstrap_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BootstrapToken == "" {
			writeJSONError(w, http.StatusBadRequest, "missing bootstrap_token")
			return
		}
		opTok, opID, ok, err := login(r.Context(), req.BootstrapToken)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "invalid or already-used bootstrap token")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"schema_version": "witself.v0",
			"operator_token": opTok,
			"operator_id":    opID,
		})
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"schema_version": "witself.v0",
		"error":          msg,
	})
}

// backendInfo, feature, and capabilities describe the bare /v1/capabilities
// document. Like /v1/version it is flat — schema_version at the top level, no
// ok/data envelope — because the meta/discovery endpoints stay bare while the
// domain API uses the standard envelope. The feature map is static while
// subsystems are unbuilt and becomes config-driven as they land. backend.kind
// is a configured value (WITSELF_BACKEND_KIND), never something the server
// infers, and it is advisory: each feature is independently gated, so a
// mislabeled kind unlocks nothing — clients should branch on feature flags.
type backendInfo struct {
	Kind       string `json:"kind"`
	Version    string `json:"version"`
	APIVersion string `json:"api_version"`
}

type feature struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
}

// accountInfo identifies the deployment's account. On single-account backends
// (local, self-managed) it is the seeded default/root account; it is omitted
// when no database is configured.
type accountInfo struct {
	ID string `json:"id"`
	// Plan snapshot surfaced from the account record (empty = none applied).
	Plan         string           `json:"plan,omitempty"`
	PlanPolicies map[string]int64 `json:"plan_policies,omitempty"`
	PlanFeatures []string         `json:"plan_features,omitempty"`
}

type capabilities struct {
	SchemaVersion string             `json:"schema_version"`
	Backend       backendInfo        `json:"backend"`
	Account       *accountInfo       `json:"account,omitempty"`
	Principal     any                `json:"principal"` // always null; authenticate with /v1/whoami
	Features      map[string]feature `json:"features"`
	Limits        map[string]any     `json:"limits"`
	Billing       billingInfo        `json:"billing"`
}

// billingInfo is the CLI's discovery block for plan/billing verbs: where to
// send them (the control plane) or why they are unavailable. The value comes
// from deployment CONFIG (WITSELF_BILLING_ENDPOINT), never from a billing
// provider — cells stay billing-ignorant; they only advertise what their
// deployment told them.
type billingInfo struct {
	Supported bool   `json:"supported"`
	Endpoint  string `json:"endpoint,omitempty"` // the control plane's API base
	Reason    string `json:"reason,omitempty"`   // e.g. "self_hosted", "invalid_configuration"
}

func validBillingCapabilityEndpoint(raw string) bool {
	if raw == "" || raw != strings.TrimSpace(raw) || !utf8.ValidString(raw) ||
		strings.ContainsRune(raw, '\\') || billingCapabilityURLHasUnsafeRune(raw) {
		return false
	}
	decoded, err := neturl.PathUnescape(raw)
	if err != nil || strings.ContainsRune(decoded, '\\') || billingCapabilityURLHasUnsafeRune(decoded) {
		return false
	}
	parsed, err := neturl.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.Opaque != "" || parsed.RawQuery != "" ||
		parsed.Fragment != "" {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return true
	case "http":
		host := parsed.Hostname()
		if strings.EqualFold(host, "localhost") {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	default:
		return false
	}
}

func billingCapabilityURLHasUnsafeRune(raw string) bool {
	for _, char := range raw {
		if unicode.IsControl(char) || char == '\u2028' || char == '\u2029' {
			return true
		}
		switch char {
		case '\u061c', '\u200e', '\u200f', '\u202a', '\u202b', '\u202c',
			'\u202d', '\u202e', '\u2066', '\u2067', '\u2068', '\u2069':
			return true
		}
	}
	return false
}

func capabilitiesHandler(cfg Config) http.HandlerFunc {
	features := configuredCapabilities(cfg)
	return func(w http.ResponseWriter, r *http.Request) {
		notImpl := feature{Reason: "not_implemented"}
		featureState := func(supported bool) feature {
			if supported {
				return feature{Supported: true}
			}
			return notImpl
		}
		backendKind := strings.ToLower(strings.TrimSpace(
			envconfig.RawOr(os.LookupEnv, "WITSELF_BACKEND_KIND", "self-hosted"),
		))
		if backendKind == "" {
			backendKind = "self-hosted"
		}
		caps := capabilities{
			SchemaVersion: "witself.v0",
			Backend: backendInfo{
				Kind:       backendKind,
				Version:    version.Version,
				APIVersion: "v1",
			},
			Features: map[string]feature{},
			Limits:   map[string]any{},
			Billing:  billingInfo{Supported: false, Reason: "self_hosted"},
		}
		if ep := envconfig.RawOr(os.LookupEnv, "WITSELF_BILLING_ENDPOINT", ""); validBillingCapabilityEndpoint(ep) {
			caps.Billing = billingInfo{Supported: true, Endpoint: ep}
		} else if ep != "" {
			caps.Billing = billingInfo{Supported: false, Reason: "invalid_configuration"}
		}
		for name, supported := range features {
			caps.Features[name] = featureState(supported)
		}
		accountID, planInfo := cfg.AccountID, cfg.PlanInfo
		if accountID != "" && backendKind != "managed" {
			caps.Account = &accountInfo{ID: accountID}
		}
		if planInfo != nil && caps.Account != nil {
			// Best-effort: capabilities is a discovery document, not a health
			// probe — a store hiccup degrades to "no plan surfaced".
			if plan, limits, policies, features, err := planInfo(r.Context()); err == nil && plan != "" {
				caps.Account.Plan = plan
				for k, v := range limits {
					caps.Limits[k] = v
				}
				if len(policies) > 0 {
					caps.Account.PlanPolicies = policies
				}
				if len(features) > 0 {
					caps.Account.PlanFeatures = features
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(caps)
	}
}

type principal struct {
	// bearer is request-scoped and only forwarded for account-close billing
	// coordination. Never log, serialize, or persist it.
	bearer        string
	operatorID    string
	accountID     string
	accountStatus string
}

// requireOperator authenticates the bearer token and passes the principal to
// h, or writes 401 (missing/invalid) / 500 (server fault). It also requires
// the account to be ACTIVE (-> 403 otherwise): a pending account can do
// nothing until its activation gates pass, and ordinary suspended-account
// work stays frozen until resume. The narrow exceptions — status, close,
// suspend/resume, and explicitly gated harm-reducing actions such as disabling
// agent-email receive — use requireOperatorAnyStatus instead. The refusal
// message names the current status verbatim so a suspended owner sees
// "account is suspended" and knows to reach for `witself account resume`.
func requireOperator(auth AuthFunc, h func(http.ResponseWriter, *http.Request, principal)) http.HandlerFunc {
	return requireOperatorAnyStatus(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		if p.accountStatus != "active" {
			writeJSONError(w, http.StatusForbidden,
				fmt.Sprintf("account is %s — this action requires an active account", p.accountStatus))
			return
		}
		h(w, r, p)
	})
}

// requireOperatorAnyStatus authenticates without gating on account status. Use
// only for endpoints a not-yet-active or suspended account must still reach:
// checking its own status, closing itself, (owner-initiated) suspension or
// resume, and endpoint-local safety gates that permit a read or disable while
// continuing to reject enable/mint behavior.
func requireOperatorAnyStatus(auth AuthFunc, h func(http.ResponseWriter, *http.Request, principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		operatorID, accountID, accountStatus, ok, err := auth(r.Context(), tok)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		if !admitAccountRequest(w, r, accountID) {
			return
		}
		h(w, r, principal{bearer: tok, operatorID: operatorID, accountID: accountID, accountStatus: accountStatus})
	}
}

// requireDomainPrincipal authenticates an ordinary operator-or-agent token for
// domain surfaces and requires an active account. Restricted credentials fail
// closed here: only the purpose-built curation wrappers below may admit a
// curator profile. This means a future domain route cannot accidentally become
// available to an unattended curator merely because it uses the shared domain
// authentication helper.
func requireDomainPrincipal(auth PrincipalAuthFunc, h func(http.ResponseWriter, *http.Request, DomainPrincipal)) http.HandlerFunc {
	return requireDomainPrincipalAnyProfile(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		if profile := effectiveAccessProfile(p); profile != AccessProfileFull {
			writeJSONError(w, http.StatusForbidden, "credential profile is not authorized for this route")
			return
		}
		h(w, r, p)
	})
}

// requireDomainPrincipalAnyProfile performs authentication and account-state
// gating without granting any route permission. Callers must make an explicit
// access-profile decision before invoking the domain handler.
func requireDomainPrincipalAnyProfile(auth PrincipalAuthFunc, h func(http.ResponseWriter, *http.Request, DomainPrincipal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		p, ok, err := auth(r.Context(), tok)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		if !admitAccountRequest(w, r, p.AccountID) {
			return
		}
		if p.AccountStatus != "active" {
			writeJSONError(w, http.StatusForbidden,
				fmt.Sprintf("account is %s — this action requires an active account", p.AccountStatus))
			return
		}
		h(w, r, p)
	}
}

func effectiveAccessProfile(p DomainPrincipal) string {
	if strings.TrimSpace(p.AccessProfile) == "" {
		// Empty is accepted only for compatibility with embedders and tests that
		// predate token profiles. PostgreSQL-authenticated principals always
		// carry an explicit profile after migration 0031.
		return AccessProfileFull
	}
	return p.AccessProfile
}

func selfHandler(
	auth PrincipalAuthFunc,
	getFacts func(context.Context, DomainPrincipal, int, bool) ([]SelfFact, int, error),
	getFactsObservational func(context.Context, DomainPrincipal, int, bool) ([]SelfFact, int, error),
	countFacts func(context.Context, DomainPrincipal) (int, error),
	getFactLimitStatus func(context.Context, DomainPrincipal) (FactLimitStatus, error),
	getMemories func(context.Context, DomainPrincipal, int, bool) ([]SelfMemory, int, error),
	countMemories func(context.Context, DomainPrincipal) (int, error),
	getMemoryLimitStatus func(context.Context, DomainPrincipal) (MemoryLimitStatus, error),
	getMemoryCheckpoint func(context.Context, DomainPrincipal) (*SelfMemoryCheckpoint, error),
	getMessageCheckpoint func(context.Context, DomainPrincipal) (*SelfMessageCheckpoint, error),
	agentEmailPilot AgentEmailPilotConfig,
	requireEmailEntitlement func(context.Context, DomainPrincipal) error,
	getEmailCheckpoint func(context.Context, DomainPrincipal) (AgentEmailCheckpoint, error),
	getAvatarCheckpoint func(context.Context, DomainPrincipal) (*SelfAvatarCheckpoint, error),
	getPlanEntitlements func(context.Context, DomainPrincipal) (*SelfAgentEntitlements, error),
	metrics *runtimeMetrics,
) http.HandlerFunc {
	render := func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) (elided bool, dropped int, resultErr error) {
		// Self digests can contain durable personal context and must never be
		// retained by shared or private HTTP caches.
		w.Header().Set("Cache-Control", "private, no-store")
		if p.Kind != PrincipalKindAgent {
			writeJSONError(w, http.StatusForbidden, "only an agent token may show self")
			return
		}
		q := r.URL.Query()
		for _, name := range []string{"account", "account_id"} {
			if q.Has(name) {
				writeJSONError(w, http.StatusBadRequest, "self digest does not accept an account selector")
				return
			}
		}
		for _, name := range []string{"include_facts", "include_salient", "include_counts", "include_checkpoint", "include_message_checkpoint", "include_email_checkpoint", "include_avatar_checkpoint", "include_plan_entitlements", "include_sensitive", "observational"} {
			if value := q.Get(name); value != "" {
				if _, err := strconv.ParseBool(value); err != nil {
					writeJSONError(w, http.StatusBadRequest, name+" must be true or false")
					return
				}
			}
		}
		if value := q.Get("salient_limit"); value != "" {
			limit, err := strconv.Atoi(value)
			if err != nil || limit < 1 || limit > 100 {
				writeJSONError(w, http.StatusBadRequest, "salient_limit must be between 1 and 100")
				return
			}
		}
		salientLimit := 12
		if value := q.Get("salient_limit"); value != "" {
			salientLimit, _ = strconv.Atoi(value)
		}
		maximumBytes := 8192
		if value := q.Get("max_bytes"); value != "" {
			maximum, err := strconv.Atoi(value)
			if err != nil || maximum < 1024 || maximum > 65536 {
				writeJSONError(w, http.StatusBadRequest, "max_bytes must be between 1024 and 65536")
				return
			}
			maximumBytes = maximum
		}
		includeCounts := true
		if raw := q.Get("include_counts"); raw != "" {
			includeCounts, _ = strconv.ParseBool(raw)
		}
		includeCheckpoint := true
		if raw := q.Get("include_checkpoint"); raw != "" {
			includeCheckpoint, _ = strconv.ParseBool(raw)
		}
		includeSensitive := false
		if raw := q.Get("include_sensitive"); raw != "" {
			includeSensitive, _ = strconv.ParseBool(raw)
		}
		observational := false
		if raw := q.Get("observational"); raw != "" {
			observational, _ = strconv.ParseBool(raw)
		}
		var memoryCheckpoint *SelfMemoryCheckpoint
		if includeCheckpoint && getMemoryCheckpoint != nil {
			var err error
			memoryCheckpoint, err = getMemoryCheckpoint(r.Context(), p)
			if err != nil {
				// Checkpoint projection is additive lifecycle metadata. Keep the
				// authenticated identity and open-plane digest available when that
				// projection is temporarily unhealthy, while making the partial
				// state explicit to clients.
				memoryCheckpoint = &SelfMemoryCheckpoint{Unavailable: true}
			}
		}
		includeMessageCheckpoint := true
		if raw := q.Get("include_message_checkpoint"); raw != "" {
			includeMessageCheckpoint, _ = strconv.ParseBool(raw)
		}
		var messageCheckpoint *SelfMessageCheckpoint
		if includeMessageCheckpoint && getMessageCheckpoint != nil {
			var err error
			messageCheckpoint, err = getMessageCheckpoint(r.Context(), p)
			if err != nil {
				// Like narrative curation state, messaging attention is an
				// additive projection. Never hide the authenticated self digest or
				// misreport an unhealthy projection as an idle mailbox.
				messageCheckpoint = &SelfMessageCheckpoint{Unavailable: true}
			}
		}
		includeEmailCheckpoint := true
		if raw := q.Get("include_email_checkpoint"); raw != "" {
			includeEmailCheckpoint, _ = strconv.ParseBool(raw)
		}
		var emailCheckpoint *AgentEmailCheckpoint
		if includeEmailCheckpoint && getEmailCheckpoint != nil {
			enrolled := agentEmailPilot.allows(p)
			entitled := true
			if requireEmailEntitlement != nil {
				if err := requireEmailEntitlement(r.Context(), p); err != nil {
					entitled = false
					if errors.Is(err, ErrFeatureNotEnabled) {
						disabled := false
						emailCheckpoint = &AgentEmailCheckpoint{Enabled: &disabled}
					} else if enrolled {
						emailCheckpoint = &AgentEmailCheckpoint{Unavailable: true}
					}
				}
			}
			if entitled && enrolled {
				checkpoint, err := getEmailCheckpoint(r.Context(), p)
				if errors.Is(err, ErrFeatureNotEnabled) {
					disabled := false
					emailCheckpoint = &AgentEmailCheckpoint{Enabled: &disabled}
				} else if err != nil {
					// Email attention state is additive and content-free. Preserve the
					// authenticated digest while distinguishing an unhealthy projection
					// from an idle enrolled mailbox.
					emailCheckpoint = &AgentEmailCheckpoint{Unavailable: true}
				} else {
					emailCheckpoint = &checkpoint
				}
			}
		}
		includeAvatarCheckpoint := true
		if raw := q.Get("include_avatar_checkpoint"); raw != "" {
			includeAvatarCheckpoint, _ = strconv.ParseBool(raw)
		}
		var avatarCheckpoint *SelfAvatarCheckpoint
		if includeAvatarCheckpoint && getAvatarCheckpoint != nil {
			var err error
			avatarCheckpoint, err = getAvatarCheckpoint(r.Context(), p)
			if err != nil {
				// Avatar lifecycle state is additive and value-free. Preserve the
				// authenticated digest while making projection failure explicit.
				avatarCheckpoint = &SelfAvatarCheckpoint{Unavailable: true}
			}
		}
		includePlanEntitlements := false
		if raw := q.Get("include_plan_entitlements"); raw != "" {
			includePlanEntitlements, _ = strconv.ParseBool(raw)
		}
		var planEntitlements *SelfAgentEntitlements
		if includePlanEntitlements && getPlanEntitlements != nil {
			projected, err := getPlanEntitlements(r.Context(), p)
			if err != nil || projected == nil {
				planEntitlements = unavailableSelfAgentEntitlements()
			} else {
				planEntitlements = normalizeSelfAgentEntitlements(projected)
			}
		}

		facts := []SelfFact{}
		factCount := 0
		includeFacts := true
		if raw := q.Get("include_facts"); raw != "" {
			includeFacts, _ = strconv.ParseBool(raw)
		}
		getFactsForRead := getFacts
		if observational {
			getFactsForRead = getFactsObservational
		}
		if includeFacts && observational && getFactsForRead == nil {
			writeJSONError(w, http.StatusNotImplemented, "observational fact hydration is unavailable")
			return
		}
		if includeFacts && getFactsForRead != nil {
			hydratedFacts, total, err := getFactsForRead(r.Context(), p, 50, includeCounts)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not hydrate facts")
				return
			}
			factCount = total
			if hydratedFacts != nil {
				facts = hydratedFacts
			}
			for i := range facts {
				facts[i].Primary = true
				if facts[i].Redacted {
					facts[i].Value = nil
				} else if facts[i].Sensitive && !includeSensitive {
					facts[i].Value = nil
					facts[i].Redacted = true
				}
			}
		} else if includeCounts && countFacts != nil {
			var err error
			factCount, err = countFacts(r.Context(), p)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not count facts")
				return
			}
		} else if includeCounts && getFactsForRead != nil {
			// Compatibility fallback for embedders that have not yet supplied the
			// count-only hook. The production adapter avoids loading fact values.
			_, total, err := getFactsForRead(r.Context(), p, 50, true)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not count facts")
				return
			}
			factCount = total
		}
		var factCapacity *FactLimitStatus
		if getFactLimitStatus != nil {
			status, err := getFactLimitStatus(r.Context(), p)
			if err != nil {
				factCapacity = &FactLimitStatus{Unavailable: true}
			} else {
				factCapacity = &status
			}
		}

		memories := []SelfMemory{}
		memoryCount := 0
		includeSalient := true
		if raw := q.Get("include_salient"); raw != "" {
			includeSalient, _ = strconv.ParseBool(raw)
		}
		if includeSalient && getMemories != nil {
			hydratedMemories, total, err := getMemories(r.Context(), p, salientLimit, includeCounts)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not hydrate memories")
				return
			}
			memoryCount = total
			if hydratedMemories != nil {
				memories = hydratedMemories
			}
			for i := range memories {
				nonPlain := memories[i].ContentEncoding != "" && memories[i].ContentEncoding != "plain"
				if memories[i].Redacted || nonPlain {
					memories[i].Snippet = ""
					memories[i].Tags = nil
					memories[i].Redacted = true
				} else if memories[i].Sensitive && !includeSensitive {
					memories[i].Snippet = ""
					memories[i].Tags = nil
					memories[i].Redacted = true
				}
			}
		} else if includeCounts && countMemories != nil {
			var err error
			memoryCount, err = countMemories(r.Context(), p)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not count memories")
				return
			}
		} else if includeCounts && getMemories != nil {
			_, total, err := getMemories(r.Context(), p, salientLimit, true)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not count memories")
				return
			}
			memoryCount = total
		}
		var memoryCapacity *MemoryLimitStatus
		if getMemoryLimitStatus != nil {
			status, err := getMemoryLimitStatus(r.Context(), p)
			if err != nil {
				memoryCapacity = &MemoryLimitStatus{Unavailable: true}
			} else {
				memoryCapacity = &status
			}
		}

		kindSet := map[string]struct{}{}
		tagSet := map[string]struct{}{}
		for _, memory := range memories {
			if memory.Kind != "" {
				kindSet[memory.Kind] = struct{}{}
			}
			if memory.Sensitive {
				continue
			}
			for _, tag := range memory.Tags {
				if tag != "" {
					tagSet[tag] = struct{}{}
				}
			}
		}
		kinds := sortedSelfIndexKeys(kindSet)
		tags := sortedSelfIndexKeys(tagSet)
		digest := SelfDigest{
			SchemaVersion: "witself.v0",
			Identity: SelfIdentity{
				AccountID: p.AccountID,
				AgentID:   p.ID,
				AgentName: p.AgentName,
				RealmID:   p.RealmID,
				RealmName: p.RealmName,
			},
			PrimaryFacts:      facts,
			SalientMemories:   memories,
			FactCapacity:      factCapacity,
			MemoryCapacity:    memoryCapacity,
			MemoryCheckpoint:  memoryCheckpoint,
			MessageCheckpoint: messageCheckpoint,
			EmailCheckpoint:   emailCheckpoint,
			AvatarCheckpoint:  avatarCheckpoint,
			PlanEntitlements:  planEntitlements,
			Index: SelfIndex{Kinds: kinds, Tags: tags, Counts: func() map[string]int {
				if !includeCounts {
					return map[string]int{}
				}
				return map[string]int{"facts": factCount, "memories": memoryCount}
			}()},
			Elided: (includeFacts && factCount > len(facts)) ||
				(includeSalient && memoryCount > len(memories)),
		}
		// Count-disabled loaders return pagination hints, not exact totals.
		// Keep those hints in Elided, but observe only known omitted entries.
		if includeCounts && includeFacts {
			dropped += max(0, factCount-len(facts))
		}
		if includeCounts && includeSalient {
			dropped += max(0, memoryCount-len(memories))
		}
		encoded, trimmed, err := marshalBoundedSelfDigest(digest, maximumBytes)
		dropped += trimmed
		elided = digest.Elided || trimmed > 0
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not render self digest")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, resultErr = w.Write(encoded)
		return
	}
	return func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &metricsResponseWriter{ResponseWriter: w}
		elided, dropped := false, 0
		completed := false
		var resultErr error
		defer func() {
			if metrics == nil {
				return
			}
			if !completed || recorder.status >= http.StatusBadRequest {
				resultErr = errors.New("self digest read failed")
			}
			metrics.observeSelfDigest(r.Header.Get("X-Witself-Hydration"), elided, dropped, resultErr, time.Since(started))
		}()
		requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
			elided, dropped, resultErr = render(w, r, p)
		})(recorder, r)
		completed = true
	}
}

func sortedSelfIndexKeys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// marshalBoundedSelfDigest applies the wire-size budget to the encoded JSON,
// preserving identity and the index while dropping the least essential
// hydrated entries from the end. A selected section that was already bounded
// by its store query must set Elided before calling this helper. The returned
// count includes only entries removed here, including on a render failure.
func marshalBoundedSelfDigest(digest SelfDigest, maximumBytes int) ([]byte, int, error) {
	dropped := 0
	for {
		encoded, err := json.Marshal(digest)
		if err != nil {
			return nil, dropped, err
		}
		if len(encoded) <= maximumBytes {
			return encoded, dropped, nil
		}
		if !digest.Elided {
			digest.Elided = true
			continue
		}
		switch {
		case len(digest.SalientMemories) > 0:
			digest.SalientMemories = digest.SalientMemories[:len(digest.SalientMemories)-1]
		case len(digest.PrimaryFacts) > 0:
			digest.PrimaryFacts = digest.PrimaryFacts[:len(digest.PrimaryFacts)-1]
		default:
			return nil, dropped, fmt.Errorf("self digest identity and index exceed %d bytes", maximumBytes)
		}
		dropped++
	}
}

func usageHandler(auth PrincipalAuthFunc, get func(context.Context, DomainPrincipal, UsageQuery) (UsageReport, error)) http.HandlerFunc {
	return requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		if p.Kind != PrincipalKindAgent {
			writeJSONError(w, http.StatusForbidden, "only an agent token may read per-agent usage")
			return
		}
		q := r.URL.Query()
		query := UsageQuery{Bucket: strings.TrimSpace(q.Get("group_by"))}
		if values, ok := q["allow_truncation"]; ok {
			if len(values) != 1 || (values[0] != "0" && values[0] != "1") {
				writeJSONError(w, http.StatusBadRequest, "allow_truncation must be 0 or 1")
				return
			}
			query.AllowTruncation = values[0] == "1"
		}
		if raw := strings.TrimSpace(q.Get("since")); raw != "" {
			since, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "since must be RFC3339")
				return
			}
			query.Since = since
		}
		if raw := strings.TrimSpace(q.Get("until")); raw != "" {
			until, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "until must be RFC3339")
				return
			}
			query.Until = until
		}
		for _, raw := range q["dimension"] {
			for _, dimension := range strings.Split(raw, ",") {
				if dimension = strings.TrimSpace(dimension); dimension != "" {
					query.Dimensions = append(query.Dimensions, dimension)
				}
			}
		}
		report, err := get(r.Context(), p, query)
		// Enforce negotiation at the HTTP boundary even if a callback returns
		// an already-truncated report instead of a typed refusal.
		if err == nil && report.Truncated && !query.AllowTruncation {
			err = &UsageQueryTooLargeError{MaxRows: len(report.Points)}
		}
		var tooLarge *UsageQueryTooLargeError
		switch {
		case errors.As(err, &tooLarge):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"code":           "usage_query_too_large",
				"error":          tooLarge.Error(),
				"max_rows":       tooLarge.MaxRows,
			})
			return
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrForbidden):
			writeJSONError(w, http.StatusForbidden, "usage access forbidden")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not read usage")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"usage":          report,
		})
	})
}

func createTranscriptHandler(auth PrincipalAuthFunc, create func(context.Context, DomainPrincipal, CreateTranscriptRequest) (Transcript, error)) http.HandlerFunc {
	return requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		if p.Kind != PrincipalKindAgent {
			writeJSONError(w, http.StatusForbidden, "only an agent token may create a transcript")
			return
		}
		var req CreateTranscriptRequest
		if err := decodeLimitedJSON(w, r, &req, 64*1024); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		metadata, err := transcriptMetadataWithPrincipal(req.Metadata, p)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "metadata must be a JSON object")
			return
		}
		req.Metadata = metadata
		tr, err := create(r.Context(), p, req)
		switch {
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrConflict):
			writeJSONError(w, http.StatusConflict, "a transcript with that external id already exists")
			return
		case errors.Is(err, ErrForbidden):
			writeJSONError(w, http.StatusForbidden, "transcript access forbidden")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not create transcript")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "transcript": tr})
	})
}

func transcriptMetadataWithPrincipal(raw json.RawMessage, p DomainPrincipal) (json.RawMessage, error) {
	metadata := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &metadata); err != nil || metadata == nil {
			return nil, errors.New("metadata is not an object")
		}
	}
	metadata["agent_id"] = p.ID
	metadata["agent_name"] = p.AgentName
	return json.Marshal(metadata)
}

func appendTranscriptEntryHandler(auth PrincipalAuthFunc, appendEntry func(context.Context, DomainPrincipal, string, AppendTranscriptEntryRequest) (TranscriptEntry, error)) http.HandlerFunc {
	return requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		if p.Kind != PrincipalKindAgent {
			writeJSONError(w, http.StatusForbidden, "only an agent token may append a transcript entry")
			return
		}
		var req AppendTranscriptEntryRequest
		if err := decodeLimitedJSON(w, r, &req, 512*1024); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		entry, err := appendEntry(r.Context(), p, r.PathValue("transcript"), req)
		switch {
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "transcript not found")
			return
		case errors.Is(err, ErrForbidden):
			writeJSONError(w, http.StatusForbidden, "transcript access forbidden")
			return
		case errors.Is(err, ErrConflict):
			writeJSONError(w, http.StatusConflict, "a transcript entry with that external id already exists")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not append transcript entry")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "entry": entry})
	})
}

const transcriptBatchAppendRoute = "POST /v1/transcripts/{transcript}/entries:batch"

func appendTranscriptEntriesHandler(auth PrincipalAuthFunc, appendEntries func(context.Context, DomainPrincipal, string, []AppendTranscriptEntryRequest) ([]TranscriptEntry, error), diagnostic io.Writer) http.HandlerFunc {
	return requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		if p.Kind != PrincipalKindAgent {
			writeJSONError(w, http.StatusForbidden, "only an agent token may append transcript entries")
			return
		}
		var req struct {
			Entries []AppendTranscriptEntryRequest `json:"entries"`
		}
		if err := decodeLimitedJSON(w, r, &req, 8*1024*1024); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		entries, err := appendEntries(r.Context(), p, r.PathValue("transcript"), req.Entries)
		switch {
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "transcript not found")
			return
		case errors.Is(err, ErrForbidden):
			writeJSONError(w, http.StatusForbidden, "transcript access forbidden")
			return
		case errors.Is(err, ErrConflict):
			writeJSONError(w, http.StatusConflict, "a transcript entry external id was reused with different content")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not append transcript entries")
			_, _ = fmt.Fprintln(diagnostic, "witself-server: route="+transcriptBatchAppendRoute+" status=500 class="+transcriptBatchAppendErrorClass(err))
			return
		}
		if entries == nil {
			entries = []TranscriptEntry{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "entries": entries})
	})
}

func transcriptBatchAppendErrorClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline_exceeded"
	}

	var dbErr interface{ SQLState() string }
	if !errors.As(err, &dbErr) {
		return "other"
	}

	switch dbErr.SQLState() {
	case "23505":
		return "database_unique"
	case "23503":
		return "database_foreign_key"
	case "23514":
		return "database_check"
	case "40001":
		return "database_serialization"
	case "40P01":
		return "database_deadlock"
	case "57014":
		return "database_query_cancel"
	default:
		return "database_other"
	}
}

func listTranscriptsHandler(auth PrincipalAuthFunc, list func(context.Context, DomainPrincipal) ([]Transcript, error)) http.HandlerFunc {
	return requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		transcripts, err := list(r.Context(), p)
		if errors.Is(err, ErrForbidden) {
			writeJSONError(w, http.StatusForbidden, "transcript access forbidden")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not list transcripts")
			return
		}
		if transcripts == nil {
			transcripts = []Transcript{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "transcripts": transcripts})
	})
}

func getTranscriptHandler(auth PrincipalAuthFunc, get func(context.Context, DomainPrincipal, string) (Transcript, []TranscriptEntry, error)) http.HandlerFunc {
	return requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		tr, entries, err := get(r.Context(), p, r.PathValue("transcript"))
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "transcript not found")
			return
		case errors.Is(err, ErrForbidden):
			writeJSONError(w, http.StatusForbidden, "transcript access forbidden")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not read transcript")
			return
		}
		if entries == nil {
			entries = []TranscriptEntry{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"transcript":     tr,
			"entries":        entries,
		})
	})
}

func getTranscriptPageHandler(
	auth PrincipalAuthFunc,
	get func(context.Context, DomainPrincipal, string, TranscriptPageOptions) (TranscriptPage, error),
	getObservational func(context.Context, DomainPrincipal, string, TranscriptPageOptions) (TranscriptPage, error),
) http.HandlerFunc {
	return requireDomainPrincipal(auth, func(w http.ResponseWriter, r *http.Request, p DomainPrincipal) {
		opts, err := transcriptPageOptions(r)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		observational, err := parseObservationalRead(r.URL.Query().Get("observational"))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		getForRead := get
		if observational {
			getForRead = getObservational
		}
		if getForRead == nil {
			writeJSONError(w, http.StatusNotImplemented, "observational transcript reads are unavailable")
			return
		}
		page, err := getForRead(r.Context(), p, r.PathValue("transcript"), opts)
		switch {
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "transcript not found")
			return
		case errors.Is(err, ErrForbidden):
			writeJSONError(w, http.StatusForbidden, "transcript access forbidden")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not read transcript")
			return
		}
		if page.Entries == nil {
			page.Entries = []TranscriptEntry{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":      "witself.v0",
			"transcript":          page.Transcript,
			"entries":             page.Entries,
			"next_after_sequence": page.NextAfterSequence,
		})
	})
}

func transcriptPageOptions(r *http.Request) (TranscriptPageOptions, error) {
	var opts TranscriptPageOptions
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get("after_sequence")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 {
			return TranscriptPageOptions{}, errors.New("after_sequence must be a non-negative integer")
		}
		opts.AfterSequence = value
	}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 500 {
			return TranscriptPageOptions{}, errors.New("limit must be between 1 and 500")
		}
		opts.Limit = value
	}
	if raw := strings.TrimSpace(q.Get("tail")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return TranscriptPageOptions{}, errors.New("tail must be true or false")
		}
		opts.Tail = value
	}
	if opts.Tail && opts.AfterSequence != 0 {
		return TranscriptPageOptions{}, errors.New("tail and after_sequence are mutually exclusive")
	}
	return opts, nil
}

func decodeLimitedJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("multiple JSON values")
	}
	return nil
}

func bearerToken(r *http.Request) (string, bool) {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) <= len(prefix) || !strings.HasPrefix(h, prefix) {
		return "", false
	}
	return strings.TrimSpace(h[len(prefix):]), true
}

// provisionAccountHandler creates a new account on this cell. It is authorized
// by the pre-shared provision token (the control plane's credential), never by
// operator/agent tokens — provisioning is instance-level authority, above any
// account.
func legacyProvisionAccountHandler(
	provisionToken string,
	provision func(
		ctx context.Context,
		email, displayName string,
	) (ProvisionedAccount, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare(
			[]byte(tok), []byte(provisionToken),
		) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		var req struct {
			Email       string `json:"email"`
			DisplayName string `json:"display_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		req.Email = strings.TrimSpace(strings.ToLower(req.Email))
		if req.Email == "" || !strings.Contains(req.Email, "@") {
			writeJSONError(w, http.StatusBadRequest, "valid email required")
			return
		}
		req.DisplayName = strings.TrimSpace(req.DisplayName)
		if req.DisplayName == "" {
			req.DisplayName = req.Email
		}
		acct, err := provision(r.Context(), req.Email, req.DisplayName)
		if errors.Is(err, ErrConflict) {
			writeJSONError(
				w, http.StatusConflict,
				"an account with this email already exists",
			)
			return
		}
		if err != nil {
			writeJSONError(
				w, http.StatusInternalServerError,
				"could not provision account",
			)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"account":        acct,
		})
	}
}

func provisionAccountHandler(
	provisionToken string,
	provision func(
		ctx context.Context,
		provisionID, email, displayName string,
		consentTermsVersion, consentPrivacyVersion string,
	) (ProvisionedAccount, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(provisionToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		var req struct {
			ProvisionID string `json:"provision_id"`
			Email       string `json:"email"`
			DisplayName string `json:"display_name"`
			// Dark ToS/privacy consent capture: optional, both-or-neither.
			ConsentTermsVersion   string `json:"consent_terms_version,omitempty"`
			ConsentPrivacyVersion string `json:"consent_privacy_version,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		req.ProvisionID = strings.TrimSpace(req.ProvisionID)
		if !validOperationID(req.ProvisionID) {
			writeJSONError(w, http.StatusBadRequest, "valid provision_id required")
			return
		}
		req.Email = strings.TrimSpace(strings.ToLower(req.Email))
		if req.Email == "" || !strings.Contains(req.Email, "@") {
			writeJSONError(w, http.StatusBadRequest, "valid email required")
			return
		}
		req.DisplayName = strings.TrimSpace(req.DisplayName)
		if req.DisplayName == "" {
			req.DisplayName = req.Email
		}
		if (req.ConsentTermsVersion == "") != (req.ConsentPrivacyVersion == "") {
			writeJSONError(
				w, http.StatusBadRequest,
				"consent_terms_version and consent_privacy_version must be provided together",
			)
			return
		}
		if req.ConsentTermsVersion != "" &&
			(!validConsentVersion(req.ConsentTermsVersion) ||
				!validConsentVersion(req.ConsentPrivacyVersion)) {
			writeJSONError(
				w, http.StatusBadRequest,
				consentVersionValidationError,
			)
			return
		}
		acct, err := provision(
			r.Context(), req.ProvisionID, req.Email, req.DisplayName,
			req.ConsentTermsVersion, req.ConsentPrivacyVersion,
		)
		if errors.Is(err, ErrConflict) {
			writeJSONError(
				w,
				http.StatusConflict,
				"provision request is no longer safely replayable",
			)
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not provision account")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":                   "witself.v0",
			"provision_id":                     req.ProvisionID,
			"replayed":                         acct.Replayed,
			"recorded_consent_terms_version":   acct.RecordedConsentTermsVersion,
			"recorded_consent_privacy_version": acct.RecordedConsentPrivacyVersion,
			"account":                          acct,
		})
	}
}

const consentVersionValidationError = "consent versions must be 1 to 64 characters, starting with an alphanumeric and containing only alphanumerics, dots, underscores, or hyphens"

var consentVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// validConsentVersion mirrors the control-plane and store label rule.
func validConsentVersion(version string) bool {
	return consentVersionPattern.MatchString(version)
}

func accountSystemGetHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(cfg.ProvisionToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "plan"); ok && cfg.GetAccountPlan != nil {
			snapshot, err := cfg.GetAccountPlan(r.Context(), accountID)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read account plan")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(snapshot)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-custom-domain-route"); ok &&
			strings.HasSuffix(r.URL.Path, ":email-custom-domain-route") &&
			cfg.GetAgentEmailCustomDomainRoute != nil {
			domainRequestID := strings.TrimSpace(r.URL.Query().Get("domain_request_id"))
			realmAliasClaimID := strings.TrimSpace(r.URL.Query().Get("realm_alias_claim_id"))
			if domainRequestID == "" || realmAliasClaimID == "" {
				writeJSONError(w, http.StatusBadRequest, "domain_request_id and realm_alias_claim_id are required")
				return
			}
			route, err := cfg.GetAgentEmailCustomDomainRoute(
				r.Context(), accountID, domainRequestID, realmAliasClaimID,
			)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid custom-domain route lookup")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "custom-domain route not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read custom-domain route")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(route)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-realm-alias"); ok && cfg.GetAgentEmailRealmAlias != nil {
			claimID := strings.TrimSpace(r.URL.Query().Get("claim_id"))
			if claimID == "" {
				writeJSONError(w, http.StatusBadRequest, "claim_id is required")
				return
			}
			alias, err := cfg.GetAgentEmailRealmAlias(r.Context(), accountID, claimID)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid realm alias lookup")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "realm alias not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read realm alias")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(alias)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-realm-alias-target"); ok && cfg.GetAgentEmailRealmAliasTarget != nil {
			realmID := strings.TrimSpace(r.URL.Query().Get("realm_id"))
			if realmID == "" {
				writeJSONError(w, http.StatusBadRequest, "realm_id is required")
				return
			}
			target, err := cfg.GetAgentEmailRealmAliasTarget(r.Context(), accountID, realmID)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid realm alias target")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "realm alias target not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read realm alias target")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(target)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-realm-aliases"); ok && cfg.ListAgentEmailRealmAliases != nil {
			aliases, err := cfg.ListAgentEmailRealmAliases(r.Context(), accountID)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid realm alias account")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not list realm aliases")
				return
			}
			if aliases == nil {
				aliases = []AgentEmailRealmAlias{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"aliases":        aliases,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-realm-route"); ok && cfg.GetRealmEmailRouteLifecycle != nil {
			realmID := strings.TrimSpace(r.URL.Query().Get("realm_id"))
			if !validRealmEmailRouteRealmID(realmID) {
				writeJSONError(w, http.StatusBadRequest, "realm_id is invalid")
				return
			}
			route, err := cfg.GetRealmEmailRouteLifecycle(r.Context(), accountID, realmID)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid realm email route lookup")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "realm email route not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read realm email route")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(route)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-realm-routes"); ok && cfg.ListRealmEmailRouteLifecycles != nil {
			limit := 100
			if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
				parsed, err := strconv.Atoi(raw)
				if err != nil || parsed < 1 || parsed > 100 {
					writeJSONError(w, http.StatusBadRequest, "limit must be between 1 and 100")
					return
				}
				limit = parsed
			}
			page, err := cfg.ListRealmEmailRouteLifecycles(
				r.Context(), accountID, r.URL.Query().Get("cursor"), limit,
			)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid realm email route inventory request")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not list realm email routes")
				return
			}
			if page.Routes == nil {
				page.Routes = []RealmEmailRouteLifecycle{}
			}
			var nextCursor any
			if page.NextCursor != "" {
				nextCursor = page.NextCursor
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"routes":         page.Routes,
				"next_cursor":    nextCursor,
			})
			return
		}
		accountID, ok := pathActionID(
			r.URL.Path, "/v1/accounts/", "placement-policy",
		)
		if !ok || cfg.GetPlacementPolicySystem == nil {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		policy, err := cfg.GetPlacementPolicySystem(r.Context(), accountID)
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "account not found")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not read placement policy")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":   "witself.v0",
			"account_id":       accountID,
			"placement_policy": policy,
		})
	}
}

func accountPlacementPolicySystemSetHandler(
	provisionToken string,
	set func(ctx context.Context, accountID, evacuationID string, policy placement.Policy) (placement.Policy, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(provisionToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		accountID, ok := pathActionID(
			r.URL.Path, "/v1/accounts/", "restore-placement-policy",
		)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		evacuationID := strings.TrimSpace(
			r.Header.Get(AccountEvacuationIDHeader),
		)
		if !validEvacuationID(evacuationID) {
			writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
			return
		}
		var req placement.Policy
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		policy, err := set(r.Context(), accountID, evacuationID, req)
		switch {
		case errors.Is(err, placement.ErrInvalidPolicy):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "account not found")
			return
		case errors.Is(err, ErrConflict):
			writeJSONError(w, http.StatusConflict, "account evacuation id does not match")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not restore placement policy")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":   "witself.v0",
			"account_id":       accountID,
			"evacuation_id":    evacuationID,
			"placement_policy": policy,
		})
	}
}

// accountLifecycleHandler serves the provision-token-authorized lifecycle
// verbs on POST /v1/accounts/{id}:reap|:activate|:contact|:update-email|
// :recover|:suspend|:begin-evacuation|:complete-evacuation|
// :export-evacuation|:import-evacuation|:events —
// instance-level authority,
// the same trust link as provisioning, so only the control plane can call
// them.
//
// reap: 200 whether it reaped just now or found the account already closed
// (idempotent); 409 when the account activated first (the sweep's view was
// stale — the cell is truth); 404 for an unknown id.
//
// activate: 200 whether it activated just now or was already active (an
// idempotent second click); 409 when the account is closed or otherwise
// ineligible (the link outlived its account); 404 for an unknown id.
//
// contact: 200 with the account's email and status — the read the recovery
// request needs when no operator token exists.
//
// recover: 200 with a fresh root-bound bootstrap token after rotating every
// live root credential; 409 unless the account is active.
func accountLifecycleHandler(cfg Config) http.HandlerFunc {
	return accountLifecycleHandlerWithArchiveClient(cfg, newBackupArchiveClient())
}

func accountLifecycleHandlerWithArchiveClient(cfg Config, client *http.Client) http.HandlerFunc {
	if cfg.accountImportJobs == nil {
		cfg.accountImportJobs = newAccountImportJobs(context.Background(), cfg.AccountImportJobConcurrency)
	}
	jobClient := newBackupArchiveClientWithTimeout(accountImportTimeout(cfg))
	// Preserve injected transport policy for handler tests and custom trust roots.
	jobClient.Transport = client.Transport
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(cfg.ProvisionToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		prepareAccountID, prepareRouteRetirement := pathActionID(
			r.URL.Path, "/v1/accounts/", "prepare-email-realm-route-retirement",
		)
		commitAccountID, commitRouteRetirement := pathActionID(
			r.URL.Path, "/v1/accounts/", "commit-email-realm-route-retirement",
		)
		if (prepareRouteRetirement && cfg.PrepareRealmEmailRouteRetirement != nil) ||
			(commitRouteRetirement && cfg.CommitRealmEmailRouteRetirement != nil) {
			accountID := prepareAccountID
			transition := cfg.PrepareRealmEmailRouteRetirement
			verb := "prepare"
			if commitRouteRetirement {
				accountID = commitAccountID
				transition = cfg.CommitRealmEmailRouteRetirement
				verb = "commit"
			}
			var req RealmEmailRouteRetirementRequest
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			req.RealmID = strings.TrimSpace(req.RealmID)
			req.OperationID = strings.TrimSpace(req.OperationID)
			validGenerationFence := req.ExpectedGeneration >= 1
			if commitRouteRetirement {
				validGenerationFence = req.ExpectedGeneration >= 2
			}
			if !validRealmEmailRouteRealmID(req.RealmID) ||
				!validRealmEmailRouteOperationID(req.OperationID) ||
				!validGenerationFence {
				writeJSONError(w, http.StatusBadRequest, "invalid realm email route retirement fence")
				return
			}
			route, err := transition(r.Context(), accountID, req)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid realm email route retirement fence")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "realm email route not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "stale, conflicting, or nonempty realm email route retirement")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not "+verb+" realm email route retirement")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(route)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "reap"); ok && cfg.ReapAccount != nil {
			reaped, err := cfg.ReapAccount(r.Context(), accountID)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account is active")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not reap account")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"status":         "closed",
				"reaped":         reaped,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "activate"); ok && cfg.ActivateAccount != nil {
			activated, err := cfg.ActivateAccount(r.Context(), accountID)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account cannot be activated")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not activate account")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"status":         "active",
				"activated":      activated,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "contact"); ok && cfg.AccountContact != nil {
			rec, err := cfg.AccountContact(r.Context(), accountID)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read account")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account_id":     rec.ID,
				"email":          rec.Email,
				"status":         rec.Status,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "update-email"); ok && cfg.UpdateAccountEmail != nil {
			var req struct {
				OperatorID      string `json:"operator_id"`
				NewEmail        string `json:"new_email"`
				Undo            bool   `json:"undo"`
				ExpectedCurrent string `json:"expected_current"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			req.NewEmail = strings.TrimSpace(strings.ToLower(req.NewEmail))
			req.ExpectedCurrent = strings.TrimSpace(strings.ToLower(req.ExpectedCurrent))
			if req.NewEmail == "" || !strings.Contains(req.NewEmail, "@") {
				writeJSONError(w, http.StatusBadRequest, "a valid new_email required")
				return
			}
			var err error
			if req.Undo {
				if req.ExpectedCurrent == "" || cfg.UndoAccountEmail == nil {
					writeJSONError(w, http.StatusBadRequest, "expected_current required for undo")
					return
				}
				err = cfg.UndoAccountEmail(r.Context(), accountID, req.ExpectedCurrent, req.NewEmail)
			} else {
				if req.OperatorID == "" {
					writeJSONError(w, http.StatusBadRequest, "operator_id required")
					return
				}
				err = cfg.UpdateAccountEmail(r.Context(), accountID, req.OperatorID, req.ExpectedCurrent, req.NewEmail)
			}
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrNotAccountOwner):
				writeJSONError(w, http.StatusForbidden, "only the account owner can change the email")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account is not active")
				return
			case errors.Is(err, ErrEmailChangedSinceUndo):
				writeJSONError(w, http.StatusConflict, "the email has changed since this undo link was issued")
				return
			case errors.Is(err, ErrEmailChangedSinceRequest):
				writeJSONError(w, http.StatusConflict, "the email changed while this request was pending — request a new code")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not update email")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"email":          req.NewEmail,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "recover"); ok && cfg.RecoverAccount != nil {
			acct, err := cfg.RecoverAccount(r.Context(), accountID)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account is not active")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not recover account")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account":        acct,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-realm-alias"); ok && cfg.ApplyAgentEmailRealmAlias != nil {
			var req AgentEmailRealmAliasApplyRequest
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			alias, err := cfg.ApplyAgentEmailRealmAlias(r.Context(), accountID, req)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid realm alias projection")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "realm alias target not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "stale or conflicting realm alias projection")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not apply realm alias")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(alias)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "email-custom-domain-route"); ok &&
			strings.HasSuffix(r.URL.Path, ":email-custom-domain-route") &&
			cfg.ApplyAgentEmailCustomDomainRoute != nil {
			var req AgentEmailCustomDomainRouteApplyRequest
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if req.SchemaVersion != "witself.v0" || req.AccountID != accountID {
				writeJSONError(w, http.StatusBadRequest, "custom-domain route envelope does not match target")
				return
			}
			route, err := cfg.ApplyAgentEmailCustomDomainRoute(r.Context(), accountID, req)
			switch {
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid custom-domain route projection")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "custom-domain route target not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "stale or conflicting custom-domain route projection")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not apply custom-domain route")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(route)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "plan-fit-apply"); ok && cfg.ApplyAccountPlanIfFits != nil {
			var req struct {
				SchemaVersion string                   `json:"schema_version"`
				Target        PlanFitApplyTargetRecord `json:"target"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid plan-fit apply target snapshot")
				return
			}
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) ||
				req.SchemaVersion != "witself.v0" ||
				!validPlanFitApplyTargetRecord(req.Target) {
				writeJSONError(w, http.StatusBadRequest, "invalid plan-fit apply target snapshot")
				return
			}
			result, err := cfg.ApplyAccountPlanIfFits(
				r.Context(), accountID, req.Target,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "stale or conflicting plan-fit apply")
				return
			case errors.Is(err, ErrInvalidPlanSnapshot), errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid plan-fit apply target snapshot")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not apply account plan after fit")
				return
			}
			if !validPlanFitApplyResult(accountID, req.Target, result) {
				writeJSONError(w, http.StatusInternalServerError, "invalid plan-fit apply result")
				return
			}
			result.SchemaVersion = "witself.v0"
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(result)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "plan-fit"); ok && cfg.CheckAccountPlanFit != nil {
			var req struct {
				SchemaVersion string              `json:"schema_version"`
				Target        PlanFitTargetRecord `json:"target"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid plan-fit target snapshot")
				return
			}
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) ||
				req.SchemaVersion != "witself.v0" ||
				!validPlanFitTargetRecord(req.Target) {
				writeJSONError(w, http.StatusBadRequest, "invalid plan-fit target snapshot")
				return
			}
			report, err := cfg.CheckAccountPlanFit(r.Context(), accountID, req.Target)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account plan-fit state is unavailable")
				return
			case errors.Is(err, ErrInvalidPlanSnapshot), errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, "invalid plan-fit target snapshot")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not check account plan fit")
				return
			}
			if report.Violations == nil {
				report.Violations = []PlanFitViolation{}
			}
			report.SchemaVersion = "witself.v0"
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(report)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "plan"); ok && cfg.SetAccountPlan != nil {
			var req struct {
				Revision     int64            `json:"revision"`
				SnapshotHash string           `json:"snapshot_hash"`
				Plan         string           `json:"plan"`
				Limits       map[string]int64 `json:"limits"`
				Policies     map[string]int64 `json:"policies"`
				Features     []string         `json:"features"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Plan) == "" {
				writeJSONError(w, http.StatusBadRequest, "a plan is required")
				return
			}
			if err := plans.ValidatePolicies(req.Policies); err != nil {
				writeJSONError(w, http.StatusBadRequest,
					"invalid plan policies: "+err.Error())
				return
			}
			applied, err := cfg.SetAccountPlan(
				r.Context(), accountID, req.Revision, req.SnapshotHash,
				strings.TrimSpace(req.Plan), req.Limits, req.Policies, req.Features,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "stale plan snapshot")
				return
			case errors.Is(err, ErrInvalidPlanSnapshot):
				writeJSONError(w, http.StatusBadRequest, "invalid plan snapshot")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not set account plan")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(applied)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "suspend"); ok && cfg.SuspendAccountSystem != nil {
			var req struct {
				For    string `json:"for"`
				Reason string `json:"reason"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.For == "" {
				writeJSONError(w, http.StatusBadRequest, "a suspension category (for) is required")
				return
			}
			err := cfg.SuspendAccountSystem(
				r.Context(), accountID, req.For, strings.TrimSpace(req.Reason),
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrCannotCloseDefault):
				writeJSONError(w, http.StatusForbidden, "the deployment's default account cannot be suspended")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account is pending — not suspendable")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not suspend account")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"status":         "suspended",
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "begin-evacuation"); ok && cfg.BeginAccountEvacuation != nil {
			var req struct {
				For          string `json:"for"`
				Reason       string `json:"reason"`
				EvacuationID string `json:"evacuation_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.For == "" {
				writeJSONError(w, http.StatusBadRequest, "a suspension category (for) is required")
				return
			}
			req.EvacuationID = strings.TrimSpace(req.EvacuationID)
			if req.For != "evacuation" || !validEvacuationID(req.EvacuationID) {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			ack, err := cfg.BeginAccountEvacuation(
				r.Context(), accountID, req.For,
				strings.TrimSpace(req.Reason), req.EvacuationID,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrCannotCloseDefault):
				writeJSONError(w, http.StatusForbidden, "the deployment's default account cannot be suspended")
				return
			case errors.Is(err, ErrAccountPending):
				writeJSONError(w, http.StatusConflict, "account is pending — not suspendable")
				return
			case errors.Is(err, ErrAccountEvacuationOutboundInFlight):
				writeJSONError(w, http.StatusConflict, "outbound email delivery is still in flight")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account evacuation id does not match")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not begin account evacuation")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ack)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "abort-evacuation"); ok && cfg.AbortAccountEvacuation != nil {
			var req struct {
				EvacuationID string `json:"evacuation_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			req.EvacuationID = strings.TrimSpace(req.EvacuationID)
			if !validEvacuationID(req.EvacuationID) {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			ack, err := cfg.AbortAccountEvacuation(
				r.Context(), accountID, req.EvacuationID,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account evacuation id does not match")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not abort account evacuation")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ack)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "finalize-evacuation"); ok && cfg.FinalizeAccountEvacuation != nil {
			var req struct {
				EvacuationID string `json:"evacuation_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			req.EvacuationID = strings.TrimSpace(req.EvacuationID)
			if !validEvacuationID(req.EvacuationID) {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			ack, err := cfg.FinalizeAccountEvacuation(
				r.Context(), accountID, req.EvacuationID,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account evacuation source not found")
				return
			case errors.Is(err, ErrCannotCloseDefault):
				writeJSONError(w, http.StatusForbidden, "the deployment's default account cannot be finalized")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account is not this evacuation's source")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not finalize account evacuation")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ack)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "complete-evacuation"); ok && cfg.ResumeAccountSystem != nil {
			var req struct {
				For          string `json:"for"`
				EvacuationID string `json:"evacuation_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.For == "" {
				writeJSONError(w, http.StatusBadRequest, "a suspension category (for) is required")
				return
			}
			req.EvacuationID = strings.TrimSpace(req.EvacuationID)
			if req.For != "evacuation" || !validEvacuationID(req.EvacuationID) {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			ack, err := cfg.ResumeAccountSystem(
				r.Context(), accountID, req.For, req.EvacuationID,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrAccountNotSuspended):
				writeJSONError(w, http.StatusConflict, "account is not suspended")
				return
			case errors.Is(err, ErrResumeWrongCategory):
				writeJSONError(w, http.StatusConflict, "suspension category does not match")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account evacuation id does not match")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not resume account")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ack)
			return
		}
		if cfg.ImportAccountArchive != nil && cfg.BeginAccountImport != nil && cfg.AccountImportStatus != nil {
			if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "start-import-evacuation"); ok {
				accountImportAction(w, r, cfg, jobClient, accountID, true)
				return
			}
			if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "import-evacuation-status"); ok {
				accountImportAction(w, r, cfg, jobClient, accountID, false)
				return
			}
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "import-evacuation"); ok && cfg.ImportAccountArchive != nil {
			evacuationID := strings.TrimSpace(
				r.Header.Get(AccountEvacuationIDHeader),
			)
			if !validEvacuationID(evacuationID) {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			var body io.Reader = r.Body
			var stream *validationStream
			report := func(err error) {
				if cfg.ReportAccountImportFailure != nil {
					cfg.ReportAccountImportFailure(r.Context(), accountID, err)
				}
			}
			if _, present := r.Header[http.CanonicalHeaderKey("X-Witself-Archive-URL")]; present {
				// Reuse the exact backup origin/token/size policy without changing
				// its wire headers or legacy validation behavior.
				source := r.Clone(r.Context())
				for _, name := range []string{"URL", "Token", "Size"} {
					source.Header.Set("X-Witself-Backup-Archive-"+name, r.Header.Get("X-Witself-Archive-"+name))
				}
				u, size, valid := backupArchiveSource(source, cfg.BackupValidationArchiveOrigin)
				if !valid {
					writeJSONError(w, http.StatusBadRequest, "a valid archive source is required")
					return
				}
				stream = startValidationStream(w, backupValidationHeartbeat)
				spool, err := downloadImportArchive(r, client, u, size, cfg)
				if err != nil {
					report(err)
					stream.finish(map[string]any{"schema_version": "witself.v0", "error": "archive download failed"})
					return
				}
				defer func() {
					_ = spool.Close()
					_ = cfg.removeArchiveSpool(spool)
				}()
				body = spool
			}
			fail := func(status int, message string) {
				if stream != nil {
					stream.finish(map[string]any{"schema_version": "witself.v0", "error": message})
					return
				}
				writeJSONError(w, status, message)
			}
			sum, err := cfg.ImportAccountArchive(
				r.Context(), accountID, evacuationID, body,
			)
			if err != nil {
				report(err)
			}
			switch {
			case errors.Is(err, ErrConflict):
				fail(http.StatusConflict, "account exists under a different evacuation")
				return
			case errors.Is(err, ErrArchiveTooNew):
				fail(http.StatusConflict, "archive schema is newer than this cell — upgrade the cell first")
				return
			case errors.Is(err, ErrBadArchive):
				fail(http.StatusBadRequest, "invalid or corrupt archive")
				return
			case err != nil:
				fail(http.StatusInternalServerError, "could not import account")
				return
			}
			ack := map[string]any{
				"schema_version":         "witself.v0",
				"account_id":             sum.AccountID,
				"status":                 sum.Status,
				"archive_schema_version": sum.SchemaVersion,
				"evacuation_id":          sum.EvacuationID,
				"evacuation_role":        sum.EvacuationRole,
				"already_imported":       sum.AlreadyImported,
				"evacuation_completed":   sum.EvacuationCompleted,
			}
			if stream != nil {
				stream.finish(ack)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ack)
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "events"); ok && cfg.LogAccountEvent != nil {
			var req struct {
				Verb      string         `json:"verb"`
				ActorKind string         `json:"actor_kind"`
				Metadata  map[string]any `json:"metadata"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if req.Verb == "" || req.ActorKind == "" {
				writeJSONError(w, http.StatusBadRequest, "verb and actor_kind are required")
				return
			}
			err := cfg.LogAccountEvent(r.Context(), accountID, req.Verb, req.ActorKind, req.Metadata)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrBadInput):
				// verb/actor/metadata mismatch — the caller has to fix
				// the caller, not swallow the error.
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not record account event")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"logged":         "true",
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "export-evacuation"); ok && cfg.StreamAccountExport != nil {
			evacuationID := strings.TrimSpace(
				r.Header.Get(AccountEvacuationIDHeader),
			)
			if !validEvacuationID(evacuationID) {
				writeJSONError(w, http.StatusBadRequest, "a valid evacuation id is required")
				return
			}
			// Preconditions surface as JSON errors; once streaming begins,
			// the archive's own trailing checksums are the integrity story.
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Witself-Export-Format", "1")
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			guard := newExportWriteGuard(w, exportWriteStallTimeout(cfg), cancel)
			err := cfg.StreamAccountExport(
				ctx, accountID, evacuationID, guard, guard.Flush,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case errors.Is(err, ErrConflict):
				writeJSONError(w, http.StatusConflict, "account is not fenced by this evacuation")
				return
			case err != nil:
				// Headers may already be sent; the truncated stream fails
				// the trailing-checksum verification downstream. Report the
				// exact error server-side because no safe response body remains
				// for diagnostics.
				if cfg.ReportAccountExportFailure != nil {
					cfg.ReportAccountExportFailure(r.Context(), accountID, err)
				}
				return
			}
			if err := guard.finish(); err != nil && cfg.ReportAccountExportFailure != nil {
				cfg.ReportAccountExportFailure(r.Context(), accountID, err)
			}
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:list-tickets"); ok && cfg.ListAdminTickets != nil {
			var req struct {
				AdminHandle string `json:"admin_handle"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if err := validateAdminHandle(req.AdminHandle); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			tickets, err := cfg.ListAdminTickets(r.Context(), accountID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not list support tickets")
				return
			}
			if tickets == nil {
				tickets = []SupportTicket{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"tickets":        tickets,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:get-ticket"); ok && cfg.GetAdminTicket != nil {
			var req struct {
				AdminHandle string `json:"admin_handle"`
				TicketID    string `json:"ticket_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if err := validateAdminHandle(req.AdminHandle); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if strings.TrimSpace(req.TicketID) == "" {
				writeJSONError(w, http.StatusBadRequest, "missing ticket_id")
				return
			}
			ticket, messages, err := cfg.GetAdminTicket(r.Context(), accountID, req.TicketID)
			switch {
			case errors.Is(err, ErrTicketNotFound):
				writeJSONError(w, http.StatusNotFound, "ticket not found")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read support ticket")
				return
			}
			if messages == nil {
				messages = []SupportTicketMessage{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"ticket":         ticket,
				"messages":       messages,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:open-email-ticket"); ok && cfg.OpenEmailTicket != nil {
			var req struct {
				Email          string `json:"email"`
				Subject        string `json:"subject"`
				Body           string `json:"body"`
				EmailMessageID string `json:"email_message_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			req.Email = strings.TrimSpace(req.Email)
			if req.Email == "" {
				writeJSONError(w, http.StatusBadRequest, "missing email")
				return
			}
			ticket, message, err := cfg.OpenEmailTicket(r.Context(), OpenEmailTicketRequest{
				AccountID:      accountID,
				Email:          req.Email,
				Subject:        req.Subject,
				Body:           req.Body,
				EmailMessageID: req.EmailMessageID,
			})
			if writeSupportEmailRouteError(w, err, "could not open support ticket from email") {
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"ticket_id":      ticket.ID,
				"message_id":     message.ID,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:reply-email-ticket"); ok && cfg.ReplyEmailTicket != nil {
			var req struct {
				Email          string `json:"email"`
				TicketID       string `json:"ticket_id"`
				Body           string `json:"body"`
				EmailMessageID string `json:"email_message_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			req.Email = strings.TrimSpace(req.Email)
			req.TicketID = strings.TrimSpace(req.TicketID)
			if req.Email == "" {
				writeJSONError(w, http.StatusBadRequest, "missing email")
				return
			}
			if req.TicketID == "" {
				writeJSONError(w, http.StatusBadRequest, "missing ticket_id")
				return
			}
			message, err := cfg.ReplyEmailTicket(r.Context(), ReplyEmailTicketRequest{
				AccountID:      accountID,
				Email:          req.Email,
				TicketID:       req.TicketID,
				Body:           req.Body,
				EmailMessageID: req.EmailMessageID,
			})
			if writeSupportEmailRouteError(w, err, "could not reply to support ticket from email") {
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"message_id":     message.ID,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:reply-ticket"); ok && cfg.ReplyAdminTicket != nil {
			var req struct {
				AdminHandle string `json:"admin_handle"`
				TicketID    string `json:"ticket_id"`
				Body        string `json:"body"`
				AsAssistant bool   `json:"as_assistant"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if err := validateAdminHandle(req.AdminHandle); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if strings.TrimSpace(req.TicketID) == "" {
				writeJSONError(w, http.StatusBadRequest, "missing ticket_id")
				return
			}
			msg, err := cfg.ReplyAdminTicket(r.Context(), ReplyAdminTicketRequest{
				AccountID:   accountID,
				AdminHandle: req.AdminHandle,
				TicketID:    req.TicketID,
				Body:        req.Body,
				AsAssistant: req.AsAssistant,
			})
			switch {
			case errors.Is(err, ErrTicketInputInvalid):
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			case errors.Is(err, ErrTicketNotFound):
				writeJSONError(w, http.StatusNotFound, "ticket not found")
				return
			case errors.Is(err, ErrTicketStateInvalid):
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not reply to support ticket")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"message":        msg,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:retriage-ticket"); ok && cfg.RetriageAdminTicket != nil {
			var req struct {
				AdminHandle string `json:"admin_handle"`
				TicketID    string `json:"ticket_id"`
				Category    string `json:"category"`
				Priority    string `json:"priority"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if err := validateAdminHandle(req.AdminHandle); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if strings.TrimSpace(req.TicketID) == "" {
				writeJSONError(w, http.StatusBadRequest, "missing ticket_id")
				return
			}
			ticket, err := cfg.RetriageAdminTicket(r.Context(), RetriageAdminTicketRequest{
				AccountID:   accountID,
				AdminHandle: req.AdminHandle,
				TicketID:    req.TicketID,
				Category:    req.Category,
				Priority:    req.Priority,
			})
			switch {
			case errors.Is(err, ErrTicketInputInvalid):
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			case errors.Is(err, ErrTicketNotFound):
				writeJSONError(w, http.StatusNotFound, "ticket not found")
				return
			case errors.Is(err, ErrTicketStateInvalid):
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not retriage support ticket")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"ticket":         ticket,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:change-ticket-state"); ok && cfg.ChangeAdminTicketState != nil {
			var req struct {
				AdminHandle string `json:"admin_handle"`
				TicketID    string `json:"ticket_id"`
				State       string `json:"state"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if err := validateAdminHandle(req.AdminHandle); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if strings.TrimSpace(req.TicketID) == "" {
				writeJSONError(w, http.StatusBadRequest, "missing ticket_id")
				return
			}
			if strings.TrimSpace(req.State) == "" {
				writeJSONError(w, http.StatusBadRequest, "missing state")
				return
			}
			ticket, err := cfg.ChangeAdminTicketState(r.Context(), ChangeAdminTicketStateRequest{
				AccountID:   accountID,
				AdminHandle: req.AdminHandle,
				TicketID:    req.TicketID,
				NewState:    strings.TrimSpace(req.State),
			})
			switch {
			case errors.Is(err, ErrTicketStateInvalid):
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			case errors.Is(err, ErrTicketNotFound):
				writeJSONError(w, http.StatusNotFound, "ticket not found")
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not change ticket state")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"ticket":         ticket,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:get-support-policy"); ok && cfg.GetAdminSupportPolicy != nil {
			var req struct {
				AdminHandle string `json:"admin_handle"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if err := validateAdminHandle(req.AdminHandle); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			policy, err := cfg.GetAdminSupportPolicy(r.Context(), accountID)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not read support_policy")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account_id":     accountID,
				"support_policy": policy,
			})
			return
		}
		if accountID, ok := pathActionID(r.URL.Path, "/v1/accounts/", "admin:set-support-policy"); ok && cfg.SetAdminSupportPolicy != nil {
			var req struct {
				AdminHandle string `json:"admin_handle"`
				Policy      string `json:"policy"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if err := validateAdminHandle(req.AdminHandle); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if strings.TrimSpace(req.Policy) == "" {
				writeJSONError(w, http.StatusBadRequest, "missing policy")
				return
			}
			result, err := cfg.SetAdminSupportPolicy(r.Context(), SetAdminSupportPolicyRequest{
				AccountID:   accountID,
				AdminHandle: req.AdminHandle,
				NewPolicy:   strings.TrimSpace(req.Policy),
			})
			switch {
			case errors.Is(err, ErrTicketInputInvalid):
				// Reused: store returns ErrTicketInputInvalid for
				// unknown policy strings — same "bad input" bucket.
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
				return
			case err != nil:
				writeJSONError(w, http.StatusInternalServerError, "could not set support_policy")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": "witself.v0",
				"account_id":     result.AccountID,
				"policy_from":    result.PolicyFrom,
				"policy_to":      result.PolicyTo,
			})
			return
		}
		// Deliberately distinct from the handlers' "account not found": the
		// control plane treats that exact string as authoritative and this
		// one as retryable, so a cell that doesn't serve an action yet never
		// burns a verification link or a reap candidate.
		writeJSONError(w, http.StatusNotFound, "unknown account action")
	}
}

// Each socket read gets a fresh idle deadline; the client timeout also bounds
// the complete response download. No redirect may forward the capability.
type backupArchiveConn struct{ net.Conn }

func (c backupArchiveConn) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(2 * time.Minute)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func newBackupArchiveClient() *http.Client {
	return newBackupArchiveClientWithTimeout(15 * time.Minute)
}

func newBackupArchiveClientWithTimeout(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	transport.ForceAttemptHTTP2 = false
	transport.ResponseHeaderTimeout = 2 * time.Minute
	// The cloned default transport may already advertise h2 through ALPN while
	// this transport, with HTTP/2 disabled and its own dialer, only speaks
	// HTTP/1.1. Pin ALPN so an h2-capable origin cannot select a protocol the
	// client will not parse (the failure is an immediate "malformed HTTP
	// response" on the first SETTINGS frame).
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if transport.TLSClientConfig != nil {
		tlsConfig = transport.TLSClientConfig.Clone()
		if tlsConfig.MinVersion < tls.VersionTLS12 {
			tlsConfig.MinVersion = tls.VersionTLS12
		}
	}
	tlsConfig.NextProtos = []string{"http/1.1"}
	transport.TLSClientConfig = tlsConfig
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return backupArchiveConn{conn}, nil
	}
	return &http.Client{
		Transport: transport, Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var backupArchiveCapabilityPattern = regexp.MustCompile(`^cap_[0-9a-f]{64}$`)
var backupArchiveSizePattern = regexp.MustCompile(`^[0-9]+$`)

// NormalizeBackupValidationArchiveOrigin validates the optional pull origin.
// Empty leaves legacy request-body validation available without enabling pulls.
func NormalizeBackupValidationArchiveOrigin(origin string) (string, error) {
	if origin == "" {
		return "", nil
	}
	normalized := strings.TrimSuffix(origin, "/")
	u, err := neturl.Parse(normalized)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(normalized, "?#") {
		return "", errors.New("backup validation archive origin must be an HTTPS origin with a host and no path, query, fragment, or userinfo")
	}
	return normalized, nil
}

func backupArchiveSource(r *http.Request, origin string) (*neturl.URL, int64, bool) {
	u, err := neturl.Parse(r.Header.Get("X-Witself-Backup-Archive-URL"))
	normalized, originErr := NormalizeBackupValidationArchiveOrigin(origin)
	allowed, allowedErr := neturl.Parse(normalized)
	sizeText := r.Header.Get("X-Witself-Backup-Archive-Size")
	size, sizeErr := strconv.ParseInt(sizeText, 10, 64)
	valid := err == nil && originErr == nil && allowedErr == nil && normalized != "" &&
		u.Scheme == "https" && allowed.Scheme == "https" && u.Host != "" && u.Host == allowed.Host &&
		u.User == nil && u.Fragment == "" && allowed.User == nil && allowed.Path == "" &&
		allowed.RawQuery == "" && allowed.Fragment == "" &&
		backupArchiveCapabilityPattern.MatchString(r.Header.Get("X-Witself-Backup-Archive-Token")) &&
		backupArchiveSizePattern.MatchString(sizeText) && sizeErr == nil && size > 0 && size <= 8<<30
	return u, size, valid
}

// backupValidationHeartbeat is how often a pull-path validation writes a
// newline to the already-started response so no proxy between the control
// plane and the cell times out waiting for the first byte while the cell
// downloads and imports an archive that can take many minutes.
var backupValidationHeartbeat = 10 * time.Second

// validationStream sends the response headers for a pull-path validation
// immediately and keeps the connection alive with newline heartbeats until
// finish writes the exact acknowledgement or a value-free error object. The
// control plane accepts only the exact acknowledgement, so a failure after
// the headers stays fail-closed even though the status is already 200.
type validationStream struct {
	w    http.ResponseWriter
	mu   sync.Mutex
	stop chan struct{}
	done chan struct{}
}

func flushResponse(w http.ResponseWriter) {
	if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
}

func startValidationStream(w http.ResponseWriter, interval time.Duration) *validationStream {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	flushResponse(w)
	s := &validationStream{w: w, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.mu.Lock()
				_, _ = io.WriteString(s.w, "\n")
				flushResponse(s.w)
				s.mu.Unlock()
			}
		}
	}()
	return s
}

func (s *validationStream) finish(body map[string]any) {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = json.NewEncoder(s.w).Encode(body)
}

// accountBackupHandler is a separate authority boundary from account
// lifecycle and provisioning. A provisioning credential is explicitly
// rejected even if configuration accidentally gives both token classes the
// same value. Disabled backup actions return 404 before authentication so a
// routine committed restore endpoint cannot appear by configuration drift.
func accountBackupHandler(cfg Config) http.HandlerFunc {
	return accountBackupHandlerWithArchiveClient(cfg, newBackupArchiveClient())
}

func accountBackupHandlerWithArchiveClient(cfg Config, client *http.Client) http.HandlerFunc {
	if cfg.backupValidationJobs == nil {
		cfg.backupValidationJobs = newBackupValidationJobs(context.Background(), cfg.BackupValidationJobConcurrency, cfg.BackupValidationResultRetention)
	}
	jobClient := newBackupArchiveClientWithTimeout(backupValidationJobTimeout(cfg))
	// Preserve injected transport policy for handler tests and custom trust roots.
	jobClient.Transport = client.Transport
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		exportAccountID, exportBackup := pathActionID(
			r.URL.Path, "/v1/accounts/", "export-backup",
		)
		validateAccountID, validateBackup := pathActionID(
			r.URL.Path, "/v1/accounts/", "validate-backup",
		)
		startAccountID, startValidation := pathActionID(
			r.URL.Path, "/v1/accounts/", "start-validate-backup",
		)
		statusAccountID, validationStatus := pathActionID(
			r.URL.Path, "/v1/accounts/", "validate-backup-status",
		)
		exportBackup = exportBackup && cfg.StreamAccountBackup != nil
		validateBackup = validateBackup &&
			cfg.BackupValidationEnabled &&
			cfg.ValidateAccountBackup != nil
		asyncValidationEnabled := cfg.BackupValidationEnabled && cfg.ValidateAccountBackup != nil &&
			cfg.BeginBackupValidation != nil && cfg.BackupValidationInProgress != nil
		startValidation = startValidation && asyncValidationEnabled
		validationStatus = validationStatus && asyncValidationEnabled
		if !exportBackup && !validateBackup && !startValidation && !validationStatus {
			writeJSONError(w, http.StatusNotFound, "unknown backup action")
			return
		}

		tok, ok := bearerToken(r)
		provisionTokenPresented := ok && cfg.ProvisionToken != "" &&
			subtle.ConstantTimeCompare(
				[]byte(tok), []byte(cfg.ProvisionToken),
			) == 1
		if !ok || cfg.BackupToken == "" || provisionTokenPresented ||
			subtle.ConstantTimeCompare(
				[]byte(tok), []byte(cfg.BackupToken),
			) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid backup token")
			return
		}

		backupID := strings.TrimSpace(r.Header.Get(AccountBackupIDHeader))
		if !validBackupID(backupID) {
			writeJSONError(w, http.StatusBadRequest, "a valid backup id is required")
			return
		}

		if exportBackup {
			cellName := cfg.CellName
			if names, present := r.Header[http.CanonicalHeaderKey(AccountBackupCellHeader)]; present {
				if len(names) != 1 || !validCellName(names[0]) {
					writeJSONError(w, http.StatusBadRequest, "a valid backup cell name is required")
					return
				}
				cellName = names[0]
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Witself-Export-Format", "1")
			w.Header().Set("X-Witself-Export-Purpose", "backup")
			w.Header().Set(AccountBackupIDHeader, backupID)
			w.Header().Set(AccountBackupCellHeader, cellName)
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			guard := newExportWriteGuard(w, exportWriteStallTimeout(cfg), cancel)
			err := cfg.StreamAccountBackup(
				ctx, exportAccountID, backupID, cellName, guard, guard.Flush,
			)
			switch {
			case errors.Is(err, ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "account not found")
			case errors.Is(err, ErrConflict):
				writeJSONError(
					w, http.StatusConflict,
					"account is temporarily not backup-portable",
				)
			case err != nil:
				if cfg.ReportAccountExportFailure != nil {
					cfg.ReportAccountExportFailure(
						r.Context(), exportAccountID, err,
					)
				}
			default:
				if err := guard.finish(); err != nil && cfg.ReportAccountExportFailure != nil {
					cfg.ReportAccountExportFailure(r.Context(), exportAccountID, err)
				}
			}
			return
		}

		if startValidation || validationStatus {
			accountID := statusAccountID
			if startValidation {
				accountID = startAccountID
			}
			backupValidationAction(w, r, cfg, jobClient, accountID, backupID, startValidation)
			return
		}

		var body io.Reader = r.Body
		var stream *validationStream
		report := func(err error) {
			if cfg.ReportAccountBackupValidationFailure != nil {
				cfg.ReportAccountBackupValidationFailure(r.Context(), validateAccountID, err)
			}
		}
		if _, present := r.Header[http.CanonicalHeaderKey("X-Witself-Backup-Archive-URL")]; present {
			u, size, valid := backupArchiveSource(r, cfg.BackupValidationArchiveOrigin)
			if !valid {
				writeJSONError(w, http.StatusBadRequest, "a valid backup archive source is required")
				return
			}
			download, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "a valid backup archive source is required")
				return
			}
			download.Header.Set("Authorization", "Bearer "+r.Header.Get("X-Witself-Backup-Archive-Token"))
			response, err := client.Do(download)
			if err != nil {
				report(fmt.Errorf("start backup archive download: %w", err))
				writeJSONError(w, http.StatusBadGateway, "backup archive download failed")
				return
			}
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != http.StatusOK || response.ContentLength != size {
				report(fmt.Errorf("backup archive download answered status %d with content length %d for advertised size %d", response.StatusCode, response.ContentLength, size))
				writeJSONError(w, http.StatusBadGateway, "backup archive download failed")
				return
			}
			// The download and the rollback-only import together take minutes;
			// send the headers now and heartbeat so the control plane's fetch is
			// never left waiting for a first byte.
			stream = startValidationStream(w, backupValidationHeartbeat)
			// Spool the archive to the pod's writable temp directory at network
			// speed and prove the exact advertised size before validating. The
			// import must never pace the control plane's stream: a single slow
			// import step would otherwise exceed the download client's idle read
			// deadline and fail a healthy archive.
			spool, err := cfg.createArchiveSpool("witself-backup-validate-*.tar.gz")
			if err != nil {
				report(fmt.Errorf("spool backup archive: %w", err))
				stream.finish(map[string]any{"schema_version": "witself.v0", "error": "could not validate backup"})
				return
			}
			defer func() {
				_ = spool.Close()
				_ = cfg.removeArchiveSpool(spool)
			}()
			copied, copyErr := io.Copy(spool, io.LimitReader(response.Body, size))
			if copyErr != nil || copied != size {
				if copyErr == nil {
					copyErr = io.ErrUnexpectedEOF
				}
				report(fmt.Errorf("download backup archive (%d of %d bytes): %w", copied, size, copyErr))
				stream.finish(map[string]any{"schema_version": "witself.v0", "error": "backup archive download failed"})
				return
			}
			if _, err := spool.Seek(0, io.SeekStart); err != nil {
				report(fmt.Errorf("rewind backup archive spool: %w", err))
				stream.finish(map[string]any{"schema_version": "witself.v0", "error": "could not validate backup"})
				return
			}
			body = spool
		}
		fail := func(status int, msg string) {
			if stream != nil {
				stream.finish(map[string]any{"schema_version": "witself.v0", "error": msg})
				return
			}
			writeJSONError(w, status, msg)
		}
		sum, err := cfg.ValidateAccountBackup(
			r.Context(), validateAccountID, backupID, body,
		)
		if err != nil {
			report(err)
		}
		switch {
		case errors.Is(err, ErrConflict):
			fail(http.StatusConflict, "backup validation target already contains the account")
			return
		case errors.Is(err, ErrArchiveTooNew):
			fail(http.StatusConflict, "backup schema is newer than this cell — upgrade the cell first")
			return
		case errors.Is(err, ErrBadArchive):
			fail(http.StatusBadRequest, "invalid or mismatched backup archive")
			return
		case err != nil:
			fail(http.StatusInternalServerError, "could not validate backup")
			return
		}
		ack := map[string]any{
			"schema_version":         "witself.v0",
			"account_id":             sum.AccountID,
			"status":                 sum.Status,
			"archive_schema_version": sum.SchemaVersion,
			"purpose":                "backup",
			"backup_id":              sum.BackupID,
			"validated":              true,
		}
		if stream != nil {
			stream.finish(ack)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ack)
	}
}

// eventsAdminCellHandler serves POST /v1/events/admin:list — the
// cell-wide audit-event tail the control plane fans out to for the
// fleet dashboard's events pane. Body carries optional filters
// (since, until, verb, limit) and a page_token cursor.
func eventsAdminCellHandler(provisionToken string, list func(ctx context.Context, filter EventFilter) (EventPage, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(provisionToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		var req struct {
			AdminHandle string `json:"admin_handle"`
			Since       string `json:"since"`
			Until       string `json:"until"`
			Verb        string `json:"verb"`
			Limit       int    `json:"limit"`
			PageToken   string `json:"page_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if err := validateAdminHandle(req.AdminHandle); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		filter := EventFilter{
			Verb:   req.Verb,
			Limit:  req.Limit,
			Cursor: req.PageToken,
		}
		if s := strings.TrimSpace(req.Since); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "since must be RFC3339")
				return
			}
			filter.Since = &t
		}
		if s := strings.TrimSpace(req.Until); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "until must be RFC3339")
				return
			}
			filter.Until = &t
		}
		page, err := list(r.Context(), filter)
		switch {
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not list events")
			return
		}
		if page.Events == nil {
			page.Events = []Event{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":  "witself.v0",
			"events":          page.Events,
			"next_page_token": page.NextCursor,
		})
	}
}

// validateAdminHandle checks that s matches the ADMIN_HANDLE shape the
// control plane uses when minting an admin. Cell-side is defense in
// depth; the CP already runs the same check.
func validateAdminHandle(s string) error {
	if len(s) < 2 || len(s) > 32 {
		return errors.New("invalid admin_handle (2-32 chars)")
	}
	if s[0] < 'a' || s[0] > 'z' {
		return errors.New("invalid admin_handle (must start with a lowercase letter)")
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !ok {
			return errors.New("invalid admin_handle (letters/digits/underscore/hyphen only)")
		}
	}
	return nil
}

// supportAdminCellHandler serves POST /v1/support/admin:list-tickets —
// the cell-wide admin ticket list used by the control-plane fan-out.
// Provision-token authorized like the other admin routes; body carries
// optional filters (states, since, limit) and a page_token for cursor
// pagination.
func supportAdminCellHandler(provisionToken string, list func(ctx context.Context, in ListAdminTicketsAllRequest) (ListAdminTicketsAllResult, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		tok, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(provisionToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		var req struct {
			AdminHandle string   `json:"admin_handle"`
			States      []string `json:"states"`
			Since       string   `json:"since"`
			Limit       int      `json:"limit"`
			PageToken   string   `json:"page_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if err := validateAdminHandle(req.AdminHandle); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		var since *time.Time
		if s := strings.TrimSpace(req.Since); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "since must be RFC3339")
				return
			}
			since = &t
		}
		result, err := list(r.Context(), ListAdminTicketsAllRequest{
			States:    req.States,
			Since:     since,
			Limit:     req.Limit,
			PageToken: req.PageToken,
		})
		switch {
		case errors.Is(err, ErrTicketStateInvalid):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not list support tickets")
			return
		}
		if result.Tickets == nil {
			result.Tickets = []SupportTicket{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":  "witself.v0",
			"tickets":         result.Tickets,
			"next_page_token": result.NextPageToken,
		})
	}
}

// supportContactMatchAdminHandler serves the provision-token-authorized,
// cell-wide contact-email lookup used by support-email intake fan-out.
func supportContactMatchAdminHandler(provisionToken string, match func(ctx context.Context, email string) ([]SupportContactMatch, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAuthenticatedNoStoreDefault(w)
		token, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(provisionToken)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "invalid provision token")
			return
		}
		var req struct {
			Email string `json:"email"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		req.Email = strings.TrimSpace(req.Email)
		if req.Email == "" {
			writeJSONError(w, http.StatusBadRequest, "missing email")
			return
		}
		matches, err := match(r.Context(), req.Email)
		switch {
		case errors.Is(err, ErrTicketInputInvalid), errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, "invalid support contact match request")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not match support contact")
			return
		}
		if matches == nil {
			matches = []SupportContactMatch{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"matches":        matches,
		})
	}
}

func writeSupportEmailRouteError(w http.ResponseWriter, err error, internalMessage string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrTicketInputInvalid), errors.Is(err, ErrBadInput):
		writeJSONError(w, http.StatusBadRequest, "invalid support email intake")
	case errors.Is(err, ErrSupportSenderMismatch):
		writeJSONError(w, http.StatusForbidden, ErrSupportSenderMismatch.Error())
	case errors.Is(err, ErrSupportNotIncluded):
		writeJSONError(w, http.StatusForbidden, ErrSupportNotIncluded.Error())
	case errors.Is(err, ErrSupportDisabled):
		writeJSONError(w, http.StatusConflict, ErrSupportDisabled.Error())
	case errors.Is(err, ErrTicketNotFound), errors.Is(err, ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "ticket or account not found")
	case errors.Is(err, ErrTicketStateInvalid):
		writeJSONError(w, http.StatusConflict, "support ticket is closed")
	case errors.Is(err, ErrAccountNotActive):
		writeJSONError(w, http.StatusForbidden, ErrAccountNotActive.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, internalMessage)
	}
	return true
}

// suspendAccountHandler freezes every write on the account at the owner's
// request. Owner-only; the seeded default account is refused; only-if-active.
// Reachable at any status the caller reaches with (a pending caller gets a
// 409, not a 403) — the auth gate lets it through, the store adjudicates.
func suspendAccountHandler(auth AuthFunc, suspend func(ctx context.Context, accountID, operatorID, reason string) error) http.HandlerFunc {
	return requireOperatorAnyStatus(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req) // body optional
		err := suspend(r.Context(), p.accountID, p.operatorID, strings.TrimSpace(req.Reason))
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "account not found")
			return
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "only the account owner can suspend the account")
			return
		case errors.Is(err, ErrCannotCloseDefault):
			writeJSONError(w, http.StatusForbidden, "the deployment's default account cannot be suspended")
			return
		case errors.Is(err, ErrAccountNotActive):
			writeJSONError(w, http.StatusConflict, "account is not active — nothing to suspend")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not suspend account")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"schema_version": "witself.v0",
			"account_id":     p.accountID,
			"status":         "suspended",
		})
	})
}

// resumeAccountHandler undoes an owner-initiated suspension. Owner-only, and
// refuses to un-suspend a suspension initiated by a different authority
// (fleet-admin, migration, ...) — the authority that suspended is the one
// that resumes.
func resumeAccountHandler(auth AuthFunc, resume func(ctx context.Context, accountID, operatorID string) error) http.HandlerFunc {
	return requireOperatorAnyStatus(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		err := resume(r.Context(), p.accountID, p.operatorID)
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "account not found")
			return
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "only the account owner can resume the account")
			return
		case errors.Is(err, ErrCannotSelfResume):
			writeJSONError(w, http.StatusForbidden, "this suspension was not initiated by you — the authority that suspended must resume")
			return
		case errors.Is(err, ErrAccountNotSuspended):
			writeJSONError(w, http.StatusConflict, "account is not suspended")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not resume account")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"schema_version": "witself.v0",
			"account_id":     p.accountID,
			"status":         "active",
		})
	})
}

// closeAccountHandler permanently closes the authenticated operator's account:
// tombstone + revoke every live credential. Owner-only; the seeded default
// account is refused. Idempotent. Not status-gated: a pending account can
// always be abandoned by its owner.
func closeAccountHandler(auth AuthFunc, closeAccount func(ctx context.Context, accountID, operatorID, reason, ownerBearer string) error) http.HandlerFunc {
	return requireOperatorAnyStatus(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req) // body optional
		if writeAccountCloseError(w, closeAccount(r.Context(), p.accountID, p.operatorID, req.Reason, p.bearer)) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"schema_version": "witself.v0",
			"account_id":     p.accountID,
			"status":         "closed",
		})
	})
}

// ErrAccountBillingClosePending leaves the account and its credentials intact
// when the billing coordinator cannot confirm durable cancellation.
var ErrAccountBillingClosePending = errors.New("account billing closure could not be confirmed")

func writeAccountCloseError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, ErrNotAccountOwner):
		writeJSONError(w, http.StatusForbidden, "only the account owner can close the account")
	case errors.Is(err, ErrCannotCloseDefault):
		writeJSONError(w, http.StatusForbidden, "the deployment's default account cannot be closed")
	case errors.Is(err, ErrConflict):
		writeJSONError(w, http.StatusConflict, "active vault key enrollment or rotation must be cancelled before closing the account")
	case errors.Is(err, ErrAccountBillingClosePending):
		writeJSONError(w, http.StatusServiceUnavailable, "billing cancellation could not be confirmed; the account remains open; retry closing the account")
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, "could not close account")
	default:
		return false
	}
	return true
}

func accountCloseEligibilityHandler(auth AuthFunc, check func(context.Context, string, string) error) http.HandlerFunc {
	return requireOperatorAnyStatus(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		if writeAccountCloseError(w, check(r.Context(), p.accountID, p.operatorID)) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"schema_version": "witself.v0",
			"kind":           "operator",
			"account_id":     p.accountID,
			"operator_id":    p.operatorID,
			"account_role":   "account_owner",
		})
	})
}

// getAccountHandler returns the authenticated operator's account lifecycle
// record. Deliberately not status-gated: a pending account's owner checks here
// whether activation has happened yet.
func getAccountHandler(auth AuthFunc, get func(ctx context.Context, accountID string) (AccountRecord, error)) http.HandlerFunc {
	return requireOperatorAnyStatus(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		rec, err := get(r.Context(), p.accountID)
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "account not found")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not read account")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "account": rec})
	})
}

// renameAccountHandler changes the account's server-side display name.
// Owner-only, active-only (requireOperator's gate covers the latter).
func renameAccountHandler(auth AuthFunc, rename func(ctx context.Context, accountID, operatorID, displayName string) error) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			DisplayName string `json:"display_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		req.DisplayName = strings.TrimSpace(req.DisplayName)
		if req.DisplayName == "" {
			writeJSONError(w, http.StatusBadRequest, "missing display_name")
			return
		}
		err := rename(r.Context(), p.accountID, p.operatorID, req.DisplayName)
		switch {
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "only the account owner can rename the account")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not rename account")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"schema_version": "witself.v0",
			"account_id":     p.accountID,
			"display_name":   req.DisplayName,
		})
	})
}

func getPlacementPolicyHandler(auth AuthFunc, get func(ctx context.Context, accountID, operatorID string) (placement.Policy, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		policy, err := get(r.Context(), p.accountID, p.operatorID)
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "account not found")
			return
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "only the account owner may view placement policy")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not read placement policy")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":   "witself.v0",
			"placement_policy": policy,
		})
	})
}

func setPlacementPolicyHandler(auth AuthFunc, set func(ctx context.Context, accountID, operatorID string, policy placement.Policy) (placement.Policy, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req placement.Policy
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		policy, err := set(r.Context(), p.accountID, p.operatorID, req)
		switch {
		case errors.Is(err, placement.ErrInvalidPolicy):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "account not found")
			return
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "only the account owner may change placement policy")
			return
		case errors.Is(err, ErrAccountNotActive):
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not change placement policy")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":   "witself.v0",
			"placement_policy": policy,
		})
	})
}

// whoamiHandler returns the authenticated operator principal, or 401.
func whoamiHandler(
	auth AuthFunc,
	getAccountRole func(context.Context, string, string) (string, error),
) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		principal := map[string]string{
			"kind":        "operator",
			"operator_id": p.operatorID,
			"account_id":  p.accountID,
		}
		if getAccountRole != nil {
			role, err := getAccountRole(r.Context(), p.accountID, p.operatorID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not resolve account role")
				return
			}
			role = strings.TrimSpace(role)
			if role == "" || len(role) > 64 {
				writeJSONError(w, http.StatusInternalServerError, "invalid account role")
				return
			}
			principal["account_role"] = role
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"principal":      principal,
		})
	})
}

func createRealmHandler(auth AuthFunc, create func(ctx context.Context, accountID, name string) (Realm, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
			writeJSONError(w, http.StatusBadRequest, "missing name")
			return
		}
		realm, err := create(r.Context(), p.accountID, req.Name)
		if errors.Is(err, ErrConflict) {
			writeJSONError(w, http.StatusConflict, "realm already exists")
			return
		}
		if errors.Is(err, ErrPlanLimit) {
			// The message names the cap and the plan; pass it through so the
			// refusal explains itself.
			writeJSONError(w, http.StatusForbidden, err.Error())
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not create realm")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "realm": realm})
	})
}

// listAccountEventsHandler serves the owner's audit trail. Query params
// (all optional): since, until (RFC3339), verb (exact), limit (default
// 50, capped at 500 in the store), after (opaque cursor from a previous
// page's next_cursor). Non-owner operators are refused with 403 —
// audit visibility is an owner-tier privilege, not a general operator
// one.
func listAccountEventsHandler(auth AuthFunc, list func(ctx context.Context, accountID, operatorID string, filter EventFilter) (EventPage, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		q := r.URL.Query()
		filter := EventFilter{
			Verb:   q.Get("verb"),
			Cursor: q.Get("after"),
		}
		if s := q.Get("since"); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "since must be RFC3339 (e.g. 2026-01-02T15:04:05Z)")
				return
			}
			filter.Since = &t
		}
		if s := q.Get("until"); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "until must be RFC3339 (e.g. 2026-01-02T15:04:05Z)")
				return
			}
			filter.Until = &t
		}
		if s := q.Get("limit"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 {
				writeJSONError(w, http.StatusBadRequest, "limit must be a positive integer")
				return
			}
			filter.Limit = n
		}
		page, err := list(r.Context(), p.accountID, p.operatorID, filter)
		if err != nil {
			switch {
			case errors.Is(err, ErrNotAccountOwner):
				writeJSONError(w, http.StatusForbidden, "only the account owner may view the audit trail")
			case errors.Is(err, ErrBadInput):
				writeJSONError(w, http.StatusBadRequest, err.Error())
			default:
				writeJSONError(w, http.StatusInternalServerError, "could not list account events")
			}
			return
		}
		if page.Events == nil {
			page.Events = []Event{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"events":         page.Events,
			"next_cursor":    page.NextCursor,
		})
	})
}

func listRealmsHandler(auth AuthFunc, list func(ctx context.Context, accountID string) ([]Realm, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		realms, err := list(r.Context(), p.accountID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not list realms")
			return
		}
		if realms == nil {
			realms = []Realm{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "realms": realms})
	})
}

func deleteRealmHandler(auth AuthFunc, deleteRealm func(ctx context.Context, accountID, realmID string) error) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		err := deleteRealm(r.Context(), p.accountID, r.PathValue("realm"))
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "realm not found")
			return
		case errors.Is(err, ErrRealmEmailRouteRetirementRequired):
			writeJSONError(w, http.StatusConflict, "realm deletion requires managed email route retirement")
			return
		case errors.Is(err, ErrConflict):
			writeJSONError(w, http.StatusConflict, "realm is not empty")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not delete realm")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func createAgentHandler(
	auth AuthFunc,
	create func(ctx context.Context, accountID, realmID string, in CreateAgentRequest) (Agent, error),
) http.HandlerFunc {
	return createAgentRequestHandler(auth, create, false)
}

func createAgentWithEmailSegmentHandler(
	auth AuthFunc,
	create func(ctx context.Context, accountID, realmID string, in CreateAgentRequest) (Agent, error),
) http.HandlerFunc {
	return createAgentRequestHandler(auth, create, true)
}

func createAgentRequestHandler(
	auth AuthFunc,
	create func(ctx context.Context, accountID, realmID string, in CreateAgentRequest) (Agent, error),
	requireEmailSegment bool,
) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req CreateAgentRequest
		if requireEmailSegment {
			var body createAgentWithEmailSegmentBody
			if err := decodeStrictAgentEmailJSON(w, r, &body, 8*1024); err != nil ||
				body.Name == "" || body.EmailAgentSegment == nil ||
				!validCanonicalAgentEmailSegment(*body.EmailAgentSegment) {
				writeJSONError(w, http.StatusBadRequest, "invalid agent email segment request")
				return
			}
			req = CreateAgentRequest{
				Name: body.Name, EmailAgentSegment: *body.EmailAgentSegment,
			}
		} else {
			var body createAgentBody
			if err := decodeStrictAgentEmailJSON(w, r, &body, 8*1024); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid agent create request")
				return
			}
			req.Name = body.Name
		}
		if req.Name == "" {
			writeJSONError(w, http.StatusBadRequest, "missing name")
			return
		}
		agent, err := create(r.Context(), p.accountID, r.PathValue("realm"), req)
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "realm not found")
			return
		case errors.Is(err, ErrAgentEmailAddressConflict):
			writeAgentEmailAddressConflictError(w)
			return
		case errors.Is(err, ErrConflict):
			writeJSONError(w, http.StatusConflict, "agent already exists")
			return
		case errors.Is(err, ErrPlanLimit):
			// The message names the cap and the plan; pass it through so the
			// refusal explains itself.
			writeJSONError(w, http.StatusForbidden, err.Error())
			return
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, "invalid agent email segment")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not create agent")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "agent": agent})
	})
}

func writeAgentEmailAddressConflictError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"schema_version": "witself.v0",
		"code":           "agent_email_address_conflict",
		"error":          "agent email address is already reserved; retry with a different --email-agent-segment",
		"retryable":      false,
	})
}

func listAgentsHandler(auth AuthFunc, list func(ctx context.Context, accountID, realmID string) ([]Agent, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		agents, err := list(r.Context(), p.accountID, r.PathValue("realm"))
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not list agents")
			return
		}
		if agents == nil {
			agents = []Agent{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "agents": agents})
	})
}

func deleteAgentHandler(auth AuthFunc, deleteAgent func(ctx context.Context, accountID, realmID, agentID string) error) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		err := deleteAgent(r.Context(), p.accountID, r.PathValue("realm"), r.PathValue("agent"))
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "agent not found")
			return
		case errors.Is(err, ErrConflict):
			writeJSONError(w, http.StatusConflict, "active vault key enrollment or rotation must be cancelled before deleting the agent")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not delete agent")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func createAgentTokenHandler(auth AuthFunc, create func(ctx context.Context, accountID, actorOperatorID, agentID string) (string, string, string, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		agentID := r.PathValue("agent")
		tok, tokenID, agentName, err := create(r.Context(), p.accountID, p.operatorID, agentID)
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "agent not found")
			return
		}
		if errors.Is(err, ErrAccountNotActive) {
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not create token")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"schema_version": "witself.v0",
			"agent_token":    tok,
			"token_id":       tokenID,
			"agent_id":       agentID,
			"agent_name":     agentName,
		})
	})
}

func createCuratorTokenHandler(
	auth AuthFunc,
	create func(context.Context, string, string, string, string, string, time.Duration) (string, string, string, time.Time, error),
) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			AccessProfile string `json:"access_profile"`
			DisplayName   string `json:"display_name"`
			TTL           string `json:"ttl"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid curator token request")
			return
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid curator token request")
			return
		}
		req.AccessProfile = strings.TrimSpace(req.AccessProfile)
		req.DisplayName = strings.TrimSpace(req.DisplayName)
		if req.AccessProfile != AccessProfileCuratorPreview && req.AccessProfile != AccessProfileCuratorApply {
			writeJSONError(w, http.StatusBadRequest, "access_profile must be curator-preview or curator-apply")
			return
		}
		if req.DisplayName == "" || len(req.DisplayName) > 255 {
			writeJSONError(w, http.StatusBadRequest, "display_name is required and must not exceed 255 bytes")
			return
		}
		for _, char := range req.DisplayName {
			if unicode.IsControl(char) {
				writeJSONError(w, http.StatusBadRequest, "display_name must not contain control characters")
				return
			}
		}
		ttl, err := time.ParseDuration(strings.TrimSpace(req.TTL))
		if err != nil || ttl <= 0 || ttl > 24*time.Hour {
			writeJSONError(w, http.StatusBadRequest, "ttl must be greater than zero and no more than 24h")
			return
		}

		agentID := strings.TrimSpace(r.PathValue("agent"))
		if agentID == "" {
			writeJSONError(w, http.StatusBadRequest, "agent id is required")
			return
		}
		tok, tokenID, agentName, expiresAt, err := create(
			r.Context(), p.accountID, p.operatorID, agentID,
			req.AccessProfile, req.DisplayName, ttl,
		)
		switch {
		case errors.Is(err, ErrBadInput):
			writeJSONError(w, http.StatusBadRequest, "invalid curator token request")
			return
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "agent not found")
			return
		case errors.Is(err, ErrAccountNotActive):
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not create curator token")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"agent_token":    tok,
			"token_id":       tokenID,
			"agent_id":       agentID,
			"agent_name":     agentName,
			"access_profile": req.AccessProfile,
			"display_name":   req.DisplayName,
			"expires_at":     expiresAt,
		})
	})
}

func createOperatorTokenHandler(auth AuthFunc, create func(ctx context.Context, accountID, operatorID, displayName string, ttl *time.Duration) (string, string, *time.Time, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			DisplayName string `json:"display_name,omitempty"`
			TTL         string `json:"ttl,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		displayName := strings.TrimSpace(req.DisplayName)

		var ttl *time.Duration
		if req.TTL != "" {
			d, err := time.ParseDuration(req.TTL)
			if err != nil || d <= 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid ttl")
				return
			}
			ttl = &d
		}

		tok, tokenID, expiresAt, err := create(r.Context(), p.accountID, p.operatorID, displayName, ttl)
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "operator not found")
			return
		}
		if errors.Is(err, ErrAccountNotActive) {
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not create token")
			return
		}
		out := map[string]string{
			"schema_version": "witself.v0",
			"operator_token": tok,
			"operator_id":    p.operatorID,
			"token_id":       tokenID,
			"display_name":   displayName,
		}
		if expiresAt != nil {
			out["expires_at"] = expiresAt.Format(time.RFC3339)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(out)
	})
}

func listOperatorsHandler(auth AuthFunc, list func(ctx context.Context, accountID string) ([]Operator, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		operators, err := list(r.Context(), p.accountID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not list operators")
			return
		}
		if operators == nil {
			operators = []Operator{}
		}
		for i := range operators {
			if operators[i].Tokens == nil {
				operators[i].Tokens = []OperatorToken{}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": "witself.v0", "operators": operators})
	})
}

func createOperatorHandler(auth AuthFunc, create func(ctx context.Context, accountID, actorOperatorID, displayName, tokenDisplayName string, ttl *time.Duration) (Operator, string, *time.Time, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			DisplayName      string `json:"display_name"`
			TokenDisplayName string `json:"token_display_name,omitempty"`
			TTL              string `json:"ttl,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		displayName := strings.TrimSpace(req.DisplayName)
		if displayName == "" {
			writeJSONError(w, http.StatusBadRequest, "missing display_name")
			return
		}
		tokenDisplayName := strings.TrimSpace(req.TokenDisplayName)
		if tokenDisplayName == "" {
			tokenDisplayName = displayName
		}

		var ttl *time.Duration
		if req.TTL != "" {
			d, err := time.ParseDuration(req.TTL)
			if err != nil || d <= 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid ttl")
				return
			}
			ttl = &d
		}

		operator, token, expiresAt, err := create(r.Context(), p.accountID, p.operatorID, displayName, tokenDisplayName, ttl)
		if errors.Is(err, ErrPlanLimit) {
			// The message names the cap and the plan; pass it through so the
			// refusal explains itself, exactly like realm and agent creates.
			writeJSONError(w, http.StatusForbidden, err.Error())
			return
		}
		if errors.Is(err, ErrAccountNotActive) {
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not create operator")
			return
		}
		out := map[string]any{
			"schema_version":   "witself.v0",
			"operator":         operator,
			"operator_token":   token,
			"token_expires_at": expiresAt,
		}
		if expiresAt == nil {
			delete(out, "token_expires_at")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(out)
	})
}

func deleteOperatorHandler(auth AuthFunc, deleteOperator func(ctx context.Context, accountID, actorOperatorID, targetOperatorID string) error) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		err := deleteOperator(r.Context(), p.accountID, p.operatorID, r.PathValue("operator"))
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "operator not found")
			return
		case errors.Is(err, ErrCannotDeleteSelf):
			writeJSONError(w, http.StatusConflict, "cannot delete the authenticated operator")
			return
		case errors.Is(err, ErrCannotDeleteRoot):
			writeJSONError(w, http.StatusConflict, "cannot delete the root operator")
			return
		case errors.Is(err, ErrLastOperator):
			writeJSONError(w, http.StatusConflict, "cannot delete the last operator")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not delete operator")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func revokeTokenHandler(auth AuthFunc, revoke func(ctx context.Context, accountID, actorOperatorID, tokenID string) error) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		tokenID, ok := tokenActionID(r.URL.Path, "revoke")
		if !ok {
			writeJSONError(w, http.StatusNotFound, "token not found")
			return
		}
		err := revoke(r.Context(), p.accountID, p.operatorID, tokenID)
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "token not found")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not revoke token")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func tokenActionID(path, action string) (string, bool) {
	return pathActionID(path, "/v1/tokens/", action)
}

// pathActionID extracts the id from "{prefix}{id}:{action}" (or the
// "/{action}" spelling), refusing empty or multi-segment ids.
func pathActionID(path, prefix, action string) (string, bool) {
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(path, prefix)
	for _, suffix := range []string{":" + action, "/" + action} {
		if strings.HasSuffix(rest, suffix) {
			id := strings.TrimSuffix(rest, suffix)
			if id != "" && !strings.Contains(id, "/") {
				return id, true
			}
		}
	}
	return "", false
}

func validOperationID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') ||
			(ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '_' || ch == '-' {
			continue
		}
		return false
	}
	return true
}

func validRealmEmailRouteOperationID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') ||
			(ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '_' || ch == '-' || ch == '.' || ch == ':' {
			continue
		}
		return false
	}
	return true
}

func validRealmEmailRouteRealmID(value string) bool {
	if len(value) != len("realm_")+16 || !strings.HasPrefix(value, "realm_") {
		return false
	}
	for _, ch := range value[len("realm_"):] {
		if (ch >= 'a' && ch <= 'z') || (ch >= '2' && ch <= '7') {
			continue
		}
		return false
	}
	return true
}

func validEvacuationID(value string) bool {
	return validOperationID(value)
}

func validBackupID(value string) bool {
	return validOperationID(value)
}

// cellNamePattern is the control plane's registration grammar for cell names
// (the same one its backup runtime applies to source cells), so any name the
// fleet can register is accepted here.
var cellNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

func validCellName(value string) bool {
	return cellNamePattern.MatchString(value)
}

// Support-ticket handlers. Every one runs behind requireOperator so the
// account membership + active-status check happens up front. Ticket
// visibility is any-operator (locked with the product decision) so no
// extra role guard is needed here.

const (
	// Support bodies allow 64 KiB after JSON decoding. Leave room for the
	// six-byte Unicode escape form of every body byte plus ticket metadata.
	maxSupportTicketRequestBytes      = 512 * 1024
	maxSupportTicketStateRequestBytes = 8 * 1024
)

func openSupportTicketHandler(auth AuthFunc, open func(ctx context.Context, in OpenTicketRequest) (SupportTicket, SupportTicketMessage, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		var req struct {
			Subject  string `json:"subject"`
			Category string `json:"category"`
			Priority string `json:"priority"`
			Body     string `json:"body"`
		}
		if err := decodeLimitedJSON(w, r, &req, maxSupportTicketRequestBytes); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		ticket, msg, err := open(r.Context(), OpenTicketRequest{
			AccountID:  p.accountID,
			OperatorID: p.operatorID,
			Subject:    req.Subject,
			Category:   req.Category,
			Priority:   req.Priority,
			Body:       req.Body,
		})
		switch {
		case errors.Is(err, ErrSupportRateLimited):
			writeSupportRateLimitError(w, err)
			return
		case errors.Is(err, ErrTicketInputInvalid):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrSupportDisabled):
			writeJSONError(w, http.StatusConflict, "support is not enabled for this account")
			return
		case errors.Is(err, ErrSupportNotIncluded):
			writeJSONError(w, http.StatusForbidden, "support is not included in this plan")
			return
		case errors.Is(err, ErrNotAccountOwner):
			// Store returns this when the operator no longer belongs
			// to the account (race with a delete). It's not truly an
			// owner-only rule here, just a membership check.
			writeJSONError(w, http.StatusForbidden, "operator is not a member of this account")
			return
		case errors.Is(err, ErrAccountNotActive):
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not open support ticket")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version":  "witself.v0",
			"ticket":          ticket,
			"initial_message": msg,
		})
	})
}

func listSupportTicketsHandler(auth AuthFunc, list func(ctx context.Context, accountID, operatorID string) ([]SupportTicket, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		tickets, err := list(r.Context(), p.accountID, p.operatorID)
		switch {
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "operator is not a member of this account")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not list support tickets")
			return
		}
		if tickets == nil {
			tickets = []SupportTicket{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"tickets":        tickets,
		})
	})
}

func getSupportTicketHandler(auth AuthFunc, get func(ctx context.Context, accountID, operatorID, ticketID string) (SupportTicket, []SupportTicketMessage, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		ticketID := r.PathValue("ticket")
		if ticketID == "" {
			writeJSONError(w, http.StatusBadRequest, "missing ticket id")
			return
		}
		ticket, messages, err := get(r.Context(), p.accountID, p.operatorID, ticketID)
		switch {
		case errors.Is(err, ErrTicketNotFound):
			writeJSONError(w, http.StatusNotFound, "ticket not found")
			return
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "operator is not a member of this account")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not read support ticket")
			return
		}
		if messages == nil {
			messages = []SupportTicketMessage{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"ticket":         ticket,
			"messages":       messages,
		})
	})
}

func replySupportTicketHandler(auth AuthFunc, reply func(ctx context.Context, accountID, operatorID, ticketID, body string) (SupportTicketMessage, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		ticketID := r.PathValue("ticket")
		if ticketID == "" {
			writeJSONError(w, http.StatusBadRequest, "missing ticket id")
			return
		}
		var req struct {
			Body string `json:"body"`
		}
		if err := decodeLimitedJSON(w, r, &req, maxSupportTicketRequestBytes); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		msg, err := reply(r.Context(), p.accountID, p.operatorID, ticketID, req.Body)
		switch {
		case errors.Is(err, ErrTicketInputInvalid):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case errors.Is(err, ErrTicketNotFound):
			writeJSONError(w, http.StatusNotFound, "ticket not found")
			return
		case errors.Is(err, ErrTicketStateInvalid):
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "operator is not a member of this account")
			return
		case errors.Is(err, ErrAccountNotActive):
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not reply to support ticket")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"message":        msg,
		})
	})
}

func changeSupportTicketStateHandler(auth AuthFunc, changeState func(ctx context.Context, in ChangeTicketStateRequest) (SupportTicket, error)) http.HandlerFunc {
	return requireOperator(auth, func(w http.ResponseWriter, r *http.Request, p principal) {
		ticketID := r.PathValue("ticket")
		if ticketID == "" {
			writeJSONError(w, http.StatusBadRequest, "missing ticket id")
			return
		}
		var req struct {
			State string `json:"state"`
		}
		if err := decodeLimitedJSON(w, r, &req, maxSupportTicketStateRequestBytes); err != nil || strings.TrimSpace(req.State) == "" {
			writeJSONError(w, http.StatusBadRequest, "missing state")
			return
		}
		ticket, err := changeState(r.Context(), ChangeTicketStateRequest{
			AccountID:  p.accountID,
			OperatorID: p.operatorID,
			TicketID:   ticketID,
			NewState:   strings.TrimSpace(req.State),
		})
		switch {
		case errors.Is(err, ErrTicketStateInvalid):
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		case errors.Is(err, ErrTicketNotFound):
			writeJSONError(w, http.StatusNotFound, "ticket not found")
			return
		case errors.Is(err, ErrNotAccountOwner):
			writeJSONError(w, http.StatusForbidden, "operator is not a member of this account")
			return
		case errors.Is(err, ErrAccountNotActive):
			writeJSONError(w, http.StatusForbidden, "account is not active")
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, "could not change ticket state")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema_version": "witself.v0",
			"ticket":         ticket,
		})
	})
}

func healthMux(ready func(context.Context) error) http.Handler {
	return healthMuxWithSync(ready, nil)
}

// localProcessIDHeader names the answering program. Two local cells can choose
// the same free port, and the one that started this program must know whose
// answer it reads. Hosted programs do not send it.
const localProcessIDHeader = "X-Witself-Process-ID"

func runtimeHealthMux(cfg Config) http.Handler {
	if !cfg.LocalRuntime {
		return healthMux(cfg.Ready)
	}
	health := healthMuxWithSync(cfg.Ready, cfg.SyncSchemaReady)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.Header().Set(localProcessIDHeader, strconv.Itoa(os.Getpid()))
		}
		health.ServeHTTP(w, r)
	})
}

func healthMuxWithSync(ready, syncReady func(context.Context) error) http.Handler {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}
	// Liveness and startup never gate on dependencies — a DB blip must not
	// restart the pod, only pull it from the load balancer via readiness.
	mux.HandleFunc("/livez", ok)
	mux.HandleFunc("/startupz", ok)
	mux.HandleFunc("/healthz", ok) // convenience alias
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if ready != nil {
			if err := ready(r.Context()); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprintf(w, "not ready: %v\n", err)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	if syncReady != nil {
		mux.HandleFunc("/sync-readyz", func(w http.ResponseWriter, r *http.Request) {
			if syncReady(r.Context()) != nil {
				http.Error(w, "local sync schema is not ready", http.StatusServiceUnavailable)
				return
			}
			ok(w, r)
		})
	}
	return securityResponseHeaders(mux)
}

func metricsMux() http.Handler {
	return metricsMuxFor(newRuntimeMetrics(), nil, nil, nil, nil, nil, nil, nil, nil)
}

func metricsMuxFor(
	metrics *runtimeMetrics,
	readAgentEmailCellStorage func(context.Context) (AgentEmailCellStorageMetrics, error),
	readSupportSLO func(context.Context) (SupportSLOMetrics, error),
	readIdentityCapacity func(context.Context) (IdentityCapacityMetrics, error),
	readAuditAppend func(context.Context) (AuditAppendMetrics, error),
	readSealedPlanePosture func(context.Context) (SealedPlanePostureMetrics, error),
	readMemoryCurationCounters func() MemoryCurationCounters,
	readMemoryCurationQueue func(context.Context) (MemoryCurationQueueMetrics, error),
	readActivityMeteringFailures func() uint64,
) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		// Overlap the curation projection with existing database collectors so
		// its two-second deadline does not consume the remaining margin in the
		// default ten-second scrape timeout. Only this handler writes w.
		var curationOutput chan []byte
		if readMemoryCurationCounters != nil || readMemoryCurationQueue != nil {
			curationOutput = make(chan []byte, 1)
			go func() {
				var output bytes.Buffer
				metrics.writeMemoryCurationPrometheus(r.Context(), &output, readMemoryCurationCounters, readMemoryCurationQueue)
				curationOutput <- output.Bytes()
			}()
		}
		metrics.writePrometheus(w)
		if readActivityMeteringFailures != nil {
			_, _ = fmt.Fprintf(w, "# HELP witself_activity_metering_failures_total Failed nonbilling activity read metering transactions.\n# TYPE witself_activity_metering_failures_total counter\nwitself_activity_metering_failures_total %d\n", readActivityMeteringFailures())
		}
		writeAgentEmailCellStoragePrometheus(
			r.Context(), w, readAgentEmailCellStorage,
		)
		writeSupportSLOPrometheus(r.Context(), w, readSupportSLO)
		writeSealedPlanePosturePrometheus(r.Context(), w, readSealedPlanePosture)
		writeIdentityCapacityPrometheus(r.Context(), w, readIdentityCapacity)
		writeAuditAppendPrometheus(r.Context(), w, readAuditAppend)
		if curationOutput != nil {
			_, _ = w.Write(<-curationOutput)
		}
	})
	return securityResponseHeaders(mux)
}

// downloadImportArchive completes the network transfer before database work.
// Errors deliberately exclude URLs, capabilities, and remote response bodies.
func downloadImportArchive(r *http.Request, client *http.Client, u *neturl.URL, size int64, cfg Config) (*os.File, error) {
	return downloadImportArchiveContext(r.Context(), client, u, r.Header.Get("X-Witself-Archive-Token"), size, cfg)
}

func downloadImportArchiveContext(ctx context.Context, client *http.Client, u *neturl.URL, token string, size int64, cfg Config) (*os.File, error) {
	return downloadArchiveSpool(ctx, client, u, token, size, "witself-account-import-*.tar.gz", cfg)
}

func downloadArchiveSpool(ctx context.Context, client *http.Client, u *neturl.URL, token string, size int64, pattern string, cfg Config) (*os.File, error) {
	download, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("invalid archive download request")
	}
	download.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(download)
	if err != nil {
		return nil, errors.New("archive download request failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.ContentLength != size {
		return nil, errors.New("archive download status or size mismatch")
	}
	spool, err := cfg.createArchiveSpool(pattern)
	if err != nil {
		return nil, errors.New("archive spool creation failed")
	}
	complete := false
	defer func() {
		if !complete {
			_ = spool.Close()
			_ = cfg.removeArchiveSpool(spool)
		}
	}()
	copied, err := io.Copy(spool, io.LimitReader(response.Body, size+1))
	if err != nil || copied != size {
		return nil, errors.New("archive download incomplete or oversized")
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return nil, errors.New("archive spool rewind failed")
	}
	complete = true
	return spool, nil
}
