package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestFreezeLimits pins the installed readers' acceptance and refusal at durable record and protocol boundaries.
// These results must survive updates and recovery while an earlier release is still reading the installation.
func TestFreezeLimits(t *testing.T) {
	t.Run("09", freezeMaintenanceFenceLimits)
	t.Run("10", freezeJournalLimits)
	t.Run("11", freezeManifestLimits)
	t.Run("12", freezePostmasterLimits)
	t.Run("13", freezeCredentialLimits)
	t.Run("16", freezeSupervisorLimits)
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		t.Run("17", freezeSocketLimits)
	} else {
		t.Log("NOT RUN TestFreezeLimits/17: Windows control uses a named pipe. Filesystem socket paths apply on Linux and macOS.")
	}
	t.Run("18", freezeControlLimits)
}

func freezeWrite(t *testing.T, path, wire string) {
	t.Helper()
	if err := testWriteFile(path, []byte(wire), 0o600); err != nil {
		t.Fatal(err)
	}
}

func freezeError(t *testing.T, err error, want string) {
	t.Helper()
	var got string
	if err != nil {
		got = err.Error()
	}
	if got != want {
		t.Fatalf("reader error = %q, want %q", got, want)
	}
}

func freezeMaintenanceFenceLimits(t *testing.T) {
	const valid = `{"generation":1,"operation_id":"update-fixture","since":"2026-01-02T03:04:05Z"}`
	for _, tc := range []struct {
		name, wire string
		refused    bool
	}{
		{"4096", valid + strings.Repeat(" ", 4096-len(valid)), false},
		{"4097", valid + strings.Repeat(" ", 4097-len(valid)), true},
		{"fourth_member", strings.TrimSuffix(valid, "}") + `,"extra":false}`, true},
		{"null_value", strings.Replace(valid, `"generation":1`, `"generation":null`, 1), true},
		{"null_record", "null", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := unitCell(t)
			freezeWrite(t, c.path("journal", "maintenance.json"), tc.wire)
			fence, err := c.readMaintenanceFence(t.Context())
			if tc.refused {
				if fence != nil || !errors.Is(err, errMaintenanceFenceActive) {
					t.Fatalf("invalid fence = %v, error = %v, want maintenance refusal", fence, err)
				}
			} else if err != nil || fence == nil || fence.Generation != 1 || fence.OperationID != "update-fixture" ||
				!fence.Since.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
				t.Fatalf("valid fence = %v, error = %v", fence, err)
			}
		})
	}
}

func freezeJournalLimits(t *testing.T) {
	const opener = `{"operation":"update","step":"operation","state":"started","at":"2026-01-02T03:04:05Z","update_id":"update-fixture"}` + "\n"
	const prepared = `{"operation":"update","step":"prepared","state":"done","at":"2026-01-02T03:04:05Z"}`
	const atLimit = 65536
	full := prepared + strings.Repeat(" ", atLimit-1-len(prepared)) + "\n"
	for _, tc := range []struct {
		name, line, wantError string
		durable               int
		torn                  bool
	}{
		{"65536", full, "", len(opener) + atLimit, false},
		{"65537", " " + full, "cannot read local cell journal; manual recovery required", len(opener), false},
		{"unknown_stage", strings.Replace(prepared, "prepared", "future_stage", 1) + "\n", "invalid local cell journal; manual recovery required", len(opener), false},
		{"cut_last_line", strings.TrimSuffix(prepared, "}"), "", len(opener), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := unitCell(t)
			freezeWrite(t, c.path("journal", "operations.jsonl"), opener+tc.line)
			for _, reader := range []struct {
				name string
				read func() (journalProgress, error)
			}{
				{"installed", func() (journalProgress, error) { return c.readJournal(t.Context()) }},
				{"update", c.readUpdateJournal},
			} {
				t.Run(reader.name, func(t *testing.T) {
					progress, err := reader.read()
					freezeError(t, err, tc.wantError)
					step := "operation"
					if tc.durable > len(opener) {
						step = "prepared"
					}
					if progress.durableBytes != int64(tc.durable) || progress.tornTail != tc.torn ||
						progress.pending == nil || progress.pending.Operation != "update" || progress.pending.Step != step {
						t.Fatalf("journal = %+v (pending %+v), want durable bytes %d, torn %v and pending update/%s",
							progress, progress.pending, tc.durable, tc.torn, step)
					}
				})
			}
		})
	}
}

