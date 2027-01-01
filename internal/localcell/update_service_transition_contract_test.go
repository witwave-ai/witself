package localcell

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This is a whole-body pin, not a search for an admission anywhere in a branch.
const maintenanceTransitionSetterBody = `d, err := c.serviceDescriptor(ctx)
if err != nil { return err }
if d.Faulted && state == "running" { return ErrServiceDesiredState }
if state == "running" {
 if d.DesiredState == "maintenance" { return ErrServiceDesiredState }
 if _, err := os.Lstat(c.path("service", "transition.json")); !errors.Is(err, os.ErrNotExist) { return ErrServiceDesiredState }
 ` + maintenanceReleasedAdmissionStatement + `
 ` + linuxStartUpdateLineAdmissionStatement + `
}
d.DesiredState, d.Revision = state, d.Revision+1
return c.writeServiceDescriptor(d)`

const removalStoppedGuard = `if err := c.RemovalAllows(ctx); err != nil { return err }`

var maintenanceTransitionCallerPrefixes = map[string]string{
	"SetServiceDesiredState": `if !validServiceDesiredState(state) { return ErrServiceDesiredState }
if err := ctx.Err(); err != nil { return err }
lock, err := c.own(ctx, false)
if err != nil { return err }
defer func() { _ = lock.Close() }()
return c.setServiceDesiredStateLocked(ctx, state)`,
	"setServiceDesiredStateForRemoval": `if !guardedRemoval(ctx) || ctx.Err() != nil { return c.SetServiceDesiredState(ctx, "stopped") }
lock, err := c.own(ctx, false)
if err != nil { return err }
defer func() { _ = lock.Close() }()
c.serviceDescriptorBoundary("removal_stopped", ServiceDescriptor{})
` + removalStoppedGuard + `
return c.setServiceDesiredStateLocked(ctx, "stopped")`,
	"stopWithServiceFence": `ctx, cancel := c.serviceShutdownDeadline(ctx)
defer cancel()
lock, err := c.own(context.Background(), false)
if err != nil { return err }
defer func() { _ = lock.Close() }()
return c.stopWithServiceFenceLocked(ctx, fence)`,
	"stopWithServiceFenceLocked": `	if fence {
		if err := c.setServiceDesiredStateLocked(context.Background(), "stopped"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	m, err := readManifest(context.Background(), c.cfg.Root)
	if err != nil {
		return err
	}
	if err := c.verifyAll(context.Background()); err != nil {
		return err
	}
	if err := c.layout(); err != nil {
		return err
	}
	progress, err := c.readJournal(context.Background())
	if err != nil {
		return err
	}
	if progress.pending != nil && progress.pending.Operation == "update" {
		if err := c.syncLifecycleJournalPrefix(context.Background(), progress); err != nil {
			return err
		}
		return c.stopAll(ctx)
	}
	if err := c.begin(context.Background(), "stop"); err != nil {
		return err
	}
	if err := c.step(context.Background(), "stop", "stop", func() error { return c.stopAll(ctx) }); err != nil {
		return err
	}
	return c.finish(context.Background(), m, "stop")`,
	"Remove": `ctx, cancel := c.serviceShutdownDeadline(ctx)
defer cancel()
if err := c.exitServiceHostForRemoval(ctx); err != nil { return err }
lock, err := c.ownExisting(context.Background())
if err != nil { return err }
defer func() { _ = lock.Close() }()
` + maintenanceAdmissionStatement + `
if err := c.setServiceDesiredStateLocked(context.Background(), "stopped"); err != nil && !errors.Is(err, os.ErrNotExist) { return err }`,
}

// The fault repair adds one writer of the service record and one function that
// retires a cut write. The hold-specific write paths are pinned whole.
const serviceRepairFile = "service_repair_linux.go"

