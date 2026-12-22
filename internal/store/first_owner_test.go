package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Fail only after the database has executed the statement, including SELECTs
// returning no rows. The caller must still own the entire rollback.
type ownerTrace struct {
	pgx.Tx
	count, fail int
	last        string
	waitUntil   time.Time
}

func (q *ownerTrace) after(sql string, err error) error {
	q.count++
	q.last = sql
	if q.count == q.fail {
		return errors.New("private driver detail")
	}
	return err
}

func (q *ownerTrace) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := q.Tx.Exec(ctx, sql, args...)
	return tag, q.after(sql, err)
}

type ownerRow func(...any) error

func (r ownerRow) Scan(dest ...any) error { return r(dest...) }
func (q *ownerTrace) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !q.waitUntil.IsZero() && sql == "SELECT clock_timestamp()" {
		_, _ = q.Tx.Exec(ctx, "SELECT pg_sleep(GREATEST(0,extract(epoch from ($1::timestamptz-clock_timestamp()))))", q.waitUntil)
	}
	row := q.Tx.QueryRow(ctx, sql, args...)
	return ownerRow(func(dest ...any) error { return q.after(sql, row.Scan(dest...)) })
}

func ownerTx(t *testing.T, st *Store, iso pgx.TxIsoLevel) pgx.Tx {
	t.Helper()
	tx, err := st.pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: iso})
	if err != nil {
		t.Fatal("begin installation transaction")
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func ownerClock(t *testing.T, q queryer) time.Time {
	t.Helper()
	var at time.Time
	if err := q.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&at); err != nil {
		t.Fatal("database clock unavailable")
	}
	return at.UTC()
}

func ownerCounts(t *testing.T, st *Store, success bool) {
	t.Helper()
	for table, want := range map[string]int{"accounts": 1, "operators": 1, "realms": 1, "agents": 1, "tokens": 2,
		"avatar_style_packs": 1, "avatar_style_pack_versions": 1, "realm_avatar_styles": 1, "agent_avatar_profiles": 1,
		"account_events": 3} {
		if !success {
			want = 0
		}
		var count int
		if st.pool.QueryRow(t.Context(), "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&count) != nil || count != want {
			t.Fatalf("wrong row count in %s", table)
		}
	}
}

func TestFirstOwnerAtomic(t *testing.T) {
	st, _ := newSyncSchemaTestStore(t)
	ctx := t.Context()
	expiry := ownerClock(t, st.pool).Add(48 * time.Hour)
	for n := 0; ; n++ {
		tx := &ownerTrace{Tx: ownerTx(t, st, pgx.ReadCommitted), fail: n}
		owner, err := CreateFirstOwner(ctx, tx, expiry)
		if n == 0 && err == nil {
			var tokens, locks, audit bool
			err := tx.Tx.QueryRow(ctx, `SELECT
 (SELECT count(*)=2 AND count(*) FILTER (WHERE expires_at=$1)=2
 AND count(*) FILTER (WHERE kind='operator' AND display_name='owner')=1
 AND count(*) FILTER (WHERE kind='agent')=1 FROM tokens),
 (SELECT count(DISTINCT relation)=5 FROM pg_locks WHERE pid=pg_backend_pid()
 AND granted AND mode='ShareRowExclusiveLock' AND relation IN
 ('accounts'::regclass,'operators'::regclass,'realms'::regclass,'agents'::regclass,'tokens'::regclass)),
 (SELECT count(*)=2 AND count(DISTINCT verb)=2 FROM account_events
 WHERE verb IN ($2,$3) AND metadata->>'expires_at'=$4)`,
				owner.Window.Deadline, VerbAgentTokenMinted, VerbOperatorTokenMinted, owner.Window.Deadline.Format(time.RFC3339)).Scan(&tokens, &locks, &audit)
			if err != nil || !tokens || !locks || !audit {
				t.Fatalf("owner rows: tokens=%t locks=%t audit=%t", tokens, locks, audit)
			}
		}
		if tx.Rollback(ctx) != nil {
			t.Fatal("lost outer transaction")
		}
		ownerCounts(t, st, false)
		if n == 0 || n > tx.count {
			if err != nil || tx.last != "SELECT clock_timestamp()" || owner.Window.Deadline != owner.Window.Admission.Add(24*time.Hour) {
				t.Fatal("failed to finish with database time check")
			}
			if n > 0 {
				t.Logf("checked %d statement failures", tx.count)
				break
			}
		} else if err == nil || owner != (FirstOwner{}) || strings.Contains(fmt.Sprint(err), "private driver detail") {
			t.Fatalf("unsafe failure at statement %d", n)
		}
	}
	expiry = ownerClock(t, st.pool).Add(time.Second)
	tx := &ownerTrace{Tx: ownerTx(t, st, pgx.ReadCommitted), waitUntil: expiry}
	owner, err := CreateFirstOwner(ctx, tx, expiry)
	if !errors.Is(err, ErrFirstOwnerExpiryInvalid) || owner != (FirstOwner{}) || tx.last != "SELECT clock_timestamp()" || tx.Rollback(ctx) != nil {
		t.Fatal("elapsed deadline survived last statement")
	}
	ownerCounts(t, st, false)
}

