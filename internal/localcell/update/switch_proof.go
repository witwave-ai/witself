package update

// SwitchMoment identifies the publication authorized by a live proof.
type SwitchMoment uint8

// SwitchIntent and SwitchCommit identify the two activation publications.
const (
	SwitchIntent SwitchMoment = iota + 1
	SwitchCommit
)

// SwitchProof carries the full live round and the final short check together
// under one binding commitment and publication moment.
type SwitchProof struct {
	binding     string
	moment      SwitchMoment
	full, final func() error
}

// NewSwitchProof associates both checks with an already admitted binding.
func NewSwitchProof(binding string, moment SwitchMoment, full, final func() error) SwitchProof {
	return SwitchProof{binding: binding, moment: moment, full: full, final: final}
}

// SwitchChecks returns both checks for the exact scope, or neither on refusal.
func (p SwitchProof) SwitchChecks(binding string, moment SwitchMoment) (full, final func() error) {
	if binding == "" || p.binding != binding || p.moment != moment ||
		(moment != SwitchIntent && moment != SwitchCommit) || p.full == nil || p.final == nil {
		return nil, nil
	}
	return p.full, p.final
}
