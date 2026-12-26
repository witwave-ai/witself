package trust

// RepublishResult says what one call of Republish found and did. The zero value
// means that the entry was not looked at, or that the look decided nothing.
type RepublishResult struct {
	// Right says that the entry already was the link this call would write.
	// Written says that this call wrote it, synced it and read it back. Each is
	// set only beside a nil error, and never both.
	Right, Written bool
	// MayHaveWritten says that the first change below the root was about to run:
	// the removal of a leftover temporary link, or the new link. Beside an error
	// the entry may be the old one, the new one or missing.
	MayHaveWritten bool
	// Leaf is the one name directly below the root that refused the call,
	// because what stands there is not a link of this user. It is empty for
	// every other refusal, also for those with the same reason.
	Leaf string
}
