package update

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

func TestOwnerCanonicalEvidence(t *testing.T) {
	owner := StableOwner{InstallationID: "lc-1", UID: "42", Root: "/é", Host: "witself-cell-lc-1.service",
		CreatedAt: "2026-12-30T08:00:00Z", LayoutVersion: 2, PrincipalLayoutVersion: 1,
		PrincipalRoles: []string{"ab", "c"}, Database: "witself", Role: "localcell"}
	original := owner.Evidence()
	const domain = "witself-localcell-update-owner-v1-"
	t.Run("canonical_bytes", func(t *testing.T) {
		for _, row := range []struct{ member, preimage, digest string }{
			{"identity", domain + "identity\x004:lc-12:42", original.Identity},
			{"directory", domain + "directory\x003:/é", original.Directory},
			{"host", domain + "host\x002:4225:witself-cell-lc-1.service", original.Host},
			{"configuration", domain + "configuration\x0020:2026-12-30T08:00:00Z1:21:17:witself9:localcell1:22:ab1:c", original.Configuration},
		} {
			t.Run(row.member, func(t *testing.T) {
				if row.digest != fmt.Sprintf("%x", sha256.Sum256([]byte(row.preimage))) {
					t.Fatal("member is not the SHA-256 of its canonical preimage")
				}
			})
		}
	})
	for _, row := range []struct {
		name   string
		change func(*StableOwner)
		member string
	}{
		// Marker and manifest agreement: ../lockfile/installation_record.go:30,
		// ../trust/installation_create_unix.go:62, ../lifecycle.go:170.
		{"installation_id", func(o *StableOwner) { o.InstallationID = "lc-2" }, "identity"},
		{"uid", func(o *StableOwner) { o.UID = "43" }, "identity,host"},
		// Physical root: ../trust/installation_create_unix.go:62, ../files.go:63.
		{"root", func(o *StableOwner) { o.Root = "/elsewhere" }, "directory"},
		// User-service identity: ../service_descriptor.go:53,211, ../service_systemd.go:41.
		{"host", func(o *StableOwner) { o.Host = "witself-cell-other.service" }, "host"},
		// Creation and configuration: ../types.go:83, ../lifecycle.go:170,175.
		{"created_at", func(o *StableOwner) { o.CreatedAt = "2027-01-01T00:00:00Z" }, "configuration"},
		{"layout_version", func(o *StableOwner) { o.LayoutVersion++ }, "configuration"},
		{"principal_layout_version", func(o *StableOwner) { o.PrincipalLayoutVersion++ }, "configuration"},
		{"principal_roles_order", func(o *StableOwner) { o.PrincipalRoles = []string{"c", "ab"} }, "configuration"},
		{"principal_roles_boundary", func(o *StableOwner) { o.PrincipalRoles = []string{"a", "bc"} }, "configuration"},
		{"database", func(o *StableOwner) { o.Database = "other" }, "configuration"},
		{"role", func(o *StableOwner) { o.Role = "other" }, "configuration"},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := owner
			row.change(&changed)
			got := changed.Evidence()
			if (got.Identity != original.Identity) != (row.member == "identity" || row.member == "identity,host") ||
				(got.Directory != original.Directory) != (row.member == "directory") ||
				(got.Host != original.Host) != (row.member == "host" || row.member == "identity,host") ||
				(got.Configuration != original.Configuration) != (row.member == "configuration") {
				t.Errorf("owner change did not alter exactly %s", row.member)
			}
		})
	}
}

func TestOwnerLinuxIdentityEncodings(t *testing.T) {
	// Kernel boot identity and process start ticks: ../service_boot_linux.go:11,
	// ../process_linux.go:15,33. The lease format remains colon-delimited.
	const uuid = "1a2b3c4d-5e6f-7890-1234-abcdef000000"
	const leaseBoot = "linux:" + uuid
	const leaseStart = leaseBoot + ":1234"
	const updateBoot = "linux-" + uuid
	const updateStart = updateBoot + "-1234"
	want := PreparationWitness{BootID: updateBoot, PID: 101, StartIdentity: updateStart}
	t.Run("lease_conversion", func(t *testing.T) {
		if got, ok := PreparationWitnessFromLinuxLease(leaseBoot, leaseStart, want.PID); !ok || got != want || !got.Valid() {
			t.Errorf("lease conversion = %#v, valid = %v", got, ok)
		}
	})
	for _, row := range []struct {
		name  string
		boot  string
		pid   int
		start string
	}{
		{"lease_boot", leaseBoot, 101, updateStart},
		{"lease_process", updateBoot, 101, leaseStart},
		{"malformed_boot", "linux-1a2b3c4dX5e6f-7890-1234-abcdef000000", 101, "linux-1a2b3c4dX5e6f-7890-1234-abcdef000000-1234"},
		{"wrong_boot", updateBoot, 101, "linux-9a2b3c4d-5e6f-7890-1234-abcdef000000-1234"},
		{"pid", updateBoot, 0, updateStart},
		{"zero_ticks", updateBoot, 101, updateBoot + "-0"},
		{"leading_zero", updateBoot, 101, updateBoot + "-01234"},
		{"tick_overflow", updateBoot, 101, updateBoot + "-18446744073709551616"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if (PreparationWitness{BootID: row.boot, PID: row.pid, StartIdentity: row.start}).Valid() {
				t.Error("invalid update identity accepted")
			}
		})
	}
	t.Run("update_as_lease", func(t *testing.T) {
		for _, pair := range [][2]string{{updateBoot, updateStart}, {leaseBoot, updateStart}, {updateBoot, leaseStart}} {
			if _, ok := PreparationWitnessFromLinuxLease(pair[0], pair[1], want.PID); ok {
				t.Error("update identity accepted in the lease encoding")
			}
		}
	})
}
