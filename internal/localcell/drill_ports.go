package localcell

import (
	"context"
	"net"
	"net/netip"
)

type drillPortGuard struct {
	endpoint netip.AddrPort
	listener net.Listener
}

func (g *drillPortGuard) release() error {
	if g == nil || g.listener == nil {
		return drillStartupError{reason: "endpoint_unproved"}
	}
	listener := g.listener
	g.listener = nil
	if err := listener.Close(); err != nil {
		return drillStartupError{reason: "endpoint_unproved"}
	}
	return nil
}

func listenDrillCandidate(ctx context.Context) (net.Listener, error) {
	var config net.ListenConfig
	return config.Listen(ctx, "tcp4", addr(0))
}

// allocateDrillPort holds excluded listeners until it finishes choosing. The
// source transfers ownership of every non-nil listener it returns.
func allocateDrillPort(ctx context.Context, live, kept Ports, source func(context.Context) (net.Listener, error)) (guard *drillPortGuard, result error) {
	var held []*drillPortGuard
	dispose := func() {
		for _, candidate := range held {
			if candidate != guard {
				if err := candidate.release(); err != nil && result == nil {
					result = err
				}
			}
		}
		if guard != nil {
			if cut := drillCopyContextResult(ctx); cut != nil {
				result = cut
			}
			if result != nil {
				_ = guard.release()
				guard = nil
			}
		}
	}
	defer dispose()

	excluded := make(map[int]bool)
	for _, port := range live.all() {
		excluded[port] = true
	}
	for _, port := range kept.all() {
		excluded[port] = true
	}
	for range 16 {
		if cut := drillCopyContextResult(ctx); cut != nil {
			return nil, cut
		}
		listener, err := source(ctx)
		candidate := &drillPortGuard{listener: listener}
		if listener != nil {
			held = append(held, candidate)
		}
		if err != nil {
			return nil, drillStartupRefusal(ctx, "endpoint_unavailable")
		}
		if listener == nil {
			return nil, drillStartupRefusal(ctx, "endpoint_unproved")
		}
		tuple, _ := listener.Addr().(*net.TCPAddr)
		if tuple == nil || tuple.Zone != "" || tuple.Port < 1024 || tuple.Port > 65535 {
			return nil, drillStartupRefusal(ctx, "endpoint_unproved")
		}
		candidate.endpoint = tuple.AddrPort()
		if candidate.endpoint.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
			return nil, drillStartupRefusal(ctx, "endpoint_unproved")
		}
		if !excluded[tuple.Port] {
			return candidate, nil
		}
	}
	return nil, drillStartupRefusal(ctx, "endpoint_unavailable")
}

// drillCheckEndpoint evaluates evidence collected around a listener observation.
// G7 supplies the directory match under its held root and the independently
// established bounds for the postmaster's epoch. A nil error with false means
// the PID-file evidence is pending.
func drillCheckEndpoint(o struct {
	endpoint, listenerEndpoint                            netip.AddrPort
	childPID, filePID, listenerPID, listenerCount         int
	childIncarnation, beforeIncarnation, afterIncarnation string
	fileState                                             string
	fileEpoch, firstEpoch, lastEpoch                      int64
	filePort                                              uint16
	fileDirectoryMatches, fileReady                       bool
	released, childBindFailed, beforeDeadline, childAlive bool
}) (bool, error) {
	unproved := drillStartupError{reason: "endpoint_unproved"}
	if !o.released || o.endpoint.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) || o.endpoint.Port() < 1024 {
		return false, unproved
	}
	if o.childPID <= 1 || o.childIncarnation == "" ||
		o.beforeIncarnation != o.childIncarnation || o.afterIncarnation != o.childIncarnation {
		return false, unproved
	}
	if !o.childBindFailed {
		if !o.childAlive {
			return false, unproved
		}
		switch o.fileState {
		case "absent", "partial":
			if o.beforeDeadline {
				return false, nil
			}
			return false, unproved
		case "complete":
			if o.filePID != o.childPID || !o.fileDirectoryMatches ||
				o.firstEpoch <= 0 || o.fileEpoch < o.firstEpoch || o.fileEpoch > o.lastEpoch ||
				o.filePort != o.endpoint.Port() || !o.fileReady {
				return false, unproved
			}
		default:
			return false, unproved
		}
	}
	if o.listenerCount != 1 || o.listenerEndpoint.Addr() != o.endpoint.Addr() ||
		o.listenerEndpoint.Port() != o.endpoint.Port() || o.listenerPID <= 0 {
		return false, unproved
	}
	if o.childBindFailed {
		if o.listenerPID != o.childPID {
			return false, drillStartupError{reason: "bind_theft"}
		}
		return false, unproved
	}
	if o.listenerPID != o.childPID {
		return false, drillStartupError{reason: "foreign_endpoint"}
	}
	return true, nil
}
