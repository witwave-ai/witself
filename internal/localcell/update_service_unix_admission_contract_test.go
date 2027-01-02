package localcell

import (
	"go/ast"
	"go/token"
	"slices"
	"sort"
	"strings"
	"testing"
)

const maintenanceUnixAdapterFence = `if err := cell.maintenanceFenceAllows(ctx, 0); err != nil { return err }`
const systemdAdapterLine = `if err := cell.updateLineAllows(ctx); err != nil { return err }`

const maintenanceUnixAdapterBlock = `cell, fresh, unlock, err := serviceAdapterAdmission(ctx, a.uid, d, a.ARTIFACT)
if err != nil { return err }
defer unlock()
` + maintenanceUnixAdapterFence + `
if !reflect.DeepEqual(fresh, d) { return serviceSystemdError(ErrServiceOwnershipConflict, "apply:descriptor", "stale_plan") }`

var maintenanceUnixAdapterFiles = map[string]string{
	"systemdUserAdapter":  "service_systemd_adapter.go",
	"launchdAgentAdapter": "service_launchd.go",
}

// These independently written prefixes include every BASE privilege and Inspect
// refusal. The first effect remains after the complete admission and plan check.
var maintenanceUnixAdapterBoundaries = map[string]string{
	"systemdUserAdapter": `if plan.RequiredPrivilege != "user" { return serviceSystemdError(ErrServiceOwnershipConflict, "apply:privilege", "not_user") }
if _, err := a.Inspect(ctx, plan.Spec); err != nil { return err }
d := plan.Spec
cell, fresh, unlock, err := serviceAdapterAdmission(ctx, a.uid, d, a.unitDir)
if err != nil { return err }
defer unlock()
` + maintenanceUnixAdapterFence + "\n" + systemdAdapterLine + `
if !reflect.DeepEqual(fresh, d) { return serviceSystemdError(ErrServiceOwnershipConflict, "apply:descriptor", "stale_plan") }
want, err := RenderSystemdUserUnit(d)`,
	"launchdAgentAdapter": `if plan.RequiredPrivilege != "user" { return serviceSystemdError(ErrServiceOwnershipConflict, "apply:privilege", "not_user") }
d := plan.Spec
obs, err := a.Inspect(ctx, d)
if err != nil && (!errors.Is(err, ErrServiceRegistrationFailed) || obs.Reason != "service_registration_failed") { return err }
owned := err == nil && obs.Registered && obs.Owned
` + strings.ReplaceAll(maintenanceUnixAdapterBlock, "ARTIFACT", "agentDir") + `
if owned { return nil }
want, err := RenderLaunchdAgentPlist(d)`,
}

const maintenanceSystemdRepairBoundary = `if err := ctx.Err(); err != nil { return false, err }
cell, fresh, unlock, err := serviceAdapterRepairAdmission(ctx, a.uid, d, a.unitDir)
if err != nil { return false, err }
defer unlock()
if err := cell.maintenanceFenceAllows(ctx, 0); err != nil { return false, err }
if err := cell.updateLineAllows(ctx); err != nil { return false, err }
if !reflect.DeepEqual(fresh, d) { return false, serviceSystemdError(ErrServiceOwnershipConflict, "enablement_repair:descriptor", "stale_plan") }`

const systemdAdapterEffectDeclaration = `func (a *systemdUserAdapter) admitStartEffect(ctx context.Context, cell *Cell, effect string) error {
 if a.beforeStartEffect != nil { a.beforeStartEffect(effect) }
 if err := cell.maintenanceFenceAllows(ctx, 0); err != nil { return err }
 return cell.updateLineAllows(ctx)
}`

var systemdAdapterEffectSites = map[string]map[string]string{
	"Apply": {
		"unit_directories":  `if err := a.inspectDirectories(true);`,
		"unit_stage":        `_ = os.Remove(pending)`,
		"unit_publish":      `if err := os.Link(pending, a.unitPath(d));`,
		"unit_reload":       `if _, err := a.command(ctx, a.systemctl, "--user", "daemon-reload");`,
		"unit_enable_start": `if _, err := a.command(ctx, a.systemctl, "--user", "enable", "--now", serviceUnitLabel(d));`,
		"unit_enable_sync":  `if err := a.syncEnabled(d);`,
	},
	"RepairEnablement": {
		"repair_directories": `switch err := os.Mkdir(filepath.Dir(link), 0o755);`,
		"repair_enable":      `if err := os.Symlink(unit, link);`,
		"repair_enable_sync": `if err := a.syncEnabled(d);`,
	},
}

func systemdAdapterEffectCheck(owner, name string) string {
	refusal := "err"
	if owner == "RepairEnablement" {
		refusal = "changed, err"
		if name == "repair_directories" {
			refusal = "false, err"
		}
	}
	return admissionStatements(`if err := a.admitStartEffect(ctx, cell, "` + name + `"); err != nil { return ` + refusal + ` }`)[0]
}

func systemdAdapterEffectFailures(fn *ast.FuncDecl) []string {
	sites := systemdAdapterEffectSites[fn.Name.Name]
	var failures []string
	for name, effect := range sites {
		gate := systemdAdapterEffectCheck(fn.Name.Name, name)
		occurrences, admitted := 0, 0
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if block, ok := node.(*ast.BlockStmt); ok {
				// Apply also retires the pending link after publication. The
				// staging removal is the one in the outer block.
				if name == "unit_stage" && block != fn.Body {
					return true
				}
				for i, stmt := range block.List {
					if !strings.HasPrefix(admissionNodeText(stmt), effect) {
						continue
					}
					occurrences++
					if i != 0 && admissionNodeText(block.List[i-1]) == gate {
						admitted++
					}
				}
			}
			return true
		})
		if occurrences != 1 || admitted != 1 {
			failures = append(failures, "systemd_"+name)
		}
	}
	return failures
}