func TestFirstOwnerSignIns(t *testing.T) {
	st, _ := newSyncSchemaTestStore(t)
	ctx := t.Context()
	expiry := ownerClock(t, st.pool).Add(3 * time.Second)
	tx := ownerTx(t, st, pgx.ReadCommitted)
	owner, err := CreateFirstOwner(ctx, tx, expiry)
	if err != nil || tx.Commit(ctx) != nil {
		t.Fatal("could not commit first owner")
	}
	ownerCounts(t, st, true)
	if owner.Window.Deadline != expiry {
		t.Fatal("an earlier expiry did not end the sign-ins")
	}
	var exact bool
	if st.pool.QueryRow(ctx, `SELECT a.is_default AND a.status='active' AND o.is_root AND o.role='account_owner'
 AND r.name='default' AND ag.name='default'
 AND (SELECT bool_and(expires_at IS NOT NULL AND expires_at=$5 AND kind IN ('agent','operator')) FROM tokens)
 AND (SELECT count(DISTINCT verb)=3 FROM account_events WHERE verb IN ($6,$7,$8))
 FROM accounts a JOIN operators o ON o.account_id=a.id JOIN realms r ON r.account_id=a.id JOIN agents ag ON ag.realm_id=r.id
 JOIN realm_avatar_styles s ON s.realm_id=r.id JOIN agent_avatar_profiles p ON p.agent_id=ag.id AND p.style_pack_id=s.style_pack_id AND p.style_pack_version=s.style_pack_version
 WHERE a.id=$1 AND o.id=$2 AND r.id=$3 AND ag.id=$4`,
		owner.AccountID, owner.OperatorID, owner.RealmID, owner.AgentID, expiry, VerbOperatorTokenMinted, VerbAgentTokenMinted, VerbAvatarGenerationRequested).Scan(&exact) != nil || !exact {
		t.Fatal("unexpected identity, credentials, audit or avatar rows")
	}
	check := func(live bool) {
		t.Helper()
		for token, id := range map[InstallationToken]string{owner.OperatorToken: owner.OperatorID, owner.AgentToken: owner.AgentID} {
			if token.Reveal() == "" || strings.Contains(fmt.Sprintf("%v %+v %#v %q %s %x", owner, owner, owner, token, token, token), token.Reveal()) {
				t.Fatal("missing or printable bearer")
			}
			p, ok, err := st.AuthenticatePrincipal(ctx, token.Reveal())
			if err != nil || ok != live || ok && (p.ID != id || p.AccountID != owner.AccountID) {
				t.Fatal("wrong authentication at admission boundary")
			}
		}
	}
	check(true)
	again := ownerTx(t, st, pgx.ReadCommitted)
	if _, err := CreateFirstOwner(ctx, again, expiry); !errors.Is(err, ErrFirstOwnerExists) || again.Rollback(ctx) != nil {
		t.Fatal("existing principals adopted")
	}
	if _, err := st.pool.Exec(ctx, "SELECT pg_sleep(GREATEST(0,extract(epoch from ($1::timestamptz-clock_timestamp()))))", expiry); err != nil {
		t.Fatal("could not wait for deadline")
	}
	check(false)
}

func TestFirstOwnerRefusesExpiry(t *testing.T) {
	st, _ := newSyncSchemaTestStore(t)
	now := ownerClock(t, st.pool)
	for name, expiry := range map[string]time.Time{
		"elapsed": now.Add(-time.Second), "nanosecond": now.Add(time.Hour).Truncate(time.Microsecond).Add(time.Nanosecond),
		"zero": {}, "early": time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC), "late": time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		tx := ownerTx(t, st, pgx.ReadCommitted)
		owner, err := CreateFirstOwner(t.Context(), tx, expiry)
		if !errors.Is(err, ErrFirstOwnerExpiryInvalid) || owner != (FirstOwner{}) || tx.Rollback(t.Context()) != nil {
			t.Fatalf("%s: expiry accepted", name)
		}
	}
	ownerCounts(t, st, false)
}