func freezeManifestLimits(t *testing.T) {
	t.Run("bytes_and_members", func(t *testing.T) {
		c, m := unitCell(t)
		wire, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		atLimit := strings.Repeat(" ", (1<<20)-len(wire)) + string(wire)
		for _, tc := range []struct{ name, wire, wantError string }{
			{"1048576", atLimit, ""},
			{"1048577_object_cut", " " + atLimit, "invalid local cell record"},
			{"1048577_whitespace_past_limit", atLimit + " ", ""},
			{"1048577_content_past_limit", atLimit + "x", ""},
			{"1048576_trailing_content_visible", atLimit[1:] + "x", "invalid trailing local cell record"},
			{"unknown_member", strings.TrimSuffix(string(wire), "}") + `,"extra":false}`, "invalid local cell record"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				freezeWrite(t, c.path("manifest.json"), tc.wire)
				got, err := readManifest(t.Context(), c.cfg.Root)
				freezeError(t, err, tc.wantError)
				if tc.wantError == "" && (got == nil || got.InstallationID != m.InstallationID || got.Ports != m.Ports) {
					t.Fatalf("manifest did not preserve identity and ports: %v", got)
				}
			})
		}
	})
	t.Run("ports", func(t *testing.T) {
		c, m := unitCell(t)
		for _, tc := range []struct {
			name      string
			port      int
			wantError string
		}{
			{"0", 0, "invalid local cell manifest ports"},
			{"1", 1, ""},
			{"65535", 65535, ""},
			{"65536", 65536, "invalid local cell manifest ports"},
			{"duplicate", m.Ports.ServerAPI, "invalid local cell manifest ports"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fixture := *m
				fixture.Ports.Postgres = tc.port
				if err := writeAtomic(c.path("manifest.json"), &fixture, nil); err != nil {
					t.Fatal(err)
				}
				got, err := readManifest(t.Context(), c.cfg.Root)
				freezeError(t, err, tc.wantError)
				if tc.wantError == "" && (got == nil || got.Ports.Postgres != tc.port) {
					t.Fatalf("manifest did not preserve port %d", tc.port)
				}
			})
		}
	})
}

func freezePostmasterLimits(t *testing.T) {
	c, _ := unitCell(t)
	if err := testMkdir(c.path("pg"), 0o700); err != nil {
		t.Fatal(err)
	}
	const pid = 1234
	head := fmt.Sprintf("%d\n%s\n1767323045\n", pid, c.path("pg"))
	for _, tc := range []struct {
		size, wantPID int
		wantError     string
	}{
		{8192, pid, ""},
		{8193, 0, "invalid PostgreSQL process record"},
	} {
		t.Run(fmt.Sprint(tc.size), func(t *testing.T) {
			freezeWrite(t, c.path("pg", "postmaster.pid"), head+strings.Repeat(" ", tc.size-len(head)-1)+"\n")
			got, absent, err := c.observePostmaster(t.Context())
			freezeError(t, err, tc.wantError)
			if absent || got != tc.wantPID {
				t.Fatalf("postmaster PID = %d, absent = %v, want %d and present", got, absent, tc.wantPID)
			}
		})
	}
}

