//go:build linux || darwin

package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

func TestServiceBindingMatches(t *testing.T) {
	active := ServiceBindingPair{"stable-7-0123456789abcdef", 3}
	predecessor := ServiceBindingPair{"stable-6-0123456789abcdef", 2}
	for _, row := range []struct {
		name                       string
		bound, active, predecessor ServiceBindingPair
		want                       bool
	}{
		{name: "active", bound: active, active: active, want: true},
		{name: "predecessor", bound: predecessor, active: active, predecessor: predecessor, want: true},
		{name: "zero_predecessor", active: active},
		{name: "predecessor_name_only", bound: ServiceBindingPair{Generation: predecessor.Generation}, active: active,
			predecessor: ServiceBindingPair{Generation: predecessor.Generation}},
		{name: "predecessor_revision_only", bound: ServiceBindingPair{ActivationRevision: predecessor.ActivationRevision}, active: active,
			predecessor: ServiceBindingPair{ActivationRevision: predecessor.ActivationRevision}},
		{name: "zero_active", bound: predecessor, predecessor: predecessor},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ServiceBindingMatches(row.bound, row.active, row.predecessor); got != row.want {
				t.Fatalf("ServiceBindingMatches = %t, want %t", got, row.want)
			}
		})
	}
}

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

func admittedServiceFixture(t *testing.T) (*Cell, *heldServiceLease, ServiceDescriptor) {
	t.Helper()
	c, m := unitCell(t)
	t.Setenv("WITSELF_RUNTIME", "local")
	entry := c.path("witself-service-host")
	a := ServiceHostAdmission{InstallationID: m.InstallationID, Generation: admittedFixtureGeneration,
		Host: c.path("payload", admittedFixtureGeneration, "service_host", "service_host", "witself-service-host")}
	held := &heldServiceLease{
		cell: c, lock: &admissionTestLock{t: t, cell: c}, admission: a, entry: entry,
		pair:        ServiceBindingPair{Generation: a.Generation, ActivationRevision: 3},
		predecessor: ServiceBindingPair{Generation: "stable-6-0123456789abcdef", ActivationRevision: 2},
	}
	if c.PrepareService(t.Context(), ServiceDescriptor{
		Adapter: "systemd-user", DesiredState: "stopped",
		Payload: ServicePayload{Host: entry, Args: []string{}},
	}) != nil {
		t.Fatal("could not prepare service for admission")
	}
	d, err := c.ServiceDescriptor()
	if err != nil || d.Payload.Generation != m.InstallationID+"-1" {
		t.Fatal("could not read the cut descriptor")
	}
	writeAdmissionBinding(t, c, held.pair)
	// End a successful admission at control setup without starting a listener.
	if os.Remove(c.path("service", "control.secret")) != nil {
		t.Fatal("could not remove fixture control secret")
	}
	return c, held, d
}

func TestServiceAdmissionMismatch(t *testing.T) {
	for _, name := range []string{"installation", "member", "spelling", "arguments", "placeholder"} {
		t.Run(name, func(t *testing.T) {
			c, held, d := admittedServiceFixture(t)
			switch name {
			case "installation":
				held.admission.InstallationID += "-other"
			case "member":
				d.Payload.Host = held.admission.Host
			case "spelling":
				d.Payload.Host = c.cfg.Root + "//" + filepath.Base(held.entry)
			case "arguments":
				d.Payload.Args = []string{"unexpected"}
			case "placeholder":
				d.Payload.Generation = "edited-placeholder"
				_, err := held.admit(t.Context(), d)
				if err != nil || !held.admitted {
					t.Fatal("edited placeholder refused a right binding")
				}
				return
			}
			requireAdmissionMismatch(t, c, held, d)
			if name == "installation" || name == "arguments" {
				if name == "arguments" {
					if err := writeAtomic(c.path("service", "descriptor.json"), d, nil); err != nil {
						t.Fatal("could not persist the admission fixture argument")
					}
				}
				before := checkpointTreeState(t, c)
				admitted, err := c.RunAdmitted(t.Context(), held.lock, held.admission, held.entry, held.pair, held.predecessor)
				if admitted || err != ErrServiceOwnershipConflict || held.lock.(*admissionTestLock).calls != 0 {
					t.Fatalf("RunAdmitted did not refuse %s before lock validation: %v", name, err)
				}
				requireNoServiceLease(t, c)
				checkpointUnchanged(t, c, before)
			}
		})
	}
}