func TestSystemdStartEffectSourceContract(t *testing.T) {
	const filename = "service_systemd_adapter.go"
	sources := admissionReadSources(t)
	for owner, sites := range systemdAdapterEffectSites {
		for name := range sites {
			t.Run(name, func(t *testing.T) {
				original := serviceAdmissionFunction(t, filename, sources[filename], owner)
				guard := systemdAdapterEffectCheck(owner, name)
				for _, ending := range []string{"LF", "CRLF"} {
					t.Run(ending, func(t *testing.T) {
						input := serviceAdmissionClone(sources)
						before := admissionNodeText(original)
						stmt := admissionIndent(guard)
						if name == "unit_publish" || name == "repair_directories" || name == "repair_enable" {
							stmt = "\t" + strings.ReplaceAll(stmt, "\n", "\n\t")
						}
						after := strings.Replace(before, stmt, "", 1)
						if after == before {
							t.Fatal("Missing the named start effect guard")
						}
						input[filename] = admissionMutateFunction(t, sources[filename], owner, func(string) string { return after })
						if ending == "CRLF" {
							input[filename] = strings.ReplaceAll(strings.ReplaceAll(input[filename], "\r\n", "\n"), "\n", "\r\n")
						}
						mutated := serviceAdmissionFunction(t, filename, input[filename], owner)
						if got := systemdAdapterEffectFailures(mutated); !slices.Equal(got, []string{"systemd_" + name}) {
							t.Fatalf("Start effect failures = %v, want only %s", got, name)
						}
					})
				}
			})
		}
	}
}

func maintenanceSystemdRepair(fn *ast.FuncDecl) bool {
	return fn.Name.Name == "RepairEnablement" && updateReceiverName(fn) == "systemdUserAdapter"
}

func maintenanceUnixAdapterCellBinding(fn *ast.FuncDecl) *ast.Ident {
	if fn.Body == nil {
		return nil
	}
	admission := "serviceAdapterAdmission"
	if maintenanceSystemdRepair(fn) {
		admission = "serviceAdapterRepairAdmission"
	}
	for _, statement := range fn.Body.List {
		assignment, ok := statement.(*ast.AssignStmt)
		if !ok || assignment.Tok != token.DEFINE || len(assignment.Lhs) != 4 || len(assignment.Rhs) != 1 {
			continue
		}
		call, ok := assignment.Rhs[0].(*ast.CallExpr)
		if !ok {
			continue
		}
		callee, ok := call.Fun.(*ast.Ident)
		if ok && (callee.Name == admission || (fn.Name.Name == "Remove" && callee.Name == "serviceAdapterRemovalAdmission")) {
			identifier, _ := assignment.Lhs[0].(*ast.Ident)
			return identifier
		}
	}
	return nil
}

func maintenanceUnixAdapterAdmissionOwner(filename string, fn *ast.FuncDecl) string {
	receiverName := updateReceiverName(fn)
	file, known := maintenanceUnixAdapterFiles[receiverName]
	repair := maintenanceSystemdRepair(fn)
	if !known || filename != file || (fn.Name.Name != "Apply" && !repair) || fn.Type.TypeParams != nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return "signature"
	}
	signature, boundary := "func(ctx context.Context, plan ServicePlan) error", maintenanceUnixAdapterBoundaries[receiverName]
	if repair {
		signature, boundary = "func(ctx context.Context, d ServiceDescriptor) (bool, error)", maintenanceSystemdRepairBoundary
	}
	receiver := fn.Recv.List[0]
	if len(receiver.Names) != 1 || receiver.Names[0].Name != "a" || receiver.Names[0].Obj == nil || admissionNodeText(receiver.Type) != "*"+receiverName || admissionNodeText(fn.Type) != signature {
		return "signature"
	}
	want := admissionStatements(boundary)
	if fn.Body == nil || len(fn.Body.List) < len(want) {
		return "position"
	}
	for index, statement := range want {
		if admissionNodeText(fn.Body.List[index]) != statement {
			return "position"
		}
	}
	cell := maintenanceUnixAdapterCellBinding(fn)
	if cell == nil || cell.Obj == nil {
		return "binding"
	}
	binding, ok := cell.Obj.Decl.(*ast.AssignStmt)
	if !ok {
		return "binding"
	}
	fresh, freshOK := binding.Lhs[1].(*ast.Ident)
	unlock, unlockOK := binding.Lhs[2].(*ast.Ident)
	if !freshOK || !unlockOK || fresh.Obj == nil || unlock.Obj == nil {
		return "binding"
	}
	counts := map[string]int{}
	valid := true
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Ident:
			for _, expected := range []*ast.Ident{cell, fresh, unlock} {
				if node.Name == expected.Name {
					counts[expected.Name]++
					valid = valid && node.Obj == expected.Obj
				}
			}
			if node.Name == "serviceAdapterAdmission" || node.Name == "serviceAdapterRepairAdmission" {
				counts["helper"]++
			}
		case *ast.SelectorExpr:
			switch node.Sel.Name {
			case "maintenanceFenceAllows":
				counts["fence"]++
			case "updateLineAllows", "admitStartEffect":
				counts[node.Sel.Name]++
			case "own", "ownExisting":
				valid = false
			}
		case *ast.CallExpr:
			if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "New" {
				valid = false
			}
		case *ast.DeferStmt:
			counts["defer"]++
		case *ast.GoStmt:
			valid = false
		}
		return true
	})
	late, line := 0, 0
	if receiverName == "systemdUserAdapter" {
		late, line = len(systemdAdapterEffectSites[fn.Name.Name]), 1
	}
	if !valid || counts["cell"] != 2+late+line || counts["fresh"] != 2 || counts["unlock"] != 2 || counts["helper"] != 1 || counts["fence"] != 1 || counts["defer"] != 1 ||
		counts["updateLineAllows"] != line || counts["admitStartEffect"] != late {
		return "continuous_hold"
	}
	return ""
}