var serviceRepairPins = map[string]string{
	"repairedDescriptor": `func repairedDescriptor(d ServiceDescriptor) ServiceDescriptor {
	d.Faulted, d.Revision, d.RepairRevision = false, d.Revision+1, d.RepairRevision+1
	return d
}`,
	"retireServiceTransition": `func (c *Cell) retireServiceTransition() error {
	if err := removePrivateFile(c.path("service", "transition.json")); err != nil {
		return err
	}
	return syncDirectory(c.path("service"))
}`,
	"clearServiceFault": `func (c *Cell) clearServiceFault(host *lockfile.Guard, decided faultRecords) (faultRecords, faultRepairRefusal) {
	lock, err := c.holdExistingLocks()
	if errors.Is(err, os.ErrNotExist) {
		return decided, faultRepairRefusal{reason: FaultStateUnreadable, record: "owner_lock"}
	}
	if err != nil {
		return decided, faultRepairRefusal{reason: FaultOperationOpen}
	}
	defer func() { _ = lock.Close() }()
	records, unreadable := c.readFaultRecords()
	if records.faulted && records.changed(decided) {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	if records.changed(decided) && !records.faulted && unreadable == "transition" {
		return records, faultRepairRefusal{reason: FaultNone}
	}
	if unreadable != "" {
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	if !records.faulted {
		return records, faultRepairRefusal{reason: FaultNone}
	}
	if host.Revalidate(context.Background()) != nil {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	m, progress, unreadable := c.readRepairState(records.descriptor)
	if unreadable != "" {
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	if faultRepairPendingOperation(progress) {
		return records, faultRepairRefusal{reason: FaultOperationOpen, unfinished: true}
	}
	if records.descriptor.DesiredState == "maintenance" || c.repairMaintenanceAdmission() != nil ||
		repairOperationOpen(m, progress) || progress.pending != nil || progress.tornTail {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	if !repairAdvances(*records.descriptor) {
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	if records.transition != nil && (!decided.repairPending() || !records.repairPending()) {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	if c.proveStopped(context.Background()) != nil {
		return records, faultRepairRefusal{reason: FaultNotStopped}
	}
	d := repairedDescriptor(*records.descriptor)
	if c.writeServiceDescriptor(d) != nil {
		records, _ = c.readFaultRecords() // it can fail on either side of the published record
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	return records, faultRepairRefusal{reason: FaultRepaired}
}`,
	"recover": `func (r *faultRepair) recover(parent context.Context, host *lockfile.Guard) (faultRepairRefusal, error) {
	c := r.stop
	ctx, cancel := c.deadline(parent)
	defer cancel()
	return r.holdStep(host, func(progress journalProgress, journalErr error) error {
		m, manifestErr := readManifest(context.Background(), c.cfg.Root)
		if manifestErr != nil && !errors.Is(manifestErr, os.ErrNotExist) {
			return manifestErr
		}
		if m != nil && m.PrincipalLayoutVersion != 0 {
			selected, selectedCancel := context.WithTimeout(parent, c.readinessTimeout("server", m))
			defer selectedCancel()
			ctx = selected
		}
		if err := c.repairMaintenanceAdmission(); err != nil {
			return err
		}
		if journalErr != nil {
			return journalErr
		}
		if m != nil && m.Cleanup != nil && progress.pending != nil {
			return errors.New("mismatched local cell journal operation")
		}
		if err := c.discardJournalTail(context.Background(), progress, &r.JournalTailDiscarded); err != nil {
			return err
		}
		pending := progress.pending
		if pending == nil {
			return nil
		}
		// Recovery can act on a process before its first journal append.
		if err := c.syncLifecycleJournalPrefix(context.Background(), progress); err != nil {
			return err
		}
		if pending.Operation == "start" && pending.Step == "postgres" {
			if err := c.recoverPostgresRecord(context.Background()); err != nil {
				return err
			}
		}
		if err := c.verifyAll(context.Background()); err != nil {
			return err
		}
		if err := c.step(context.Background(), pending.Operation, "revert_stop", func() error { return c.stopAll(ctx) }); err != nil {
			return err
		}
		if m != nil {
			if progress.installComplete(m) {
				m.Installed = true
			}
			m.LastOperation = "repair"
			if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
				return err
			}
		}
		return c.journal(context.Background(), pending.Operation, "operation", "done")
	})
}`,
	"settle": `func (r *faultRepair) settle(ctx context.Context, host *lockfile.Guard) faultRepairRefusal {
	c := r.cell
	refusal, err := r.holdStep(host, func(journalProgress, error) error {
		recorded := c.bootRecords()
		err := c.reconcileServiceBootLocked(context.Background())
		r.StaleBootRecordsRemoved = recorded != c.bootRecords()
		r.StepsTaken, r.MayHaveChanged = true, true
		return err
	})
	if refusal.reason != "" {
		return refusal
	}
	if err != nil {
		return r.unsettled(err)
	}
	r.reach("boot_settled")
	refusal, err = r.recover(ctx, host)
	if refusal.reason != "" {
		return refusal
	}
	if err != nil {
		return r.unsettled(err)
	}
	r.reach("repaired")
	ctx, cancel := r.stop.serviceShutdownDeadline(ctx)
	defer cancel()
	refusal, err = r.holdStep(host, func(journalProgress, error) error {
		// The ordinary stop body includes layout creation for its other callers.
		// Fault repair requires that layout to exist under this owner hold.
		for _, name := range []string{"spool", "run", "journal", "logs", "tmp", "home"} {
			if err := privateDir(r.stop.path(name), false); err != nil {
				return err
			}
		}
		return r.stop.stopWithServiceFenceLocked(ctx, false)
	})
	if err != nil {
		return r.unsettled(err)
	}
	return refusal
}`,
}

// Every mention of the cut write's name, by declaration, with the call that
// takes it. Only the first writer and the one retirement function remove it.
var serviceTransitionMentions = map[string][]string{
	"checkpoint.go:(*Cell).admitCheckpoint":                      {"os.Lstat"},
	"drill_config_admission.go:(*Cell).drillSourceIntent":        {"drillSourceNameMatches"},
	"reinstall.go:(*Cell).reinstallServiceFence":                 {"os.Lstat"},
	"service_descriptor.go:(*Cell).commitServiceFault":           {"os.Lstat"},
	"service_descriptor.go:(*Cell).serviceStartFence":            {"os.Lstat"},
	"service_descriptor.go:(*Cell).setServiceDesiredStateLocked": {"os.Lstat"},
	"service_descriptor.go:(*Cell).writeServiceDescriptor":       {"removePrivateFile", "writeAtomic"},
	serviceRepairFile + ":(*Cell).readFaultRecords":              {"c.readFaultRecord"},
	serviceRepairFile + ":(*Cell).retireServiceTransition":       {"removePrivateFile"},
	serviceRepairFile + ":(*faultRepair).decide":                 {"os.Lstat"},
}

func serviceRepairPinned(fn *ast.FuncDecl) bool {
	var row sourceParses
	defer row.close()
	bare := *fn
	bare.Doc = nil
	file, err := row.parse("pin.go", "package localcell\n"+serviceRepairPins[fn.Name.Name], 0)
	return err == nil && len(file.Decls) == 1 && admissionNodeText(&bare) == admissionNodeText(file.Decls[0])
}

// Local walks use only their file and fixed pins. Retain all occurrences
// (including repeated owners) and let the package checks compare totals.
type serviceRetirementSummary struct {
	mentions        map[string][]string
	pinned, callers map[string]int
	failures        []string
}

type serviceTransitionSummary struct {
	counts, ownerCounts map[string]int
	setterOwners        int
	failures            []string
}

// serviceTransitionRetirementContract inventories every production mention of
// transition.json, so a removal under a new name or in a new function fails
// even where no removal primitive takes the literal.
func serviceTransitionRetirementContract(sources map[string]string) []string {
	var row sourceParses
	defer row.close()
	return row.serviceTransitionRetirementContract(sources)
}

