package localcell

import (
	"context"
	"errors"
	"os"
)

// serviceFaulted is the one fault predicate, shared by status and repair: the
// mark in the service record, or a full failure window that a host recorded
// under the current repair revision. A window of another revision is void, as
// it is for the host that loads it.
func serviceFaulted(d ServiceDescriptor, record supervisorRecord) bool {
	return d.Faulted || record.RepairRevision == d.RepairRevision && len(record.Failures) >= 5
}

// readSupervisorRecord makes the checks supervisor.load makes, before any
// revision is compared. An absent record holds no failures.
func (c *Cell) readSupervisorRecord() (supervisorRecord, error) {
	var record supervisorRecord
	path := c.path("service", "supervisor.json")
	err := servicePrivateRecord(path)
	if err == nil {
		err = readJSON(context.Background(), path, &record)
	}
	if errors.Is(err, os.ErrNotExist) {
		return supervisorRecord{}, nil
	}
	if err == nil && !validSupervisorRecord(record) {
		err = errors.New("localcell: invalid_supervisor_record")
	}
	return record, err
}

func validSupervisorRecord(record supervisorRecord) bool {
	return (record.Version == 0 || record.Version == 1) && record.Attempts >= 0 && len(record.Failures) <= 5
}

// ServiceFaulted observes the fault without a lock and changes nothing. The
// mark decides alone. A cell without a service record has no fault.
func (c *Cell) ServiceFaulted() (bool, error) {
	d, err := c.ServiceDescriptor()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || d.Faulted {
		return err == nil, err
	}
	record, err := c.readSupervisorRecord()
	return err == nil && serviceFaulted(d, record), err
}
