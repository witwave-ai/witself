package localcell

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var serviceFailureSitesReviewed = []string{
	"host_config", "host_descriptor", "host_prepare", "host_persisted_config",
	"initial_descriptor", "lease_directory", "lease_record", "lease_write",
	"control_secret", "control_transport", "control_cancelled", "endpoint_descriptor", "endpoint_read", "endpoint_write", "endpoint_lease", "endpoint_remove",
	"supervisor_load", "supervisor_traversal", "supervisor_save", "supervisor_start", "supervisor_stop", "supervisor_repair", "supervisor_reconcile", "supervisor_health", "supervisor_command", "binding_read",
	"health_lock", "health_tree", "health_database", "health_credential", "health_probe", "health_ready",
	"startup_reconcile", "startup_repair", "startup_stop", "shutdown_repair", "shutdown_stop", "boot_binding", "descriptor_write",
}

func TestServiceFailureSiteVocabulary(t *testing.T) {
	source, err := os.ReadFile("service_failure_site.go")
	if err != nil {
		t.Fatal("cannot read service failure vocabulary")
	}
	file, err := parser.ParseFile(token.NewFileSet(), "sites.go", source, 0)
	if err != nil {
		t.Fatal("cannot parse service failure vocabulary")
	}
	var cases []string
	fallback := ""
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "serviceFailureSite" {
			continue
		}
		if len(fn.Body.List) != 1 {
			t.Fatal("service site vocabulary has an unreviewed return path")
		}
		switchSite, ok := fn.Body.List[0].(*ast.SwitchStmt)
		if !ok || switchSite.Init != nil {
			t.Fatal("service site vocabulary lost its closed switch")
		}
		input, ok := switchSite.Tag.(*ast.Ident)
		if !ok || input.Name != "site" {
			t.Fatal("service site vocabulary switched on an unreviewed input")
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			branch, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			if len(branch.List) == 0 {
				if len(branch.Body) != 1 {
					t.Fatal("service site fallback changed")
				}
				ret, ok := branch.Body[0].(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					t.Fatal("service site fallback changed")
				}
				literal, ok := ret.Results[0].(*ast.BasicLit)
				if !ok {
					t.Fatal("service site fallback changed")
				}
				fallback, _ = strconv.Unquote(literal.Value)
			} else {
				if len(branch.Body) != 1 {
					t.Fatal("service site vocabulary has an unreviewed accepted return")
				}
				ret, ok := branch.Body[0].(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					t.Fatal("service site vocabulary has an unreviewed accepted return")
				}
				value, ok := ret.Results[0].(*ast.Ident)
				if !ok || value.Name != "site" {
					t.Fatal("service site vocabulary renamed an accepted site")
				}
			}
			for _, expr := range branch.List {
				literal, ok := expr.(*ast.BasicLit)
				if !ok {
					t.Fatal("service site has dynamic vocabulary")
				}
				value, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal("service site has invalid vocabulary")
				}
				cases = append(cases, value)
			}
			return true
		})
	}
	if !reflect.DeepEqual(cases, serviceFailureSitesReviewed) || fallback != "unknown" {
		t.Fatal("service failure site vocabulary changed")
	}
	for _, site := range append(append([]string{}, serviceFailureSitesReviewed...), "unknown") {
		if serviceFailureSite(site) != site {
			t.Fatal("service failure site lost reviewed spelling")
		}
		cause := errors.New("private Windows filesystem object required")
		wrapped := serviceFailureAt(cause, site)
		if !errors.Is(wrapped, cause) || wrapped.Error() != cause.Error() {
			t.Fatal("service site changed error identity or checker literal")
		}
		var out bytes.Buffer
		WriteServiceHostFailure(&out, wrapped, "host_config")
		if out.String() != "native service host site="+site+"\n" {
			t.Fatal("service site receipt changed")
		}
	}
	for _, forged := range []string{"health", "", "private/path", "endpoint-read", "site=lease_write"} {
		if serviceFailureSite(forged) != "unknown" {
			t.Fatal("service site admitted unreviewed input")
		}
		var out bytes.Buffer
		WriteServiceHostFailure(&out, &serviceFailure{cause: errors.New("private path"), site: forged}, forged)
		if out.String() != "native service host site=unknown\n" {
			t.Fatal("service site exposed unreviewed input")
		}
	}
}

func TestServiceFailureSiteJoinedShutdown(t *testing.T) {
	cause := errors.New("private Windows filesystem object required")
	primary := serviceFailureAt(cause, "supervisor_traversal")
	repair := serviceFailureAt(cause, "shutdown_repair")
	stop := serviceFailureAt(cause, "shutdown_stop")
	var out bytes.Buffer
	WriteServiceHostFailure(&out, errors.Join(primary, repair, stop, stop), "unknown")
	if out.String() != "native service host site=supervisor_traversal\nnative service host site=shutdown_repair\nnative service host site=shutdown_stop\n" {
		t.Fatal("joined host failures lost distinct bounded site receipts")
	}
	out.Reset()
	WriteServiceHostFailure(&out, nil, "host_config")
	if out.Len() != 0 {
		t.Fatal("successful host emitted a failure site")
	}
	if serviceFailureFallback(primary, "control_transport") != primary {
		t.Fatal("outer host boundary erased a decisive inner site")
	}
}