func (row *sourceParses) serviceTransitionRetirementContract(sources map[string]string) []string {
	var failures []string
	mentions := map[string][]string{}
	pinned := map[string]int{}
	callers := map[string]int{}
	for filename, source := range sources {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		p := row.admissionEntry(filename, strings.ReplaceAll(source, "\r\n", "\n"))
		if p.err != nil {
			failures = append(failures, filename+"_parse")
			continue
		}
		p.retirementOnce.Do(func() {
			file := p.file
			var failures []string
			mentions := map[string][]string{}
			pinned, callers := map[string]int{}, map[string]int{}
			for _, declaration := range file.Decls {
				owner := filename + ":initializer"
				if fn, ok := declaration.(*ast.FuncDecl); ok {
					owner = filename + ":" + fn.Name.Name
					if receiver := updateReceiverName(fn); receiver != "" {
						owner = filename + ":(*" + receiver + ")." + fn.Name.Name
					}
					if _, pin := serviceRepairPins[fn.Name.Name]; pin {
						pinned[fn.Name.Name]++
						if filename != serviceRepairFile || !serviceRepairPinned(fn) {
							failures = append(failures, fn.Name.Name+"_declaration")
						}
					}
				}
				var calls []*ast.CallExpr
				ast.Inspect(declaration, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.CallExpr:
						calls = append(calls, node)
					case *ast.Ident:
						if fn, ok := declaration.(*ast.FuncDecl); node.Name == "retireServiceTransition" && (!ok || node != fn.Name) {
							callers[owner]++
						}
					case *ast.BasicLit:
						value, err := strconv.Unquote(node.Value)
						if node.Kind != token.STRING || err != nil || !strings.Contains(value, "transition.json") {
							break
						}
						use := "other"
						for _, call := range calls { // the innermost call that is not the path itself
							if call.Pos() < node.Pos() && node.End() < call.End() && admissionNodeText(call.Fun) != "c.path" {
								use = admissionNodeText(call.Fun)
							}
						}
						mentions[owner] = append(mentions[owner], use)
					}
					return true
				})
			}
			p.retirement = &serviceRetirementSummary{mentions, pinned, callers, failures}
		})
		failures = append(failures, p.retirement.failures...)
		for owner, uses := range p.retirement.mentions {
			// The package check sorts each merged slice in place.
			mentions[owner] = append(mentions[owner], uses...)
		}
		for name, count := range p.retirement.pinned {
			pinned[name] += count
		}
		for caller, count := range p.retirement.callers {
			callers[caller] += count
		}
	}
	for owner, uses := range mentions {
		sort.Strings(uses)
		if strings.Join(uses, " ") != strings.Join(serviceTransitionMentions[owner], " ") {
			failures = append(failures, "transition_retirement_site_inventory")
		}
	}
	if len(mentions) != len(serviceTransitionMentions) {
		failures = append(failures, "transition_retirement_site_inventory")
	}
	for name := range serviceRepairPins {
		if pinned[name] != 1 {
			failures = append(failures, name+"_owner_count")
		}
	}
	if len(callers) != 1 || callers[serviceRepairFile+":(*faultRepair).decide"] != 1 {
		failures = append(failures, "retireServiceTransition_caller_inventory")
	}
	return failures
}

func maintenanceTransitionSetterOwner(file string, fn *ast.FuncDecl) string {
	if file != "service_descriptor.go" || fn.Name.Name != "setServiceDesiredStateLocked" || fn.Type.TypeParams != nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return "signature"
	}
	receiver := fn.Recv.List[0]
	pointer, pointerOK := receiver.Type.(*ast.StarExpr)
	if !pointerOK || len(receiver.Names) != 1 || receiver.Names[0].Name != "c" || receiver.Names[0].Obj == nil {
		return "signature"
	}
	typ, typeOK := pointer.X.(*ast.Ident)
	if !typeOK || typ.Name != "Cell" || admissionNodeText(&ast.FuncType{Params: fn.Type.Params}) != "func(ctx context.Context, state string)" {
		return "signature"
	}
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 || len(fn.Type.Results.List[0].Names) != 0 {
		return "signature"
	}
	result, resultOK := fn.Type.Results.List[0].Type.(*ast.Ident)
	if !resultOK || result.Name != "error" {
		return "signature"
	}
	want := admissionStatements(maintenanceTransitionSetterBody)
	if fn.Body == nil || len(fn.Body.List) != 6 {
		return "position"
	}
	for index, statement := range want {
		if admissionNodeText(fn.Body.List[index]) != statement {
			return "position"
		}
	}
	if !maintenanceTransitionSetterInherits(fn) {
		return "inherited_hold"
	}
	return ""
}

func maintenanceTransitionSetterInherits(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}
	valid := true
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			if node.Sel.Name == "own" || node.Sel.Name == "ownExisting" {
				valid = false
			}
		case *ast.Ident:
			if node.Name == "lock" {
				valid = false
			}
		case *ast.DeferStmt, *ast.GoStmt:
			valid = false
		}
		return true
	})
	return valid
}

func maintenanceTransitionCallerHold(fn *ast.FuncDecl) bool {
	want, known := maintenanceTransitionCallerPrefixes[fn.Name.Name]
	if !known || fn.Body == nil || fn.Type.TypeParams != nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	receiver := fn.Recv.List[0]
	pointer, pointerOK := receiver.Type.(*ast.StarExpr)
	if !pointerOK || len(receiver.Names) != 1 || receiver.Names[0].Name != "c" || receiver.Names[0].Obj == nil {
		return false
	}
	typ, typeOK := pointer.X.(*ast.Ident)
	if !typeOK || typ.Name != "Cell" {
		return false
	}
	parameters := map[string]string{
		"SetServiceDesiredState":           "ctx context.Context, state string",
		"setServiceDesiredStateForRemoval": "ctx context.Context",
		"stopWithServiceFence":             "ctx context.Context, fence bool",
		"stopWithServiceFenceLocked":       "ctx context.Context, fence bool",
		"Remove":                           "ctx context.Context, options RemoveOptions",
	}
	if admissionNodeText(fn.Type) != "func("+parameters[fn.Name.Name]+") error" {
		return false
	}
	statements := admissionStatements(want)
	if len(fn.Body.List) < len(statements) {
		return false
	}
	for index, statement := range statements {
		if admissionNodeText(fn.Body.List[index]) != statement {
			return false
		}
	}
	if fn.Name.Name == "stopWithServiceFenceLocked" {
		return len(fn.Body.List) == len(statements) && maintenanceTransitionSetterInherits(fn)
	}
	if fn.Name.Name == "stopWithServiceFence" && len(fn.Body.List) != len(statements) {
		return false
	}
	if fn.Name.Name == "SetServiceDesiredState" || fn.Name.Name == "setServiceDesiredStateForRemoval" {
		return len(fn.Body.List) == len(statements) && maintenanceServiceContinuousHold(fn)
	}
	// The two lifecycle callers also defer cancellation. Its exact statement and
	// position are pinned above; remove only that statement from this shallow
	// view so the existing lock-identity/one-deferred-close proof is unchanged.
	copyFn, copyBody := *fn, *fn.Body
	copyFn.Body = &copyBody
	copyBody.List = append(append([]ast.Stmt{}, fn.Body.List[:1]...), fn.Body.List[2:]...)
	return maintenanceServiceContinuousHold(&copyFn)
}