func requireAdmissionMismatch(t *testing.T, c *Cell, held *heldServiceLease, d ServiceDescriptor) {
	t.Helper()
	before := checkpointTreeState(t, c)
	path := c.path("service", servicebinding.FileName)
	link, _ := os.Readlink(path)
	_, err := held.admit(t.Context(), d)
	if err != ErrServiceOwnershipConflict || errors.Is(err, os.ErrNotExist) || held.admitted || held.lock.(*admissionTestLock).calls != 0 {
		t.Fatalf("wanted ownership conflict before lock validation, got %v", err)
	}
	requireNoServiceLease(t, c)
	checkpointUnchanged(t, c, before)
	if after, _ := os.Readlink(path); after != link {
		t.Fatal("admission changed the binding link text")
	}
}

func TestServiceAdmissionBinding(t *testing.T) {
	for _, name := range []string{"absent", "generation", "revision", "invalid", "empty", "oversized", "folder", "link", "mode", "empty_pair", "partial_active", "crossed_name", "crossed_revision", "admission_generation"} {
		t.Run(name, func(t *testing.T) {
			c, held, d := admittedServiceFixture(t)
			path := c.path("service", servicebinding.FileName)
			var err error
			switch name {
			case "absent":
				err = os.Remove(path)
			case "generation":
				writeAdmissionBinding(t, c, ServiceBindingPair{"stable-8-0123456789abcdef", held.pair.ActivationRevision})
			case "revision":
				writeAdmissionBinding(t, c, ServiceBindingPair{held.pair.Generation, held.pair.ActivationRevision + 1})
			case "invalid":
				err = os.WriteFile(path, []byte("{"), 0600)
			case "empty":
				err = os.WriteFile(path, nil, 0600)
			case "oversized":
				err = os.WriteFile(path, make([]byte, servicebinding.MaxBytes+1), 0600)
			case "folder":
				if err = os.Remove(path); err == nil {
					err = os.Mkdir(path, 0700)
				}
			case "link":
				if err = os.Rename(path, path+".good"); err == nil {
					err = os.Symlink(path+".good", path)
				}
			case "mode":
				err = os.Chmod(path, 0644)
			case "empty_pair":
				held.pair = ServiceBindingPair{}
			case "partial_active":
				held.pair.ActivationRevision = 0
				writeAdmissionBinding(t, c, held.predecessor)
			case "crossed_name":
				writeAdmissionBinding(t, c, ServiceBindingPair{held.predecessor.Generation, held.pair.ActivationRevision})
			case "crossed_revision":
				writeAdmissionBinding(t, c, ServiceBindingPair{held.pair.Generation, held.predecessor.ActivationRevision})
			case "admission_generation":
				held.admission.Generation = held.predecessor.Generation
			}
			if err != nil {
				t.Fatal("could not set up binding fixture")
			}
			requireAdmissionMismatch(t, c, held, d)
		})
	}
}

func TestServiceAdmissionRun(t *testing.T) {
	for _, name := range []string{"active", "predecessor"} {
		t.Run(name, func(t *testing.T) {
			checkAdmittedServiceRun(t, name == "predecessor")
		})
	}
}

