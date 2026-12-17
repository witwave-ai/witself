package standalonepolicy

// Identity binds one installation and its principals to an admitted release and policy.
type Identity struct {
	Owner                string
	Machine              string
	PhysicalInstallation string
	InstallationID       string
	Release              string
	Generation           uint64
	Account              string
	Realm                string
	Operator             string
	Agent                string
	Policy               PolicyIdentity
}

// ExpectedIdentity comes from the caller's independent authority decision.
type ExpectedIdentity struct {
	Identity
	Authorized bool
}

// ReceiptObservation represents all results of the caller's receipt read.
type ReceiptObservation struct {
	Readable bool
	Receipts []Identity
}

// Scope contains the caller-selected snapshot, expected authority and observed receipt.
type Scope struct {
	Snapshot Snapshot
	Expected ExpectedIdentity
	Observed ReceiptObservation
}

func (identity Identity) complete() bool {
	return identity.Owner != "" && identity.Machine != "" && identity.PhysicalInstallation != "" &&
		identity.InstallationID != "" && identity.Release != "" && identity.Generation > 0 &&
		identity.Account != "" && identity.Realm != "" && identity.Operator != "" && identity.Agent != "" &&
		identity.Policy.ID != "" && identity.Policy.Schema > 0 && identity.Policy.Version > 0 &&
		identity.Policy.Revision > 0 && identity.Policy.Digest != ""
}

// ValidateReceipt checks the applied snapshot and exactly one complete, independently bound receipt.
func ValidateReceipt(scope Scope) Reason {
	if reason := ValidateSnapshot(scope.Snapshot); reason != Allowed {
		return reason
	}
	expected := scope.Expected.Identity
	if !scope.Expected.Authorized || !expected.complete() {
		return Unauthorized
	}
	if !scope.Observed.Readable || len(scope.Observed.Receipts) != 1 {
		return InvalidReceipt
	}
	receipt := scope.Observed.Receipts[0]
	if !receipt.complete() {
		return InvalidReceipt
	}
	if expected.Policy != scope.Snapshot.Identity || !receipt.matches(expected) {
		return IdentityMismatch
	}
	return Allowed
}

func (identity Identity) matches(expected Identity) bool {
	return identity.Owner == expected.Owner && identity.Machine == expected.Machine &&
		identity.PhysicalInstallation == expected.PhysicalInstallation &&
		identity.InstallationID == expected.InstallationID && identity.Release == expected.Release &&
		identity.Generation == expected.Generation && identity.Account == expected.Account &&
		identity.Realm == expected.Realm && identity.Operator == expected.Operator && identity.Agent == expected.Agent &&
		identity.Policy.ID == expected.Policy.ID && identity.Policy.Schema == expected.Policy.Schema &&
		identity.Policy.Version == expected.Policy.Version &&
		identity.Policy.Revision == expected.Policy.Revision && identity.Policy.Digest == expected.Policy.Digest
}
