//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateBarrierAnswer string

const (
	updateBarrierCensus      updateBarrierAnswer = "census"
	updateBarrierEarlierBoot updateBarrierAnswer = "earlier_boot"
	updateBarrierFound       updateBarrierAnswer = "found"
	updateBarrierUnknown     updateBarrierAnswer = "unknown"

	errUpdateBarrierFound   fixedCause = "localcell: an installation process is still running or starting"
	errUpdateBarrierUnknown fixedCause = "localcell: update launch exclusion is unverified"
	errUpdateBarrierReboot  fixedCause = "localcell: update launch exclusion is unverified. Disable automatic start, restart the machine, then retry the update before starting or repairing the installation"
	updateBarrierMaxBytes              = 768
)

type updateBarrierRecord struct {
	Version        int                       `json:"version"`
	Method         updateBarrierAnswer       `json:"method"`
	InstallationID string                    `json:"installation_id"`
	BootID         string                    `json:"boot_id"`
	Passes         int                       `json:"passes,omitempty"`
	Observer       update.PreparationWitness `json:"observer,omitzero"`
	EarlierBootID  string                    `json:"earlier_boot_id,omitempty"`
	SourceDigest   string                    `json:"source_digest"`
}

type updateBarrierResult struct {
	answer updateBarrierAnswer
	reason fixedCause
	record updateBarrierRecord
}

func validUpdateBarrierBoot(boot string) bool {
	_, ok := update.PreparationWitnessFromLinuxLease(boot, boot+":1", 1)
	return ok
}

func (r updateBarrierRecord) validUpdateBarrier() bool {
	if r.Version != 1 || !validUpdateOperationID(r.InstallationID) || !validUpdateBarrierBoot(r.BootID) ||
		len(r.SourceDigest) != 64 || strings.Trim(r.SourceDigest, "0123456789abcdef") != "" {
		return false
	}
	switch r.Method {
	case updateBarrierCensus:
		return r.Passes == processCensusPasses && r.Observer.Valid() &&
			r.Observer.BootID == "linux-"+strings.TrimPrefix(r.BootID, "linux:") && r.EarlierBootID == ""
	case updateBarrierEarlierBoot:
		return r.Passes == 0 && r.Observer == (update.PreparationWitness{}) &&
			r.EarlierBootID != r.BootID && validUpdateBarrierBoot(r.EarlierBootID)
	default:
		return false
	}
}

func (r updateBarrierRecord) updateBarrierBytes() ([]byte, error) {
	if !r.validUpdateBarrier() {
		return nil, errUpdateBarrierUnknown
	}
	return json.Marshal(r)
}

func readUpdateBarrier(data []byte) (updateBarrierRecord, error) {
	type image updateBarrierRecord
	var decoded image
	if len(data) > updateBarrierMaxBytes || json.Unmarshal(data, &decoded) != nil {
		return updateBarrierRecord{}, errUpdateBarrierUnknown
	}
	r := updateBarrierRecord(decoded)
	canonical, err := r.updateBarrierBytes()
	if err != nil || !bytes.Equal(data, canonical) {
		return updateBarrierRecord{}, errUpdateBarrierUnknown
	}
	return r, nil
}

func (r *updateBarrierRecord) UnmarshalJSON(data []byte) error {
	decoded, err := readUpdateBarrier(data)
	if err == nil {
		*r = decoded
	}
	return err
}

func (c *Cell) readUpdateBarrierBoot(ctx context.Context) (serviceBootRecord, error) {
	const refusal = errUpdateBarrierUnknown
	var stamp serviceBootRecord
	if _, err := updateLockDirectory(c.path("service")); err != nil {
		return stamp, refusal
	}
	f, err := openRegularBy(ctx, openUpdateColdReader, privateUpdateLockFile, c.path("service", "boot.json"), refusal, refusal, refusal)
	if err != nil {
		return stamp, refusal
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, updateBarrierMaxBytes+1))
	if err != nil || len(data) > updateBarrierMaxBytes || json.Unmarshal(data, &stamp) != nil {
		return serviceBootRecord{}, refusal
	}
	canonical, err := json.MarshalIndent(stamp, "", "  ")
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) {
		return serviceBootRecord{}, refusal
	}
	return stamp, nil
}

// bootStampedSource is established by admission of a supported source release.
func (o updateColdObservation) proveUpdateBarrier(ctx context.Context, survey *processSurvey, readBoot func() (string, error), bootStampedSource bool) (updateBarrierResult, error) {
	unknown := updateBarrierResult{answer: updateBarrierUnknown, reason: errUpdateBarrierUnknown}
	seen, err := survey.runWithHold(ctx, o.source.checkUpdateColdHolds)
	if seen.Answer == censusFound {
		return updateBarrierResult{answer: updateBarrierFound, reason: errUpdateBarrierFound}, nil
	}
	if err != nil {
		return unknown, err
	}
	if _, reason := survey.updateNamespace(); reason != "" {
		return unknown, nil
	}
	boot, err := readBoot()
	if err != nil || !validUpdateBarrierBoot(boot) || o.host == updateHostLeaseUnproven || o.pg.directory == 0 {
		return unknown, nil
	}
	record := updateBarrierRecord{Version: 1, InstallationID: o.source.installationID, BootID: boot, SourceDigest: o.pg.updateColdDurableDigest()}
	switch seen.Answer {
	case censusEmpty:
		birth, live, err := survey.proc.identity(survey.self)
		if err != nil || !live {
			return unknown, nil
		}
		record.Method, record.Passes = updateBarrierCensus, processCensusPasses
		record.Observer, _ = update.PreparationWitnessFromLinuxLease(boot, birth, survey.self)
	case censusUnknown:
		if !bootStampedSource {
			return unknown, nil
		}
		stamp, err := o.source.cell.readUpdateBarrierBoot(ctx)
		if err != nil || stamp.InstallationID != record.InstallationID || !validUpdateBarrierBoot(stamp.BootID) {
			return unknown, nil
		}
		if stamp.BootID == boot {
			unknown.reason = errUpdateBarrierReboot
			return unknown, nil
		}
		for _, launch := range o.launches {
			if launch == (ProcessRecord{}) {
				continue
			}
			birthBoot := linuxRecordBoot(launch.StartTime)
			if launch.LaunchPending || !validUpdateBarrierBoot(birthBoot) || birthBoot == boot ||
				launch.BootID != "" && launch.BootID != birthBoot {
				return unknown, nil
			}
		}
		record.Method, record.EarlierBootID = updateBarrierEarlierBoot, stamp.BootID
	default:
		return unknown, nil
	}
	if !record.validUpdateBarrier() {
		return unknown, nil
	}
	if err := o.source.checkUpdateColdHolds(ctx); err != nil {
		return unknown, err
	}
	return updateBarrierResult{answer: record.Method, record: record}, nil
}

// Recovery supplies new exclusion of ordinary writers and the independently
// observed source. Authenticated operation records supply the original barrier.
type updateBarrierObservation struct {
	installationID, bootID string
	pg                     updateColdPG
	excluded               bool
}

func recoverUpdateBarrier(record updateBarrierRecord, present updateBarrierObservation) updateBarrierAnswer {
	if !record.validUpdateBarrier() || !present.excluded || !validUpdateBarrierBoot(present.bootID) ||
		present.installationID != record.InstallationID || present.pg.directory == 0 ||
		present.pg.updateColdDurableDigest() != record.SourceDigest {
		return updateBarrierUnknown
	}
	return record.Method
}