func freezeCredentialLimits(t *testing.T) {
	t.Run("principal_sizes", func(t *testing.T) {
		for _, purpose := range principalCredentialPurposes {
			role, err := credentialRole(purpose)
			if err != nil {
				t.Fatal("cannot select a principal credential fixture")
			}
			t.Run(role, func(t *testing.T) {
				c, m, credentials := selectedCredentialFixture(t)
				path, err := c.credentialPath(purpose)
				if err != nil {
					t.Fatal("cannot locate the principal credential fixture")
				}
				value := credentials[purpose]
				if len(value) != 43 {
					t.Fatal("fixture must have a 43-byte value before its line ending")
				}
				for _, row := range []struct {
					name   string
					ending string
					want   error
				}{
					{name: "43_bytes", want: ErrLocalPrincipalCredentialsRefused},
					{name: "44_bytes", ending: "\n"},
					{name: "45_bytes", ending: "\r\n", want: ErrLocalPrincipalCredentialsRefused},
				} {
					t.Run(row.name, func(t *testing.T) {
						if err := writeAtomicBytes(path, []byte(value+row.ending), nil); err != nil {
							t.Fatal("cannot publish a synthetic principal credential")
						}
						got, err := c.credentialPassword(t.Context(), m, purpose)
						want := value
						if row.want != nil {
							want = ""
						}
						if err != row.want || got != want {
							t.Errorf("principal credential read returned %v, want %v and the expected value or empty refusal", err, row.want)
						}
						if err := c.validatePrincipalPasswords(t.Context(), m); err != row.want {
							t.Errorf("credential set read returned %v, want %v", err, row.want)
						}
					})
				}
			})
		}
	})
	t.Run("bootstrap_sizes", func(t *testing.T) {
		c, m, credentials := selectedCredentialFixture(t)
		path, err := c.credentialPath(credentialBootstrap)
		if err != nil {
			t.Fatal("cannot locate the bootstrap credential fixture")
		}
		value := credentials[credentialBootstrap]
		if len(value) != 43 {
			t.Fatal("fixture must have a 43-byte value before its line ending")
		}
		for _, row := range []struct {
			name string
			body string
			want string
		}{
			{name: "43_bytes", body: value},
			{name: "44_bytes", body: value + "\n"},
			{name: "45_bytes", body: value + "\r\n"},
			{name: "23_trimmed_bytes", body: " " + strings.Repeat("x", 23) + "\n", want: "local cell password file is invalid"},
			{name: "24_trimmed_bytes", body: " " + strings.Repeat("x", 24) + "\n"},
			{name: "128_bytes", body: strings.Repeat("x", 127) + "\n"},
			{name: "129_bytes", body: strings.Repeat("x", 127) + "\r\n", want: "local cell password file is unavailable or not private"},
		} {
			t.Run(row.name, func(t *testing.T) {
				if err := writeAtomicBytes(path, []byte(row.body), nil); err != nil {
					t.Fatal("cannot publish a synthetic bootstrap credential")
				}
				got, err := c.credentialPassword(t.Context(), m, credentialBootstrap)
				if row.want != "" {
					if got != "" || err == nil || err.Error() != row.want {
						t.Fatalf("bootstrap credential refusal = %v, want %q and no value", err, row.want)
					}
					return
				}
				if err != nil || got != strings.TrimSpace(row.body) {
					t.Fatalf("bootstrap credential read returned %v, want the trimmed value", err)
				}
			})
		}
	})
	t.Run("seventh_name", func(t *testing.T) {
		c, m, credentials := selectedCredentialFixture(t)
		entries, err := os.ReadDir(c.path("run", "credentials"))
		if err != nil || len(entries) != 6 {
			t.Fatal("fixture must have exactly six principal credential names")
		}
		if err := c.validatePrincipalPasswords(t.Context(), m); err != nil {
			t.Fatalf("six principal credentials returned %v, want success", err)
		}
		if err := writeAtomicBytes(c.path("run", "credentials", "unexpected"), []byte(credentials[credentialBootstrap]+"\n"), nil); err != nil {
			t.Fatal("cannot publish the seventh synthetic credential fixture")
		}
		if err := c.validatePrincipalPasswords(t.Context(), m); err != ErrLocalPrincipalCredentialsRefused {
			t.Errorf("seventh credential returned %v, want %v", err, ErrLocalPrincipalCredentialsRefused)
		}
		got, err := c.credentialPassword(t.Context(), m, credentialServer)
		if err != nil || got != credentials[credentialServer] {
			t.Fatalf("single selected credential returned %v, want the expected value", err)
		}
	})
}