// Pin the entire small helper independently from production. This fixes the
// order, unchanged contention identity, descriptor binding, and release paths.
const maintenanceUnixAdapterHelperBody = `if owner == "" { return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "owner") }
if err := serviceAdapterConfinementForStep(d.Root, artifactDir, step); err != nil { return nil, ServiceDescriptor{}, nil, err }
cell, err := New(Config{Root: d.Root, Timeout: 60 * time.Second})
if err != nil { return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":root", "unavailable") }
var lock *operationLock
if existingOnly {
 lock, err = serviceAdapterExistingLocks(ctx, cell)
} else {
 lock, err = cell.own(ctx, false)
}
if err != nil {
 if errors.Is(err, ErrLocked) { return nil, ServiceDescriptor{}, nil, err }
 return nil, ServiceDescriptor{}, nil, serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceOwnershipConflict, step+":root", "unavailable"))
}
fresh, err := cell.serviceDescriptorForOwner(ctx, owner)
if err != nil {
 _ = lock.Close()
 return nil, ServiceDescriptor{}, nil, serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "unavailable"))
}
if !reflect.DeepEqual(windowsTaskImmutable(fresh), windowsTaskImmutable(d)) {
 _ = lock.Close()
 return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "stale_identity")
}
return cell, fresh, func() { _ = lock.Close() }, nil`

func maintenanceUnixAdapterAdmissionContract(sources map[string]string) []string {
	var row sourceParses
	defer row.close()
	return row.maintenanceUnixAdapterAdmissionContract(sources)
}

func (row *sourceParses) maintenanceUnixAdapterAdmissionContract(sources map[string]string) []string {
	var failures []string
	for receiver, filename := range maintenanceUnixAdapterFiles {
		file, err := row.parse(filename, strings.ReplaceAll(sources[filename], "\r\n", "\n"), 0)
		if err != nil {
			failures = append(failures, receiver+"_parse")
			continue
		}
		methods := map[string]*ast.FuncDecl{}
		owners, repairs, startEffects := 0, 0, 0
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok {
				ast.Inspect(declaration, func(node ast.Node) bool {
					if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "maintenanceFenceAllows" {
						failures = append(failures, receiver+"_initializer")
					}
					return true
				})
				continue
			}
			if updateReceiverName(fn) == receiver {
				methods[fn.Name.Name] = fn
			}
			if fn.Name.Name == "admitStartEffect" && updateReceiverName(fn) == receiver && receiver == "systemdUserAdapter" {
				startEffects++
				bare := *fn
				bare.Doc = nil
				pin, err := row.admissionReadOnlyParse(filename, "package localcell\n"+systemdAdapterEffectDeclaration)
				if err != nil || admissionNodeText(&bare) != admissionNodeText(pin.Decls[0]) {
					failures = append(failures, "systemd_effect_declaration")
				}
				continue
			}
			if fn.Name.Name == "Apply" && updateReceiverName(fn) == receiver {
				owners++
				if invariant := maintenanceUnixAdapterAdmissionOwner(filename, fn); invariant != "" {
					failures = append(failures, receiver+"_"+invariant)
				}
				if len(updateOrdinaryAdmissions(filename, fn)) != 1 {
					failures = append(failures, receiver+"_admission")
				}
				if receiver == "systemdUserAdapter" {
					failures = append(failures, systemdAdapterEffectFailures(fn)...)
				}
				continue
			}
			if maintenanceSystemdRepair(fn) {
				repairs++
				if maintenanceUnixAdapterAdmissionOwner(filename, fn) != "" || len(updateOrdinaryAdmissions(filename, fn)) != 1 {
					failures = append(failures, receiver+"_repair_admission")
				}
				failures = append(failures, systemdAdapterEffectFailures(fn)...)
				continue
			}
			removalOwner := receiver == "launchdAgentAdapter" && fn.Name.Name == "Remove" && updateReceiverName(fn) == receiver &&
				maintenanceRemovalAdmissionOwner(filename, fn) == ""
			ast.Inspect(fn, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok {
					switch selector.Sel.Name {
					case "maintenanceFenceAllows":
						if !removalOwner {
							failures = append(failures, receiver+"_unexpected_fence")
						}
					case "updateLineAllows", "admitStartEffect":
						failures = append(failures, receiver+"_unexpected_start_effect")
					}
				}
				if identifier, ok := node.(*ast.Ident); ok && (identifier.Name == "serviceAdapterAdmission" || identifier.Name == "serviceAdapterRepairAdmission") {
					failures = append(failures, receiver+"_unexpected_helper")
				}
				return true
			})
		}
		if owners != 1 {
			failures = append(failures, receiver+"_owner_count")
		}
		wantRepairs := 0
		if receiver == "systemdUserAdapter" {
			wantRepairs = 1
			if startEffects != 1 {
				failures = append(failures, "systemd_effect_owner_count")
			}
		}
		if repairs != wantRepairs {
			failures = append(failures, receiver+"_repair_owner_count")
		}
		// Follow receiver method calls from Apply, including cleanup closures.
		// Remove and its stop commands remain outside this reachable subgraph.
		visited := map[string]bool{}
		var visit func(string)
		visit = func(name string) {
			if visited[name] || methods[name] == nil {
				return
			}
			visited[name] = true
			ast.Inspect(methods[name].Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				owner, ok := selector.X.(*ast.Ident)
				if !ok || owner.Name != "a" {
					return true
				}
				if selector.Sel.Name == "bootout" {
					failures = append(failures, receiver+"_stop_cleanup")
				}
				if selector.Sel.Name == "command" {
					for _, argument := range call.Args {
						if text := admissionNodeText(argument); text == `"disable"` || text == `"bootout"` {
							failures = append(failures, receiver+"_stop_cleanup")
						}
					}
				}
				visit(selector.Sel.Name)
				return true
			})
		}
		visit("Apply")
	}
	file, err := row.parse("service_adapter_admission.go", strings.ReplaceAll(sources["service_adapter_admission.go"], "\r\n", "\n"), 0)
	if err != nil {
		failures = append(failures, "helper_parse")
	} else {
		owners := 0
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "serviceAdapterAdmissionForStep" {
				continue
			}
			owners++
			want := admissionStatements(maintenanceUnixAdapterHelperBody)
			if fn.Recv != nil || admissionNodeText(fn.Type) != "func(ctx context.Context, owner string, d ServiceDescriptor, artifactDir, step string, existingOnly bool) (*Cell, ServiceDescriptor, func(), error)" || fn.Body == nil || len(fn.Body.List) != len(want) {
				failures = append(failures, "helper_order")
				continue
			}
			for index, statement := range want {
				if admissionNodeText(fn.Body.List[index]) != statement {
					failures = append(failures, "helper_order")
					break
				}
			}
		}
		if owners != 1 {
			failures = append(failures, "helper_owner_count")
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "maintenanceFenceAllows" {
				failures = append(failures, "helper_fence")
			}
			return true
		})
	}
	sort.Strings(failures)
	return failures
}

