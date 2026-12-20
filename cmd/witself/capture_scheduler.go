package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

var errCaptureCreateReceipt = errors.New("uncorrelated capture transcript receipt")

type captureDrain struct {
	runtime   string
	cfg       transcriptcapture.Config
	now       func() time.Time
	started   time.Time
	pacing    *capturePacing
	conn      agentConnection
	connected bool

	created        map[string]client.Transcript
	closed         map[string]bool
	failed         map[string]bool
	activityFailed map[string]bool
	attempted      map[string]struct{}
	charged        map[captureChargeKey]captureBackoff
	flushed        int
}

type captureChargeKey struct {
	group    string
	activity bool
}

type captureWorkGroup struct {
	key         string
	position    int
	runs        [][]transcriptcapture.PendingEvent
	activities  []transcriptcapture.PendingEvent
	activityErr error

	batches   []pendingCaptureAppendBatch
	remaining map[string]int
	fallback  []pendingCaptureAppendBatch
	isolated  bool
	mismatch  bool
	rejected  map[string]bool
}

func (d *captureDrain) groups(ready []transcriptcapture.PendingEvent) []*captureWorkGroup {
	var groups []*captureWorkGroup
	byKey := make(map[string]*captureWorkGroup)
	for first := 0; first < len(ready); {
		key := captureGroupKey(ready[first].Event)
		last := first + 1
		for last < len(ready) && captureGroupKey(ready[last].Event) == key {
			last++
		}
		if d.eligible(key) {
			group := byKey[key]
			if group == nil {
				group = &captureWorkGroup{key: key, position: len(groups), rejected: make(map[string]bool)}
				byKey[key] = group
				groups = append(groups, group)
			}
			group.runs = append(group.runs, ready[first:last])
		}
		first = last
	}
	for _, selection := range latestCaptureActivitySelections(ready) {
		group := byKey[captureGroupKey(selection.Event)]
		if group == nil {
			continue
		}
		latest := selection.PendingEvent
		state := d.pacing.Groups[group.key]
		if len(state.Activity.Events) == 1 {
			for _, run := range group.runs {
				for _, item := range run {
					if item.Path != latest.Path && captureEventKey(item) == state.Activity.Events[0] {
						group.activities = append(group.activities, item)
					}
				}
			}
		}
		group.activities = append(group.activities, latest)
	}

	return orderCaptureGroups(groups, byKey, d.pacing.Resume, d.pacing.Cursor, d.pacing.resumeLimit())
}

func orderCaptureGroups(groups []*captureWorkGroup, byKey map[string]*captureWorkGroup, resume []string, cursorKey string, limit int) []*captureWorkGroup {
	ordered := make([]*captureWorkGroup, 0, len(groups))
	cursor := byKey[cursorKey]
	for _, key := range resume[:min(len(resume), limit)] {
		if group := byKey[key]; group != nil {
			ordered = append(ordered, group)
			delete(byKey, key)
		}
	}
	// Continue through omitted groups after the last retained group in scan
	// order. Earlier arrivals will wait for the current pass to wrap.
	if cursor != nil && len(groups) > limit {
		for _, group := range groups[cursor.position+1:] {
			if byKey[group.key] != nil {
				ordered = append(ordered, group)
				delete(byKey, group.key)
			}
		}
	}
	for _, group := range groups {
		if byKey[group.key] != nil {
			ordered = append(ordered, group)
		}
	}
	return ordered
}

func captureResumeAfterTurn(queue []*captureWorkGroup, group *captureWorkGroup, limit int) []string {
	resume := make([]string, 0, min(len(queue)+1, limit))
	for _, waiting := range queue[:min(len(queue), limit)] {
		resume = append(resume, waiting.key)
	}
	if len(resume) < limit {
		resume = append(resume, group.key)
	}
	return resume
}

func (d *captureDrain) eligible(key string) bool {
	state := d.pacing.Groups[key]
	return !d.closed[key] && !state.Parked && !state.Ledger.cooling(d.started) && !state.Activity.cooling(d.started)
}

func (d *captureDrain) connect(ctx context.Context) error {
	conn, err := connectInstalledAgent(ctx, d.cfg, nil)
	d.conn, d.connected = conn, err == nil
	return err
}