func freezeSupervisorLimits(t *testing.T) {
	for _, row := range []struct {
		name     string
		version  int
		failures int
		refused  bool
		faulted  bool
	}{
		{name: "version_0", version: 0},
		{name: "version_1", version: 1},
		{name: "version_2", version: 2, refused: true},
		{name: "four_failures", version: 1, failures: 4},
		{name: "five_failures", version: 1, failures: 5, faulted: true},
		{name: "six_failures", version: 1, failures: 6, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, d := descriptorTestCell(t)
			record := repairFaultFailures(row.failures, d.RepairRevision)
			record.Version = row.version
			if err := writeAtomic(c.path("service", "supervisor.json"), record, nil); err != nil {
				t.Fatal("cannot publish the supervisor fixture")
			}
			s := newSupervisor(c, SupervisorPolicy{})
			loadErr := s.load(t.Context(), d)
			faulted, faultErr := c.ServiceFaulted()
			if row.refused {
				const want = "localcell: invalid_supervisor_record"
				var located *serviceFailure
				if loadErr == nil || loadErr.Error() != want || !errors.As(loadErr, &located) || located.site != "supervisor_load" {
					t.Errorf("host load returned %v, want %q at supervisor_load", loadErr, want)
				}
				if faulted || faultErr == nil || faultErr.Error() != want {
					t.Errorf("fault observation returned %t, %v, want false and %q", faulted, faultErr, want)
				}
				return
			}
			if loadErr != nil || s.record.Version != 1 || len(s.record.Failures) != row.failures || s.startupFaulted != row.faulted {
				t.Errorf("host load returned %v, want version 1 with %d failures and faulted = %t", loadErr, row.failures, row.faulted)
			}
			if faultErr != nil || faulted != row.faulted {
				t.Errorf("fault observation returned %t, %v, want %t and success", faulted, faultErr, row.faulted)
			}
		})
	}
}

func freezeSocketLimits(t *testing.T) {
	sizes, maxPath := []int{107, 108}, 107
	if runtime.GOOS == "darwin" {
		sizes, maxPath = []int{103, 104, 107, 108}, 103
	}
	dir, err := os.MkdirTemp("", "frz-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, size := range sizes {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			overhead := len(filepath.Join(dir, "x", "service", "control.sock")) - 1
			if overhead >= size {
				t.Skip("temporary directory path leaves no room for the filesystem socket boundary")
			}
			c := &Cell{cfg: Config{Root: filepath.Join(dir, strings.Repeat("x", size-overhead))}}
			if err := os.MkdirAll(c.path("service"), 0o700); err != nil {
				t.Fatal(err)
			}
			listener, err := c.listenRunServiceControl(t.Context(), ServiceDescriptor{})
			if listener != nil {
				t.Cleanup(func() { _ = listener.Close() })
			}
			if size > maxPath {
				freezeError(t, err, "localcell: service_control_unavailable")
				if listener != nil {
					t.Fatal("over-limit socket returned a listener")
				}
				return
			}
			freezeError(t, err, "")
			if listener == nil {
				t.Fatal("at-limit socket returned no listener")
			}
			if err := c.validateServiceControlEndpoint(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func freezeServeControl(t *testing.T, handler http.HandlerFunc) *Cell {
	t.Helper()
	c, m := unitCell(t)
	if runtime.GOOS != "windows" {
		root, err := os.MkdirTemp("", "frz-control-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		c, err = New(Config{Root: root, Timeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if err = c.layout(); err != nil {
			t.Fatal(err)
		}
		if err = writeAtomic(c.path("manifest.json"), m, nil); err != nil {
			t.Fatal(err)
		}
	}
	d := prepareSupervisorTest(t, c)
	lease, err := c.acquireServiceLease(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	listener, err := c.listenRunServiceControl(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.removeServiceControlEndpoint(context.WithoutCancel(t.Context())) })
	server := &http.Server{Handler: handler, ReadHeaderTimeout: c.cfg.Timeout, WriteTimeout: c.cfg.Timeout}
	t.Cleanup(startServiceControlServer(server, listener, make(chan struct{}), c.cfg.Timeout))
	return c
}

type freezeRoundTripper func(*http.Request) (*http.Response, error)

func (f freezeRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func freezeControlLimits(t *testing.T) {
	t.Run("control", func(t *testing.T) {
		const status = `{"desired_state":"running","state":"running","healthy":true}`
		wire := strings.Repeat(" ", 4096-len(status)) + status
		var reply atomic.Pointer[string]
		c := freezeServeControl(t, func(w http.ResponseWriter, _ *http.Request) {
			freezeWriteAnswer(w, *reply.Load())
		})
		for _, tc := range []struct {
			name, wire string
			want       error
		}{
			{"4096", wire, nil},
			{"4097_object_cut", " " + wire, ErrServiceControlRefused},
			{"4097_whitespace_past_limit", wire + " ", nil},
			{"4097_content_past_limit", wire + "x", nil},
			{"4096_trailing_content_visible", wire[1:] + "x", ErrServiceControlRefused},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reply.Store(&tc.wire)
				got, err := c.Control(t.Context(), "status")
				if !errors.Is(err, tc.want) {
					t.Fatalf("Control error = %v, want %v", err, tc.want)
				}
				if tc.want == nil && (!got.Healthy || got.State != "running" || got.DesiredState != "running") {
					t.Fatalf("control lost the returned status: %+v", got)
				}
			})
		}
	})
	t.Run("host_exit", freezeHostExitLimits)
	t.Run("health", func(t *testing.T) {
		const answer = `{"principal":{"kind":"operator","account_id":"acc_fixture","operator_id":"opr_fixture"}}`
		wire := strings.Repeat(" ", 8192-len(answer)) + answer
		cred := serviceHealthCredential{Bearer: "fixture-only", AccountID: "acc_fixture", OperatorID: "opr_fixture"}
		for _, tc := range []struct {
			name, wire string
			want       error
		}{
			{"8192", wire, nil},
			{"8193_object_cut", " " + wire, errServiceHealth},
			{"8193_whitespace_past_limit", wire + " ", nil},
			{"8193_content_past_limit", wire + "x", nil},
			{"8192_trailing_content_visible", wire[1:] + "x", errServiceHealth},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := &http.Client{Transport: freezeRoundTripper(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path != "/v1/auth/whoami" || r.URL.Query().Get("challenge") == "" {
						t.Error("health reader did not make the authenticated probe")
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.wire))}, nil
				})}
				if err := serviceAuthenticatedProbe(t.Context(), client, "http://fixture.invalid", cred); !errors.Is(err, tc.want) {
					t.Fatalf("health probe error = %v, want %v", err, tc.want)
				}
			})
		}
	})
}