// Pin each production attachment, including all return expressions and defer
// assignments. A wrapper present elsewhere in a function cannot satisfy this
// contract. CRLF normalization precedes all multiline comparisons.
func TestServiceFailureSiteSourceContract(t *testing.T) {
	contracts := map[string][]string{
		"service_health.go": {
			`func (c *Cell) ServiceHealth(parent context.Context) (result error) {
	ctx, cancel := c.deadline(parent)
	defer cancel()
	site := serviceHealthStep(ctx, "health_lock")
	defer func() { result = serviceFailureAt(result, site) }()
	lock, err := c.own(ctx, false)`,
			`site = serviceHealthStep(ctx, "health_tree")
	d, err := c.serviceDescriptor(ctx)`,
			`site = serviceHealthStep(ctx, "health_database")
	dsn := localDatabaseURL(m.Ports.Postgres, m.Database, role, password, false)
	st, err := store.Open(ctx, dsn)`,
			`site = serviceHealthStep(ctx, "health_credential")
	credential, err := c.serviceAPICredential(ctx, st, m)`,
			`site = serviceHealthStep(ctx, "health_probe")
	client := localHTTPClient()`,
			`site = serviceHealthStep(ctx, "health_ready")
	if !ready(ctx, client, m.Ports.ServerHealth, live["server"]) || !ready(ctx, client, m.Ports.WorkerHealth, live["worker"])`,
			`site = serviceHealthStep(ctx, "health_tree")
	last, err := c.serviceLiveTree(ctx)
	if err == nil && !maps.Equal(live, last) {
		// A record that changed in between names a program that did not answer.
		return errServiceHealth
	}
	return err`,
			`role, password, err := c.healthPrincipal(ctx, m)
	if err != nil {
		return serviceContextReadFailure(ctx, err, errServiceHealth)`,
			`credential, err := c.serviceAPICredential(ctx, st, m)
	if err != nil {
		return err
	}`,
			`dsn, err := c.healthDSN(ctx, m)
	if err != nil {
		return nil, serviceContextReadFailure(ctx, err, errServiceHealth)`,
			`if err := c.verifyAll(ctx); err != nil {
		return nil, serviceContextReadFailure(ctx, err, errServiceHealth)`,
			`s, err := c.processState(ctx, component)
		if err != nil || !s.Alive || !s.Matches {
			return nil, serviceContextReadFailure(ctx, err, errServiceHealth)`,
			`if err := readJSON(ctx, path, &credential); err != nil {
			return credential, serviceContextReadFailure(ctx, err, errServiceHealth)`,
			`func serviceHealthStep(ctx context.Context, site string) string {
	site = serviceHealthSite(site)
	if progress, ok := ctx.Value(serviceHealthProgressKey{}).(*serviceHealthProgress); ok {
		progress.site = site
	}
	return site
}`,
			`func serviceHealthSite(site string) string {
	switch site {
	case "health_lock", "health_tree", "health_database", "health_credential", "health_probe", "health_ready":
		return site
	default:
		return "unknown"
	}
}`,
		},
		"service_control_exit.go": {
			`ctx, cancel := context.WithTimeout(ctx, serviceHostExitPhaseBudget(ctx, ServiceHostExitBudget(c.cfg.Timeout)))`,
			`ctx, cancel := context.WithTimeout(r.Context(), serviceHostExitPhaseBudget(r.Context(), budgets.transaction))`,
			`return d, serviceLeaseRecord{}, hostExitFailure("identity_tree", false, serviceContextReadFailure(ctx, err, errors.Join(hostExitRefused("envelope"), err)))`,
			`return d, lease, hostExitFailure("lease_validate", false, serviceContextReadFailure(ctx, err, errors.Join(hostExitRefused("envelope"), err)))`,
			`return s.status, serviceContextReadFailure(ctx, err, hostExitRefused("envelope"))`,
			`return false, serviceContextReadFailure(ctx, err, hostExitRefused("envelope"))`,
			`return serviceContextReadFailure(ctx, err, hostExitRefused("envelope"))`,
			`lock, err := c.own(ctx, false)
		if err != nil {
			return serviceContextReadFailure(ctx, err, hostExitRefused("child_tree_unknown"))`,
			`if held, err := c.serviceHostLeaseHeld(ctx); err != nil || held {
			return serviceContextReadFailure(ctx, err, hostExitRefused("child_tree_unknown"))`,
			`if err := readJSON(ctx, c.path("run", component+".json"), &record); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return serviceContextReadFailure(ctx, err, hostExitRefused("child_tree_unknown"))`,
			`pid, err := c.postmaster(ctx)
		if err != nil {
			return serviceContextReadFailure(ctx, err, hostExitRefused("child_tree_unknown"))`,
			`return hostExitFailure("lease_validate", true, serviceContextReadFailure(ctx, err, errors.Join(hostExitRefused("envelope"), err)))`,
			`return hostExitFailure("observe", true, serviceContextReadFailure(ctx, err, errors.Join(hostExitRefused("drain"), ctx.Err())))`,
			`if serviceContextLeaseCut(ctx, statusErr) {
				return hostExitFailure("observe", true, statusErr)`,
			`if err := c.validateHostExitEnvelope(admissionCtx, envelope, listener); serviceContextLeaseCut(admissionCtx, err) {
		answerAdmissionEnd()
		return
	} else if err != nil {
		http.Error(w, "service_control_refused: host_exit:envelope", http.StatusConflict)`,
		},
		"service_foreground.go": {
			`return nil, serviceContextReadFailure(ctx, err, errors.New("localcell: service_lease_unavailable"))`,
			`if err := privateDir(c.path("service"), false); err != nil {
		return nil, serviceFailureAt(err, "lease_directory")`,
			`if err := servicePrivateRecord(c.path(".service-host.lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, serviceFailureAt(err, "lease_record")`,
			`if err := c.publishServiceLease(c.path("service", "lease.json"), record); err != nil {
		return serviceFailureAt(err, "lease_write")`,
		},
		"service_supervisor.go": {
			`d, err := c.serviceDescriptor(ctx)
	if err != nil {
		if serviceContextLeaseCut(ctx, err) {
			return nil
		}
		return serviceFailureAt(err, "initial_descriptor")`,
			`closeControl, err := c.serveServiceControlForPlatform(ctx, commands, runtime.GOOS, d)
	if err != nil {
		if serviceContextLeaseCut(ctx, err) {
			return nil
		}
		return serviceFailureFallback(err, "control_transport")`,
			`result = errors.Join(result, serviceFailureAt(repairErr, "shutdown_repair"), serviceFailureAt(stopErr, "shutdown_stop"))`,
			`func (s *supervisor) load(ctx context.Context, d ServiceDescriptor) (result error) {
	defer func() { result = serviceFailureFallback(result, "supervisor_load") }()`,
			`if err := s.load(ctx, d); err != nil {
		if serviceContextLeaseCut(ctx, err) {
			return nil
		}
		return err
	}`,
			`err := readJSON(ctx, s.cell.path("run", component+".json"), &record)
		if serviceContextLeaseCut(ctx, err) {
			return err
		}`,
			`err := readJSON(ctx, s.cell.path("service", "lease.json"), lease.hostFields())
	if serviceContextLeaseCut(ctx, err) {
		return err
	}`,
			`return serviceFailureAt(writeAtomic(s.cell.path("service", "supervisor.json"), s.record, nil), "supervisor_save")`,
			`func (s *supervisor) call(ctx context.Context, operation string, hook func(context.Context) error) (result error) {
	defer func() { s.hostCut = serviceHostEnded(ctx) && errors.Is(result, ctx.Err()) }()
	// No operation receipt may claim a hook which never ran.
	if err := ctx.Err(); err != nil {
		if cancellation := serviceControlCancellation(ctx); cancellation != nil {
			return cancellation
		}
		return err
	}
	defer func() {
		result = serviceFailureOperation(result, operation)
		// Some failed operations enter backoff instead of exiting the host.
		// Preserve their fixed site before that error is reduced to status.
		// Every caller retries bare contention or returns it to a boundary that
		// still owns its unreported receipt, so a held lock is not a failure yet.
		if !serviceContentionOnly(result) {
			WriteServiceHostFailure(os.Stderr, result, "unknown")
		}
	}()`,
			`if operation == "health" {
		s.healthProgress.site = "health_lock"
		var cancel context.CancelFunc
		hookCtx, cancel = context.WithTimeout(ctx, s.cell.cfg.Timeout)
		defer cancel()
		hookCtx = withServiceHealthProgress(hookCtx, &s.healthProgress)
	}`,
			`if ctx.Err() != nil {
		if operation == "health" {
			return serviceFailureFallback(ctx.Err(), serviceHealthSite(s.healthProgress.site))
		}
		return ctx.Err()
	}
	if hookCtx.Err() != nil {
		err = serviceFailureFallback(hookCtx.Err(), serviceHealthSite(s.healthProgress.site))
	}`,
			`if s.operation == "health" {
				fmt.Fprintf(os.Stderr, "service_shutdown phase=%s operation=health site=%s journal_pending=%t journal_read_ok=%t\n",
					s.phase, serviceHealthSite(s.healthProgress.site), progress.pending != nil || progress.tornTail, journalErr == nil)
			} else {
				fmt.Fprintf(os.Stderr, "service_shutdown phase=%s operation=%s journal_pending=%t journal_read_ok=%t\n",
					s.phase, s.operation, progress.pending != nil || progress.tornTail, journalErr == nil)
			}`,
			`if s.completingStop {
		d, err = s.cell.serviceDescriptor(ctx)
		if cancellation := serviceControlCancellation(ctx); cancellation != nil && !serviceLeaseCut(err) {
			return cancellation
		}
		if err != nil {
			return serviceFailureAt(err, "supervisor_traversal")`,
			`return status, serviceFailureFallback(err, "supervisor_command")`,
			`held, err = s.observeServiceMaintenanceInto(ctx, &d)
		if cancellation := serviceControlCancellation(ctx); cancellation != nil && !serviceLeaseCut(err) {
			return cancellation
		}
		if errors.Is(err, ErrLocked) {
			d, err = s.cell.serviceDescriptor(ctx)
			if cancellation := serviceControlCancellation(ctx); cancellation != nil && !serviceLeaseCut(err) {
				return cancellation
			}
			if err != nil {
				return serviceFailureAt(err, "supervisor_traversal")
			}
			defer func() { _ = s.rememberProcesses(ctx, d) }()
			return s.busy()
		}
		if err != nil {
			return serviceFailureAt(err, "supervisor_traversal")
		}`,
			`status, err := s.command(commandCtx, command.action)
	cancel()
	WriteServiceHostFailure(os.Stderr, err, "supervisor_command")
	if command.action != "exit-host" || err != nil {
		return supervisorWork{action: command.action, reply: command.reply, status: status, err: err}
	}
	command.reply <- serviceReply{status: status, err: err}`,
		},
		"service_maintenance.go": {
			`if err := s.call(ctx, "reconcile", s.hooks.reconcile); err != nil {
			if ctx.Err() == nil && errors.Is(err, errMaintenanceFenceActive) {
				return s.holdMaintenance()
			}
			return serviceFailureAt(err, "startup_reconcile")`,
			`if err := s.call(ctx, "repair", s.hooks.repair); err != nil {
			if ctx.Err() == nil && errors.Is(err, errMaintenanceFenceActive) {
				return s.holdMaintenance()
			}
			return serviceFailureAt(err, "startup_repair")`,
			`if err := s.call(ctx, "stop", s.hooks.stop); err != nil {
			return serviceFailureAt(err, "startup_stop")`,
		},
		"service_control.go": {`func (c *Cell) readServiceControlSecret(ctx context.Context) (secretBytes []byte, result error) {
	defer func() { result = serviceFailureAt(result, "control_secret") }()`,
			`if errors.As(err, &refusal) {
		var located *serviceFailure
		if errors.As(err, &located) {
			return serviceFailureAt(refusal, located.site)
		}`,
			`WriteServiceHostFailure(os.Stderr, c.removeServiceControlEndpoint(context.WithoutCancel(ctx)), "endpoint_remove")`,
		},
		"service_control_endpoint.go": {
			`func (c *Cell) readServiceControlEndpointRecordBy(ctx context.Context, open func(context.Context, string, error) (*os.File, error)) (endpoint serviceControlEndpointRecord, result error) {
	defer func() { result = serviceFailureFallback(result, "endpoint_read") }()`,
			`func (c *Cell) publishServiceControlEndpointWithBoot(ctx context.Context, pipeName string, readBoot func() (string, error)) (endpoint serviceControlEndpointRecord, result error) {
	defer func() { result = serviceFailureFallback(result, "endpoint_write") }()`,
			`func (c *Cell) removeOwnedServiceControlEndpointBy(ctx context.Context, owned serviceControlEndpointRecord, matched func()) (result error) {
	defer func() { result = serviceFailureFallback(result, "endpoint_remove") }()`,
			`d, err := c.serviceListenerDescriptor(ctx, initial)
	if err != nil {
		return serviceFailureAt(err, "endpoint_descriptor")
	}`,
			`if err := readServiceRecordJSON(ctx, path, &provisional); err != nil {
		return serviceFailureAt(serviceReadFailure(err, serviceEndpointRefused("host_identity")), "endpoint_lease")
	}`,
			`if err := c.publishServiceLease(path, provisional); err != nil {
		return serviceFailureAt(err, "lease_write")
	}`,
			`if privateDir(c.path("service"), false) != nil {
		return serviceFailureAt(serviceEndpointRefused("host_identity"), "endpoint_read")
	}`,
			`f, err := openServiceRecord(ctx, path, serviceEndpointRefused("record"))
	if err != nil {
		return serviceFailureAt(serviceReadFailure(err, serviceEndpointRefused("host_identity")), "endpoint_read")
	}`,
			`record, err := decodeServiceControlEndpoint(f)
	if err != nil {
		return serviceFailureAt(serviceEndpointRefused("host_identity"), "endpoint_read")
	}`,
		},
		"service_control_windows.go": {
			`d, err := c.serviceListenerDescriptor(ctx, initial)
	if err != nil {
		return nil, serviceFailureAt(serviceReadFailure(err, windowsControlRefusal("endpoint:record")), "endpoint_descriptor")`,
		},
		"service_control_exit_windows.go": {
			`record, err := c.readServiceControlEndpoint(ctx)
	if err != nil || !binding.matches(record) {
		return serviceControlEndpointRecord{}, serviceReadFailure(err, hostExitRefused("envelope"))`,
		},
		"service_native_diagnostics_test.go": {
			`var sites strings.Builder
	localcell.WriteServiceHostFailure(&sites, d.controlErr, "control_transport")
	for _, line := range strings.Split(strings.TrimSpace(sites.String()), "\n") {
		if line != "" {
			d.logf("%s", line)
		}
	}`,
		},
		"service_boot.go": {`func (c *Cell) bindServiceProcessBootWithReader(ctx context.Context, component string, readBoot func() (string, error)) (result error) {
	defer func() { result = serviceFailureFallback(result, "boot_binding") }()`},
		"service_binding.go": {`failed := serviceFailureAt(errors.New("localcell: service binding could not be read"), "binding_read")`},
		"service_descriptor.go": {`return ctx.Err() != nil && errors.As(err, &cut) && errors.Is(cut, ctx.Err())`,
			`func serviceContextReadFailure(ctx context.Context, err, refusal error) error {
	if serviceContextLeaseCut(ctx, err) {
		return err
	}
	return refusal
}`,
			`func (c *Cell) writeServiceDescriptor(d ServiceDescriptor) (result error) {
	defer func() { result = serviceFailureFallback(result, "descriptor_write") }()`},
		"../tools/localcellharness/service.go": {
			`defer func() {
		if action != "install" && action != "remove" {
			localcell.WriteServiceHostFailure(os.Stderr, result, site)
		}
	}()`,
			`site := "host_config"`, `site = "host_descriptor"`, `site = "host_prepare"`, `site = "host_persisted_config"`,
			`if action == "run" {
		site = "control_transport"
		return cell.Run(ctx, localcell.SupervisorPolicy{})
	}`,
			`site = "control_transport"
	adapter := localcell.NewServiceAdapter()`,
		},
	}
	var attached []string
	for path, snippets := range contracts {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("cannot read service site emitter contract")
		}
		source := strings.ReplaceAll(string(data), "\r\n", "\n")
		for _, snippet := range snippets {
			if strings.Count(source, snippet) != 1 {
				t.Fatal("service emitter lost its decisive site binding")
			}
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, source, 0)
		if err != nil {
			t.Fatal("cannot parse service site emitter contract")
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			ident, ok := call.Fun.(*ast.Ident)
			if !ok || (ident.Name != "serviceFailureAt" && ident.Name != "serviceFailureFallback") {
				return true
			}
			if len(call.Args) != 2 {
				t.Fatal("service emitter site has dynamic arguments")
			}
			literal, ok := call.Args[1].(*ast.BasicLit)
			if !ok && path == "service_supervisor.go" {
				// Only the health-specific sanitizer may supply dynamic substeps;
				// both exact call sites are pinned above.
				if sanitized, yes := call.Args[1].(*ast.CallExpr); yes && len(sanitized.Args) == 1 {
					if name, yes := sanitized.Fun.(*ast.Ident); yes && name.Name == "serviceHealthSite" {
						if site, yes := sanitized.Args[0].(*ast.SelectorExpr); yes && site.Sel.Name == "site" {
							if progress, yes := site.X.(*ast.SelectorExpr); yes && progress.Sel.Name == "healthProgress" {
								if receiver, yes := progress.X.(*ast.Ident); yes && receiver.Name == "s" {
									return true
								}
							}
						}
					}
				}
			}
			if !ok && path == "service_health.go" {
				// The exact deferred attachment and every closed step assignment
				// are pinned above; no other dynamic health site is admitted.
				if id, yes := call.Args[1].(*ast.Ident); yes && id.Name == "site" {
					return true
				}
			}
			if !ok && path == "service_control.go" {
				if sel, yes := call.Args[1].(*ast.SelectorExpr); yes && sel.Sel.Name == "site" {
					if id, yes := sel.X.(*ast.Ident); yes && id.Name == "located" {
						return true
					}
				}
			}
			if !ok {
				t.Fatal("service emitter site has dynamic arguments")
			}
			value, err := strconv.Unquote(literal.Value)
			if err != nil || serviceFailureSite(value) == "unknown" {
				t.Fatal("service emitter site is outside the reviewed vocabulary")
			}
			attached = append(attached, value)
			return true
		})
	}
	want := []string{"binding_read", "boot_binding", "control_cancelled", "control_secret", "control_transport", "descriptor_write", "endpoint_descriptor", "endpoint_descriptor", "endpoint_descriptor", "endpoint_descriptor", "endpoint_lease", "endpoint_lease", "endpoint_lease", "endpoint_read", "endpoint_read", "endpoint_read", "endpoint_read", "endpoint_remove", "endpoint_write", "initial_descriptor", "lease_directory", "lease_record", "lease_write", "lease_write", "shutdown_repair", "shutdown_stop", "startup_reconcile", "startup_repair", "startup_stop", "supervisor_command", "supervisor_load", "supervisor_save", "supervisor_traversal", "supervisor_traversal", "supervisor_traversal"}
	sort.Strings(attached)
	sort.Strings(want)
	if !reflect.DeepEqual(attached, want) {
		t.Fatal("production service emitter site inventory changed")
	}
}

