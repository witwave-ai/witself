package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/id"
)

var (
	// ErrFirstOwnerExpiryInvalid covers an invalid or elapsed end of the sign-ins.
	ErrFirstOwnerExpiryInvalid = errors.New("expiry of the first sign-ins is invalid")
	// ErrFirstOwnerExists means that the database already holds an identity.
	ErrFirstOwnerExists = errors.New("database already has an owner")
	// ErrFirstOwnerUnavailable covers database and context failures.
	ErrFirstOwnerUnavailable = errors.New("first owner could not be created")
)

// Keep only a standard context sentinel. Even a wrapped driver error can
// expose row values through the server's error detail.
type firstOwnerContextError struct{ cause error }

func (e firstOwnerContextError) Error() string { return ErrFirstOwnerUnavailable.Error() }

func (e firstOwnerContextError) Is(target error) bool {
	return target == ErrFirstOwnerUnavailable || target == e.cause
}

func firstOwnerFailure(ctx context.Context, err error) error {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if ctx.Err() == cause || errors.Is(err, cause) {
			return firstOwnerContextError{cause}
		}
	}
	return ErrFirstOwnerUnavailable
}

// InstallationWindow is the life of the first sign-ins on the database clock.
type InstallationWindow struct{ Admission, Deadline time.Time }

// InstallationToken keeps plaintext out of formatted and serialized results.
type InstallationToken struct{ value *string }

// Format always redacts the token, including in composite values.
func (InstallationToken) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, "[redacted]") }

// Reveal explicitly returns the bearer for delivery to its owner.
func (t InstallationToken) Reveal() string {
	if t.value == nil {
		return ""
	}
	return *t.value
}

// FirstOwner is provisional until the caller commits and finishes installing.
type FirstOwner struct {
	AccountID, RealmID, OperatorID, AgentID string
	Window                                  InstallationWindow
	OperatorToken, AgentToken               InstallationToken
}

// CreateFirstOwner requires a fresh database and an outermost transaction
// with credential logging suppressed. Roll back that transaction on any error.
// Both sign-ins end at expiry, and at the latest 24 hours after creation.
func CreateFirstOwner(ctx context.Context, tx pgx.Tx, expiry time.Time) (FirstOwner, error) {
	expiry = expiry.UTC()
	if expiry.Year() < 2000 || expiry.Year() > 9999 || expiry.Nanosecond()%1000 != 0 {
		return FirstOwner{}, ErrFirstOwnerExpiryInvalid
	}
	// Exclude concurrent seeding, including inserts into initially empty tables.
	if _, err := tx.Exec(ctx, `LOCK TABLE accounts, operators, realms, agents, tokens IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	var occupied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM accounts) OR EXISTS (SELECT FROM operators)
 OR EXISTS (SELECT FROM realms) OR EXISTS (SELECT FROM agents) OR EXISTS (SELECT FROM tokens)`).Scan(&occupied); err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	if occupied {
		return FirstOwner{}, ErrFirstOwnerExists
	}
	var st Store // All writes use tx. No independent connection or pool.
	account, err := ensureDefaultAccount(ctx, tx)
	if err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	operator, err := ensureRootOperator(ctx, tx, account)
	if err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	realm, err := createRealmTx(ctx, tx, account, "default")
	if err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	agentID, err := id.New("agent")
	if err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	agent, err := st.createAgentTx(ctx, tx, account, realm.ID, agentID, "default")
	if err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	var w InstallationWindow
	if err := tx.QueryRow(ctx, `WITH tick AS MATERIALIZED (SELECT clock_timestamp() AS at)
 SELECT at, LEAST(at + interval '24 hours', $1) FROM tick`, expiry).Scan(&w.Admission, &w.Deadline); err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	w.Admission, w.Deadline = w.Admission.UTC(), w.Deadline.UTC()
	if err := lockAccountForMint(ctx, tx, account, false); err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	op, _, _, err := st.createOperatorTokenTx(ctx, tx, account, operator, "owner", nil, &w.Deadline)
	if err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	ag, _, _, err := st.createAgentTokenTx(ctx, tx, account, operator, agent.ID, &w.Deadline)
	if err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return FirstOwner{}, firstOwnerFailure(ctx, err)
	}
	if !w.Deadline.After(now) {
		return FirstOwner{}, ErrFirstOwnerExpiryInvalid
	}
	return FirstOwner{AccountID: account, OperatorID: operator, RealmID: realm.ID, AgentID: agent.ID, Window: w, OperatorToken: InstallationToken{&op}, AgentToken: InstallationToken{&ag}}, nil
}
