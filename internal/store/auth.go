package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/token"
)

// ErrInvalidBootstrap is returned when a presented bootstrap token does not
// match an unconsumed bootstrap record.
var ErrInvalidBootstrap = errors.New("invalid or already-used bootstrap token")

// ErrOperatorNotFound is returned when an operator is not in the account.
var ErrOperatorNotFound = errors.New("operator not found")

// ErrTokenNotFound is returned when a token does not exist in the account, is
// already revoked, or is not a revocable credential token.
var ErrTokenNotFound = errors.New("token not found")

var (
	// ErrInvalidCuratorAccessProfile is returned when a curator token is
	// requested with anything other than one of the two restricted profiles.
	ErrInvalidCuratorAccessProfile = errors.New("invalid curator access profile")
	// ErrInvalidCuratorTokenTTL is returned when a curator credential is not
	// short-lived. Curator credentials always expire and cannot exceed one day.
	ErrInvalidCuratorTokenTTL = errors.New("invalid curator token ttl")
	// ErrInvalidCuratorTokenDisplayName is returned when the required audit-safe
	// token label is blank, malformed, or too large.
	ErrInvalidCuratorTokenDisplayName = errors.New("invalid curator token display name")
)

// Principal kinds returned by AuthenticatePrincipal.
const (
	PrincipalOperator = "operator"
	PrincipalAgent    = "agent"
)

// Token access profiles are persisted on the credential and projected into
// every authenticated principal. Full is the compatibility/default profile;
// the two curator profiles are valid only for agent tokens.
const (
	AccessProfileFull           = "full"
	AccessProfileCuratorPreview = "curator-preview"
	AccessProfileCuratorApply   = "curator-apply"

	MaxCuratorTokenTTL = 24 * time.Hour

	maxCuratorTokenDisplayNameBytes = 255
)

// Principal is the token-derived identity used by domain surfaces that accept
// both agent and operator tokens. RealmID is populated only for agents.
type Principal struct {
	Kind           string
	ID             string
	TokenID        string
	AccessProfile  string
	TokenExpiresAt *time.Time
	AccountID      string
	RealmID        string
	AgentName      string
	RealmName      string
	AccountStatus  string
}

func hashToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// AdoptBootstrapToken records the hash of a bootstrap token bound to the root
// operator, so it can later be exchanged. Idempotent: re-adopting the same token
// is a no-op, so a restart does not extend the token's original expiry.
func (s *Store) AdoptBootstrapToken(ctx context.Context, accountID, operatorID, plaintext string, ttl time.Duration) error {
	tokID, err := id.New("tok")
	if err != nil {
		return err
	}
	expiresAt := time.Now().UTC().Add(ttl)
	_, err = s.pool.Exec(ctx,
		`INSERT INTO tokens (id, account_id, operator_id, kind, token_hash, expires_at)
		 VALUES ($1, $2, $3, 'bootstrap', $4, $5)
		 ON CONFLICT (token_hash) DO NOTHING`,
		tokID, accountID, operatorID, hashToken(plaintext), expiresAt)
	if err != nil {
		return fmt.Errorf("adopt bootstrap token: %w", err)
	}
	return nil
}

