package run

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

type admissionRequest struct {
	directory        string
	tag              string
	roots            []trust.PublicKey
	clock            trust.Clock
	readRegistration func(context.Context) (string, string, error)
	admitPair        func(update.Observed) (update.Pair, update.Schemas, update.Reason)
	room             func(context.Context, admissionAnswer) (uint64, uint64, uint64, error)
}

type admissionKind uint8

const (
	admissionMayStart admissionKind = iota + 1
	admissionUpdateOpen
	admissionNamesDue
)

type admissionAnswer struct {
	kind            admissionKind
	observation     trust.UpdateObservation
	opening         port.Opening
	selection       trust.UpdateSelectionInput
	set             trust.SetBundle
	target          trust.Generation
	pair            update.Pair
	sourceSchemas   update.Schemas
	workingBytes    uint64
	blockSize       uint64
	settlementBytes uint64
}

func admitUpdate(ctx context.Context, local port.Local, session trust.UpdateSession, req admissionRequest) (admissionAnswer, error) {
	if req.tag == "" {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonDevelopmentBuild}
	}
	observation, err := session.Observe()
	if err != nil {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable, Cause: err}
	}
	judge := func(token update.ResultToken, reason update.ResultReason, err error) *update.Refusal {
		return judgeAdmissionError(ctx, session, observation.Journal, token, reason, err)
	}
	opening, err := local.Normalize(ctx, port.Subject{})
	if err != nil {
		return admissionAnswer{}, judge(update.ResultUnfinished, update.ReasonRecordsNotReadable, err)
	}
	kind, err := classifyAdmissionOpening(opening)
	if err != nil {
		return admissionAnswer{}, err
	}
	answer := admissionAnswer{kind: kind, observation: observation, opening: opening}
	if kind == admissionUpdateOpen {
		return answer, nil
	}
	if observation.Activated == "" || observation.Activating != "" {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	}
	if err := trust.ManagedInstallation(observation.Channel, strconv.Itoa(observation.UID)); err != nil {
		return admissionAnswer{}, judge(update.ResultRefused, update.ReasonCellDiffers, err)
	}
	answer.set, err = session.ReadUpdateInput(req.directory, req.roots, req.clock, req.tag, "linux", "amd64")
	if err != nil {
		reason := update.ReasonSetNotAccepted
		if errors.Is(err, trust.ReasonReplay) {
			reason = update.ReasonTargetNotNewer
		}
		return admissionAnswer{}, judge(update.ResultRefused, reason, err)
	}
	answer.target, err = answer.set.GenerationMetadata()
	if err != nil {
		return admissionAnswer{}, judge(update.ResultRefused, update.ReasonSetNotAccepted, err)
	}
	answer.selection, err = session.ReadUpdateSelection(observation)
	if err != nil {
		return admissionAnswer{}, judge(update.ResultRefused, update.ReasonCellDiffers, err)
	}
	source := answer.selection.Generation
	if answer.target.ManifestDigest == source.ManifestDigest {
		if opening.Closed {
			exact, err := session.LookIdleNames(observation.Journal)
			if err != nil {
				return admissionAnswer{}, judge(update.ResultRefused, update.ReasonNamesNotOurs, err)
			}
			if !exact {
				answer.kind = admissionNamesDue
				return answer, nil
			}
		}
		return admissionAnswer{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonAlreadyInstalled}
	}
	row := answer.selection.Rows[observation.Activated]
	layouts, err := local.ReadSource(ctx, port.Source{
		Generation: row.Generation, Receipt: row.Receipt, Commitment: row.Binding,
		PostgreSQL: answer.selection.PostgreSQLVersion, Core: answer.selection.CoreSchemaTarget,
	})
	if err != nil {
		return admissionAnswer{}, judge(update.ResultRefused, update.ReasonCellDiffers, err)
	}
	admitPair := req.admitPair
	if admitPair == nil {
		admitPair = update.AdmitProductionPair
	}
	var targetVersion trust.Component
	for _, component := range answer.target.Components {
		if component.Component.Role == "postgresql" {
			targetVersion = component.Component
			break
		}
	}
	pair, schemas, reason := admitPair(update.Observed{
		Source: admissionSetIdentity(source), Target: admissionSetIdentity(answer.target),
		Platform: update.Platform{OS: "linux", Arch: "amd64"},
		// ReadSource proved the signed core version is the manifest's int.
		InstalledSchemas: update.Schemas{Core: int(answer.selection.CoreSchemaTarget)},
		SourcePostgreSQL: answer.selection.PostgreSQLVersion, TargetPostgreSQL: targetVersion.Version,
		LayoutVersion: layouts.Cell, PrincipalLayoutVersion: layouts.Principals,
		RunningRelease: strings.TrimPrefix(req.tag, "v"),
	})
	if reason != update.ReasonAllowed {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonReleasePairNotSupported, Cause: errors.New(reason.String())}
	}
	if pair.TargetSchemas.Core < 0 || uint64(pair.TargetSchemas.Core) != targetVersion.Schema.Target {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonReleasePairNotSupported}
	}
	answer.pair, answer.sourceSchemas = pair, schemas
	if _, err := session.LookIdleNames(observation.Journal); err != nil {
		return admissionAnswer{}, judge(update.ResultRefused, update.ReasonNamesNotOurs, err)
	}
	if err := local.AdmitCold(ctx, req.readRegistration); err != nil {
		return admissionAnswer{}, judge(update.ResultRefused, update.ReasonCellDiffers, err)
	}
	if req.room == nil {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	}
	answer.workingBytes, answer.blockSize, answer.settlementBytes, err = req.room(ctx, answer)
	if err != nil {
		return admissionAnswer{}, judge(update.ResultRefused, update.ReasonCellDiffers, err)
	}
	if err := session.Revalidate(observation.Journal); err != nil {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: err}
	}
	if err := ctx.Err(); err != nil {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonStopped, Cause: err}
	}
	if err := local.Reap(ctx); err != nil {
		return admissionAnswer{}, judge(update.ResultUnfinished, update.ReasonStateUnclear, err)
	}
	if err := ctx.Err(); err != nil {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonStopped, Cause: err}
	}
	if err := session.RestoreIdleNames(observation.Journal); err != nil {
		return admissionAnswer{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear, Cause: err}
	}
	answer.kind = admissionMayStart
	return answer, nil
}

