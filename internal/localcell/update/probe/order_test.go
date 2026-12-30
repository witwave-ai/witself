package probe

import (
	"encoding/json"
	"math"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const goldenProgramOrder = `{"version":1,"binding":{"Installation":"installation","Operation":"operation","Attempt":"attempt_abcdefghijklmnop","Challenge":"challenge","Generation":9,"Process":{"Role":"server","Image":"image","Instance":"instance"},"Candidate":{"Identity":"candidate","Database":"copy","Role":"proof_reader","DefaultAccount":"account","Marker":"update-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}},"deadline":"2027-01-02T03:04:05.123Z","hold_deadline":"2027-01-02T03:04:35.123Z","connection":{"directory":"/private/candidate","device":17,"inode":19,"socket":".s.PGSQL.5432","password":"Zml4dHVyZS1wdw==","postmaster_pid":23,"postmaster_creation":"boot:29","postmaster_start":31}}`

func fixtureProgramOrder() programOrder {
	delivery := time.Date(2027, 1, 2, 3, 4, 5, 123_000_000, time.UTC)
	return programOrder{
		Version: orderVersion,
		Binding: Binding{Installation: "installation", Operation: "operation", Attempt: "attempt_abcdefghijklmnop", Challenge: "challenge", Generation: 9,
			Process:   Process{Role: ServerRole, Image: "image", Instance: "instance"},
			Candidate: Candidate{Identity: "candidate", Database: "copy", Role: "proof_reader", DefaultAccount: "account", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}},
		Deadline: delivery, Hold: delivery.Add(30 * time.Second),
		Connection: ProgramConnection{Directory: "/private/candidate", Device: 17, Inode: 19, Socket: ".s.PGSQL.5432", Password: []byte("fixture-pw"),
			PostmasterPID: 23, PostmasterCreation: "boot:29", PostmasterStart: 31},
	}
}

func marshalProgramOrder(t *testing.T, order programOrder) string {
	t.Helper()
	raw, err := json.Marshal(order)
	if err != nil {
		t.Fatal("could not encode test order")
	}
	return string(raw)
}

func TestProgramOrderGolden(t *testing.T) {
	t.Setenv(orderEnv, "parent order")
	t.Setenv("PGORDER_FIXTURE", "parent setting")
	order := fixtureProgramOrder()
	zone := time.FixedZone("caller zone", 60*60)
	supplied := []string{"HOME=/test-home", "SAFE=PG", "SPARE=caller-slice-tail"}
	args, environment, err := BuildProgramOrder(Grant{order.Binding, order.Deadline.In(zone)}, order.Hold.In(zone), order.Connection, supplied[:2])
	if err != nil || !reflect.DeepEqual(args, []string{"--localcell-update-probe"}) {
		t.Fatal("writer did not produce the sole restricted word")
	}
	want := []string{supplied[0], supplied[1], "WITSELF_LOCALCELL_UPDATE_ORDER=" + goldenProgramOrder}
	if !reflect.DeepEqual(environment, want) || supplied[2] != "SPARE=caller-slice-tail" {
		t.Fatal("writer did not preserve the canonical environment and caller slice")
	}
	decoded, ok := decodeProgramOrder(goldenProgramOrder)
	if !ok || !reflect.DeepEqual(decoded, order) {
		t.Fatal("reader did not recover the complete golden order")
	}
}

func TestProgramOrderRejectsNonCanonicalText(t *testing.T) {
	for _, row := range []struct{ name, raw string }{
		{"missing", ""},
		{"another_form", `{"version":1,"operation":"elsewhere"}`},
		{"second_text", goldenProgramOrder + ` {}`},
		{"whitespace", goldenProgramOrder + "\n"},
		{"unknown_top", strings.Replace(goldenProgramOrder, `"version":1`, `"version":1,"different":true`, 1)},
		{"duplicate_top", strings.Replace(goldenProgramOrder, `"version":1`, `"version":1,"version":1`, 1)},
		{"unknown_binding", strings.Replace(goldenProgramOrder, `"Generation":9`, `"Generation":9,"Intent":"elsewhere"`, 1)},
		{"duplicate_binding", strings.Replace(goldenProgramOrder, `"Generation":9`, `"Generation":8,"Generation":9`, 1)},
		{"unknown_connection", strings.Replace(goldenProgramOrder, `"inode":19`, `"inode":19,"extra":0`, 1)},
		{"duplicate_connection", strings.Replace(goldenProgramOrder, `"inode":19`, `"inode":19,"inode":19`, 1)},
		{"case_alias", strings.Replace(goldenProgramOrder, `"Challenge":`, `"challenge":`, 1)},
		{"escaped_alias", strings.Replace(goldenProgramOrder, `"operation"`, `"operatio\u006e"`, 1)},
		{"offset_alias", strings.Replace(goldenProgramOrder, `05.123Z`, `05.123+00:00`, 1)},
		{"delivery_non_utc", strings.Replace(goldenProgramOrder, `T03:04:05.123Z`, `T04:04:05.123+01:00`, 1)},
		{"hold_non_utc", strings.Replace(goldenProgramOrder, `T03:04:35.123Z`, `T04:04:35.123+01:00`, 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, ok := decodeProgramOrder(row.raw); ok {
				t.Fatal("reader admitted a noncanonical program order")
			}
		})
	}
}

func TestProgramOrderRejectsEachInvalidMember(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*programOrder)
	}{
		{"version", func(o *programOrder) { o.Version++ }},
		{"installation", func(o *programOrder) { o.Binding.Installation = "" }},
		{"operation", func(o *programOrder) { o.Binding.Operation += "." }},
		{"operation_too_long", func(o *programOrder) { o.Binding.Operation = strings.Repeat("a", 129) }},
		{"attempt", func(o *programOrder) { o.Binding.Attempt = "attempt_abcdefghijklmno0" }},
		{"challenge", func(o *programOrder) { o.Binding.Challenge += "\n" }},
		{"generation", func(o *programOrder) { o.Binding.Generation = 1 }},
		{"generation_too_high", func(o *programOrder) { o.Binding.Generation = uint64(math.MaxInt) + 1 }},
		{"program_role", func(o *programOrder) { o.Binding.Process.Role = "foreign" }},
		{"program_image", func(o *programOrder) { o.Binding.Process.Image = "" }},
		{"program_instance", func(o *programOrder) { o.Binding.Process.Instance = "" }},
		{"candidate", func(o *programOrder) { o.Binding.Candidate.Identity = "" }},
		{"database", func(o *programOrder) { o.Binding.Candidate.Database = strings.Repeat("d", 64) }},
		{"login", func(o *programOrder) { o.Binding.Candidate.Role += "\x00" }},
		{"account", func(o *programOrder) { o.Binding.Candidate.DefaultAccount = "" }},
		{"marker", func(o *programOrder) { o.Binding.Candidate.Marker += "A" }},
		{"delivery", func(o *programOrder) { o.Deadline = time.Time{} }},
		{"hold", func(o *programOrder) { o.Hold = o.Deadline }},
		{"directory_relative", func(o *programOrder) { o.Connection.Directory = "candidate" }},
		{"directory_unclean", func(o *programOrder) { o.Connection.Directory += "/../candidate" }},
		{"directory_root", func(o *programOrder) { o.Connection.Directory = "/" }},
		{"directory_too_long", func(o *programOrder) { o.Connection.Directory = "/" + strings.Repeat("d", 4095) }},
		{"device", func(o *programOrder) { o.Connection.Device = 0 }},
		{"inode", func(o *programOrder) { o.Connection.Inode = 0 }},
		{"socket_prefix", func(o *programOrder) { o.Connection.Socket = "5432" }},
		{"socket_zero", func(o *programOrder) { o.Connection.Socket = ".s.PGSQL.0" }},
		{"socket_port", func(o *programOrder) { o.Connection.Socket = ".s.PGSQL.65536" }},
		{"socket_numeral", func(o *programOrder) { o.Connection.Socket = ".s.PGSQL.05432" }},
		{"password_empty", func(o *programOrder) { o.Connection.Password = nil }},
		{"password_too_long", func(o *programOrder) { o.Connection.Password = []byte(strings.Repeat("x", 1025)) }},
		{"password_nul", func(o *programOrder) { o.Connection.Password = []byte{'p', 0} }},
		{"pid_zero", func(o *programOrder) { o.Connection.PostmasterPID = 0 }},
		{"pid_negative", func(o *programOrder) { o.Connection.PostmasterPID = -1 }},
		{"creation", func(o *programOrder) { o.Connection.PostmasterCreation = "" }},
		{"start", func(o *programOrder) { o.Connection.PostmasterStart = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			order := fixtureProgramOrder()
			row.change(&order)
			if _, ok := decodeProgramOrder(marshalProgramOrder(t, order)); ok {
				t.Fatal("reader admitted an invalid order member")
			}
			if row.name == "version" {
				return // The writer chooses the form version.
			}
			args, environment, err := BuildProgramOrder(Grant{order.Binding, order.Deadline}, order.Hold, order.Connection, nil)
			if err != errProgramOrder || args != nil || environment != nil {
				t.Fatal("writer emitted a partial or invalid order")
			}
		})
	}
}

