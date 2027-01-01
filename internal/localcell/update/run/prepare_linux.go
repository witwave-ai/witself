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

const directUpdateChannelAction = "none"

func updatePreparation(answer admissionAnswer) (port.Preparation, error) {
	selection := answer.selection
	anchor := selection.TargetAnchor
	if anchor == nil {
		return port.Preparation{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	}
	host, err := trust.HandoffSignedHost(answer.target)
	if err != nil {
		return port.Preparation{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonSetNotAccepted, Cause: err}
	}
	source, target := answer.observation.Activated, answer.target.Name
	targetRow, staged := selection.Rows[target]
	targetRecord, recorded := selection.Journal.Generations[target]
	if staged && (targetRow.State != "staged" || !recorded || targetRecord.StagingAnchor != *anchor) {
		return port.Preparation{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonReleasePairNotSupported}
	}
	otherRows, err := trust.HandoffRemaining(selection.Canonical, source, target)
	if err != nil {
		return port.Preparation{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear, Cause: err}
	}
	var postgres string
	for _, component := range answer.target.Components {
		if component.Component.Role == "postgresql" {
			postgres = component.Component.Version
			break
		}
	}
	sourceRow := selection.Rows[source]
	return port.Preparation{
		Journal: selection.Canonical,
		Source:  answer.pair.Source, Target: answer.pair.Target,
		SchemaFrom: answer.sourceSchemas, SchemaTo: answer.pair.TargetSchemas,
		Migration: answer.pair.MigrationDigest, PostgreSQL: postgres,
		Channel: answer.observation.Channel.Channel, ChannelAction: directUpdateChannelAction,
		SourceGeneration: source, SourceEntry: sourceRow.Entry, SourceReceipt: sourceRow.Receipt,
		TargetGeneration: target, TargetDocument: anchor.Document, TargetInstalled: anchor.Installed,
		Host:      update.HostMember{Path: host.Path, Role: host.Role, Size: host.Size, Digest: host.Digest},
		OtherRows: update.Digest([]byte(otherRows)), TargetStaged: staged,
		WorkingBytes: answer.room.WorkingBytes, SettlementBytes: answer.room.SettlementBytes, BlockSize: answer.room.BlockSize,
	}, nil
}

// admissionRoom returns the room function of an admission request. The
// measurement is the member MeasureUpdateStage of the admission's own session.
func admissionRoom(local port.Local, budget uint64,
	measure func(context.Context, trust.UpdateObservation, trust.UpdateStageMeasurementRequest) (trust.UpdateStageMeasurement, error),
) func(context.Context, admissionAnswer) (port.Room, error) {
	return func(ctx context.Context, answer admissionAnswer) (port.Room, error) {
		values, err := updatePreparation(answer)
		if err != nil {
			return port.Room{}, err
		}
		host, _ := trust.HandoffSignedHost(answer.target) // updatePreparation has just accepted it.
		return local.Room(ctx, values, func(work context.Context, unit uint64, claims map[string]update.StageMember) (port.StageRoom, error) {
			measured, err := measure(work, answer.observation, trust.UpdateStageMeasurementRequest{
				Unit: unit, Set: answer.set.Set, Components: answer.set.Platform.Components, Verifier: answer.set.Verifier,
				Host: host, Anchor: *answer.selection.TargetAnchor, Budget: budget, Members: claims,
				Binding: update.Digest(nil), // The images need a commitment of full width.
			})
			if err != nil {
				if object := measuredObject(err); object != "" {
					return port.StageRoom{Object: object}, nil
				}
				return port.StageRoom{}, err
			}
			return port.StageRoom{
				Revision: measured.Handoff.Revision, Rows: measured.Handoff.Rows, TrustBytes: measured.TrustBytes,
				Folders: uint64(measured.Generations), FolderBytes: measured.InventoryBytes, TargetBytes: measured.NewInventoryBytes,
				BindingBasis: measured.BindingBasis, BindingMovements: measured.BindingMovements, Images: measured.Handoff.Images,
				TreeBlocks: measured.TreeBlocks, TreeNames: measured.TreeInodes, Staged: measured.Staged, Fits: measured.Fits,
			}, nil
		})
	}
}

// measuredObject returns the quoted name that the measurement puts behind its
// reason. The name is relative to the installation.
func measuredObject(err error) string {
	reason := errors.Unwrap(err)
	if reason == nil {
		return ""
	}
	quoted, _ := strings.CutPrefix(err.Error(), reason.Error()+": ")
	name, bad := strconv.Unquote(quoted)
	if bad != nil || !trust.ValidPath(name) {
		return ""
	}
	return name
}

// prepareUpdate publishes the preparation and opens the update log. Once Open
// succeeds, the caller must continue or abort. A later result cannot be refused.
func prepareUpdate(work context.Context, local port.Local, answer admissionAnswer) (port.Prepared, error) {
	if answer.kind != admissionMayStart {
		return port.Prepared{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	}
	values, err := updatePreparation(answer)
	if err != nil {
		return port.Prepared{}, err
	}
	prepared, err := local.Prepare(work, values)
	if err != nil {
		return port.Prepared{}, err
	}
	if err := work.Err(); err != nil {
		return port.Prepared{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonStopped, Cause: err}
	}
	return prepared, local.Open(work)
}
