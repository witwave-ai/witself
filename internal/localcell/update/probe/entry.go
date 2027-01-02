package probe

import (
	"context"
	"time"
)

// Request contains the caller's private channel operations and the evidence
// expected from the candidate. Deadline bounds answer delivery. HoldDeadline
// bounds the retained session. At entry the program sets Core and Sync.
type Request struct {
	Deadline     time.Time
	HoldDeadline time.Time
	Binding      Binding
	Process      Process
	Channel      Channel
	Acquire      func(context.Context) (Session, error)
	Core         int
	Sync         int
	close        func()
}

func (r Request) complete() bool {
	return !r.Deadline.IsZero() && r.HoldDeadline.After(r.Deadline) &&
		r.Acquire != nil && r.Channel.TakeGrant != nil &&
		r.Channel.CheckCurrent != nil && r.Channel.SendAnswer != nil &&
		r.Channel.NextRequest != nil && r.Channel.SendSample != nil
}

// RunEntry returns launcher bookkeeping. A present supplier is terminal,
// and only a successfully released hold exits with status zero.
func RunEntry(declaredRole string, coreVersion, syncVersion func() int, restricted func() *Request, ordinary func() int) int {
	if restricted == nil {
		return ordinary()
	}
	request := restricted()
	if request != nil && request.close != nil {
		defer request.close()
	}
	if request == nil || !request.complete() ||
		coreVersion == nil || syncVersion == nil {
		return 1
	}
	bound := *request
	bound.Core, bound.Sync = coreVersion(), syncVersion()
	ctx, cancel := context.WithDeadline(context.Background(), bound.HoldDeadline)
	defer cancel()
	if Run(ctx, declaredRole, bound) == Released {
		return 0
	}
	return 1
}