// ExchangeBootstrap consumes a valid bootstrap token (single-use, atomically)
// and mints a durable operator token bound to the same operator. It returns the
// operator token plaintext (shown once) and the operator id, or
// ErrInvalidBootstrap if the token is unknown or already used.
func (s *Store) ExchangeBootstrap(ctx context.Context, plaintext string) (string, string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Resolve the token first WITHOUT locking it, then lock the account, then
	// consume. Lock order is accounts-before-tokens everywhere (mints, close,
	// reap) — consuming the token row first would invert it and deadlock
	// against a reap/close sweeping this very account.
	var tokID, accountID, operatorID string
	err = tx.QueryRow(ctx,
		`SELECT t.id, t.account_id, t.operator_id FROM tokens t
		 JOIN operators o ON o.id = t.operator_id AND o.account_id = t.account_id
		 WHERE t.token_hash = $1 AND t.kind = 'bootstrap' AND t.consumed_at IS NULL
		   AND (t.expires_at IS NULL OR t.expires_at > now())
		   AND o.deleted_at IS NULL`, hashToken(plaintext)).Scan(&tokID, &accountID, &operatorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrInvalidBootstrap
	}
	if err != nil {
		return "", "", fmt.Errorf("resolve bootstrap token: %w", err)
	}
	// Pending is allowed — claiming the credential is how a new owner watches
	// for activation. A closed account's bootstrap is simply dead.
	if err := lockAccountForMint(ctx, tx, accountID, true); err != nil {
		if errors.Is(err, ErrAccountNotActive) || errors.Is(err, ErrAccountNotFound) {
			return "", "", ErrInvalidBootstrap
		}
		return "", "", err
	}
	// Single-use, atomically: a concurrent exchange (or a close/reap sweep
	// that fired between the SELECT and the account lock) wins here, and this
	// caller gets the same answer as any spent token.
	tag, err := tx.Exec(ctx,
		`UPDATE tokens SET consumed_at = now()
		 WHERE id = $1 AND consumed_at IS NULL
		   AND (expires_at IS NULL OR expires_at > now())`, tokID)
	if err != nil {
		return "", "", fmt.Errorf("consume bootstrap token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return "", "", ErrInvalidBootstrap
	}

	opTok, err := token.New(token.KindOperator)
	if err != nil {
		return "", "", err
	}
	opTokID, err := id.New("tok")
	if err != nil {
		return "", "", err
	}
	// The exchanged token always belongs to the root operator (signup, seed,
	// and recovery bootstraps are all root-bound), so it is born named after
	// it — no more nameless first tokens.
	if _, err := tx.Exec(ctx,
		`INSERT INTO tokens (id, account_id, operator_id, kind, token_hash, display_name)
		 VALUES ($1, $2, $3, 'operator', $4, 'owner')`,
		opTokID, accountID, operatorID, hashToken(opTok)); err != nil {
		return "", "", fmt.Errorf("store operator token: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return "", "", err
	}
	return opTok, operatorID, nil
}

// AuthenticateOperator resolves an operator bearer token to its principal,
// including the account's lifecycle status — status is part of the principal,
// so callers can gate actions on it without a second lookup. ok is false when
// the token is not a live operator token. (Revocation later sets consumed_at,
// which excludes the token here.)
func (s *Store) AuthenticateOperator(ctx context.Context, plaintext string) (operatorID, accountID, accountStatus string, ok bool, err error) {
	err = s.pool.QueryRow(ctx,
		`SELECT t.operator_id, t.account_id, a.status FROM tokens t
		 JOIN operators o ON o.id = t.operator_id AND o.account_id = t.account_id
		 JOIN accounts a ON a.id = t.account_id
		 WHERE t.token_hash = $1 AND t.kind = 'operator' AND t.consumed_at IS NULL
		   AND (t.expires_at IS NULL OR t.expires_at > now())
		   AND o.deleted_at IS NULL`,
		hashToken(plaintext)).Scan(&operatorID, &accountID, &accountStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", false, fmt.Errorf("authenticate: %w", err)
	}
	return operatorID, accountID, accountStatus, true, nil
}

// GetOperatorAccountRole returns the authenticated cell-side account role for
// an operator. It is intentionally a separate lookup from AuthenticateOperator
// so existing route authentication contracts remain stable while trusted
// callers such as /v1/whoami can expose the role needed for account-scope
// authorization. The root bit is authoritative for older imported rows.
func (s *Store) GetOperatorAccountRole(
	ctx context.Context, accountID, operatorID string,
) (string, error) {
	var role string
	var isRoot bool
	err := s.pool.QueryRow(ctx,
		`SELECT role, is_root FROM operators
		 WHERE id = $1 AND account_id = $2 AND deleted_at IS NULL`,
		operatorID, accountID).Scan(&role, &isRoot)
	if err != nil {
		return "", fmt.Errorf("get operator account role: %w", err)
	}
	if isRoot {
		return "account_owner", nil
	}
	return role, nil
}

// AuthenticatePrincipal resolves either a live operator or a live agent token.
// The returned kind and ids are derived entirely from the token row and its FK
// targets. It is intentionally separate from AuthenticateOperator so existing
// operator-only routes cannot accidentally begin accepting agent credentials.
func (s *Store) AuthenticatePrincipal(ctx context.Context, plaintext string) (Principal, bool, error) {
	var p Principal
	var realmID, agentName, realmName *string
	err := s.pool.QueryRow(ctx, `
		SELECT principal_kind, principal_id, token_id, access_profile,
		       token_expires_at, account_id, realm_id, agent_name,
		       realm_name, account_status
		FROM (
		  SELECT 'operator'::text AS principal_kind, o.id AS principal_id,
		         t.id AS token_id, t.access_profile, t.expires_at AS token_expires_at,
		         t.account_id, NULL::text AS realm_id,
		         NULL::text AS agent_name, NULL::text AS realm_name,
		         a.status AS account_status
		  FROM tokens t
		  JOIN operators o ON o.id = t.operator_id AND o.account_id = t.account_id
		  JOIN accounts a ON a.id = t.account_id
		  WHERE t.token_hash = $1 AND t.kind = 'operator'
		    AND t.consumed_at IS NULL
		    AND (t.expires_at IS NULL OR t.expires_at > now())
		    AND o.deleted_at IS NULL
		  UNION ALL
		  SELECT 'agent'::text AS principal_kind, ag.id AS principal_id,
		         t.id AS token_id, t.access_profile, t.expires_at AS token_expires_at,
		         t.account_id, ag.realm_id, ag.name AS agent_name,
		         r.name AS realm_name, a.status AS account_status
		  FROM tokens t
		  JOIN agents ag ON ag.id = t.agent_id
		  JOIN realms r ON r.id = ag.realm_id AND r.account_id = t.account_id
		  JOIN accounts a ON a.id = t.account_id
		  WHERE t.token_hash = $1 AND t.kind = 'agent'
		    AND t.consumed_at IS NULL
		    AND (t.expires_at IS NULL OR t.expires_at > now())
		    AND ag.deleted_at IS NULL AND r.deleted_at IS NULL
		) principals
		LIMIT 1`, hashToken(plaintext)).
		Scan(&p.Kind, &p.ID, &p.TokenID, &p.AccessProfile, &p.TokenExpiresAt,
			&p.AccountID, &realmID, &agentName, &realmName, &p.AccountStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, false, nil
	}
	if err != nil {
		return Principal{}, false, fmt.Errorf("authenticate principal: %w", err)
	}
	if realmID != nil {
		p.RealmID = *realmID
	}
	if agentName != nil {
		p.AgentName = *agentName
	}
	if realmName != nil {
		p.RealmName = *realmName
	}
	return p, true, nil
}

// CreateCuratorToken mints one short-lived, restricted agent token. The
// caller is an authenticated operator supplied by the server boundary; the
// target agent remains the token-derived principal. The raw token is returned
// once and only its hash plus bounded, non-sensitive metadata are persisted.
func (s *Store) CreateCuratorToken(
	ctx context.Context,
	accountID, actorOperatorID, agentID, accessProfile, displayName string,
	ttl time.Duration,
) (tok, tokenID, agentName string, expiresAt time.Time, err error) {
	displayName, err = validateCuratorTokenInput(accessProfile, displayName, ttl)
	if err != nil {
		return "", "", "", time.Time{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", "", time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAccountForMint(ctx, tx, accountID, false); err != nil {
		return "", "", "", time.Time{}, err
	}
	err = tx.QueryRow(ctx,
		`SELECT a.name FROM agents a
		 JOIN realms r ON r.id = a.realm_id
		 WHERE a.id = $1 AND r.account_id = $2
		   AND a.deleted_at IS NULL AND r.deleted_at IS NULL`, agentID, accountID).Scan(&agentName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", time.Time{}, ErrAgentNotFound
	}
	if err != nil {
		return "", "", "", time.Time{}, fmt.Errorf("verify curator agent: %w", err)
	}

	rawToken, err := token.New(token.KindAgent)
	if err != nil {
		return "", "", "", time.Time{}, err
	}
	tokID, err := id.New("tok")
	if err != nil {
		return "", "", "", time.Time{}, err
	}
	// PostgreSQL timestamps have microsecond precision. Return exactly the value
	// that authentication will later project instead of a sub-microsecond variant.
	expiresAt = time.Now().UTC().Add(ttl).Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx,
		`INSERT INTO tokens
		   (id, account_id, agent_id, kind, token_hash, expires_at, display_name, access_profile)
		 VALUES ($1, $2, $3, 'agent', $4, $5, $6, $7)`,
		tokID, accountID, agentID, hashToken(rawToken), expiresAt, displayName, accessProfile); err != nil {
		return "", "", "", time.Time{}, fmt.Errorf("store curator token: %w", err)
	}
	if err := s.logEventTx(ctx, tx, EventInput{
		AccountID: accountID, ActorKind: ActorOwner, ActorID: actorOperatorID,
		Verb: VerbAgentTokenMinted,
		Metadata: map[string]any{
			"token_id":       tokID,
			"agent_id":       agentID,
			"agent_name":     agentName,
			"access_profile": accessProfile,
			"display_name":   displayName,
			"expires_at":     expiresAt.Format(time.RFC3339Nano),
		},
	}); err != nil {
		return "", "", "", time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", "", time.Time{}, err
	}
	return rawToken, tokID, agentName, expiresAt, nil
}

func validateCuratorTokenInput(accessProfile, displayName string, ttl time.Duration) (string, error) {
	if accessProfile != AccessProfileCuratorPreview && accessProfile != AccessProfileCuratorApply {
		return "", ErrInvalidCuratorAccessProfile
	}
	if ttl <= 0 || ttl > MaxCuratorTokenTTL {
		return "", ErrInvalidCuratorTokenTTL
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" || len(displayName) > maxCuratorTokenDisplayNameBytes || !utf8.ValidString(displayName) {
		return "", ErrInvalidCuratorTokenDisplayName
	}
	for _, r := range displayName {
		if unicode.IsControl(r) {
			return "", ErrInvalidCuratorTokenDisplayName
		}
	}
	return displayName, nil
}

func validTokenAccessProfile(kind, accessProfile string) bool {
	if kind != "agent" {
		return accessProfile == AccessProfileFull
	}
	return accessProfile == AccessProfileFull ||
		accessProfile == AccessProfileCuratorPreview ||
		accessProfile == AccessProfileCuratorApply
}

// CreateOperatorToken mints a durable operator token bound to an operator that
// belongs to the account, and returns the plaintext (shown once). Expiration is
// optional; nil ttl means no explicit expiry.
func (s *Store) CreateOperatorToken(ctx context.Context, accountID, operatorID, displayName string, ttl *time.Duration) (string, string, *time.Time, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAccountForMint(ctx, tx, accountID, false); err != nil {
		return "", "", nil, err
	}
	opTok, tokID, expiresAt, err := s.createOperatorTokenTx(ctx, tx, accountID, operatorID, displayName, ttl, nil)
	if err != nil {
		return "", "", nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", nil, err
	}
	return opTok, tokID, expiresAt, nil
}

// The caller holds the account mint lock. Ordinary tokens have an optional TTL.
// Installation passes a fixed database deadline instead.
func (s *Store) createOperatorTokenTx(ctx context.Context, tx pgx.Tx, accountID, operatorID, displayName string, ttl *time.Duration, expiresAt *time.Time) (string, string, *time.Time, error) {
	var exists bool
	err := tx.QueryRow(ctx,
		`SELECT true FROM operators
		 WHERE id = $1 AND account_id = $2 AND deleted_at IS NULL`,
		operatorID, accountID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil, ErrOperatorNotFound
	}
	if err != nil {
		return "", "", nil, fmt.Errorf("verify operator: %w", err)
	}

	opTok, err := token.New(token.KindOperator)
	if err != nil {
		return "", "", nil, err
	}
	tokID, err := id.New("tok")
	if err != nil {
		return "", "", nil, err
	}

	if ttl != nil {
		t := time.Now().UTC().Add(*ttl)
		expiresAt = &t
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO tokens (id, account_id, operator_id, kind, token_hash, expires_at, display_name)
		 VALUES ($1, $2, $3, 'operator', $4, $5, $6)`,
		tokID, accountID, operatorID, hashToken(opTok), expiresAt, displayName); err != nil {
		return "", "", nil, fmt.Errorf("store operator token: %w", err)
	}
	// Audit: minting an operator token is a security event the owner
	// needs to see. Metadata carries the token's server-side id (not the
	// plaintext) so future queries can correlate with tokens.
	eventMeta := map[string]any{"token_id": tokID, "operator_id": operatorID}
	if displayName != "" {
		eventMeta["display_name"] = displayName
	}
	if expiresAt != nil {
		eventMeta["expires_at"] = expiresAt.Format(time.RFC3339)
	}
	if err := s.logEventTx(ctx, tx, EventInput{
		AccountID: accountID, ActorKind: ActorOperator, ActorID: operatorID,
		Verb: VerbOperatorTokenMinted, Metadata: eventMeta,
	}); err != nil {
		return "", "", nil, err
	}
	return opTok, tokID, expiresAt, nil
}

// CreateAgentToken mints a durable agent token bound to an agent that belongs to
// the account, and returns the plaintext (shown once). ErrAgentNotFound if the
// agent is not in the account. actorOperatorID names the owner performing the
// mint — recorded as the audit-trail actor of the agent.token.minted event.
func (s *Store) CreateAgentToken(ctx context.Context, accountID, actorOperatorID, agentID string) (tok, tokenID, agentName string, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tok, tokenID, agentName, err = s.createAgentTokenTx(ctx, tx, accountID, actorOperatorID, agentID, nil)
	if err != nil {
		return "", "", "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", "", err
	}
	return tok, tokenID, agentName, nil
}

func (s *Store) createAgentTokenTx(ctx context.Context, tx pgx.Tx, accountID, actorOperatorID, agentID string, expiresAt *time.Time) (tok, tokenID, agentName string, err error) {
	if err := lockAccountForMint(ctx, tx, accountID, false); err != nil {
		return "", "", "", err
	}
	err = tx.QueryRow(ctx,
		`SELECT a.name FROM agents a
		 JOIN realms r ON r.id = a.realm_id
		 WHERE a.id = $1 AND r.account_id = $2
		   AND a.deleted_at IS NULL AND r.deleted_at IS NULL`, agentID, accountID).Scan(&agentName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", ErrAgentNotFound
	}
	if err != nil {
		return "", "", "", fmt.Errorf("verify agent: %w", err)
	}

	agtTok, err := token.New(token.KindAgent)
	if err != nil {
		return "", "", "", err
	}
	tokID, err := id.New("tok")
	if err != nil {
		return "", "", "", err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO tokens (id, account_id, agent_id, kind, token_hash, expires_at)
		 VALUES ($1, $2, $3, 'agent', $4, $5)`,
		tokID, accountID, agentID, hashToken(agtTok), expiresAt); err != nil {
		return "", "", "", fmt.Errorf("store agent token: %w", err)
	}
	eventMeta := map[string]any{"token_id": tokID, "agent_id": agentID, "agent_name": agentName}
	if expiresAt != nil {
		eventMeta["expires_at"] = expiresAt.Format(time.RFC3339)
	}
	if err := s.logEventTx(ctx, tx, EventInput{
		AccountID: accountID, ActorKind: ActorOwner, ActorID: actorOperatorID,
		Verb: VerbAgentTokenMinted, Metadata: eventMeta,
	}); err != nil {
		return "", "", "", err
	}
	return agtTok, tokID, agentName, nil
}

// RevokeToken immediately invalidates a live operator or agent token in the
// account. Bootstrap token consumption remains part of ExchangeBootstrap.
// actorOperatorID names the owner performing the revoke — recorded as the
// audit-trail actor of the token.revoked event so the owner can see who
// killed which token when.
func (s *Store) RevokeToken(ctx context.Context, accountID, actorOperatorID, tokenID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Allowed during suspension: revoking a leaked token is safety-preserving,
	// exactly the class of write the freeze must not block.
	if err := lockAccountForSafetyWrite(ctx, tx, accountID); err != nil {
		return err
	}
	// Read the token's kind + operator/agent id BEFORE consuming it so the
	// audit metadata carries useful context. Skipping is fine — a missing
	// row just means the revoke will 404 below.
	var kind string
	var opID, agID *string
	err = tx.QueryRow(ctx,
		`SELECT kind, operator_id, agent_id FROM tokens
		 WHERE account_id = $1 AND id = $2
		   AND kind IN ('operator', 'agent')
		   AND consumed_at IS NULL
		   AND (expires_at IS NULL OR expires_at > now())`,
		accountID, tokenID).Scan(&kind, &opID, &agID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTokenNotFound
	}
	if err != nil {
		return fmt.Errorf("lookup token: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tokens SET consumed_at = now()
		 WHERE account_id = $1 AND id = $2
		   AND consumed_at IS NULL`,
		accountID, tokenID)
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTokenNotFound
	}
	revMeta := map[string]any{"token_id": tokenID, "kind": kind}
	if opID != nil {
		revMeta["operator_id"] = *opID
	}
	if agID != nil {
		revMeta["agent_id"] = *agID
	}
	if err := s.logEventTx(ctx, tx, EventInput{
		AccountID: accountID, ActorKind: ActorOwner, ActorID: actorOperatorID,
		Verb: VerbTokenRevoked, Metadata: revMeta,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
