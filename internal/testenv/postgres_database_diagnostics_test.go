package testenv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	diagnosticDatabaseBase     = "host=127.0.0.1 user=fixture dbname=diagnostic_fixture sslmode=disable"
	diagnosticPackageIdentity  = "testenv/diagnostic_fixture"
	requiredDiagnosticPrefix   = "package database unavailable (WITSELF_TEST_REQUIRE_PACKAGE_DATABASE=1)"
	optionalDatabaseDiagnostic = "NOT RUN package_database_unavailable\n"
)

func TestPackageDatabaseFailureStep(t *testing.T) {
	catalogError := errors.New("catalog fixture failure")
	for _, test := range []struct {
		name       string
		step       string
		baseInputs []string
		identity   string
		catalog    fakePostgresDatabaseCatalog
		openError  error
		operations []string
	}{
		{name: "identity", step: "identity", baseInputs: []string{diagnosticDatabaseBase}},
		{
			name: "parse", step: "parse", identity: diagnosticPackageIdentity,
			baseInputs: []string{"malformed-fixture", "user=fixture dbname='' sslmode=disable"},
		},
		{name: "rewrite", step: "rewrite", operations: []string{"rewrite"}},
		{name: "open", step: "open", openError: catalogError, operations: []string{"open"}},
		{
			name: "exists", step: "exists",
			catalog: fakePostgresDatabaseCatalog{existsError: catalogError}, operations: []string{"open", "exists", "close"},
		},
		{
			name: "create", step: "create",
			catalog:    fakePostgresDatabaseCatalog{exists: []bool{false}, createError: catalogError},
			operations: []string{"open", "exists", "create", "close"},
		},
		{
			name: "recheck_error", step: "recheck",
			catalog: fakePostgresDatabaseCatalog{
				exists: []bool{false}, createError: &pgconn.PgError{Code: "42P04"}, recheckError: catalogError,
			},
			operations: []string{"open", "exists", "create", "exists", "close"},
		},
		{
			name: "recheck_absent", step: "recheck",
			catalog:    fakePostgresDatabaseCatalog{exists: []bool{false, false}, createError: &pgconn.PgError{Code: "23505"}},
			operations: []string{"open", "exists", "create", "exists", "close"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			baseInputs, identity := test.baseInputs, test.identity
			if baseInputs == nil {
				baseInputs, identity = []string{diagnosticDatabaseBase}, diagnosticPackageIdentity
			}
			for _, base := range baseInputs {
				catalog := test.catalog
				open := func(_ context.Context, gotBase string) (postgresDatabaseCatalog, error) {
					catalog.operations = append(catalog.operations, "open")
					if gotBase != base {
						t.Fatal("catalog opener received the wrong input")
					}
					if test.openError != nil {
						return nil, test.openError
					}
					return &catalog, nil
				}

				var got, diagnostic string
				if test.name == "rewrite" {
					rewrite := func(gotBase, gotName string) (string, error) {
						catalog.operations = append(catalog.operations, "rewrite")
						if gotBase != base || gotName != PostgresDatabaseName("diagnostic_fixture", identity) {
							t.Fatal("rewriter received the wrong input")
						}
						return "", errors.New("rewrite fixture failure")
					}
					var failure *postgresDatabaseFailure
					got, failure = provisionPostgresDatabaseWithRewrite(t.Context(), base, identity, open, rewrite)
					if failure == nil {
						t.Fatal("rewrite failure was not recorded")
					}
					diagnostic = failure.requiredDiagnostic()
				} else {
					var state postgresDatabaseProvisioner
					var reporter postgresDatabaseFatalRecorder
					var output bytes.Buffer
					got = state.database(&reporter, base, identity, true, &output, open)
					if output.Len() != 0 || len(reporter.messages) != 1 {
						t.Fatal("expected one strict fatal and no optional warning")
					}
					diagnostic = reporter.messages[0]
				}

				if got != "" {
					t.Fatal("strict database failure returned a nonempty result")
				}
				if diagnostic != requiredDiagnosticPrefix+" step="+test.step+" deadline=no" {
					t.Fatal("strict failure diagnostic did not match the exact step and deadline")
				}
				if !slices.Equal(catalog.operations, test.operations) {
					t.Fatal("provisioning operation order or counts did not match")
				}
			}
		})
	}
}

