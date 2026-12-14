package main

import (
	"context"
	"time"
)

type updateEntryRequest struct {
	deadline time.Time
	binding  updateProbeBinding
	process  updateProbeProcess
	channel  updateEntryChannel
	acquire  func(context.Context) (updateProbeSession, error)
}

// The private request carries the channel operations as capabilities. An unset
// operation can be rejected before invoking any of them.
type updateEntryChannel struct {
	takeGrant    func(context.Context) (updateProbeGrant, error)
	checkCurrent func(context.Context, updateProbeBinding) bool
	sendAnswer   func(context.Context, updateProbeAnswer) error
}

func (c updateEntryChannel) take(ctx context.Context) (updateProbeGrant, error) {
	return c.takeGrant(ctx)
}

func (c updateEntryChannel) current(ctx context.Context, binding updateProbeBinding) bool {
	return c.checkCurrent(ctx, binding)
}

func (c updateEntryChannel) send(ctx context.Context, answer updateProbeAnswer) error {
	return c.sendAnswer(ctx, answer)
}

// runServerEntry returns launcher bookkeeping. Only the answer delivered on
// the private channel constitutes evidence. A present supplier is terminal.
func runServerEntry(restricted func() *updateEntryRequest, ordinary func() int) int {
	if restricted == nil {
		return ordinary()
	}
	request := restricted()
	if request == nil || request.deadline.IsZero() || request.acquire == nil ||
		request.channel.takeGrant == nil || request.channel.checkCurrent == nil || request.channel.sendAnswer == nil {
		return 1
	}
	ctx, cancel := context.WithDeadline(context.Background(), request.deadline)
	defer cancel()
	if runUpdateRestrictedProbe(ctx, request.binding, request.process, request.channel, request.acquire) == updateProbeDelivered {
		return 0
	}
	return 1
}