func maintenanceTransitionDirectReceiver(fn *ast.FuncDecl, expression ast.Expr, name string) bool {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
		return false
	}
	receiver := fn.Recv.List[0].Names[0]
	identifier, ok := expression.(*ast.Ident)
	return ok && receiver.Name == name && receiver.Obj != nil && identifier.Obj == receiver.Obj
}

// Count selections across all production files, including platform files and
// package initializers. A method value is a reference but never an approved call.
func maintenanceTransitionContract(sources map[string]string) []string {
	var row sourceParses
	defer row.close()
	return row.maintenanceTransitionContract(sources)
}

func (row *sourceParses) maintenanceTransitionContract(sources map[string]string) []string {
	failures := row.serviceTransitionRetirementContract(sources)
	counts := map[string]int{}
	ownerCounts := map[string]int{}
	setterOwners := 0
	for filename, source := range sources {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		p := row.admissionEntry(filename, strings.ReplaceAll(source, "\r\n", "\n"))
		if p.err != nil {
			failures = append(failures, filename+"_parse")
			continue
		}
		p.transitionOnce.Do(func() {
			file := p.file
			var failures []string
			counts, ownerCounts := map[string]int{}, map[string]int{}
			setterOwners := 0
			parents := map[ast.Node]ast.Node{}
			var stack []ast.Node
			ast.Inspect(file, func(node ast.Node) bool {
				if node == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				if len(stack) > 0 {
					parents[node] = stack[len(stack)-1]
				}
				stack = append(stack, node)
				return true
			})
			for _, declaration := range file.Decls {
				if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == "setServiceDesiredStateLocked" {
					setterOwners++
					if invariant := maintenanceTransitionSetterOwner(filename, fn); invariant != "" {
						failures = append(failures, "setServiceDesiredStateLocked_"+invariant)
					}
					if !maintenanceTransitionSetterInherits(fn) {
						failures = append(failures, "setServiceDesiredStateLocked_inherited_hold")
					}
					if len(updateOrdinaryAdmissions(filename, fn)) != 1 {
						failures = append(failures, "setServiceDesiredStateLocked_literal_zero_direct_error_return")
					}
					references := 0
					ast.Inspect(fn, func(node ast.Node) bool {
						if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "maintenanceFenceAllows" {
							references++
						}
						return true
					})
					if references != 1 {
						failures = append(failures, "setServiceDesiredStateLocked_reference_count")
					}
				}
			}
			ast.Inspect(file, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				method := selector.Sel.Name
				if method != "setServiceDesiredStateLocked" && method != "setServiceDesiredStateForRemoval" &&
					method != "writeServiceDescriptor" && method != "setServiceFaulted" && method != "commitServiceFault" &&
					method != "stopWithServiceFenceLocked" && method != "reconcileServiceBootLocked" {
					return true
				}
				counts[method]++
				var owner *ast.FuncDecl
				closure := false
				for ancestor := parents[selector]; ancestor != nil; ancestor = parents[ancestor] {
					if _, ok := ancestor.(*ast.FuncLit); ok {
						closure = true
					}
					if fn, ok := ancestor.(*ast.FuncDecl); ok {
						owner = fn
						break
					}
				}
				if owner != nil {
					ownerCounts[method+":"+filename+":"+owner.Name.Name]++
				}
				call, direct := parents[selector].(*ast.CallExpr)
				valid := direct && call.Fun == selector && !call.Ellipsis.IsValid() && owner != nil && !closure
				if method == "stopWithServiceFenceLocked" || method == "reconcileServiceBootLocked" {
					switch {
					case filename == serviceRepairFile && owner != nil && owner.Name.Name == "settle":
						valid = serviceRepairPinned(owner)
					case method == "stopWithServiceFenceLocked":
						valid = valid && filename == "lifecycle.go" && owner.Name.Name == "stopWithServiceFence" && maintenanceTransitionCallerHold(owner)
					default:
						valid = valid && filename == "service_boot.go" && owner.Name.Name == "reconcileServiceBoot" && maintenanceBootWrapper(owner)
					}
				}
				if valid {
					switch method {
					case "setServiceDesiredStateLocked":
						expectedFile := "lifecycle.go"
						if owner.Name.Name == "SetServiceDesiredState" || owner.Name.Name == "setServiceDesiredStateForRemoval" {
							expectedFile = "service_descriptor.go"
						}
						valid = filename == expectedFile && len(call.Args) == 2 && maintenanceTransitionDirectReceiver(owner, selector.X, "c") && maintenanceTransitionCallerHold(owner)
						if valid && owner.Name.Name == "SetServiceDesiredState" {
							argument, ok := call.Args[1].(*ast.Ident)
							valid = ok && leaseWaitOwnContext(owner, call.Args[0]) && len(owner.Type.Params.List) == 2 && len(owner.Type.Params.List[1].Names) == 1 &&
								argument.Obj != nil && argument.Obj == owner.Type.Params.List[1].Names[0].Obj && argument.Name == "state"
						} else if valid {
							argument, ok := call.Args[1].(*ast.BasicLit)
							contextOK := admissionNodeText(call.Args[0]) == "context.Background()"
							if owner.Name.Name == "setServiceDesiredStateForRemoval" {
								contextOK = leaseWaitOwnContext(owner, call.Args[0])
							}
							valid = ok && contextOK && argument.Kind == token.STRING && argument.Value == `"stopped"`
						}
					case "setServiceDesiredStateForRemoval":
						valid = len(call.Args) == 1 && maintenanceTransitionDirectReceiver(owner, selector.X, "c") && leaseWaitOwnContext(owner, call.Args[0]) &&
							((filename == "service_descriptor.go" && owner.Name.Name == "RepairService") ||
								(filename == "service_control_exit.go" && owner.Name.Name == "exitServiceHostForRemoval"))
					case "writeServiceDescriptor":
						valid = len(call.Args) == 1 && maintenanceTransitionDirectReceiver(owner, selector.X, "c") &&
							(filename == "service_descriptor.go" && (owner.Name.Name == "PrepareService" || owner.Name.Name == "setServiceDesiredStateLocked" || owner.Name.Name == "commitServiceFault" || owner.Name.Name == "RepairService") ||
								filename == serviceRepairFile && owner.Name.Name == "clearServiceFault" && serviceRepairPinned(owner))
					case "setServiceFaulted", "commitServiceFault":
						if method == "commitServiceFault" && filename == "service_descriptor.go" {
							// The generic writer passes its original argument through without a receipt.
							valid = owner.Name.Name == "setServiceFaulted" && maintenanceTransitionDirectReceiver(owner, selector.X, "c") &&
								len(owner.Body.List) == 2 && admissionNodeText(owner.Body.List[0]) == admissionStatements("if err := ctx.Err(); err != nil { return err }")[0] &&
								admissionNodeText(owner.Body.List[1]) == "return c.commitServiceFault(ctx, faulted, nil)" &&
								admissionNodeText(owner.Type) == "func(ctx context.Context, faulted bool) error"
							break
						}
						cell, ok := selector.X.(*ast.SelectorExpr)
						valid = ok && cell.Sel.Name == "cell" && maintenanceTransitionDirectReceiver(owner, cell.X, "s") &&
							((method == "setServiceFaulted" && filename == "service_supervisor.go" && owner.Name.Name == "fault" && len(call.Args) == 2) ||
								(method == "commitServiceFault" && filename == "service_shutdown_supervisor.go" && owner.Name.Name == "commitShutdownFault" &&
									len(call.Args) == 3 && admissionNodeText(call.Args[2]) == "&s.shutdownFaultCommit"))
						if valid {
							argument, ok := call.Args[1].(*ast.Ident)
							ownContext := leaseWaitOwnContext(owner, call.Args[0])
							if method == "setServiceFaulted" {
								// Both host-owned fault writes share the context detached from their caller.
								id, bound := call.Args[0].(*ast.Ident)
								ownContext = false
								if bound && id.Obj != nil {
									binding, ok := id.Obj.Decl.(*ast.AssignStmt)
									ownContext = ok && admissionNodeText(binding) == "commitCtx := context.WithoutCancel(ctx)"
								}
							}
							valid = ownContext && ok && argument.Name == "true" && argument.Obj == nil
						}
					}
				}
				if !valid {
					failures = append(failures, method+"_caller_shape")
				}
				return true
			})
			p.transition = &serviceTransitionSummary{counts, ownerCounts, setterOwners, failures}
		})
		failures = append(failures, p.transition.failures...)
		setterOwners += p.transition.setterOwners
		for method, count := range p.transition.counts {
			counts[method] += count
		}
		for owner, count := range p.transition.ownerCounts {
			ownerCounts[owner] += count
		}
	}
	if setterOwners != 1 {
		failures = append(failures, "setServiceDesiredStateLocked_owner_count")
	}
	for method, expected := range map[string]int{"setServiceDesiredStateLocked": 4, "setServiceDesiredStateForRemoval": 2, "writeServiceDescriptor": 5, "setServiceFaulted": 1, "commitServiceFault": 2,
		"stopWithServiceFenceLocked": 2, "reconcileServiceBootLocked": 2} {
		if counts[method] != expected {
			failures = append(failures, method+"_caller_count")
		}
	}
	for method, owners := range map[string][]string{
		"setServiceDesiredStateLocked": {
			"service_descriptor.go:SetServiceDesiredState", "service_descriptor.go:setServiceDesiredStateForRemoval",
			"lifecycle.go:stopWithServiceFenceLocked", "lifecycle.go:Remove",
		},
		"setServiceDesiredStateForRemoval": {"service_descriptor.go:RepairService", "service_control_exit.go:exitServiceHostForRemoval"},
		"writeServiceDescriptor":           {"service_descriptor.go:PrepareService", "service_descriptor.go:setServiceDesiredStateLocked", "service_descriptor.go:commitServiceFault", "service_descriptor.go:RepairService", serviceRepairFile + ":clearServiceFault"},
		"setServiceFaulted":                {"service_supervisor.go:fault"},
		"commitServiceFault":               {"service_descriptor.go:setServiceFaulted", "service_shutdown_supervisor.go:commitShutdownFault"},
		"stopWithServiceFenceLocked":       {"lifecycle.go:stopWithServiceFence", serviceRepairFile + ":settle"},
		"reconcileServiceBootLocked":       {"service_boot.go:reconcileServiceBoot", serviceRepairFile + ":settle"},
	} {
		for _, owner := range owners {
			if ownerCounts[method+":"+owner] != 1 {
				failures = append(failures, method+"_caller_inventory")
			}
		}
	}
	sort.Strings(failures)
	return failures
}

