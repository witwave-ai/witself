package probe

import (
	"context"
	"net"
	"strconv"
	"time"
)

// HoldRequest is a message from the coordinator after answer delivery. Only a
// sample request carries a round value.
type HoldRequest struct {
	Kind  HoldRequestKind `json:"kind"`
	Round string          `json:"round,omitempty"`
}

// HoldRequestKind identifies the operation requested on the retained session.
type HoldRequestKind uint8

// RequestSample and RequestRelease are the permitted coordinator messages.
const (
	RequestSample HoldRequestKind = iota + 1
	RequestRelease
)

// Sample binds a fresh observation of the retained session to the answer's
// attempt and the current request's round. Its session fields come from the
// sample transaction.
type Sample struct {
	Version                     uint16
	Binding                     Binding
	Sequence                    uint64
	Round                       string
	BackendPID, PostmasterStart int64
	Marker                      Marker
	Database, Role, SessionRole string
	ReadOnly                    bool
}

func (wire *updateProbeWire) hold(parent context.Context, conn net.Conn, request Request, answer Answer) Outcome {
	ctx, cancel := context.WithDeadline(parent, request.HoldDeadline)
	defer cancel()
	for sequence := uint64(1); ; sequence++ {
		if outcome := holdStatus(ctx, request.HoldDeadline); outcome != Observed {
			return outcome
		}
		next, err := request.Channel.NextRequest(ctx)
		if outcome := holdStatus(ctx, request.HoldDeadline); outcome != Observed {
			return outcome
		}
		if err != nil {
			return ChannelLost
		}
		switch next.Kind {
		case RequestRelease:
			// The coordinator releases after definitive channel readback.
			return Released
		case RequestSample:
			outcome := wire.sample(ctx, conn, request.Channel, answer, sequence, next.Round)
			if status := holdStatus(ctx, request.HoldDeadline); status != Observed && outcome != CleanupFailed {
				return status
			}
			if outcome != Observed {
				return outcome
			}
		default:
			return ChannelLost
		}
	}
}

func holdStatus(ctx context.Context, deadline time.Time) Outcome {
	if !time.Now().Before(deadline) {
		return HoldExpired
	}
	if ctx.Err() != nil {
		return ChannelLost
	}
	return Observed
}

func (wire *updateProbeWire) sample(ctx context.Context, conn net.Conn, channel Channel, answer Answer, sequence uint64, round string) Outcome {
	ctx, cancel := context.WithTimeout(ctx, updateProbeTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if ctx.Err() != nil || conn.SetDeadline(deadline) != nil {
		return SessionLost
	}
	stop := interruptProbeWire(ctx, conn)
	sample, outcome := wire.readSample(answer, sequence, round)
	stop()
	if outcome != Observed {
		return outcome
	}
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return SessionLost
	}
	if channel.SendSample(ctx, sample) != nil || ctx.Err() != nil || !time.Now().Before(deadline) {
		return ChannelLost
	}
	return Observed
}

func (wire *updateProbeWire) readSample(answer Answer, sequence uint64, round string) (Sample, Outcome) {
	if wire.beginReadOnly() != Observed {
		return Sample{}, SessionLost
	}
	rows, outcome := wire.exchange(updateProbeSessionRead, "SELECT", 'T', 7)
	if outcome != Observed {
		return Sample{}, SessionLost
	}
	if !wire.endReadOnly() {
		return Sample{}, CleanupFailed
	}
	if len(rows) != 1 {
		return Sample{}, SampleDisagreed
	}
	row := rows[0]
	pid, pidErr := strconv.ParseInt(string(row[4]), 10, 64)
	started, startErr := strconv.ParseInt(string(row[5]), 10, 64)
	sample := Sample{
		Version: answer.Version, Binding: answer.Binding, Sequence: sequence, Round: round,
		Role: string(row[0]), SessionRole: string(row[1]), Database: string(row[2]),
		ReadOnly: string(row[3]) == "on", BackendPID: pid, PostmasterStart: started,
		Marker: Marker(row[6]),
	}
	proof := answer.Proof
	if pidErr != nil || startErr != nil || sample.BackendPID != proof.BackendPID ||
		sample.PostmasterStart != proof.PostmasterStart || sample.Marker != proof.Marker ||
		sample.Database != proof.Database || sample.Role != proof.Role ||
		sample.SessionRole != proof.SessionRole || sample.ReadOnly != proof.ReadOnly {
		return Sample{}, SampleDisagreed
	}
	return sample, Observed
}

func (wire *updateProbeWire) beginReadOnly() Outcome {
	if _, result := wire.exchange("BEGIN READ ONLY", "BEGIN", 'T', 0); result != Observed {
		return result
	}
	_, result := wire.exchange("SET LOCAL search_path = pg_catalog, pg_temp", "SET", 'T', 0)
	return result
}

func (wire *updateProbeWire) endReadOnly() bool {
	if _, result := wire.exchange("ROLLBACK", "ROLLBACK", 'I', 0); result != Observed {
		// A failed rollback leaves no usable session. Close without retrying.
		wire.status = 0
		return false
	}
	return true
}