func freezeHostExitLimits(t *testing.T) {
	type exitAnswer struct {
		name          string
		extra         string
		shiftTerminal bool
		refused       bool
	}
	var answer atomic.Pointer[exitAnswer]
	c := freezeServeControl(t, func(w http.ResponseWriter, r *http.Request) {
		reply := answer.Load()
		var request serviceHostExitEnvelope
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error("could not read fixture exit request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ack := fmt.Sprintf(`{"disposition":"accepted","challenge":%q}`+"\n", request.Challenge)
		terminal := fmt.Sprintf(`{"disposition":"drained","challenge":%q}`+"\n", request.Challenge)
		pad := 4096 - len(ack) - len(terminal)
		if reply.shiftTerminal {
			pad++
		}
		freezeWriteAnswer(w, ack+strings.Repeat(" ", pad)+terminal+reply.extra)
	})
	for _, tc := range []exitAnswer{
		{"4096", "", false, false},
		{"4097_object_cut", "", true, true},
		{"4097_whitespace_past_limit", " ", false, true},
		{"4097_content_past_limit", "x", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			envelope, _, err := c.newHostExitEnvelope(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			answer.Store(&tc)
			session, err := c.startHostExitRequest(t.Context(), envelope)
			if err != nil {
				t.Fatal(err)
			}
			defer session.cancel()
			session.finish()
			if tc.refused {
				var refusal *serviceControlRefusal
				if !errors.Is(session.err, ErrServiceControlRefused) || !errors.As(session.err, &refusal) || refusal.step != "host_exit:envelope" {
					t.Fatalf("exit completion error = %v, want envelope refusal", session.err)
				}
			} else if session.err != nil || session.disposition != "drained" {
				t.Fatalf("exit completion = %q, error = %v, want drained", session.disposition, session.err)
			}
		})
	}
	t.Run("individual_line", func(t *testing.T) {
		const ack = `{"disposition":"accepted","challenge":"fixture"}` + "\n"
		for _, size := range []int{4096, 4097} {
			t.Run(fmt.Sprint(size), func(t *testing.T) {
				line := strings.Repeat(" ", size-len(ack)) + ack
				got, err := readServiceHostExitLine(strings.NewReader(line))
				if size == 4097 {
					var refusal *serviceControlRefusal
					if !errors.Is(err, ErrServiceControlRefused) || !errors.As(err, &refusal) || refusal.step != "host_exit:envelope" {
						t.Fatalf("exit line error = %v, want envelope refusal", err)
					}
				} else if err != nil || got.Disposition != "accepted" || got.Challenge != "fixture" {
					t.Fatalf("exit line = %+v, error = %v, want accepted", got, err)
				}
			})
		}
	})
}

func freezeWriteAnswer(w http.ResponseWriter, wire string) {
	w.Header().Set("Content-Length", strconv.Itoa(len(wire)))
	_, _ = io.WriteString(w, wire)
}