func TestServiceMaintenanceTransitionContractFixtures(t *testing.T) {
	sources := admissionReadSources(t)
	for name, source := range sources {
		sources[name] = strings.ReplaceAll(source, "\r\n", "\n")
	}
	if failures := maintenanceServiceAdmissionContract(sources); len(failures) != 0 {
		t.Fatalf("unchanged control: %v", failures)
	}
	gate := admissionIndent(admissionStatements(maintenanceReleasedAdmissionStatement)[0])
	nestedGate := admissionIndent(gate)
	legacyRepairGate := " else " + strings.TrimPrefix(gate, "\t")
	stoppedGate := admissionIndent(admissionStatements(removalStoppedGuard)[0])
	repairedGate := admissionIndent(admissionIndent(admissionStatements(`if err := c.RemovalAllows(ctx); err != nil { return errors.Join(ErrServiceRemovalFailed, err) }`)[0]))
	type fixture struct {
		name, file, owner, invariant string
		change                       func(string) string
	}
	replace := func(before, after string) func(string) string {
		return func(source string) string { return strings.Replace(source, before, after, 1) }
	}
	setter := "setServiceDesiredStateLocked"
	fixtures := []fixture{
		{"W3DeleteGate", "service_descriptor.go", setter, setter + "_reference_count", replace(nestedGate, "")},
		{"W3DuplicateGate", "service_descriptor.go", setter, setter + "_reference_count", replace(nestedGate, nestedGate+"\n\t"+gate)},
		{"W3LiteralOne", "service_descriptor.go", setter, setter + "_literal_zero_direct_error_return", replace("ctx, 0)", "ctx, 1)")},
		{"W3HoistTopLevel", "service_descriptor.go", setter, setter + "_position", func(source string) string {
			return serviceAdmissionInsert(strings.Replace(source, nestedGate, "", 1), 3, maintenanceReleasedAdmissionStatement)
		}},
		{"W3BeforeMaintenanceCheck", "service_descriptor.go", setter, setter + "_position", func(source string) string {
			return strings.Replace(strings.Replace(source, nestedGate, "", 1), "if state == \"running\" {", "if state == \"running\" {\n"+gate, 1)
		}},
		{"W3WrongBranch", "service_descriptor.go", setter, setter + "_position", replace(`if state == "running" {`, `if state != "stopped" {`)},
		{"W3Else", "service_descriptor.go", setter, setter + "_position", replace("\n\td.DesiredState, d.Revision =", " else { return nil }\n\td.DesiredState, d.Revision =")},
		{"W3Own", "service_descriptor.go", setter, setter + "_inherited_hold", func(source string) string {
			return serviceAdmissionInsert(source, 0, "lock, err := c.own(context.Background(), false); if err != nil { return err }; defer func() { _ = lock.Close() }()")
		}},
		{"W3LockIdentifier", "service_descriptor.go", setter, setter + "_inherited_hold", func(source string) string { return serviceAdmissionInsert(source, 0, "lock := 0; _ = lock") }},
		{"W3Go", "service_descriptor.go", setter, setter + "_inherited_hold", func(source string) string { return serviceAdmissionInsert(source, 0, "go func() {}()") }},
		{"W3Defer", "service_descriptor.go", setter, setter + "_inherited_hold", func(source string) string { return serviceAdmissionInsert(source, 0, "defer func() {}()") }},
		{"W3Bodyless", "service_descriptor.go", setter, setter + "_position", func(source string) string { return source[:strings.Index(source, " {")] }},
		{"W3WrongReceiver", "service_descriptor.go", setter, setter + "_signature", replace("(c *Cell)", "(other *Cell)")},
		{"W3NamedResult", "service_descriptor.go", setter, setter + "_signature", replace(") error {", ") (result error) {")},
		{"W3WrongParameter", "service_descriptor.go", setter, setter + "_signature", replace("state string)", "state interface{})")},
		{"SetterVariableLifecycleCall", "lifecycle.go", "stopWithServiceFenceLocked", setter + "_caller_shape", replace(`setServiceDesiredStateLocked(context.Background(), "stopped")`, `setServiceDesiredStateLocked(ctx, state)`)},
		{"StopWrapperDropsDeadline", "lifecycle.go", "stopWithServiceFence", "stopWithServiceFenceLocked_caller_shape", replace("c.serviceShutdownDeadline(ctx)", "context.WithCancel(ctx)")},
		{"StopWrapperEarlyRelease", "lifecycle.go", "stopWithServiceFence", "stopWithServiceFenceLocked_caller_shape", replace("defer func() {", "func() {")},
		{"StopWrapperChangesFence", "lifecycle.go", "stopWithServiceFence", "stopWithServiceFenceLocked_caller_shape", replace("Locked(ctx, fence)", "Locked(ctx, false)")},
		{"SetterVariableRemoveCall", "lifecycle.go", "Remove", setter + "_caller_shape", replace(`setServiceDesiredStateLocked(context.Background(), "stopped")`, `setServiceDesiredStateLocked(ctx, state)`)},
		{"SetterCallerWrongReceiver", "service_descriptor.go", "SetServiceDesiredState", setter + "_caller_shape", replace("(c *Cell)", "(c *Other)")},
		{"SetterCallerEarlyUnlock", "service_descriptor.go", "SetServiceDesiredState", setter + "_caller_shape", replace("return c.setServiceDesiredStateLocked(ctx, state)", "_ = lock.Close(); return c.setServiceDesiredStateLocked(ctx, state)")},
		{"SetterCallerReceiverAlias", "service_descriptor.go", "SetServiceDesiredState", setter + "_caller_shape", replace("return c.setServiceDesiredStateLocked(ctx, state)", "other := c; return other.setServiceDesiredStateLocked(ctx, state)")},
		{"SetterCallerStateLiteral", "service_descriptor.go", "SetServiceDesiredState", setter + "_caller_shape", replace("setServiceDesiredStateLocked(ctx, state)", `setServiceDesiredStateLocked(context.Background(), "stopped")`)},
		{"RemovalStoppedDeleteGate", "service_descriptor.go", "setServiceDesiredStateForRemoval", setter + "_caller_shape", replace(stoppedGate, "")},
		{"RemovalAcknowledgementDeleteGate", "service_descriptor.go", "RepairService", "RepairService_position", replace(repairedGate, "")},
		{"W8LiteralOne", "service_descriptor.go", "RepairService", "RepairService_literal_zero_direct_error_return", replace("ctx, 0)", "ctx, 1)")},
		{"W8DeleteGate", "service_descriptor.go", "RepairService", "RepairService_reference_count", replace(legacyRepairGate, "")},
		{"W8BeforeDescriptorRead", "service_descriptor.go", "RepairService", "RepairService_position", func(source string) string {
			return serviceAdmissionInsert(strings.Replace(source, legacyRepairGate, "", 1), 6, maintenanceReleasedAdmissionStatement)
		}},
		{"W8BeforeOwn", "service_descriptor.go", "RepairService", "RepairService_position", func(source string) string {
			return serviceAdmissionInsert(strings.Replace(source, legacyRepairGate, "", 1), 3, maintenanceReleasedAdmissionStatement)
		}},
		{"W8OuterOwn", "service_descriptor.go", "RepairService", "RepairService_continuous_hold", func(source string) string {
			return serviceAdmissionInsert(source, 0, "outer, err := c.own(context.Background(), false); if err != nil { return err }; defer func() { _ = outer.Close() }()")
		}},
		{"W8AssignmentBeforeGate", "service_descriptor.go", "RepairService", "RepairService_position", func(source string) string {
			return admissionEditStatements(source, func(statements []ast.Stmt) []ast.Stmt {
				statements[8], statements[9] = statements[9], statements[8]
				return statements
			})
		}},
		{"WriterAlias", "service_descriptor.go", "commitServiceFault", "writeServiceDescriptor_caller_shape", replace("if err := c.writeServiceDescriptor(d);", "writer := c.writeServiceDescriptor; if err := writer(d);")},
		{"FaultCallerCancel", "service_supervisor.go", "fault", "setServiceFaulted_caller_shape", replace("commitCtx := context.WithoutCancel(ctx)", "commitCtx := ctx")},
		{"FaultFalse", "service_supervisor.go", "fault", "setServiceFaulted_caller_shape", replace("setServiceFaulted(commitCtx, true)", "setServiceFaulted(commitCtx, false)")},
		{"FaultVariable", "service_shutdown_supervisor.go", "commitShutdownFault", "commitServiceFault_caller_shape", replace("commitServiceFault(ctx, true,", "commitServiceFault(ctx, faulted,")},
		{"FaultAlias", "service_supervisor.go", "fault", "setServiceFaulted_caller_shape", replace("err = s.cell.setServiceFaulted(commitCtx, true)", "fault := s.cell.setServiceFaulted; err = fault(commitCtx, true)")},
		{"GenericFaultOverride", "service_descriptor.go", "setServiceFaulted", "commitServiceFault_caller_shape", replace("commitServiceFault(ctx, faulted, nil)", "commitServiceFault(ctx, false, nil)")},
		{"RepairWriterProof", serviceRepairFile, "clearServiceFault", "writeServiceDescriptor_caller_shape", replace("c.proveStopped(context.Background()) != nil", "false")},
		{"RepairWriterHost", serviceRepairFile, "clearServiceFault", "writeServiceDescriptor_caller_shape", replace("host.Revalidate(context.Background()) != nil", "false")},
		{"RepairWriterDelta", serviceRepairFile, "repairedDescriptor", "repairedDescriptor_declaration", replace("return d", "d.DesiredState = \"stopped\"; return d")},
		{"RefusalReceiptDropped", "service_shutdown_supervisor.go", "commitShutdownFault", "commitServiceFault_caller_shape", replace("&s.shutdownFaultCommit", "nil")},
	}
	for _, extra := range []struct{ name, file, text, invariant string }{
		{"ExtraSetterCaller", "service_descriptor.go", `func (c *Cell) extraSetter() error { return c.setServiceDesiredStateLocked(context.Background(), "stopped") }`, setter + "_caller_count"},
		{"SetterMethodValue", "service_descriptor.go", `var setterAlias = (*Cell).setServiceDesiredStateLocked`, setter + "_caller_shape"},
		{"SetterDuplicateOwner", "duplicate_windows.go", `func (c *Cell) setServiceDesiredStateLocked(ctx context.Context, state string) error { return nil }`, setter + "_owner_count"},
		{"FifthWriterCaller", "service_descriptor.go", `func (c *Cell) fifthWriter(d ServiceDescriptor) error { return c.writeServiceDescriptor(d) }`, "writeServiceDescriptor_caller_count"},
		{"RepairWriterCaller", serviceRepairFile, `func (c *Cell) secondRepairWriter(d ServiceDescriptor) error { return c.writeServiceDescriptor(d) }`, "writeServiceDescriptor_caller_count"},
		{"RepairWriterAlias", serviceRepairFile, `var repairWriter = (*Cell).writeServiceDescriptor`, "writeServiceDescriptor_caller_shape"},
		{"ThirdFaultCaller", "service_descriptor.go", `func (c *Cell) clearFault(ctx context.Context) error { return c.setServiceFaulted(ctx, false) }`, "setServiceFaulted_caller_count"},
		{"ExtraFaultCommitCaller", "service_descriptor.go", `func (c *Cell) clearFault(ctx context.Context) error { return c.commitServiceFault(ctx, false, nil) }`, "commitServiceFault_caller_count"},
		{"NinthGateDescriptor", "service_descriptor.go", `func (c *Cell) ninthGate() error { ` + maintenanceAdmissionStatement + `; return nil }`, "service_descriptor.go_reference_count"},
		{"NinthGateLifecycle", "lifecycle.go", `func (c *Cell) ninthGate() error { ` + maintenanceAdmissionStatement + `; return nil }`, "lifecycle.go_reference_count"},
		{"NinthGateBoot", "service_boot.go", `func (c *Cell) ninthGate() error { ` + maintenanceAdmissionStatement + `; return nil }`, "service_boot.go_reference_count"},
	} {
		fixtures = append(fixtures, fixture{extra.name, extra.file, "", extra.invariant, func(source string) string {
			if source == "" {
				source = "package localcell\n"
			}
			return source + "\n" + extra.text
		}})
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			input := serviceAdmissionClone(sources)
			if fixture.owner == "" {
				input[fixture.file] = fixture.change(input[fixture.file])
			} else {
				input[fixture.file] = admissionMutateFunction(t, input[fixture.file], fixture.owner, fixture.change)
			}
			if input[fixture.file] == sources[fixture.file] {
				t.Fatal("fixture did not change its named site")
			}
			for _, ending := range []string{"LF", "CRLF"} {
				t.Run(ending, func(t *testing.T) {
					candidate := serviceAdmissionClone(input)
					if ending == "CRLF" {
						for name, source := range candidate {
							candidate[name] = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\n", "\r\n")
						}
					}
					serviceAdmissionRequireInvariant(t, maintenanceServiceAdmissionContract(candidate), fixture.invariant)
					if fixture.name != "W3DeleteGate" && fixture.name != "W8DeleteGate" && fixture.name != "W3Bodyless" && len(updateFoundationViolations(candidate)) == 0 {
						t.Fatal("foundation guard approved a broken transition or closure")
					}
				})
			}
		})
	}
}