func unixServiceDescriptorOwnerSourceContract(t *testing.T) {
	var row sourceParses
	defer row.close()
	t.Helper()
	sources := admissionReadSources(t)
	for _, ending := range []string{"LF", "CRLF"} {
		t.Run("source_"+ending, func(t *testing.T) {
			wrappers, validated, ownerReaders, lockReaders := 0, 0, 0, 0
			ownerCalls, lockOwnerCalls, helperCalls, nativeUIDs := 0, 0, 0, 0
			bodyMatches := func(fn *ast.FuncDecl, source string) bool {
				want := admissionStatements(source)
				if fn.Body == nil || len(fn.Body.List) != len(want) {
					return false
				}
				for index, statement := range want {
					if admissionNodeText(fn.Body.List[index]) != statement {
						return false
					}
				}
				return true
			}
			for filename, source := range sources {
				source = strings.ReplaceAll(source, "\r\n", "\n")
				if ending == "CRLF" {
					source = strings.ReplaceAll(source, "\n", "\r\n")
				}
				file, err := row.parse(filename, source, 0)
				if err != nil {
					t.Fatal("Descriptor source could not parse")
				}
				for _, declaration := range file.Decls {
					fn, _ := declaration.(*ast.FuncDecl)
					owner := ""
					if fn != nil {
						owner = fn.Name.Name
					}
					switch owner {
					case "ServiceDescriptor":
						wrappers++
						if filename != "service_descriptor.go" || updateReceiverName(fn) != "Cell" || !bodyMatches(fn, "return c.serviceDescriptor(context.Background())") {
							t.Fatal("Public descriptor wrapper changed")
						}
					case "serviceDescriptor":
						validated++
						if filename != "service_descriptor.go" || updateReceiverName(fn) != "Cell" || !bodyMatches(fn, `var d ServiceDescriptor
if err := c.validateRoot(false); err != nil { return d, err }
return c.readServiceDescriptor(ctx)`) {
							t.Fatal("Validated descriptor reader changed")
						}
					case "serviceDescriptorForOwner":
						ownerReaders++
						if filename != "service_descriptor.go" || updateReceiverName(fn) != "Cell" || !bodyMatches(fn, `var d ServiceDescriptor
if err := c.validateRoot(false); err != nil { return d, err }
return c.readServiceDescriptorForOwner(ctx, owner)`) {
							t.Fatal("Owner descriptor wrapper changed")
						}
					case "readServiceDescriptor":
						lockReaders++
						if filename != "service_descriptor.go" || updateReceiverName(fn) != "Cell" || !bodyMatches(fn, `return c.readServiceDescriptorForOwner(ctx, "")`) {
							t.Fatal("Lock held descriptor wrapper changed")
						}
					}
					ast.Inspect(declaration, func(node ast.Node) bool {
						if call, ok := node.(*ast.CallExpr); ok {
							if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "serviceDescriptorForOwner" {
								ownerCalls++
								if filename != "service_adapter_admission.go" || owner != "serviceAdapterAdmissionForStep" || admissionNodeText(call) != "cell.serviceDescriptorForOwner(ctx, owner)" {
									t.Fatal("Owner descriptor call escaped admission")
								}
							}
							if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "readServiceDescriptorForOwner" {
								lockOwnerCalls++
								want := `c.readServiceDescriptorForOwner(ctx, "")`
								if owner == "serviceDescriptorForOwner" {
									want = "c.readServiceDescriptorForOwner(ctx, owner)"
								}
								if filename != "service_descriptor.go" || fn == nil || updateReceiverName(fn) != "Cell" || (owner != "serviceDescriptorForOwner" && owner != "readServiceDescriptor") || admissionNodeText(call) != want {
									t.Fatal("Lock held owner descriptor call escaped wrappers")
								}
							}
							if identifier, ok := call.Fun.(*ast.Ident); ok && identifier.Name == "serviceAdapterAdmission" {
								helperCalls++
								if fn == nil || maintenanceUnixAdapterAdmissionOwner(filename, fn) != "" || len(call.Args) != 4 || !leaseWaitOwnContext(fn, call.Args[0]) || admissionNodeText(call.Args[1]) != "a.uid" {
									t.Fatal("Adapter owner call escaped Apply")
								}
							}
						}
						literal, ok := node.(*ast.CompositeLit)
						if !ok {
							return true
						}
						typ := admissionNodeText(literal.Type)
						if typ != "systemdUserAdapter" && typ != "launchdAgentAdapter" {
							return true
						}
						for _, element := range literal.Elts {
							pair, ok := element.(*ast.KeyValueExpr)
							if !ok || admissionNodeText(pair.Key) != "uid" {
								continue
							}
							nativeUIDs++
							if (typ == "systemdUserAdapter" && filename != "service_systemd_linux.go") || (typ == "launchdAgentAdapter" && filename != "service_launchd_darwin.go") {
								t.Fatal("Adapter owner assignment escaped native constructor")
							}
						}
						return true
					})
				}
			}
			if wrappers != 1 || validated != 1 || ownerReaders != 1 || lockReaders != 1 || ownerCalls != 1 || lockOwnerCalls != 2 || helperCalls != 2 || nativeUIDs != 2 {
				t.Fatal("Descriptor source owner inventory changed")
			}
		})
	}
}