func classifyAdmissionOpening(opening port.Opening) (admissionKind, error) {
	switch {
	case opening.Mark == update.NextExact:
		return 0, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellDiffers}
	case opening.Mark != update.NextAbsent:
		return 0, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	case opening.Operation == update.NextOpen:
		return admissionUpdateOpen, nil
	case opening.Operation == update.NextTornOpener || opening.Operation == update.NextForeign:
		return 0, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellDiffers}
	case (opening.Closed || opening.Operation == update.NextNoOperation) && opening.Fence == update.NextFenceAbsent:
		return 0, nil
	case opening.Operation == "" && !opening.Closed:
		// ReadSource distinguishes an absent log from missing history.
		return 0, nil
	}
	return 0, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
}

func admissionSetIdentity(g trust.Generation) update.Set {
	return update.Set{ManifestDigest: g.ManifestDigest, Channel: g.Channel, Sequence: g.Sequence, Tag: g.Tag}
}

func judgeAdmissionError(ctx context.Context, session trust.UpdateSession, journal trust.HandoffJournal, token update.ResultToken, reason update.ResultReason, err error) *update.Refusal {
	var refusal *update.Refusal
	if errors.As(err, &refusal) {
		return refusal
	}
	if loss := session.Revalidate(journal); loss != nil {
		return &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: loss}
	}
	if ctx.Err() != nil {
		reason = update.ReasonStopped
		if token == update.ResultUnfinished {
			reason = update.ReasonStateUnclear
		}
	}
	return &update.Refusal{Token: token, Reason: reason, Cause: err}
}
