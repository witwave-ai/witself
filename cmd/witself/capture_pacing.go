package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const (
	capturePacingVersion        = 1
	capturePacingFile           = ".flush-pacing"
	maxCapturePacingSize        = 512 * 1024
	maxCapturePacingKeys        = 1024
	capturePacingKeyJSONBytes   = 46
	capturePacingRecordOverhead = 256
	maxCapturePacingGroupBytes  = maxCapturePacingSize - maxCapturePacingKeys*capturePacingKeyJSONBytes - capturePacingRecordOverhead
	capturePacingClockSkew      = 5 * time.Second
)

type captureOperation string

const (
	captureCreate   captureOperation = "create"
	captureAppend   captureOperation = "append"
	captureActivity captureOperation = "activity"
)

type captureBackoff struct {
	Operation     captureOperation `json:"operation,omitempty"`
	CreatePending bool             `json:"create_pending,omitempty"`
	Step          int              `json:"step,omitempty"`
	Due           time.Time        `json:"due,omitzero"`
	Failures      uint64           `json:"failures,omitempty"`
	Events        []string         `json:"events,omitempty"`
}

type captureGroupPacing struct {
	Parked   bool           `json:"parked,omitempty"`
	Ledger   captureBackoff `json:"ledger,omitzero"`
	Activity captureBackoff `json:"activity,omitzero"`
}

type capturePacingRecord struct {
	Version int                           `json:"version"`
	Groups  map[string]captureGroupPacing `json:"groups,omitempty"`
	Resume  []string                      `json:"resume,omitempty"`
	Cursor  string                        `json:"cursor,omitempty"`
}

type capturePacing struct {
	capturePacingRecord
	path     string
	problem  string
	changed  bool
	overflow bool
}

func captureGroupKey(event transcriptcapture.Event) string {
	return capturePacingKey(
		event.Runtime, event.AccountID, event.Account, event.RealmID, event.Realm,
		event.AgentID, event.Agent, event.Location.ID, event.Location.Name,
		event.TranscriptExternalID(),
	)
}

func captureEventKey(event transcriptcapture.PendingEvent) string {
	return capturePacingKey(event.Event.ID)
}

func capturePacingKey(fields ...string) string {
	raw, _ := json.Marshal(fields)
	sum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func validCapturePacingKey(key string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(key)
	return err == nil && len(raw) == sha256.Size
}

func loadCapturePacing(runtime string) *capturePacing {
	pacing := &capturePacing{capturePacingRecord: capturePacingRecord{
		Version: capturePacingVersion,
		Groups:  make(map[string]captureGroupPacing),
	}}
	home, err := local.Home()
	if err != nil {
		pacing.problem = "pacing-unavailable"
		return pacing
	}
	pacing.path = filepath.Join(home, "capture", "outbox", runtime, capturePacingFile)
	record, problem := readCapturePacing(pacing.path)
	pacing.problem = problem
	if record != nil {
		pacing.capturePacingRecord = *record
		if pacing.Groups == nil {
			pacing.Groups = make(map[string]captureGroupPacing)
		}
	}
	return pacing
}

func readCapturePacing(path string) (*capturePacingRecord, string) {
	info, err := lstatCapturePacing(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, "pacing-unavailable"
	}
	if !info.Mode().IsRegular() || !privateFileMode(info.Mode()) || info.Size() > maxCapturePacingSize {
		return nil, "pacing-invalid"
	}
	return readObservedCapturePacing(path, info)
}

func readObservedCapturePacing(path string, info os.FileInfo) (*capturePacingRecord, string) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "pacing-unavailable"
	}
	defer func(file *os.File) { _ = file.Close() }(file)
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, "pacing-unavailable"
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxCapturePacingSize+1))
	if err != nil {
		return nil, "pacing-unavailable"
	}
	if len(raw) > maxCapturePacingSize || !json.Valid(raw) || !closedCapturePacingObject(raw, capturePacingRoot) {
		return nil, "pacing-invalid"
	}
	var record capturePacingRecord
	if json.Unmarshal(raw, &record) != nil {
		return nil, "pacing-invalid"
	}
	if record.Version != capturePacingVersion {
		return nil, "pacing-unsupported"
	}
	if !record.valid() {
		return nil, "pacing-invalid"
	}
	return &record, ""
}

type capturePacingShape uint8

const (
	capturePacingRoot capturePacingShape = iota
	capturePacingGroups
	capturePacingGroup
	capturePacingBackoff
	capturePacingValue
)