func TestUnixServiceMaintenanceAdmissionSourceContract(t *testing.T) {
	sources := admissionReadSources(t)
	for _, ending := range []string{"LF", "CRLF"} {
		t.Run(ending, func(t *testing.T) {
			input := serviceAdmissionClone(sources)
			for name, source := range input {
				input[name] = strings.ReplaceAll(source, "\r\n", "\n")
				if ending == "CRLF" {
					input[name] = strings.ReplaceAll(input[name], "\n", "\r\n")
				}
			}
			if failures := maintenanceUnixAdapterAdmissionContract(input); len(failures) != 0 {
				t.Fatalf("Unix admission source invariants failed %v", failures)
			}
		})
	}
	statement := func(source string) string { return admissionIndent(admissionStatements(source)[0]) }
	gate := statement(maintenanceUnixAdapterFence)
	mutable := statement(`if !reflect.DeepEqual(fresh, d) { return serviceSystemdError(ErrServiceOwnershipConflict, "apply:descriptor", "stale_plan") }`)
	type mutation struct {
		name, filename, owner, invariant string
		change                           func(string) string
	}
	var fixtures []mutation
	for receiver, filename := range maintenanceUnixAdapterFiles {
		replace := func(old, replacement string) func(string) string {
			return func(body string) string { return strings.Replace(body, old, replacement, 1) }
		}
		appendFixture := func(name, invariant string, change func(string) string) {
			fixtures = append(fixtures, mutation{receiver + "_" + name, filename, "Apply", receiver + "_" + invariant, change})
		}
		appendFixture("missing_fence", "position", replace(gate, ""))
		appendFixture("positive_generation", "position", replace("ctx, 0)", "ctx, 1)"))
		appendFixture("variable_generation", "position", replace("ctx, 0)", "ctx, generation)"))
		appendFixture("discarded_error", "position", replace(gate, "_ = cell.maintenanceFenceAllows(0)"))
		appendFixture("cell_receiver", "position", replace("cell.maintenanceFenceAllows", "c.maintenanceFenceAllows"))
		appendFixture("helper_wrong_owner", "position", replace("serviceAdapterAdmission(ctx, a.uid", "serviceAdapterAdmission(ctx, other"))
		appendFixture("helper_wrong_directory", "position", replace("serviceAdapterAdmission(ctx, a.uid, d, a.", "serviceAdapterAdmission(ctx, a.uid, d, other."))
		appendFixture("missing_defer", "position", replace("defer unlock()", ""))
		appendFixture("wrong_receiver", "owner_count", replace("*"+receiver, "*OtherAdapter"))
		appendFixture("wrong_parameter", "signature", replace("plan ServicePlan", "plan OtherPlan"))
		appendFixture("named_result", "signature", replace(") error {", ") (result error) {"))
		appendFixture("discarded_admission_error", "position", replace(statement("if err != nil { return err }"), statement("if err != nil { return nil }")))
		appendFixture("fence_method_value", "position", replace(gate, "check := cell.maintenanceFenceAllows; _ = check"))
		appendFixture("fence_alias", "position", replace(gate, "alias := cell; if err := alias.maintenanceFenceAllows(0); err != nil { return err }"))
		appendFixture("fence_free_wrapper", "position", replace(gate, "if err := checkFence(cell); err != nil { return err }"))
		appendFixture("manager_before_fence", "position", replace(gate, "_, _ = a.command(ctx, manager, command)\n"+gate))
		appendFixture("file_before_fence", "position", replace(gate, "_, _ = os.OpenFile(path, flags, mode)\n"+gate))

		appendFixture("mutable_before_fence", "position", func(body string) string {
			body = strings.Replace(body, mutable, "", 1)
			return strings.Replace(body, gate, mutable+"\n"+gate, 1)
		})
		appendFixture("missing_mutable", "position", replace(mutable, ""))
		appendFixture("before_privilege", "position", func(body string) string {
			block := strings.ReplaceAll(maintenanceUnixAdapterBlock, "ARTIFACT", "unitDir")
			if receiver == "launchdAgentAdapter" {
				block = strings.ReplaceAll(maintenanceUnixAdapterBlock, "ARTIFACT", "agentDir")
			}
			for _, text := range admissionStatements(block) {
				body = strings.Replace(body, admissionIndent(text), "", 1)
			}
			return strings.Replace(body, "{", "{\n"+block, 1)
		})
		appendFixture("after_directory_creation", "position", func(body string) string {
			return strings.Replace(body, gate, `if err := a.inspectDirectories(true); err != nil { return err }`+"\n"+gate, 1)
		})
		for _, extra := range []struct{ name, text string }{
			{"early_unlock", "unlock()"},
			{"cell_alias", "alias := cell; _ = alias"},
			{"fresh_alias", "alias := fresh; _ = alias"},
			{"cell_reassigned", "cell = other"},
			{"fresh_captured", "_ = func() { _ = fresh }"},
			{"second_helper", "_, _, _, _ = serviceAdapterAdmission(ctx, a.uid, d, outside)"},
			{"second_lock", "_, _ = other.own(context.Background(), false)"},
			{"second_cell", "_, _ = New(Config{})"},
			{"late_fence", "_ = cell.maintenanceFenceAllows(0)"},
		} {
			appendFixture(extra.name, "continuous_hold", func(body string) string {
				return strings.TrimSuffix(body, "}") + "\n" + extra.text + "\n}"
			})
		}
		for _, method := range []string{"Remove", "Plan", "Inspect"} {
			for _, extra := range []struct{ name, text, invariant string }{
				{"fence", "_ = cell.maintenanceFenceAllows(0)", "unexpected_fence"},
				{"helper", "_, _, _, _ = serviceAdapterAdmission(ctx, a.uid, d, outside)", "unexpected_helper"},
			} {
				fixtures = append(fixtures, mutation{receiver + "_" + method + "_" + extra.name, filename, method, receiver + "_" + extra.invariant, func(body string) string {
					return strings.Replace(body, "{", "{\n"+extra.text, 1)
				}})
			}
		}
		fixtures = append(fixtures, mutation{receiver + "_cleanup_stop", filename, "cleanupPartial", receiver + "_stop_cleanup", func(body string) string {
			return strings.Replace(body, "{", "{\n_, _ = a.command(ctx, manager, \"disable\")", 1)
		}})
		if receiver == "launchdAgentAdapter" {
			appendFixture("owned_before_admission", "position", func(body string) string {
				owned := statement("if owned { return nil }")
				body = strings.Replace(body, owned, "", 1)
				return strings.Replace(body, "cell, fresh, unlock, err :=", owned+"\ncell, fresh, unlock, err :=", 1)
			})
			fixtures = append(fixtures, mutation{receiver + "_cleanup_bootout", filename, "cleanupPartial", receiver + "_stop_cleanup", func(body string) string {
				return strings.Replace(body, "{", "{\n_ = a.bootout(ctx, d)", 1)
			}})
		}
	}
	for _, extra := range []struct{ name, old, replacement string }{
		{"helper_owner_missing", statement(`if owner == "" { return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "owner") }`), ""},
		{"helper_confinement_missing", statement(`if err := serviceAdapterConfinementForStep(d.Root, artifactDir, step); err != nil { return nil, ServiceDescriptor{}, nil, err }`), ""},
		{"helper_double_new", "cell, err := New", "_, _ = New(Config{})\ncell, err := New"},
		{"helper_no_lock", "lock, err = cell.own(ctx, false)", "lock, err = fakeLock, fakeError"},
		{"helper_positive_own", "cell.own(ctx, false)", "cell.own(ctx, true)"},
		{"helper_wrapped_contention", "if errors.Is(err, ErrLocked) {\n\t\t\treturn nil, ServiceDescriptor{}, nil, err", "if errors.Is(err, ErrLocked) {\n\t\t\treturn nil, ServiceDescriptor{}, nil, ErrServiceOwnershipConflict"},
		{"helper_public_reader", "cell.serviceDescriptorForOwner(ctx, owner)", "cell.ServiceDescriptor()"},
		{"helper_no_immutable", statement(`if !reflect.DeepEqual(windowsTaskImmutable(fresh), windowsTaskImmutable(d)) { _ = lock.Close(); return nil, ServiceDescriptor{}, nil, serviceSystemdError(ErrServiceOwnershipConflict, step+":descriptor", "stale_identity") }`), ""},
		{"helper_missing_failure_release", "_ = lock.Close()", "_ = lock"},
		{"helper_return_other_cell", "return cell, fresh, func()", "return other, fresh, func()"},
		{"helper_write", "cell, err := New", "_ = os.Remove(path)\ncell, err := New"},
		{"helper_manager", "cell, err := New", "_, _ = a.command(ctx)\ncell, err := New"},
		{"helper_fence", "fresh, err :=", "_ = cell.maintenanceFenceAllows(0)\nfresh, err :="},
	} {
		fixtures = append(fixtures, mutation{extra.name, "service_adapter_admission.go", "serviceAdapterAdmissionForStep", "helper_order", func(body string) string {
			return strings.Replace(body, extra.old, extra.replacement, 1)
		}})
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			original := admissionNodeText(serviceAdmissionFunction(t, fixture.filename, sources[fixture.filename], fixture.owner))
			changed := fixture.change(original)
			if changed == original {
				t.Fatal("Unix source mutation missed its raising site")
			}
			for _, ending := range []string{"LF", "CRLF"} {
				t.Run(ending, func(t *testing.T) {
					input := serviceAdmissionClone(sources)
					input[fixture.filename] = admissionMutateFunction(t, sources[fixture.filename], fixture.owner, func(string) string { return changed })
					if ending == "CRLF" {
						input[fixture.filename] = strings.ReplaceAll(strings.ReplaceAll(input[fixture.filename], "\r\n", "\n"), "\n", "\r\n")
					}
					failures := maintenanceUnixAdapterAdmissionContract(input)
					for _, failure := range failures {
						if strings.Contains(failure, "parse") {
							t.Fatal("Unix source mutation is not parse valid")
						}
					}
					if !containsAdmissionFailure(failures, fixture.invariant) {
						t.Fatalf("Unix source mutation missed invariant %s", fixture.invariant)
					}
					if fixture.owner == "Apply" && strings.Contains(changed, "maintenanceFenceAllows") {
						guardInput := map[string]string{"update_fence.go": serviceAdmissionFoundation, fixture.filename: input[fixture.filename]}
						if len(updateFoundationViolations(guardInput)) == 0 {
							t.Fatal("Unix source mutation escaped foundation guard")
						}
					}
				})
			}
		})
	}
}