func checkAdmittedServiceRun(t *testing.T, boundToPredecessor bool) {
	t.Helper()
	c, held, _ := admittedServiceFixture(t)
	if boundToPredecessor {
		writeAdmissionBinding(t, c, held.predecessor)
	}
	if err := c.Run(t.Context(), SupervisorPolicy{}); err != ErrServiceOwnershipConflict {
		t.Fatal("unadmitted Run bypassed executable validation")
	}
	requireNoServiceLease(t, c)
	admitted, err := c.RunAdmitted(t.Context(), held.lock, held.admission, held.entry, held.pair, held.predecessor)
	if !admitted || err == nil || held.lock.(*admissionTestLock).calls != 1 {
		t.Fatal("valid lock did not admit before control setup failed")
	}
	var record serviceLeaseRecord
	if readJSON(t.Context(), c.path("service", "lease.json"), &record) != nil ||
		record.Version != 1 || record.PID != os.Getpid() || record.InstallationID != held.admission.InstallationID {
		t.Fatal("published lease does not identify the admitted host")
	}
	hooks, _, _, _, _ := supervisorTestHooks()
	if err := c.SetServiceDesiredState(t.Context(), "running"); err != nil {
		t.Fatal("could not request running for the supervisor")
	}
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("could not read the running descriptor")
	}
	s := newSupervisor(c, SupervisorPolicy{hooks: &hooks, held: held})
	if err := s.load(t.Context(), d); err != nil || s.status.Generation != held.pair.Generation {
		t.Fatal("load lost the admitted generation")
	}
	if err := s.step(t.Context()); err != nil || s.status.Generation != held.pair.Generation {
		t.Fatal("step lost the admitted generation")
	}
	status, err := s.command(t.Context(), "observe")
	if err != nil || !status.Healthy || status.Generation != held.pair.Generation {
		t.Fatal("healthy status did not report the admission's generation")
	}
}

func TestServiceAdmissionLock(t *testing.T) {
	c, held, d := admittedServiceFixture(t)
	refusal := errors.New("lock revalidation refused")
	lock := held.lock.(*admissionTestLock)
	lock.refuse = refusal
	before := checkpointTreeState(t, c)
	admitted, err := c.RunAdmitted(t.Context(), lock, held.admission, held.entry, held.pair, held.predecessor)
	if admitted || err != refusal || lock.calls != 1 {
		t.Fatal("failed lock validation did not refuse admission")
	}
	requireNoServiceLease(t, c)
	checkpointUnchanged(t, c, before)

	lock.calls = 0
	held.pair.ActivationRevision++
	requireAdmissionMismatch(t, c, held, d)

	held.pair.ActivationRevision--
	lock.refuse = nil
	admitted, err = c.RunAdmitted(t.Context(), lock, held.admission, held.entry, held.pair, held.predecessor)
	if !admitted || err == nil || lock.calls != 1 {
		t.Fatal("same cell was not admitted before control setup with a good lock")
	}
	var lease serviceLeaseRecord
	if err := readJSON(t.Context(), c.path("service", "lease.json"), &lease); err != nil ||
		lease.PID != os.Getpid() || lease.InstallationID != d.InstallationID {
		t.Fatal("good lock did not reach lease publication after the refusal")
	}
}

func TestServiceAdmissionBindingCut(t *testing.T) {
	for _, name := range []string{"admit", "run"} {
		t.Run(name, func(t *testing.T) {
			c, held, d := admittedServiceFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			before := checkpointTreeState(t, c)
			held.bindingOpener = func(readCtx context.Context, _ string) (*os.File, error) {
				cancel()
				return nil, &leaseWaitCut{cause: readCtx.Err()}
			}
			if name == "admit" {
				if _, err := held.admit(ctx, d); !serviceContextLeaseCut(ctx, err) {
					t.Fatal("admission lost the binding lease cut")
				}
			} else if err := c.Run(ctx, SupervisorPolicy{held: held}); err != nil {
				t.Fatal("Run failed instead of stopping on the binding lease cut")
			}
			if held.admitted || held.lock.(*admissionTestLock).calls != 0 {
				t.Fatal("binding lease cut reached lock validation or admission")
			}
			requireNoServiceLease(t, c)
			checkpointUnchanged(t, c, before)
		})
	}
}