// Go's JSON struct decoder accepts duplicate and case-insensitive field names.
func closedCapturePacingObject(raw []byte, shape capturePacingShape) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := make(map[string]struct{})
	for decoder.More() {
		next, err := decoder.Token()
		field, ok := next.(string)
		if err != nil || !ok {
			return false
		}
		if _, duplicate := seen[field]; duplicate {
			return false
		}
		seen[field] = struct{}{}
		child, ok := capturePacingField(shape, field)
		var value json.RawMessage
		if !ok || decoder.Decode(&value) != nil ||
			(child != capturePacingValue && !closedCapturePacingObject(value, child)) {
			return false
		}
	}
	end, err := decoder.Token()
	return err == nil && end == json.Delim('}')
}

func capturePacingField(shape capturePacingShape, field string) (capturePacingShape, bool) {
	switch shape {
	case capturePacingRoot:
		switch field {
		case "groups":
			return capturePacingGroups, true
		case "version", "resume", "cursor":
			return capturePacingValue, true
		}
	case capturePacingGroups:
		return capturePacingGroup, validCapturePacingKey(field)
	case capturePacingGroup:
		switch field {
		case "ledger", "activity":
			return capturePacingBackoff, true
		case "parked":
			return capturePacingValue, true
		}
	case capturePacingBackoff:
		switch field {
		case "operation", "create_pending", "step", "due", "failures", "events":
			return capturePacingValue, true
		}
	}
	return capturePacingValue, false
}

func (r capturePacingRecord) valid() bool {
	if len(r.Groups) > maxCapturePacingKeys || !validCapturePacingKeys(r.Resume, maxCapturePacingKeys) ||
		(r.Cursor != "" && !validCapturePacingKey(r.Cursor)) {
		return false
	}
	for key, group := range r.Groups {
		if !validCapturePacingKey(key) ||
			!group.Ledger.valid(false) || !group.Activity.valid(true) ||
			(!group.Parked && group.Ledger.Step == 0 && group.Activity.Step == 0) {
			return false
		}
	}
	return true
}

func (b captureBackoff) valid(activity bool) bool {
	if b.Step == 0 {
		return b.Operation == "" && !b.CreatePending && b.Due.IsZero() && b.Failures == 0 && len(b.Events) == 0
	}
	if b.Step < 1 || b.Step > 3 || b.Failures < uint64(b.Step) || b.Due.IsZero() {
		return false
	}
	if activity {
		return b.Operation == captureActivity && !b.CreatePending && len(b.Events) == 1 && validCapturePacingKeys(b.Events, 1)
	}
	switch b.Operation {
	case captureCreate:
		return !b.CreatePending && len(b.Events) == 0
	case captureAppend:
		return len(b.Events) > 0 && validCapturePacingKeys(b.Events, maxCapturePacingKeys)
	default:
		return false
	}
}

func validCapturePacingKeys(keys []string, limit int) bool {
	if len(keys) > limit {
		return false
	}
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if !validCapturePacingKey(key) {
			return false
		}
		if _, exists := seen[key]; exists {
			return false
		}
		seen[key] = struct{}{}
	}
	return true
}

func (p *capturePacing) put(key string, group captureGroupPacing) {
	old, exists := p.Groups[key]
	if !group.Parked && group.Ledger.Step == 0 && group.Activity.Step == 0 {
		if exists {
			delete(p.Groups, key)
			p.changed = true
		}
		return
	}
	if (!exists && len(p.Groups) >= maxCapturePacingKeys) ||
		!group.Ledger.valid(false) || !group.Activity.valid(true) {
		p.overflow = true
		return
	}
	p.Groups[key] = group
	raw, _ := json.Marshal(p.Groups)
	if len(raw) > maxCapturePacingGroupBytes {
		before, _ := json.Marshal(old)
		after, _ := json.Marshal(group)
		if !exists {
			delete(p.Groups, key)
			p.overflow = true
			return
		}
		if len(after) > len(before) {
			p.Groups[key] = old
			p.overflow = true
			return
		}
	}
	p.changed = true
}

func (p *capturePacing) resumeLimit() int {
	raw, _ := json.Marshal(p.Groups)
	available := maxCapturePacingSize - capturePacingRecordOverhead - len(raw)
	return min(maxCapturePacingKeys, max(0, available/capturePacingKeyJSONBytes))
}

func (p *capturePacing) resume(keys []string, cursor string) {
	keys = keys[:min(len(keys), p.resumeLimit())]
	if !slices.Equal(p.Resume, keys) || p.Cursor != cursor {
		p.Resume = slices.Clone(keys)
		p.Cursor = cursor
		p.changed = true
	}
}

func (p *capturePacing) hasProblems() bool {
	return p.problem != "" || p.overflow
}

func (p *capturePacing) writeProblems(out io.Writer) {
	if p.problem != "" {
		_, _ = fmt.Fprintln(out, p.problem)
	}
	if p.overflow {
		_, _ = fmt.Fprintln(out, "capture pacing: capacity reached")
	}
}