// The guards that keep a lease cut ask the helper whether the cut is the
// operation's own: a guard on the cut's type alone fails this pin. A
// declaration's guards are listed in source order.
var serviceAdapterCutGuards = map[string]string{
	"service_systemd_adapter.go:systemdUserAdapter.Inspect": `if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil { return ServiceObservation{}, cut }`,
	"service_systemd_adapter.go:systemdUserAdapter.Apply": `if created != nil && serviceAdapterReadFailure(ctx, primary, nil) == nil {
 if cleanupErr := a.cleanupPartial(ctx, d, created); cleanupErr != nil { return errors.Join(primary, cleanupErr) }
}`,
	"service_systemd_adapter.go:systemdUserAdapter.Remove": `if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil { return cut }`,
	"service_launchd.go:launchdAgentAdapter.Remove": `if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil { return cut }
if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil { return cut }`,
	// LC-LEASE-2E5: launchd's plist reads; a cut is never an observation or evidence of absence.
	"service_launchd.go:launchdAgentAdapter.Inspect":        `if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil { return ServiceObservation{}, cut }`,
	"service_launchd.go:launchdAgentAdapter.cleanupPartial": `if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil { return cut }`,
}

func serviceAdapterCutGuardContract(sources map[string]string) []string {
	var row sourceParses
	defer row.close()
	sites := map[string][]string{}
	for _, filename := range maintenanceUnixAdapterFiles {
		file, err := row.parse(filename, strings.ReplaceAll(sources[filename], "\r\n", "\n"), 0)
		if err != nil {
			return []string{filename + ":parse"}
		}
		for _, declaration := range file.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				ast.Inspect(fn, func(node ast.Node) bool {
					if guard, ok := node.(*ast.IfStmt); ok {
						condition := admissionNodeText(guard.Cond)
						if guard.Init != nil {
							condition = admissionNodeText(guard.Init) + "; " + condition
						}
						if strings.Contains(condition, "serviceAdapterReadFailure(") {
							key := filename + ":" + updateReceiverName(fn) + "." + fn.Name.Name
							sites[key] = append(sites[key], admissionNodeText(guard))
						}
					}
					return true
				})
			}
		}
	}
	var failures []string
	for key, want := range serviceAdapterCutGuards {
		// A pin that does not parse lists nothing and must not match a declaration without guards.
		if expected := admissionStatements(want); len(expected) == 0 || !slices.Equal(sites[key], expected) {
			failures = append(failures, key)
		}
		delete(sites, key)
	}
	for key := range sites {
		failures = append(failures, key)
	}
	sort.Strings(failures)
	return failures
}

