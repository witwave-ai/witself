package trust

import "github.com/witwave-ai/witself/internal/localcell/servicebinding"

// ServiceBindingLeaf is the value of RepublishResult.Leaf for the record
// service/binding.json.
const ServiceBindingLeaf = servicebinding.FileName

// RepublishResult says what one call of Republish found and did with the entry
// and then with the record service/binding.json. The zero value means that the
// entry was not looked at, or that the look decided nothing. The members about
// the record are zero when there is nothing to say about it.
type RepublishResult struct {
	// Right says that the entry already was the link this call would write.
	// Written says that this call wrote it, synced it and read it back. They are
	// never both set. Beside an error each is set only with BindingRefused.
	Right, Written bool
	// MayHaveWritten says that the first change of the entry was about to run:
	// the removal of a leftover temporary link, or the new link. Beside an error
	// without Written the entry may be the old one, the new one or missing.
	MayHaveWritten bool
	// Leaf is the one name that refused the call, because what stands there is
	// not this user's to replace: the entry or its temporary name directly below
	// the root, or ServiceBindingLeaf in the folder service. It is empty for
	// every other refusal, also for those with the same reason.
	Leaf string

	// BindingRight says that the record already named the activated generation.
	// BindingWritten says that this call wrote it. Each is set only beside a nil
	// error, and never both.
	BindingRight, BindingWritten bool
	// BindingMayHaveWritten says that the record's replacement was about to
	// begin. Beside an error the record may be the old one or the new one.
	BindingMayHaveWritten bool
	// BindingDue says that the record had to be written. It is set before the
	// last look at the context, so beside an error it does not say that a write
	// began.
	BindingDue bool
	// BindingRefused says that the error is the record's own and not the
	// session's, so what this result says of the entry still holds.
	BindingRefused bool
}
