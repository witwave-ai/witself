package probe

import (
	"context"
	"time"
)

// Request contains the caller's private channel operations and the evidence
// expected from the candidate. At program entry the program sets Core and Sync.
type Request struct {
	Deadline time.Time
	Binding  Binding
	Process  Process
	Channel  Channel
	Acquire  func(context.Context) (Session, error)
	Core     int
	Sync     int
}

func (r Request) complete() bool {
	return r.Acquire != nil && r.Channel.TakeGrant != nil &&
		r.Channel.CheckCurrent != nil && r.Channel.SendAnswer != nil
}

// RunEntry returns launcher bookkeeping. Only an answer delivered on the
// private channel constitutes evidence. A present supplier is terminal.
func RunEntry(declaredRole string, coreVersion, syncVersion func() int, restricted func() *Request, ordinary func() int) int {
	if restricted == nil {
		return ordinary()
	}
	request := restricted()
	if request == nil || request.Deadline.IsZero() || !request.complete() ||
		coreVersion == nil || syncVersion == nil {
		return 1
	}
	bound := *request
	bound.Core, bound.Sync = coreVersion(), syncVersion()
	ctx, cancel := context.WithDeadline(context.Background(), bound.Deadline)
	defer cancel()
	if Run(ctx, declaredRole, bound) == Delivered {
		return 0
	}
	return 1
}