func TestServiceAdapterCutGuardSourceContract(t *testing.T) {
	sources := admissionReadSources(t)
	for _, fixture := range []struct{ name, filename, old, replacement, invariant string }{
		{"none", "", "", "", ""},
		{"inspect_type_only", "service_systemd_adapter.go", "if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {\n\t\t\treturn ServiceObservation{}, cut\n\t\t}", "if serviceLeaseCut(err) {\n\t\t\treturn ServiceObservation{}, err\n\t\t}", "systemdUserAdapter.Inspect"},
		{"cleanup_type_only", "service_systemd_adapter.go", "created != nil && serviceAdapterReadFailure(ctx, primary, nil) == nil {", "created != nil && !serviceLeaseCut(primary) {", "systemdUserAdapter.Apply"},
		{"cleanup_on_own_cut", "service_systemd_adapter.go", "created != nil && serviceAdapterReadFailure(ctx, primary, nil) == nil {", "created != nil {", "systemdUserAdapter.Apply"},
		{"systemd_host_type_only", "service_systemd_adapter.go", "if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {\n\t\t\treturn cut\n\t\t}", "if serviceLeaseCut(err) {\n\t\t\treturn err\n\t\t}", "systemdUserAdapter.Remove"},
		{"launchd_plist_type_only", "service_launchd.go", "if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {\n\t\treturn cut\n\t}\n\tif err != nil || identity == nil", "if serviceLeaseCut(err) {\n\t\treturn err\n\t}\n\tif err != nil || identity == nil", "launchdAgentAdapter.Remove"},
		{"launchd_inspect_type_only", "service_launchd.go", "if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {\n\t\t\treturn ServiceObservation{}, cut", "if serviceLeaseCut(err) {\n\t\t\treturn ServiceObservation{}, err", "launchdAgentAdapter.Inspect"},
		{"launchd_cleanup_type_only", "service_launchd.go", "if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {\n\t\t// Nor", "if serviceLeaseCut(err) {\n\t\t// Nor", "launchdAgentAdapter.cleanupPartial"},
		{"launchd_host_type_only", "service_launchd.go", "if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {\n\t\t\treturn cut\n\t\t}", "if serviceLeaseCut(err) {\n\t\t\treturn err\n\t\t}", "launchdAgentAdapter.Remove"},
	} {
		for _, ending := range []string{"LF", "CRLF"} {
			t.Run(fixture.name+"/"+ending, func(t *testing.T) {
				input := serviceAdmissionClone(sources)
				for name, source := range input {
					input[name] = strings.ReplaceAll(source, "\r\n", "\n")
				}
				if fixture.filename != "" {
					if strings.Count(input[fixture.filename], fixture.old) != 1 {
						t.Fatal("adapter cut guard mutation missed its raising site")
					}
					input[fixture.filename] = strings.Replace(input[fixture.filename], fixture.old, fixture.replacement, 1)
				}
				for name, source := range input {
					if ending == "CRLF" {
						input[name] = strings.ReplaceAll(source, "\n", "\r\n")
					}
				}
				failures := serviceAdapterCutGuardContract(input)
				if fixture.invariant == "" && len(failures) != 0 {
					t.Fatalf("adapter cut guards changed %v", failures)
				}
				if fixture.invariant != "" && (len(failures) != 1 || failures[0] != fixture.filename+":"+fixture.invariant) {
					t.Fatalf("adapter cut guard mutation escaped %v", failures)
				}
			})
		}
	}
}

// The six removal-drain guards (LC-LEASE-2E5): each adapter's Remove returns
// its drain's failure through the helper that keeps only the operation's own
// cut, from the hook and from the built-in drain. They are return statements,
// which the cut-guard pin above does not see, and no row tells a systemd Remove
// that runs on after a cut drain from one that stops: its next read of the same
// host lock is cut again. So the statements are pinned whole. A guard that lets
// Remove go on after a cut, keeps a cut by its type alone, returns the fixed
// refusal for every failure or detaches the drain from the operation's context
// changes one of them.
const serviceUnixDrainGuards = `if err := a.drain(ctx, d); err != nil { return serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceRemovalFailed, "remove:host_exit", "host_exit_failed")) }
if err := cell.exitServiceHostForRemoval(ctx); err != nil { return serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceRemovalFailed, "remove:host_exit", "host_exit_failed")) }`