func (d *captureDrain) snapshot(ctx context.Context, ready []transcriptcapture.PendingEvent) error {
	queue := d.groups(ready)
	limit := d.pacing.resumeLimit()
	var cursor string
	if limit > 0 && len(queue) > limit {
		cursor = queue[limit].key
	}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("capture flush interrupted: %w", err)
		}
		group := queue[0]
		queue = queue[1:]
		if !d.connected {
			if err := d.connect(ctx); err != nil {
				return fmt.Errorf("connect capture agent: %w", err)
			}
		}
		d.pacing.resume(captureResumeAfterTurn(queue, group, limit), cursor)
		d.pacing.publish()

		more, err := d.turn(ctx, group)
		if err != nil {
			return err
		}
		if more {
			queue = append(queue, group)
		}
	}
	d.pacing.resume(nil, "")
	d.pacing.publish()
	return nil
}

// turn sends at most one logical request. Preparing a slice or retiring a
// receipt can happen on the same turn without changing the round order.
func (d *captureDrain) turn(ctx context.Context, group *captureWorkGroup) (bool, error) {
	if len(group.activities) != 0 {
		item := group.activities[0]
		group.activities = group.activities[1:]
		d.touch(ctx, group, item)
		return true, nil
	}
	tr, created := d.created[group.key]
	if !created {
		return d.create(ctx, group)
	}
	if len(group.fallback) == 0 && group.isolated {
		group.isolated = false
		if group.mismatch {
			d.closed[group.key] = true
			return false, nil
		}
	}
	for len(group.fallback) == 0 && len(group.batches) == 0 && len(group.runs) > 0 {
		run := group.runs[0]
		n := min(len(run), maxCaptureFlushSliceEvents)
		group.runs[0] = run[n:]
		if n == len(run) {
			group.runs = group.runs[1:]
		}
		var err error
		group.batches, group.remaining, err = capturePendingAppendBatches(run[:n])
		if err != nil {
			return false, fmt.Errorf("prepare capture events: %w", err)
		}
		for _, item := range run[:n] {
			if group.remaining[item.Path] == 0 {
				if err := d.complete(group, item); err != nil {
					return false, err
				}
			}
		}
	}

	if len(group.fallback) > 0 {
		batch := group.fallback[0]
		group.fallback = group.fallback[1:]
		return d.append(ctx, group, tr.ID, batch, true)
	}
	for len(group.batches) > 0 {
		batch := group.batches[0]
		group.batches = group.batches[1:]
		if len(batch.events) == 1 && group.rejected[batch.events[0].Path] {
			continue
		}
		return d.append(ctx, group, tr.ID, batch, false)
	}
	if group.activityErr != nil {
		d.closed[group.key] = true
	}
	return len(group.runs) > 0 && !d.closed[group.key], nil
}

func (d *captureDrain) touch(ctx context.Context, group *captureWorkGroup, item transcriptcapture.PendingEvent) {
	event := item.Event
	observation := event.ActivityObservation()
	_, activityErr := client.TouchAgentActivity(ctx, d.conn.Endpoint, d.conn.Token, client.AgentActivityInput{
		Runtime: observation.Runtime, LocationID: observation.LocationID, Location: observation.Location,
		Event: observation.Event, EventID: observation.EventID, EventOccurredAt: observation.EventOccurredAt,
	})
	if errors.Is(activityErr, client.ErrNotFound) && activityErr.Error() == "not found" {
		activityErr = nil
	}
	if activityErr == nil {
		d.resolve(group.key, captureActivity, captureEventKey(item))
		return
	}
	d.attempted[item.Path] = struct{}{}
	group.activityErr = activityErr
	d.activityFailed[group.key] = true
	group.activities = nil
	d.failed[group.key] = true
	if captureServerFailure(activityErr) {
		d.charge(group.key, captureActivity, []transcriptcapture.PendingEvent{item})
		fmt.Fprintln(os.Stderr, "witself: record agent activity: server failure")
		return
	}
	fmt.Fprintf(os.Stderr, "witself: record agent activity: %v\n", activityErr)
}