func TestProgramOrderAcceptsIdentityLimits(t *testing.T) {
	for _, row := range []struct {
		name       string
		operation  string
		generation uint64
		pid        int
	}{
		{"at_min", "a", 2, 1},
		{"at_max", strings.Repeat("a", 128), uint64(math.MaxInt), math.MaxInt32},
	} {
		t.Run(row.name, func(t *testing.T) {
			order := fixtureProgramOrder()
			order.Binding.Operation, order.Binding.Generation, order.Connection.PostmasterPID = row.operation, row.generation, row.pid
			if _, ok := decodeProgramOrder(marshalProgramOrder(t, order)); !ok {
				t.Fatal("reader refused identity at its permitted limit")
			}
			if _, _, err := BuildProgramOrder(Grant{order.Binding, order.Deadline}, order.Hold, order.Connection, nil); err != nil {
				t.Fatal("writer refused identity at its permitted limit")
			}
		})
	}
}

func TestProgramOrderSizeLimit(t *testing.T) {
	order := fixtureProgramOrder()
	order.Connection.Directory = "/" + strings.Repeat("&", 1200)
	order.Connection.Directory += strings.Repeat("a", maxOrderSize-len(marshalProgramOrder(t, order)))
	for _, row := range []struct {
		name, extra string
		admitted    bool
	}{
		{"at_limit", "", true},
		{"one_over", "a", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			bound := order
			bound.Connection.Directory += row.extra
			_, decoded := decodeProgramOrder(marshalProgramOrder(t, bound))
			if decoded != row.admitted {
				t.Fatal("reader did not enforce the exact size limit")
			}
			_, _, err := BuildProgramOrder(Grant{bound.Binding, bound.Deadline}, bound.Hold, bound.Connection, nil)
			if (err == nil) != row.admitted {
				t.Fatal("writer did not enforce the exact size limit")
			}
		})
	}
}