var serviceAdapterDrainGuards = map[string]string{
	"service_systemd_adapter.go:systemdUserAdapter.Remove": strings.Replace(serviceUnixDrainGuards,
		`if err := cell.exitServiceHostForRemoval(ctx); err != nil { return`,
		`if err := cell.exitServiceHostForRemoval(ctx); err != nil { if errors.Is(err, ErrRemovalBlocked) { return err }; return`, 1),
	"service_launchd.go:launchdAgentAdapter.Remove": serviceUnixDrainGuards,
	"service_windows_task.go:windowsLogonTaskAdapter.Remove": `if err := a.drain(ctx, d); err != nil { return serviceAdapterReadFailure(ctx, err, windowsTaskError(ErrServiceRemovalFailed, "remove:host_exit", 0, "host_exit_failed")) }
if err := cell.exitServiceHostForRemoval(ctx); err != nil { return serviceAdapterReadFailure(ctx, err, windowsTaskError(ErrServiceRemovalFailed, "remove:host_exit", 0, "host_exit_failed")) }`,
}

func serviceAdapterDrainGuardContract(sources map[string]string) []string {
	var row sourceParses
	defer row.close()
	var failures []string
	for key, want := range serviceAdapterDrainGuards {
		filename, declaration, _ := strings.Cut(key, ":")
		file, err := row.parse(filename, strings.ReplaceAll(sources[filename], "\r\n", "\n"), 0)
		if err != nil {
			return []string{filename + ":parse"}
		}
		var got []string
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && updateReceiverName(fn)+"."+fn.Name.Name == declaration {
				ast.Inspect(fn, func(node ast.Node) bool {
					if guard, ok := node.(*ast.IfStmt); ok && guard.Init != nil {
						if call := admissionNodeText(guard.Init); strings.Contains(call, "a.drain(") || strings.Contains(call, "exitServiceHostForRemoval(") {
							got = append(got, admissionNodeText(guard))
						}
					}
					return true
				})
			}
		}
		if expected := admissionStatements(want); len(expected) != 2 || !slices.Equal(got, expected) {
			failures = append(failures, key)
		}
	}
	sort.Strings(failures)
	return failures
}

func TestServiceAdapterDrainGuardSourceContract(t *testing.T) {
	sources := admissionReadSources(t)
	const systemd, launchd, task = "service_systemd_adapter.go", "service_launchd.go", "service_windows_task.go"
	const hook, builtin = "if err := a.drain(ctx, d); err != nil {", "if err := cell.exitServiceHostForRemoval(ctx); err != nil {"
	const removalCause = "\n\t\t\tif errors.Is(err, ErrRemovalBlocked) {\n\t\t\t\treturn err\n\t\t\t}"
	const kept, typeOnly = "\n\t\t\treturn serviceAdapterReadFailure(ctx, err, ", "\n\t\t\treturn serviceReadFailure(err, "
	for _, fixture := range []struct{ name, filename, old, replacement, invariant string }{
		{"none", "", "", "", ""},
		{"systemd_builtin_runs_on", systemd, builtin, "if err := cell.exitServiceHostForRemoval(ctx); err != nil && !serviceContextLeaseCut(ctx, err) {", "systemdUserAdapter.Remove"},
		{"launchd_builtin_runs_on", launchd, builtin, "if err := cell.exitServiceHostForRemoval(ctx); err != nil && !serviceContextLeaseCut(ctx, err) {", "launchdAgentAdapter.Remove"},
		{"task_builtin_runs_on", task, builtin, "if err := cell.exitServiceHostForRemoval(ctx); err != nil && !serviceContextLeaseCut(ctx, err) {", "windowsLogonTaskAdapter.Remove"},
		{"systemd_hook_runs_on", systemd, hook, "if err := a.drain(ctx, d); err != nil && !serviceContextLeaseCut(ctx, err) {", "systemdUserAdapter.Remove"},
		{"systemd_builtin_detached", systemd, builtin, "if err := cell.exitServiceHostForRemoval(context.Background()); err != nil {", "systemdUserAdapter.Remove"},
		{"systemd_builtin_type_only", systemd, builtin + removalCause + kept, builtin + removalCause + typeOnly, "systemdUserAdapter.Remove"},
		{"launchd_builtin_type_only", launchd, builtin + kept, builtin + typeOnly, "launchdAgentAdapter.Remove"},
		{"task_builtin_type_only", task, builtin + kept, builtin + typeOnly, "windowsLogonTaskAdapter.Remove"},
		{"systemd_builtin_fixed", systemd, builtin + removalCause + kept + "serviceSystemdError(", builtin + removalCause + "\n\t\t\treturn (serviceSystemdError(", "systemdUserAdapter.Remove"},
		{"systemd_builtin_hides_removal_blocker", systemd, builtin + removalCause, builtin, "systemdUserAdapter.Remove"},
		{"systemd_builtin_removed", systemd, builtin, "if false {", "systemdUserAdapter.Remove"},
	} {
		for _, ending := range []string{"LF", "CRLF"} {
			t.Run(fixture.name+"/"+ending, func(t *testing.T) {
				input := serviceAdmissionClone(sources)
				for name, source := range input {
					input[name] = strings.ReplaceAll(source, "\r\n", "\n")
				}
				if fixture.filename != "" {
					if strings.Count(input[fixture.filename], fixture.old) != 1 {
						t.Fatal("removal drain guard mutation missed its raising site")
					}
					input[fixture.filename] = strings.Replace(input[fixture.filename], fixture.old, fixture.replacement, 1)
				}
				if ending == "CRLF" {
					for name, source := range input {
						input[name] = strings.ReplaceAll(source, "\n", "\r\n")
					}
				}
				failures := serviceAdapterDrainGuardContract(input)
				if fixture.invariant == "" && len(failures) != 0 {
					t.Fatalf("removal drain guards changed %v", failures)
				}
				if fixture.invariant != "" && (len(failures) != 1 || failures[0] != fixture.filename+":"+fixture.invariant) {
					t.Fatalf("removal drain guard mutation escaped %v", failures)
				}
			})
		}
	}
}
