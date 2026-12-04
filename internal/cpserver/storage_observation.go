package cpserver

import (
	"time"

	"github.com/witwave-ai/witself/internal/blob"
)

// StorageObservation is the value-free snapshot of the control plane's storage
// client's own decisions (ruling R2), carried in the lifecycle tick's
// acknowledgement as the top-level field storage_observation, beside and never
// inside stripe_observation. The Worker keeps it in its delivery checkpoint and
// projects it on the public metrics page. Counters have process lifetime. It
// holds counts only: no key, address, account or error text.
type StorageObservation struct {
	SchemaVersion   int                    `json:"schema_version"`
	Requests        uint64                 `json:"requests"`
	AttemptRetries  StorageAttemptRetries  `json:"attempt_retries"`
	RequestFailures StorageRequestFailures `json:"request_failures"`
	ObservedAt      time.Time              `json:"observed_at"`
}

// StorageAttemptRetries counts attempts followed by another attempt, by
// reason. The keys are the metric's closed label vocabulary.
type StorageAttemptRetries struct {
	NotSent    uint64 `json:"not_sent"`
	NoResponse uint64 `json:"no_response"`
}

// StorageRequestFailures counts requests that returned no response, each in
// exactly one reason. The keys are the metric's closed label vocabulary.
type StorageRequestFailures struct {
	Exhausted    uint64 `json:"exhausted"`
	WriteUnknown uint64 `json:"write_unknown"`
	CallerEnded  uint64 `json:"caller_ended"`
	Other        uint64 `json:"other"`
}

// NewStorageObservation projects a storage client's counts taken at now.
func NewStorageObservation(counts blob.Counts, now time.Time) StorageObservation {
	return StorageObservation{
		SchemaVersion: 1,
		Requests:      counts.Requests,
		AttemptRetries: StorageAttemptRetries{
			NotSent:    counts.RetriesNotSent,
			NoResponse: counts.RetriesNoResponse,
		},
		RequestFailures: StorageRequestFailures{
			Exhausted:    counts.FailuresExhausted,
			WriteUnknown: counts.FailuresWriteUnknown,
			CallerEnded:  counts.FailuresCallerEnded,
			Other:        counts.FailuresOther,
		},
		ObservedAt: now.UTC(),
	}
}