func TestProgramOrderRejectsPIDOutsideLinuxRange(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("int cannot represent an out-of-range Linux PID")
	}
	order := fixtureProgramOrder()
	pid := int64(1) << 31
	order.Connection.PostmasterPID = int(pid)
	if _, ok := decodeProgramOrder(marshalProgramOrder(t, order)); ok {
		t.Fatal("reader admitted a PID outside the Linux range")
	}
	if _, _, err := BuildProgramOrder(Grant{order.Binding, order.Deadline}, order.Hold, order.Connection, nil); err != errProgramOrder {
		t.Fatal("writer admitted a PID outside the Linux range")
	}
}

func TestProgramOrderWriterRejectsInvalidUTF8(t *testing.T) {
	order := fixtureProgramOrder()
	order.Connection.Directory += "\xff"
	if _, _, err := BuildProgramOrder(Grant{order.Binding, order.Deadline}, order.Hold, order.Connection, nil); err != errProgramOrder {
		t.Fatal("writer substituted invalid UTF-8 in the socket directory")
	}
}

func TestProgramOrderUnsupportedPlatform(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("requires a non-Linux binary")
	}
	t.Setenv(orderEnv, goldenProgramOrder)
	reader := ProgramOrderReader([]string{orderArg})
	if reader == nil || reader() != nil {
		t.Fatal("valid restricted order did not refuse on this platform")
	}
}

func TestProgramOrderRejectsCallerEnvironment(t *testing.T) {
	order := fixtureProgramOrder()
	for _, row := range []struct{ name, entry string }{
		{"order_collision", orderEnv + "=already-present"},
		{"pg_name", "PG=fixture"},
		{"pg_prefix", "PGUNKNOWN="},
		{"missing_equals", "MALFORMED"},
		{"missing_name", "=fixture"},
		{"nul", "INVALID=a\x00b"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args, environment, err := BuildProgramOrder(Grant{order.Binding, order.Deadline}, order.Hold, order.Connection, []string{"FIRST=keep", row.entry})
			if err != errProgramOrder || args != nil || environment != nil {
				t.Fatal("writer admitted or disclosed a forbidden caller environment entry")
			}
		})
	}
}