func (d *captureDrain) create(ctx context.Context, group *captureWorkGroup) (bool, error) {
	item := group.runs[0][0]
	event := item.Event
	transcriptID := event.TranscriptExternalID()
	tr, err := client.CreateTranscript(ctx, d.conn.Endpoint, d.conn.Token, client.CreateTranscriptInput{
		ExternalID: transcriptID,
		Title:      event.TranscriptTitle(),
		Metadata:   event.TranscriptMetadata(),
	})
	if err == nil && (strings.TrimSpace(tr.ID) == "" || tr.ExternalID != strings.TrimSpace(transcriptID)) {
		err = errCaptureCreateReceipt
	}
	if err == nil {
		d.created[group.key] = tr
		d.resolve(group.key, captureCreate, "")
		return true, nil
	}
	d.attempted[item.Path] = struct{}{}
	d.failed[group.key] = true
	d.closed[group.key] = true
	switch {
	case errors.Is(err, client.ErrBadRequest):
		fmt.Fprintf(os.Stderr, "witself: create capture transcript rejected: %v\n", err)
	case captureHTTPStatus(err) == http.StatusConflict:
		d.park(group.key)
		fmt.Fprintln(os.Stderr, "witself: create capture transcript: conflict")
	case captureServerFailure(err):
		d.charge(group.key, captureCreate, nil)
		fmt.Fprintln(os.Stderr, "witself: create capture transcript: server failure")
	case errors.Is(err, errCaptureCreateReceipt):
		d.charge(group.key, captureCreate, nil)
		fmt.Fprintf(os.Stderr, "witself: create capture transcript: %v\n", err)
	default:
		return false, fmt.Errorf("create capture transcript: %w", err)
	}
	return false, nil
}

func (d *captureDrain) append(ctx context.Context, group *captureWorkGroup, transcriptID string, batch pendingCaptureAppendBatch, individual bool) (bool, error) {
	// Successful activity and create turns leave the first append owed.
	rememberCapturePaths(batch.events, d.attempted)
	err := appendCaptureEntries(ctx, d.conn, transcriptID, batch.inputs)
	if err == nil {
		for _, item := range batch.events {
			group.remaining[item.Path]--
			if group.remaining[item.Path] == 0 {
				if err := d.complete(group, item); err != nil {
					return false, err
				}
			}
		}
		return true, nil
	}

	label := "append capture events"
	if individual {
		label = "append capture event"
	}
	mismatch := errors.Is(err, errCaptureAppendReceipt)
	badRequest := errors.Is(err, client.ErrBadRequest)
	serverFailure := captureServerFailure(err)
	switch {
	case captureHTTPStatus(err) == http.StatusConflict:
		d.park(group.key)
		fmt.Fprintf(os.Stderr, "witself: %s: conflict\n", label)
		return false, nil
	case mismatch, serverFailure:
		d.charge(group.key, captureAppend, batch.events)
		if mismatch {
			fmt.Fprintf(os.Stderr, "witself: %s: %v\n", label, errCaptureAppendReceipt)
		} else {
			fmt.Fprintf(os.Stderr, "witself: %s: server failure\n", label)
		}
	case badRequest:
		fmt.Fprintf(os.Stderr, "witself: %s rejected: %v\n", label, err)
	default:
		return false, fmt.Errorf("%s: %w", label, err)
	}

	if len(batch.events) > 1 && (mismatch || badRequest) {
		group.isolated = true
		group.mismatch = mismatch
		for _, item := range batch.events {
			inputs, err := captureAppendBatches(item.Event.Entries())
			if err != nil {
				return false, fmt.Errorf("prepare capture event: %w", err)
			}
			group.remaining[item.Path] = len(inputs)
			for _, input := range inputs {
				group.fallback = append(group.fallback, pendingCaptureAppendBatch{
					events: []transcriptcapture.PendingEvent{item}, inputs: input,
				})
			}
		}
		return true, nil
	}

	d.failed[group.key] = true
	for _, item := range batch.events {
		group.rejected[item.Path] = true
	}
	if !badRequest && (!individual || !group.mismatch) {
		d.closed[group.key] = true
		return false, nil
	}
	if individual {
		for len(group.fallback) > 0 && group.rejected[group.fallback[0].events[0].Path] {
			group.fallback = group.fallback[1:]
		}
	}
	return true, nil
}

func (d *captureDrain) complete(group *captureWorkGroup, item transcriptcapture.PendingEvent) error {
	d.resolve(group.key, captureAppend, captureEventKey(item))
	if group.activityErr != nil {
		return nil
	}
	if err := transcriptcapture.RemovePending(item.Path); err != nil {
		d.attempted[item.Path] = struct{}{}
		return fmt.Errorf("acknowledge capture event: %w", err)
	}
	d.flushed++
	return nil
}

func (d *captureDrain) park(key string) {
	state := d.pacing.Groups[key]
	state.Parked = true
	d.pacing.put(key, state)
	d.pacing.publish()
	d.failed[key] = true
	d.closed[key] = true
}