func TestServiceMaintenanceTransitionCallerInventoryFixtures(t *testing.T) {
	t.Run("transition_retirement", func(t *testing.T) {
		control := admissionReadSources(t)
		for name, source := range control {
			control[name] = strings.ReplaceAll(source, "\r\n", "\n")
		}
		if failures := serviceTransitionRetirementContract(control); len(failures) != 0 {
			t.Fatalf("transition retirement inventory: %v", failures)
		}
		// The rest of the installed code may look at the name, never remove it.
		var outside []string
		for _, dir := range []string{"hostentry", "install", "lockfile", "trust", filepath.Join("..", "..", "cmd", "witself"), filepath.Join("..", "..", "cmd", "witself-service-host")} {
			files, err := filepath.Glob(filepath.Join(dir, "*.go"))
			if err != nil || len(files) == 0 {
				t.Fatal("cannot inventory the importing packages")
			}
			for _, name := range files {
				if strings.HasSuffix(name, "_test.go") {
					continue
				}
				data, err := os.ReadFile(name)
				if err != nil {
					t.Fatal("cannot read an importing package's source")
				}
				for line := range strings.SplitSeq(string(data), "\n") {
					if strings.Contains(line, "transition.json") {
						outside = append(outside, filepath.ToSlash(name)+": "+strings.TrimSpace(line))
					}
				}
			}
		}
		if !slices.Equal(outside, []string{`hostentry/start_linux.go: _, err = os.Lstat(filepath.Join(root, "service", "transition.json"))`}) {
			t.Fatal("another package names the cut service record write")
		}
		for _, row := range []struct{ name, file, text, invariant string }{
			{"SecondCaller", serviceRepairFile, "func (c *Cell) retireAgain() error { return c.retireServiceTransition() }", "retireServiceTransition_caller_inventory"},
			{"MethodValue", "service_boot.go", "var retireAgain = (*Cell).retireServiceTransition", "retireServiceTransition_caller_inventory"},
			{"SecondRemoval", "service_boot.go", `func (c *Cell) retireAgain() error { return removePrivateFile(c.path("service", "transition.json")) }`, "transition_retirement_site_inventory"},
			{"NamedRemoval", "service_boot.go", `const cutWrite = "transition.json"; func (c *Cell) retireAgain() error { return removePrivateFile(c.path("service", cutWrite)) }`, "transition_retirement_site_inventory"},
			{"OtherPlatform", "service_boot_windows.go", `func (c *Cell) retireAgain() error { return os.Remove(c.path("service/transition.json")) }`, "transition_retirement_site_inventory"},
			{"SecondOwner", "service_boot_windows.go", "func (c *Cell) retireServiceTransition() error { return nil }", "retireServiceTransition_owner_count"},
			{"NoSync", serviceRepairFile, "", "retireServiceTransition_declaration"},
		} {
			t.Run(row.name, func(t *testing.T) {
				for _, ending := range []string{"\n", "\r\n"} {
					input := serviceAdmissionClone(control)
					if row.text != "" {
						input[row.file] += "\n" + row.text + "\n"
					} else {
						input[row.file] = admissionMutateFunction(t, input[row.file], "retireServiceTransition", func(source string) string {
							return strings.Replace(source, `syncDirectory(c.path("service"))`, "nil", 1)
						})
					}
					if input[row.file] == control[row.file] {
						t.Fatal("fixture did not change its named site")
					}
					input[row.file] = strings.ReplaceAll(input[row.file], "\n", ending)
					serviceAdmissionRequireInvariant(t, serviceTransitionRetirementContract(input), row.invariant)
				}
			})
		}
	})
	for _, method := range []string{"setServiceDesiredStateLocked", "writeServiceDescriptor", "setServiceFaulted", "commitServiceFault"} {
		t.Run(method, func(t *testing.T) {
			input := admissionReadSources(t)
			for name, source := range input {
				input[name] = strings.ReplaceAll(source, "\r\n", "\n")
			}
			switch method {
			case "setServiceDesiredStateLocked":
				input["lifecycle.go"] = admissionMutateFunction(t, input["lifecycle.go"], "stopWithServiceFenceLocked", func(source string) string {
					return strings.Replace(source, `c.setServiceDesiredStateLocked(context.Background(), "stopped")`, "nil", 1)
				})
				input["lifecycle.go"] = admissionMutateFunction(t, input["lifecycle.go"], "Remove", func(source string) string {
					return serviceAdmissionInsert(source, 8, `_ = c.setServiceDesiredStateLocked(context.Background(), "stopped")`)
				})
			case "writeServiceDescriptor":
				input["service_descriptor.go"] = admissionMutateFunction(t, input["service_descriptor.go"], "commitServiceFault", func(source string) string {
					return strings.Replace(source, "if err := c.writeServiceDescriptor(d); err != nil {", "if err != nil {", 1)
				})
				input["service_descriptor.go"] = admissionMutateFunction(t, input["service_descriptor.go"], "PrepareService", func(source string) string {
					return strings.Replace(source, "return c.writeServiceDescriptor(d)", "_ = c.writeServiceDescriptor(d); return c.writeServiceDescriptor(d)", 1)
				})
			case "setServiceFaulted":
				input["service_supervisor.go"] = admissionMutateFunction(t, input["service_supervisor.go"], "fault", func(source string) string {
					return strings.Replace(source, "s.cell.setServiceFaulted(commitCtx, true)", "nil", 1)
				})
				input["service_shutdown_supervisor.go"] = admissionMutateFunction(t, input["service_shutdown_supervisor.go"], "persistServiceShutdownFault", func(source string) string {
					return serviceAdmissionInsert(source, 0, "_ = s.cell.setServiceFaulted(ctx, true)")
				})
			case "commitServiceFault":
				input["service_shutdown_supervisor.go"] = admissionMutateFunction(t, input["service_shutdown_supervisor.go"], "commitShutdownFault", func(source string) string {
					return strings.Replace(source, "err := s.cell.commitServiceFault(ctx, true, &s.shutdownFaultCommit)", "var err error", 1)
				})
				input["service_descriptor.go"] = admissionMutateFunction(t, input["service_descriptor.go"], "setServiceFaulted", func(source string) string {
					return serviceAdmissionInsert(source, 0, "_ = c.commitServiceFault(ctx, faulted, nil)")
				})
			}
			for _, ending := range []string{"LF", "CRLF"} {
				t.Run(ending, func(t *testing.T) {
					candidate := serviceAdmissionClone(input)
					if ending == "CRLF" {
						for name, source := range candidate {
							candidate[name] = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\n", "\r\n")
						}
					}
					failures := maintenanceTransitionContract(candidate)
					if containsAdmissionFailure(failures, method+"_caller_count") {
						t.Fatal("redistribution changed total reference count")
					}
					serviceAdmissionRequireInvariant(t, failures, method+"_caller_inventory")
					if len(updateFoundationViolations(candidate)) == 0 {
						t.Fatal("foundation guard approved a redistributed caller inventory")
					}
				})
			}
		})
	}
}