// Count producers independently from the attachment inventory above. Adding a
// new raw filesystem/lifecycle return cannot pass merely because its function
// still contains the old reviewed wrapper somewhere else.
func TestServiceFailureSiteProducerInventory(t *testing.T) {
	producers := strings.Fields(`commitServiceFault commitShutdownFault persistServiceShutdownFault latchServiceShutdownRefusal WindowsPrivateOpenSnapshot WindowsPrivateValidateSnapshot WindowsPrivateRemoveSameFile serviceListenerDescriptor listenRunServiceControl removeServiceEndpointFile acquireServiceLeaseForPlatform recordServiceLease completeServiceLease removeOwnedServiceControlEndpointBy readServiceControlEndpointRecordBy serviceControlSecretBy readManifestBy readManifestJSON readServiceRecordJSON openAdmissionRecord decodeLocalRecord privateDir servicePrivateRecord openPrivateFile readPrivateFile openRegular openRegularBy readRegular openServiceRecord readJSON readManifest writeAtomic writeAtomicBytes removePrivateFile validateRoot validatePrivate validatePrivateTree validateRootPath openLockFile serviceControlSecret ServiceDescriptor serviceDescriptor readServiceDescriptor serviceDescriptorForOwner readServiceDescriptorForOwner PrepareService New readServiceControlSecret readServiceControlEndpointRecord readServiceControlEndpointWithBoot readServiceControlEndpoint publishServiceControlEndpoint publishServiceControlEndpointWithBoot removeOwnedServiceControlEndpoint removeServiceControlEndpoint listenServiceControl dialServiceControl serveServiceControlForPlatform Control Run load rememberProcesses save tick step call command Repair Stop Start SetServiceDesiredState setServiceDesiredStateForRemoval RepairService setServiceFaulted bindServiceProcessBoot bindServiceProcessBootWithReader reconcileServiceBoot reconcileServiceBootLocked reconcileServiceBootWithReader reconcileOldBoot reconcileStartBoot checkOldPostmaster writeServiceDescriptor own newSupervisor acquireLease acquireServiceLease acquireServiceLeaseWithBoot stopServiceChildren ServiceHealth hook operation retryServiceContention publishServiceLease serviceMaintenanceObservation observeServiceMaintenance observeServiceMaintenanceInto resumeServiceStartup failAfterMaintenanceObservation projectedStatus holdMaintenance serviceMaintenanceOnly`)
	selected := make(map[string]bool)
	for _, producer := range producers {
		selected[producer] = true
	}
	selected["readServiceBinding"] = true
	selected["openUpdateOwnerRecord"] = true
	want := map[string]map[string]string{
		"service_binding.go": {
			"readServiceBinding": "openRegularBy",
		},
		"service_shutdown_supervisor.go": {
			"commitShutdownFault":         "commitServiceFault",
			"blockedServiceShutdown":      "persistServiceShutdownFault",
			"latchServiceShutdownRefusal": "persistServiceShutdownFault",
			"persistServiceShutdownFault": "commitShutdownFault",
		},
		"service_health.go": {
			"ServiceHealth":        "own readManifest serviceDescriptor",
			"serviceAPICredential": "readJSON servicePrivateRecord writeAtomic",
		},
		"service_foreground.go": {
			"acquireServiceLease":            "acquireServiceLeaseWithBoot",
			"acquireServiceLeaseWithBoot":    "acquireServiceLeaseForPlatform",
			"acquireServiceLeaseForPlatform": "openLockFile privateDir recordServiceLease servicePrivateRecord",
			"recordServiceLease":             "publishServiceLease",
			"RunAdmitted":                    "Run",
			"admit":                          "readServiceBinding recordServiceLease",
			"ObserveServiceHost":             "serviceDescriptor",
		},
		"service_supervisor.go": {
			"Run":                    "acquireLease acquireServiceLeaseWithBoot load newSupervisor projectedStatus projectedStatus retryServiceContention retryServiceContention retryServiceContention serveServiceControlForPlatform serviceDescriptor serviceMaintenanceOnly tick tick",
			"call":                   "hook latchServiceShutdownRefusal",
			"command":                "RepairService SetServiceDesiredState SetServiceDesiredState SetServiceDesiredState call observeServiceMaintenance projectedStatus projectedStatus projectedStatus serviceDescriptor step step step step",
			"failed":                 "save",
			"fault":                  "commitShutdownFault setServiceFaulted",
			"load":                   "readJSON rememberProcesses servicePrivateRecord",
			"rememberProcesses":      "readJSON readJSON",
			"retryServiceContention": "operation",
			"save":                   "writeAtomic",
			"serveCommand":           "command",
			"step":                   "call call call call call call call failAfterMaintenanceObservation failAfterMaintenanceObservation failAfterMaintenanceObservation holdMaintenance holdMaintenance holdMaintenance holdMaintenance holdMaintenance observeServiceMaintenanceInto rememberProcesses rememberProcesses save save save save save serviceDescriptor serviceDescriptor",
			"tick":                   "observeServiceMaintenance resumeServiceStartup step",
		},
		"service_maintenance.go": {
			"serviceMaintenanceObservation":   "own readServiceDescriptor",
			"observeServiceMaintenance":       "observeServiceMaintenanceInto",
			"observeServiceMaintenanceInto":   "serviceMaintenanceObservation",
			"resumeServiceStartup":            "call call call holdMaintenance holdMaintenance",
			"failAfterMaintenanceObservation": "holdMaintenance observeServiceMaintenance",
		},
		"service_control.go": {
			"Control":                        "dialServiceControl readServiceControlSecret",
			"readServiceControlSecret":       "openAdmissionRecord serviceControlSecretBy validateRoot",
			"serveServiceControlForPlatform": "listenRunServiceControl readServiceControlSecret removeServiceControlEndpoint serviceMaintenanceOnly",
		},
		"service_control_endpoint.go": {
			"publishServiceControlEndpoint":         "publishServiceControlEndpointWithBoot",
			"publishServiceControlEndpointWithBoot": "readServiceRecordJSON serviceDescriptor writeAtomic",
			"readServiceControlEndpoint":            "readServiceControlEndpointWithBoot",
			"readServiceControlEndpointRecord":      "openServiceRecord readServiceControlEndpointRecordBy",
			"readServiceControlEndpointWithBoot":    "openAdmissionRecord readServiceControlEndpointRecordBy readServiceRecordJSON serviceDescriptor",
			"removeOwnedServiceControlEndpoint":     "removeOwnedServiceControlEndpointBy",
			"readServiceControlEndpointRecordBy":    "privateDir",
			"removeOwnedServiceControlEndpointBy":   "openServiceRecord privateDir removeServiceEndpointFile",
			"completeServiceLease":                  "publishServiceLease readServiceRecordJSON serviceListenerDescriptor",
			"serviceListenerDescriptor":             "serviceDescriptor",
		},
		"service_control_windows.go": {
			"dialServiceControl":             "readServiceControlEndpoint",
			"removeServiceControlEndpoint":   "removeOwnedServiceControlEndpoint",
			"validateServiceControlEndpoint": "readServiceControlEndpoint",
			"listenRunServiceControl":        "completeServiceLease publishServiceControlEndpoint serviceListenerDescriptor",
		},
		"service_boot.go": {
			"bindServiceProcessBoot":           "bindServiceProcessBootWithReader",
			"bindServiceProcessBootWithReader": "readJSON serviceDescriptor writeAtomic",
			"checkOldPostmaster":               "readRegular",
			"reconcileOldBoot":                 "checkOldPostmaster readJSON removePrivateFile removePrivateFile",
			"reconcileServiceBoot":             "own reconcileServiceBootLocked",
			"reconcileServiceBootLocked":       "readJSON reconcileStartBoot serviceDescriptor writeAtomic",
			"reconcileStartBoot":               "readJSON reconcileOldBoot removePrivateFile removePrivateFile",
			"startServicePostgres":             "bindServiceProcessBoot",
		},
		"service_descriptor.go": {
			"PrepareService":                   "own privateDir readManifest serviceControlSecret serviceControlSecret serviceDescriptor writeAtomicBytes writeServiceDescriptor",
			"RepairService":                    "Repair own serviceDescriptor setServiceDesiredStateForRemoval stopServiceChildren writeServiceDescriptor",
			"ServiceDescriptor":                "serviceDescriptor",
			"serviceDescriptor":                "readServiceDescriptor validateRoot",
			"serviceDescriptorForOwner":        "readServiceDescriptorForOwner validateRoot",
			"openServiceRecord":                "openRegularBy",
			"readServiceDescriptor":            "readServiceDescriptorForOwner",
			"readServiceDescriptorForOwner":    "privateDir readManifestBy readManifestJSON readServiceRecordJSON",
			"SetServiceDesiredState":           "own",
			"setServiceDesiredStateForRemoval": "SetServiceDesiredState own",
			"serviceControlSecret":             "openServiceRecord serviceControlSecretBy",
			"serviceStartFence":                "serviceDescriptor",
			"setServiceDesiredStateLocked":     "serviceDescriptor writeServiceDescriptor",
			"setServiceFaulted":                "commitServiceFault",
			"commitServiceFault":               "own serviceDescriptor writeServiceDescriptor",
			"writeServiceDescriptor":           "removePrivateFile writeAtomic writeAtomic",
			"serviceControlSecretBy":           "privateDir",
		},
		"../tools/localcellharness/service.go": {
			"runServiceCommandForGOOS": "Control New New PrepareService RepairService Run ServiceDescriptor ServiceDescriptor SetServiceDesiredState Stop",
		},
		"update_copy_linux.go": {
			"planUpdateCopy": "readManifestBy",
		},
		"update_manifest_linux.go": {
			"updateManifestBytes":        "readManifestBy",
			"publishUpdateManifest":      "readManifest",
			"publishUpdateLandingRecord": "openUpdateOwnerRecord",
		},
		"update_mark.go": {
			"readUpdateMark": "privateDir readManifest readRegular",
		},
	}
	for path, expected := range want {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("cannot read service producer inventory")
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, strings.ReplaceAll(string(source), "\r\n", "\n"), 0)
		if err != nil {
			t.Fatal("cannot parse service producer inventory")
		}
		got := make(map[string]string)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			var calls []string
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch callee := call.Fun.(type) {
				case *ast.Ident:
					name = callee.Name
				case *ast.SelectorExpr:
					name = callee.Sel.Name
					if receiver, ok := callee.X.(*ast.Ident); ok {
						// These same-spelled standard-library methods cannot emit
						// the private-filesystem error under review.
						if name == "New" && receiver.Name != "localcell" || name == "Stop" && (receiver.Name == "timer" || receiver.Name == "ticker") || name == "Control" && receiver.Name == "sd" {
							return true
						}
					}
				}
				if selected[name] {
					calls = append(calls, name)
				}
				if len(call.Args) > 0 && (name == "readManifestBy" || name == "readServiceControlEndpointRecordBy" || name == "serviceControlSecretBy") {
					if arg, ok := call.Args[len(call.Args)-1].(*ast.Ident); ok && selected[arg.Name] {
						calls = append(calls, arg.Name)
					}
				}
				return true
			})
			if len(calls) != 0 {
				sort.Strings(calls)
				got[fn.Name.Name] = strings.Join(calls, " ")
			}
		}
		if !reflect.DeepEqual(got, expected) {
			t.Fatalf("service privacy producer inventory changed in %s", path)
		}
	}
}

