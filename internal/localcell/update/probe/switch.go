package probe

// SwitchPublication is the independent readback of one publication attempt.
type SwitchPublication uint8

// SwitchUnproved, SwitchNotReplaced and SwitchReplaced are the readback results.
const (
	SwitchUnproved SwitchPublication = iota
	SwitchNotReplaced
	SwitchReplaced
)

// SwitchNext is the original holder's next step after publication readback.
type SwitchNext uint8

// SwitchStopHere and the other steps exhaust the original holder's authority.
const (
	SwitchStopHere SwitchNext = iota
	SwitchGiveUp
	SwitchCommit
	SwitchForward
	SwitchHold
)

func nextSwitch(moment LiveMoment, publication SwitchPublication) SwitchNext {
	switch moment {
	case BeforeIntent:
		switch publication {
		case SwitchNotReplaced:
			return SwitchGiveUp
		case SwitchReplaced:
			return SwitchCommit
		}
	case BeforeCommit:
		switch publication {
		case SwitchNotReplaced:
			return SwitchHold
		case SwitchReplaced:
			return SwitchForward
		}
	}
	return SwitchStopHere
}