func TestFirstOwnerRefusesSeed(t *testing.T) {
	st, _ := newSyncSchemaTestStore(t)
	if _, err := st.EnsureDefaultAccount(t.Context()); err != nil {
		t.Fatal("seed failed")
	}
	tx := ownerTx(t, st, pgx.ReadCommitted)
	if _, err := CreateFirstOwner(t.Context(), tx, ownerClock(t, tx).Add(time.Hour)); !errors.Is(err, ErrFirstOwnerExists) {
		t.Fatal("adopted existing default account")
	}
}

func seedLifetimeOperator(ctx context.Context, t *testing.T, st *Store) (string, string) {
	t.Helper()
	account, err := st.EnsureDefaultAccount(ctx)
	if err != nil {
		t.Fatal("create account")
	}
	operator, err := st.EnsureRootOperator(ctx, account)
	if err != nil {
		t.Fatal("create operator")
	}
	return account, operator
}

func TestOperatorLifetimeAfterAccountLock(t *testing.T) {
	st, _ := newSyncSchemaTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	account, operator := seedLifetimeOperator(ctx, t, st)
	tx := ownerTx(t, st, pgx.ReadCommitted)
	if _, err := tx.Exec(ctx, "SELECT id FROM accounts WHERE id=$1 FOR UPDATE", account); err != nil {
		t.Fatal("lock account")
	}
	minted := make(chan string, 1)
	go func() {
		ttl := 2 * time.Second
		token, _, _, err := st.CreateOperatorToken(ctx, account, operator, "short", &ttl)
		if err != nil {
			token = ""
		}
		minted <- token
	}()
	// Start the delay only once the server confirms the mint is waiting.
	for {
		var blocked bool
		if tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks
 WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&blocked) != nil {
			t.Fatal("mint did not block on the account")
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(3 * time.Second)
	if tx.Rollback(ctx) != nil {
		t.Fatal("release account")
	}
	p, ok, err := st.AuthenticatePrincipal(ctx, <-minted)
	if err != nil || !ok || p.ID != operator {
		t.Fatal("account lock wait consumed token lifetime")
	}
}

func TestOperatorLifetimeAfterOperatorLookup(t *testing.T) {
	st, _ := newSyncSchemaTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	account, operator := seedLifetimeOperator(ctx, t, st)
	tx := ownerTx(t, st, pgx.ReadCommitted)
	// The operator lookup is a plain SELECT, so a row lock would not block it.
	if _, err := tx.Exec(ctx, "LOCK TABLE operators IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal("lock operators")
	}
	type result struct {
		id     string
		expiry *time.Time
		err    error
	}
	ttl := time.Minute
	minted := make(chan result, 1)
	go func() {
		_, id, expiry, err := st.CreateOperatorToken(ctx, account, operator, "lookup", &ttl)
		minted <- result{id, expiry, err}
	}()

	for {
		var blocked bool
		if tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks
 WHERE locktype='relation' AND relation='operators'::regclass
 AND mode='AccessShareLock' AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&blocked) != nil {
			t.Fatal("observe operator lookup lock")
		}
		if blocked {
			break
		}
		select {
		case <-minted:
			t.Fatal("mint finished without waiting on the operator lookup")
		case <-ctx.Done():
			t.Fatal("operator lookup did not block")
		case <-time.After(10 * time.Millisecond):
		}
	}
	earliest := time.Now().UTC().Add(ttl).Truncate(time.Microsecond)
	if tx.Rollback(ctx) != nil {
		t.Fatal("release operator lookup")
	}
	select {
	case <-ctx.Done():
		t.Fatal("mint did not finish after operator lookup")
	case got := <-minted:
		if got.err != nil || got.expiry == nil {
			t.Fatal("mint finite operator token")
		}
		if got.expiry.Before(earliest) {
			t.Fatal("operator lookup wait consumed token lifetime")
		}
		var exact bool
		if st.pool.QueryRow(ctx, `SELECT t.expires_at=$2 AND e.metadata->>'expires_at'=$3
 FROM tokens t JOIN account_events e ON e.metadata->>'token_id'=t.id
 WHERE t.id=$1 AND e.verb=$4`, got.id, got.expiry.Truncate(time.Microsecond),
			got.expiry.Format(time.RFC3339), VerbOperatorTokenMinted).Scan(&exact) != nil || !exact {
			t.Fatal("operator token row or audit differs from returned expiry")
		}
	}
}