func TestServiceFailureSiteEndpointReadPropagation(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, _ := descriptorTestCell(t)
	record, _, _ := endpointFixture(t)
	for _, tc := range []struct {
		name string
		run  func() error
		text string
	}{
		{"read", func() error { _, err := c.readServiceControlEndpointRecord(t.Context()); return err }, "localcell: service_control_refused: endpoint:record"},
		{"remove", func() error { return c.removeOwnedServiceControlEndpoint(t.Context(), record) }, "localcell: service_control_refused: endpoint:host_identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if !errors.Is(err, ErrServiceControlRefused) || err.Error() != tc.text {
				t.Fatal("endpoint read failure changed its fixed refusal or identity")
			}
			var receipt bytes.Buffer
			WriteServiceHostFailure(&receipt, err, "control_transport")
			if receipt.String() != "native service host site=endpoint_read\n" {
				t.Fatal("endpoint read failure lost its site at a service boundary")
			}
		})
	}
}

func TestServiceFailureSiteTransportPropagation(t *testing.T) {
	refusal := serviceEndpointRefused("record")
	wrapped := &url.Error{Op: "Post", URL: "http://synthetic-private.invalid", Err: &serviceControlDialError{err: serviceFailureAt(refusal, "endpoint_read")}}
	classified := serviceControlTransportError(wrapped)
	if !errors.Is(classified, ErrServiceControlRefused) || classified.Error() != refusal.Error() {
		t.Fatal("transport site retention changed fixed refusal or exposed its URL")
	}
	var receipt bytes.Buffer
	WriteServiceHostFailure(&receipt, classified, "control_transport")
	if receipt.String() != "native service host site=endpoint_read\n" {
		t.Fatal("transport classification discarded its decisive endpoint site")
	}
}