func (d *captureDrain) charge(key string, operation captureOperation, events []transcriptcapture.PendingEvent) {
	state := d.pacing.Groups[key]
	backoff := &state.Ledger
	if operation == captureActivity {
		backoff = &state.Activity
	}
	chargeKey := captureChargeKey{group: key, activity: operation == captureActivity}
	charge, charged := d.charged[chargeKey]
	if !charged {
		step := min(backoff.Step+1, 3)
		charge = captureBackoff{Step: step, Due: d.now().Add(capturePacingDelay(step)).UTC()}
		d.charged[chargeKey] = charge
	}
	backoff.Step, backoff.Due = charge.Step, charge.Due
	if backoff.Failures != math.MaxUint64 {
		backoff.Failures++
	}
	if operation == captureCreate && backoff.Operation == captureAppend {
		backoff.CreatePending = true
	} else {
		backoff.Operation = operation
	}
	for _, item := range events {
		eventKey := captureEventKey(item)
		if !slices.Contains(backoff.Events, eventKey) {
			backoff.Events = append(backoff.Events, eventKey)
		}
	}
	d.pacing.put(key, state)
	d.pacing.publish()
}

func (d *captureDrain) resolve(key string, operation captureOperation, eventKey string) {
	state := d.pacing.Groups[key]
	backoff := &state.Ledger
	if operation == captureActivity {
		backoff = &state.Activity
	}
	if operation == captureCreate && backoff.CreatePending {
		backoff.CreatePending = false
		d.pacing.put(key, state)
		d.pacing.publish()
		return
	}
	if backoff.Operation != operation {
		return
	}
	if eventKey != "" {
		i := slices.Index(backoff.Events, eventKey)
		if i < 0 {
			return
		}
		backoff.Events = slices.Delete(slices.Clone(backoff.Events), i, i+1)
	}
	if len(backoff.Events) == 0 {
		*backoff = captureBackoff{}
	}
	d.pacing.put(key, state)
	d.pacing.publish()
}

func (d *captureDrain) prunePacing(pending []transcriptcapture.PendingEvent) {
	groups := make(map[string]struct{})
	for _, item := range pending {
		groups[captureGroupKey(item.Event)] = struct{}{}
	}
	for key, state := range d.pacing.Groups {
		if _, exists := groups[key]; !exists && !state.Parked {
			d.pacing.put(key, captureGroupPacing{})
		}
	}
	d.pacing.publish()
}

func (d *captureDrain) onlyActivityFailed(pending []transcriptcapture.PendingEvent, held, blocked map[string]error) bool {
	if len(pending) == 0 || len(held) != 0 || len(blocked) != 0 {
		return false
	}
	for _, item := range pending {
		if !d.activityFailed[captureGroupKey(item.Event)] {
			return false
		}
	}
	return true
}

// A release can race with an enqueue whose detached attempt saw this owner.
func (d *captureDrain) handoff(pending []transcriptcapture.PendingEvent, known map[string]struct{}, blocked, held map[string]error) bool {
	if len(pending) == 0 {
		return false
	}
	cfg, configErr := transcriptcapture.LoadConfig(d.runtime)
	arrivals := make(map[string]bool)
	wake := false
	for _, item := range pending {
		_, seen := known[item.Path]
		_, tried := d.attempted[item.Path]
		_, isHeld := held[item.Path]
		if seen || tried || isHeld {
			continue
		}
		if d.runtime == transcriptcapture.RuntimeCodex && strings.TrimSpace(item.Event.SourceTranscriptPath) == "" {
			wake = true
			continue
		}
		if configErr == nil && captureEventBindingError(item.Event, cfg) == nil {
			arrivals[captureGroupKey(item.Event)] = true
		}
	}
	if len(arrivals) == 0 {
		return wake
	}
	index := transcriptcapture.NewReadinessIndex(pending)
	pacing := loadCapturePacing(d.runtime)
	now := d.now()
	for _, item := range pending {
		key := captureGroupKey(item.Event)
		if !arrivals[key] || d.closed[key] {
			continue
		}
		state := pacing.Groups[key]
		if state.Parked || state.Ledger.cooling(now) || state.Activity.cooling(now) {
			continue
		}
		_, isHeld := held[item.Path]
		reason, wasBlocked := blocked[item.Event.TranscriptExternalID()]
		if isHeld || reason != nil || captureEventBindingError(item.Event, cfg) != nil {
			continue
		}
		_, seen := known[item.Path]
		_, tried := d.attempted[item.Path]
		if tried {
			continue
		}
		if !index.UploadReady(item) {
			delete(arrivals, key)
			continue
		}
		if !seen || wasBlocked {
			if wasBlocked {
				delete(blocked, item.Event.TranscriptExternalID())
			}
			delete(arrivals, key)
			wake = true
		}
	}
	return wake
}
