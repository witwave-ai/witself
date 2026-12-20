//go:build linux || darwin

package localcell

import (
	"context"
	"errors"
	"os"
	"testing"
)

type admissionTestLock struct {
	t      *testing.T
	cell   *Cell
	calls  int
	refuse error
}

func (l *admissionTestLock) Revalidate(context.Context) error {
	l.calls++
	requireNoServiceLease(l.t, l.cell)
	return l.refuse
}

func requireNoServiceLease(t *testing.T, c *Cell) {
	t.Helper()
	if _, err := os.Lstat(c.path("service", "lease.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("service lease present before admission")
	}
}

func admittedServiceFixture(t *testing.T, args []string) (*Cell, ServiceHostAdmission) {
	t.Helper()
	c, m := unitCell(t)
	t.Setenv("WITSELF_RUNTIME", "local")
	host, err := os.Executable()
	if err != nil {
		t.Fatal("test executable unavailable")
	}
	a := ServiceHostAdmission{InstallationID: m.InstallationID, Generation: "stable-1", Host: host}
	d := ServiceDescriptor{
		Adapter: "foreground", DesiredState: "stopped",
		Payload: ServicePayload{Generation: a.Generation, Host: host, Args: args},
	}
	if c.PrepareService(t.Context(), d) != nil {
		t.Fatal("could not prepare service for admission")
	}
	// End a successful admission at control setup without starting a listener.
	if os.Remove(c.path("service", "control.secret")) != nil {
		t.Fatal("could not remove fixture control secret")
	}
	return c, a
}

func TestServiceAdmissionMismatch(t *testing.T) {
	for _, name := range []string{"installation", "generation", "host", "arguments"} {
		t.Run(name, func(t *testing.T) {
			args := []string{}
			if name == "arguments" {
				args = []string{"unexpected"}
			}
			c, a := admittedServiceFixture(t, args)
			lock := &admissionTestLock{t: t, cell: c}
			var admitted bool
			var err error
			switch name {
			case "installation":
				a.InstallationID += "-other"
			case "generation":
				a.Generation += "-other"
			}
			if name == "host" {
				d, readErr := c.ServiceDescriptor()
				if readErr != nil {
					t.Fatal("could not read prepared descriptor")
				}
				d.Payload.Host += "-other"
				held := heldServiceLease{cell: c, admission: a, lock: lock}
				_, err = held.admit(t.Context(), d)
				admitted = held.admitted
			} else {
				admitted, err = c.RunAdmitted(t.Context(), lock, a)
			}
			if !errors.Is(err, ErrServiceOwnershipConflict) || admitted || lock.calls != 0 {
				t.Fatal("descriptor mismatch reached lock validation or admission")
			}
			requireNoServiceLease(t, c)
		})
	}
}

func TestServiceAdmissionLock(t *testing.T) {
	c, a := admittedServiceFixture(t, []string{})
	refusal := errors.New("lock revalidation refused")
	lock := &admissionTestLock{t: t, cell: c, refuse: refusal}
	admitted, err := c.RunAdmitted(t.Context(), lock, a)
	if admitted || !errors.Is(err, refusal) || lock.calls != 1 {
		t.Fatal("failed lock validation did not refuse admission")
	}
	requireNoServiceLease(t, c)

	lock.refuse = nil
	admitted, err = c.RunAdmitted(t.Context(), lock, a)
	if !admitted || err == nil || lock.calls != 2 {
		t.Fatal("valid lock did not admit before control setup failed")
	}
	var record serviceLeaseRecord
	if readJSON(t.Context(), c.path("service", "lease.json"), &record) != nil ||
		record.PID != os.Getpid() || record.InstallationID != a.InstallationID {
		t.Fatal("published lease does not identify the admitted host")
	}
}