func TestServiceFailureSiteOperationVocabulary(t *testing.T) {
	want := map[string]string{"start": "supervisor_start", "stop": "supervisor_stop", "repair": "supervisor_repair", "reconcile": "supervisor_reconcile", "health": "supervisor_health", "": "unknown"}
	source, err := os.ReadFile("service_failure_site.go")
	if err != nil {
		t.Fatal("cannot read service operation sites")
	}
	file, err := parser.ParseFile(token.NewFileSet(), "sites.go", source, 0)
	if err != nil {
		t.Fatal("cannot parse service operation sites")
	}
	got := make(map[string]string)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "serviceFailureOperation" {
			continue
		}
		if len(fn.Body.List) != 1 {
			t.Fatal("service operation vocabulary has an unreviewed return path")
		}
		switchOperation, ok := fn.Body.List[0].(*ast.SwitchStmt)
		if !ok || switchOperation.Init != nil {
			t.Fatal("service operation vocabulary lost its closed switch")
		}
		input, ok := switchOperation.Tag.(*ast.Ident)
		if !ok || input.Name != "operation" {
			t.Fatal("service operation vocabulary switched on an unreviewed input")
		}
		ast.Inspect(fn, func(node ast.Node) bool {
			branch, ok := node.(*ast.CaseClause)
			if !ok {
				return true
			}
			if len(branch.List) > 1 || len(branch.Body) != 1 {
				t.Fatal("service operation site mapping changed")
			}
			key := ""
			if len(branch.List) == 1 {
				literal, ok := branch.List[0].(*ast.BasicLit)
				if !ok {
					t.Fatal("service operation admitted a dynamic name")
				}
				key, err = strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal("service operation admitted an invalid name")
				}
			}
			ret, ok := branch.Body[0].(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				t.Fatal("service operation site lost its returned binding")
			}
			call, ok := ret.Results[0].(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				t.Fatal("service operation site lost its returned binding")
			}
			callee, ok := call.Fun.(*ast.Ident)
			if !ok || callee.Name != "serviceFailureFallback" {
				t.Fatal("service operation overwrote an existing precise site")
			}
			cause, ok := call.Args[0].(*ast.Ident)
			if !ok || cause.Name != "err" {
				t.Fatal("service operation changed its error cause")
			}
			literal, ok := call.Args[1].(*ast.BasicLit)
			if !ok {
				t.Fatal("service operation admitted a dynamic site")
			}
			value, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal("service operation admitted an invalid site")
			}
			if _, duplicate := got[key]; duplicate {
				t.Fatal("service operation duplicated a reviewed name")
			}
			got[key] = value
			return true
		})
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("service operation site vocabulary changed")
	}
	cause := errors.New("private Windows filesystem object required")
	precise := serviceFailureAt(cause, "boot_binding")
	for operation, site := range want {
		var receipt bytes.Buffer
		wrapped := serviceFailureOperation(cause, operation)
		WriteServiceHostFailure(&receipt, wrapped, "unknown")
		if receipt.String() != "native service host site="+site+"\n" || !errors.Is(wrapped, cause) || wrapped.Error() != cause.Error() {
			t.Fatal("service operation lost its distinct fixed receipt or original error")
		}
		if serviceFailureOperation(precise, operation) != precise || serviceFailureOperation(nil, operation) != nil {
			t.Fatal("service operation replaced a precise site or successful result")
		}
	}
	var receipt bytes.Buffer
	WriteServiceHostFailure(&receipt, serviceFailureOperation(cause, "synthetic/private"), "unknown")
	if receipt.String() != "native service host site=unknown\n" {
		t.Fatal("unknown operation exposed unreviewed data")
	}
}