func TestPackageDatabaseFailureDeadline(t *testing.T) {
	ordinaryError := errors.New("ordinary fixture failure")
	for _, test := range []struct {
		name       string
		contextErr error
		driverErr  error
		diagnostic string
	}{
		{name: "expired", contextErr: context.DeadlineExceeded, driverErr: ordinaryError, diagnostic: "yes"},
		{name: "canceled", contextErr: context.Canceled, driverErr: ordinaryError, diagnostic: "no"},
		{name: "driver_only", driverErr: context.DeadlineExceeded, diagnostic: "no"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var ctx context.Context
			var cancel context.CancelFunc
			if test.contextErr == context.DeadlineExceeded {
				ctx, cancel = context.WithDeadline(t.Context(), time.Time{})
			} else {
				ctx, cancel = context.WithCancel(t.Context())
			}
			defer cancel()
			if test.contextErr == context.Canceled {
				cancel()
			}
			open := func(gotCtx context.Context, _ string) (postgresDatabaseCatalog, error) {
				if gotCtx.Err() != test.contextErr {
					t.Fatal("fixture context has the wrong state at failure")
				}
				return nil, test.driverErr
			}
			got, err := provisionPostgresDatabaseWithCatalog(ctx, diagnosticDatabaseBase, diagnosticPackageIdentity, open)
			failure, ok := err.(*postgresDatabaseFailure)
			if got != "" || !ok {
				t.Fatal("expected an empty result and recorded failure")
			}
			want := requiredDiagnosticPrefix + " step=open deadline=" + test.diagnostic
			if failure.requiredDiagnostic() != want {
				t.Fatal("deadline diagnostic did not match at failure")
			}
			cancel()
			if failure.requiredDiagnostic() != want {
				t.Fatal("deadline diagnostic changed after cancellation")
			}
		})
	}

	t.Run("live", func(t *testing.T) {
		var state postgresDatabaseProvisioner
		var reporter postgresDatabaseFatalRecorder
		var output bytes.Buffer
		var provisionContext context.Context
		opens := 0
		open := func(ctx context.Context, _ string) (postgresDatabaseCatalog, error) {
			opens++
			if ctx.Err() != nil {
				t.Fatal("bounded context was not live at driver failure")
			}
			provisionContext = ctx
			return nil, ordinaryError
		}
		if state.database(&reporter, diagnosticDatabaseBase, diagnosticPackageIdentity, true, &output, open) != "" {
			t.Fatal("strict provisioning failure returned a nonempty result")
		}
		if provisionContext == nil || provisionContext.Err() != context.Canceled {
			t.Fatal("bounded context was not canceled before the cached read")
		}
		if state.database(&reporter, "malformed-fixture", diagnosticPackageIdentity, true, &output, open) != "" {
			t.Fatal("cached strict failure returned a nonempty result")
		}
		const want = requiredDiagnosticPrefix + " step=open deadline=no"
		if !slices.Equal(reporter.messages, []string{want, want}) || output.Len() != 0 {
			t.Fatal("strict deadline diagnostic changed on a cached read after cancellation")
		}
		if opens != 1 {
			t.Fatal("cached read opened a second catalog")
		}
	})
}

func TestPackageDatabaseFailurePrivacy(t *testing.T) {
	const (
		baseMarker     = "synthetic_base_marker"
		identityMarker = "synthetic_identity_marker"
		catalogMarker  = "synthetic_catalog_marker"
		serverMarker   = "synthetic_server_marker"
	)
	base := "host=127.0.0.1 user=fixture dbname=" + baseMarker + " sslmode=disable"
	target := PostgresDatabaseName(baseMarker, identityMarker)
	serverError := &pgconn.PgError{Code: "42501", Message: serverMarker}
	catalogError := fmt.Errorf("%s: %w", catalogMarker, serverError)
	catalog := fakePostgresDatabaseCatalog{exists: []bool{false}, createError: catalogError}
	var state postgresDatabaseProvisioner
	var reporter postgresDatabaseFatalRecorder
	var output bytes.Buffer
	opens := 0
	open := func(_ context.Context, gotBase string) (postgresDatabaseCatalog, error) {
		opens++
		if gotBase != base {
			t.Fatal("catalog opener received the wrong input")
		}
		return &catalog, nil
	}

	for range 2 {
		if state.database(&reporter, base, identityMarker, false, &output, open) != base {
			t.Fatal("optional provisioning failure did not return the base")
		}
	}
	if len(reporter.messages) != 0 || output.String() != optionalDatabaseDiagnostic {
		t.Fatal("optional mode did not emit exactly one fixed warning")
	}
	retained := state.failure
	const want = requiredDiagnosticPrefix + " step=create deadline=no"
	for range 3 {
		if state.database(&reporter, base, identityMarker, true, &output, open) != "" {
			t.Fatal("strict provisioning failure returned a nonempty result")
		}
	}
	if opens != 1 || !slices.Equal(catalog.operations, []string{"exists", "create", "close"}) {
		t.Fatal("cached reads did not reuse one provisioning attempt")
	}
	if !slices.Equal(reporter.messages, []string{want, want, want}) {
		t.Fatal("strict failures did not emit identical value-free diagnostics")
	}
	if retained == nil || state.failure != retained || retained.requiredDiagnostic() != want {
		t.Fatal("cached reads did not preserve the original failure metadata")
	}
	if output.String() != optionalDatabaseDiagnostic {
		t.Fatal("cached reads changed the optional warning")
	}
	if !slices.Equal(catalog.names, []string{target, target}) {
		t.Fatal("fixture did not exercise the derived target")
	}

	var postgresError *pgconn.PgError
	if retained.Error() != "package database unavailable" || errors.Unwrap(retained) != nil ||
		errors.Is(retained, catalogError) || errors.Is(retained, serverError) || errors.As(retained, &postgresError) {
		t.Fatal("retained failure did not preserve the generic error without its cause")
	}
	diagnostics := strings.Join(reporter.messages, "\n") + output.String() + fmt.Sprintf("%s %+v %#v", retained, retained, retained)
	for _, marker := range []string{baseMarker, identityMarker, catalogMarker, serverMarker, target} {
		if strings.Contains(diagnostics, marker) {
			t.Fatal("package database diagnostics retained a fixture value")
		}
	}
}
