package store

import (
	"context"
	"regexp"
)

// syncDFinishLockForm is the form of one element of the lock image (one
// granted lock of the caller): a lock type the caller can hold on an object,
// the object, and the mode. The caller's own virtualxid and transactionid
// locks are not in the image, and an empty image has no element of the form.
var syncDFinishLockForm = regexp.MustCompile(`^(advisory|relation|tuple|object|page)/[^/{}",]+/[A-Za-z]+Lock$`)

// finishAcceptedDone is finishAccepted with the proof that the accepted
// finish moved the binding to done, so a leaf that goes on to COMMIT is
// refused for what it forged afterwards and not for an unfinished binding.
func (f syncDBindingFixture) finishAcceptedDone(a syncDFinishArgs, name string) {
	f.t.Helper()
	f.finishAccepted(a, name)
	syncDAssert(f.t, f.reservePhase(name) == "done", name+": the accepted finish did not move the phase to done")
}

// finishCounterBeside plants the account's counter at last on the reserved
// stream and, beside it, the rows a count without one of its filters would
// take (the census of N22 and W3, piece FIN2): the account's counter at 5
// and its members 1 to 12 on a stream read before the reserved one, its
// counter at last on a stream read after it, and a peer account's counter
// at last on the reserved stream. It returns the peer account.
func (f syncDBindingFixture) finishCounterBeside(last int64, site string) string {
	f.t.Helper()
	f.reserveCounter("a-other-stream", 5, site+": stream before")
	f.reserveChain("a-other-stream", 12, site+": stream before")
	f.reserveCounter(syncDRsvStream, last, site)
	f.reserveCounter("z-other-stream", last, site+": stream after")
	peer := f.stagePeer(site)
	pf := syncDBindingFixture{t: f.t, tx: f.tx, account: peer, site: "peer"}
	pf.reserveCounter(syncDRsvStream, last, site+": peer")
	return peer
}

// finishCountersBeside reports whether the rows finishCounterBeside planted
// beside the account's own still hold: the three counters at their values
// and exactly the members 1 to 12 on the stream read before.
func (f syncDBindingFixture) finishCountersBeside(peer string, last int64) bool {
	f.t.Helper()
	var before, after, other, members, through int64
	err := f.tx.QueryRowContext(context.Background(), `SELECT
		(SELECT last_accepted FROM sync_acceptance_counter WHERE account_id=$1 AND issuer_stream='a-other-stream'),
		(SELECT last_accepted FROM sync_acceptance_counter WHERE account_id=$1 AND issuer_stream='z-other-stream'),
		(SELECT last_accepted FROM sync_acceptance_counter WHERE account_id=$2 AND issuer_stream=$3),
		(SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1 AND issuer_stream='a-other-stream'),
		(SELECT coalesce(max(through_ordinal), 0) FROM sync_publication_outbox WHERE account_id=$1 AND issuer_stream='a-other-stream')`,
		f.account, peer, syncDRsvStream).Scan(&before, &after, &other, &members, &through)
	return err == nil && before == 5 && after == last && other == last && members == 12 && through == 12
}

// syncDFinishCalled is a refusal call that records that it was made.
type syncDFinishCalled struct {
	call   syncDRefusalCall
	called *bool
}

// answer makes the call and records it.
func (c syncDFinishCalled) answer(f syncDBindingFixture) error {
	*c.called = true
	return c.call.answer(f)
}

// finishTableRefused judges a table leaf's refusal through reserveRefused
// (its check and its delivery, with their control) and returns whether the
// call was made, which the leaf returns: the phase a refused finish keeps is
// the one no call keeps either, so without this a table whose check is
// removed would pass.
func (f syncDBindingFixture) finishTableRefused(a syncDRefusalCall, state, message, fatal string) bool {
	f.t.Helper()
	called := false
	f.reserveRefused(syncDFinishCalled{call: a, called: &called}, state, message, fatal)
	return called
}