func (p *capturePacing) publish() {
	if !p.changed || p.problem != "" {
		return
	}
	raw, err := json.Marshal(p.capturePacingRecord)
	if err != nil || len(raw) > maxCapturePacingSize || !p.valid() {
		p.overflow = true
		return
	}
	if _, problem := readCapturePacing(p.path); problem != "" {
		p.problem = problem
		return
	}
	name := p.path + ".pending"
	// An interrupted write leaves only this unpublished sibling. A later owner
	// can replace a private regular staging file without consuming its contents.
	if info, err := os.Lstat(name); err == nil {
		if !info.Mode().IsRegular() || !privateFileMode(info.Mode()) || os.Remove(name) != nil {
			p.problem = "pacing-unavailable"
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		p.problem = "pacing-unavailable"
		return
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		p.problem = "pacing-unavailable"
		return
	}
	defer func(name string) { _ = os.Remove(name) }(name)
	_, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || os.Rename(name, p.path) != nil {
		p.problem = "pacing-unavailable"
		return
	}
	p.changed = false
}

func captureHTTPStatus(err error) int {
	var status *client.HTTPStatusError
	if errors.As(err, &status) && status != nil {
		return status.StatusCode
	}
	// The client exposes a 409 through its wrapped conflict sentinel.
	if errors.Is(err, client.ErrConflict) {
		return http.StatusConflict
	}
	return 0
}

func captureServerFailure(err error) bool {
	status := captureHTTPStatus(err)
	return status >= http.StatusInternalServerError && status <= 599
}

func (b captureBackoff) cooling(now time.Time) bool {
	return b.Step != 0 && now.Before(b.Due) && b.Due.Sub(now) <= capturePacingDelay(b.Step)+capturePacingClockSkew
}

func capturePacingDelay(step int) time.Duration {
	return [...]time.Duration{30 * time.Second, 5 * time.Minute, 30 * time.Minute}[step-1]
}

func writeCapturePacingStatus(
	out io.Writer, pending []transcriptcapture.PendingEvent, cfg *transcriptcapture.Config,
	pacing *capturePacing, now time.Time, held, blocked map[string]error, localFailed map[string]bool,
	detailLimit int,
) {
	type count struct {
		events int
		state  captureGroupPacing
	}
	var ready, local, binding, parked, paced, retry, failed int
	groups := make(map[string]count)
	order := make([]string, 0)
	index := transcriptcapture.NewReadinessIndex(pending)
	for _, item := range pending {
		event := item.Event
		if cfg != nil && !errors.Is(held[item.Path], transcriptcapture.ErrIdentityMismatch) &&
			(event.Runtime == transcriptcapture.RuntimeCodex && strings.TrimSpace(event.SourceTranscriptPath) == "" ||
				held[item.Path] != nil) {
			local++
			continue
		}
		if cfg != nil && errors.Is(captureEventBindingError(event, *cfg), transcriptcapture.ErrIdentityMismatch) {
			binding++
			continue
		}
		_, transcriptBlocked := blocked[event.TranscriptExternalID()]
		if cfg == nil || captureEventBindingError(event, *cfg) != nil || transcriptBlocked || !index.UploadReady(item) {
			local++
			continue
		}
		key := captureGroupKey(event)
		state, exists := pacing.Groups[key]
		if exists {
			entry, counted := groups[key]
			if !counted {
				order = append(order, key)
			}
			entry.events++
			entry.state = state
			groups[key] = entry
		}
		switch {
		case state.Parked:
			parked++
		case state.Ledger.cooling(now) || state.Activity.cooling(now):
			paced++
		case state.Ledger.Step != 0 || state.Activity.Step != 0:
			retry++
		case localFailed[key]:
			failed++
		default:
			ready++
		}
	}
	_, _ = fmt.Fprintf(out, "capture queue ready %d, binding-held %d, local-held %d, parked %d, cooling %d, retry-due %d, unresolved %d, deferred groups %d\n",
		ready, binding, local, parked, paced, retry, failed, len(groups))
	for i, key := range order[:min(len(order), detailLimit)] {
		entry := groups[key]
		reason := "retry-due"
		if entry.state.Parked {
			reason = "ledger-conflict"
		} else if entry.state.Ledger.cooling(now) || entry.state.Activity.cooling(now) {
			reason = "cooling"
		}
		_, _ = fmt.Fprintf(out, "deferred group %d: %s, events %d, ledger server failures %d, activity server failures %d\n",
			i+1, reason, entry.events, entry.state.Ledger.Failures, entry.state.Activity.Failures)
	}
	if len(groups) > detailLimit {
		_, _ = fmt.Fprintf(out, "additional deferred groups %d\n", len(groups)-detailLimit)
	}
	pacing.writeProblems(out)
}
