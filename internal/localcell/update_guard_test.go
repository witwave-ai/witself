package localcell

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

var _ func(updateColdProbe, context.Context, string) (updateColdControl, error) = updateColdProbe.measureUpdateColdPostgres

func TestUpdateStoreOperationIdentifierAgreement(t *testing.T) {
	operations := []string{"", "a", "aZ0-_", strings.Repeat("a", 127), strings.Repeat("a", 128),
		strings.Repeat("a", 129), "op.1", "op/1", "op\x00", "opé", "op\xff"}
	generations := []uint64{0, 1, 2, 3, math.MaxInt, uint64(math.MaxInt) + 1, math.MaxUint64}
	for i, operation := range operations {
		for _, generation := range generations {
			// The store reserves 1 and represents spent generations as int.
			stored := int(generation)
			want := validUpdateOperationID(operation) && stored >= 2 && uint64(stored) == generation
			if got := update.ValidOperationIdentifier(operation, generation); got != want {
				t.Fatalf("operation probe %d at generation %d: update validator = %t, store = %t", i, generation, got, want)
			}
		}
	}
}

type updateDeclarationKey struct {
	file, receiver, name string
}

const updateStartingHoldFile = "update_start_hold_linux.go"
const updateAdmissionSourceFile = "update_admit_linux.go"
const updatePreparationSourceFile = "update_prepare_linux.go"
const updateQuiesceSourceFile = "update_quiesce_linux.go"
const updateCandidateSourceFile = "update_candidate_linux.go"

func init() {
	// The cold observer is allowed one read of the transition name.
	serviceTransitionMentions["update_cold_linux.go:(*Cell).observeUpdateService"] = []string{"os.Lstat"}
}

func updateReceiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return ""
	}
	receiver := fn.Recv.List[0].Type
	for {
		switch node := receiver.(type) {
		case *ast.StarExpr:
			receiver = node.X
		case *ast.ParenExpr:
			receiver = node.X
		case *ast.IndexExpr:
			receiver = node.X
		case *ast.IndexListExpr:
			receiver = node.X
		case *ast.Ident:
			return node.Name
		default:
			return "<unknown>"
		}
	}

}

// updateFoundationViolations reads source, not the build-selected package: dark
// foundations must remain unreachable on every supported operating system.
func updateFoundationViolations(sourceText map[string]string) []string {
	var row sourceParses
	defer row.close()
	var violations []string
	sources := make(map[string]*ast.File)
	helpers := make(map[string]bool)
	ordinaryWriter := updateDeclarationKey{"update_writer.go", "Cell", "OrdinaryWriterAdvice"}
	markReader := updateDeclarationKey{"update_mark.go", "Cell", "readUpdateMark"}
	opener := updateDeclarationKey{"update_log.go", "updateStore", "openUpdateLog"}
	inventory := map[updateDeclarationKey]bool{
		{"files.go", "Cell", "readUpdateJournal"}:                          true,
		{"files.go", "", "validUpdateJournalStep"}:                         true,
		{"update_writer.go", "Cell", "updateLineAllows"}:                   true,
		{"update_writer.go", "Cell", "settleUpdateJournalClosure"}:         true,
		{"types.go", "updateState", "valid"}:                               true,
		{"checkpoint.go", "updateColdProbe", "measureUpdateColdPostgres"}:  true,
		{"process_census_linux.go", "Cell", "processCensus"}:               true,
		{"process_census_linux.go", "Cell", "processSurvey"}:               true,
		{"process_census_linux.go", "processSurvey", "runWithHold"}:        true,
		{"process_census_linux.go", "processSurvey", "runUpdatePass"}:      true,
		{"update_hold_linux.go", "UpdateHold", "MarkPublicationAttempted"}: true,
		{"update_hold_linux.go", "UpdateHold", "PublicationAttempted"}:     true,
		{"update_hold_linux.go", "UpdateHold", "MarkPublicationUnproved"}:  true,
		{"update_hold_linux.go", "UpdateHold", "PublicationUnproved"}:      true,
		{"drill_reserve_linux.go", "", "updateReserveXFSAdmitted"}:         true,
		{"drill_reserve_linux.go", "", "updateReserveVolumeKind"}:          true,
		{"drill_reserve_linux.go", "", "updateReserveVolumeUnit"}:          true,
		{"update_hold_linux.go", "UpdateHold", "takeUpdateMigrationTurn"}:  true,
		{"drill_reserve_linux.go", "", "updateReserveVolume"}:              true,
		{"drill_reserve_linux.go", "", "updateReserveExtent"}:              true,
		{"drill_reserve_linux.go", "", "updateReserveAllocation"}:          true,

		{"process_census_linux.go", "processSurvey", "updateNamespace"}:        true,
		{"process_census_linux.go", "processSurvey", "unrestrictedUpdateProc"}: true,
		{"process_census_linux.go", "processSurvey", "isUpdatePostgres"}:       true,
		{"update_hold_linux.go", "UpdateHold", "withdrawUpdatePublication"}:    true,
		{"update_hold_linux.go", "UpdateHold", "PublicationWithdrawn"}:         true,
		ordinaryWriter: true,
		opener:         true,
	}
	for key := range inventory {
		helpers[key.name] = true
	}
	for _, name := range []string{"updateLineAllows", "ErrUpdateOpen", "AdmitServiceRegistration", "admitStartEffect"} {
		helpers[name] = true
	}
	helpers["MaintenanceCancelled"] = true
	// Only a dark caller can construct the survey receiver. Its test wrapper
	// uses the held runner without an operation hold.
	inventory[updateDeclarationKey{"process_census_linux.go", "processSurvey", "run"}] = true
	inventory[updateDeclarationKey{"process_census_linux.go", "processSurvey", "pass"}] = true
	// The trust package's publication entries have no caller in Local Cell.
	helpers["publishUpdateRecord"] = true
	helpers["settleUpdateRecord"] = true
	helpers["withUpdatePublication"] = true
	helpers["checkPublicationEffect"] = true
	helpers["PublishActivationIntent"] = true
	helpers["PublishActivationCommit"] = true
	helpers["PublishStage"] = true
	helpers["FaultBound"] = true
	helpers["faultBound"] = true
	helpers["MeasureUpdateStage"] = true
	helpers["measureUpdateStage"] = true
	helpers["NewSwitchProof"] = true
	helpers["SwitchMoment"] = true
	helpers["SwitchIntent"] = true
	helpers["SwitchChecks"] = true
	helpers["UpdateSwitchPublicationEvidence"] = true
	for _, name := range updateProbeSwitchNames {
		if name == "NewSwitchGate" || strings.HasPrefix(name, "Switch") {
			helpers[name] = true
		}
	}
	helpers["ValidOperationIdentifier"] = true
	helpers["ValidAttemptIdentifier"] = true
	helpers["ValidProcessNumber"] = true
	helpers["ValidSet"] = true
	// Only the target server and the private update packages know migration execution.
	for _, name := range []string{"BuildMigrationOrder", "MeasureMigration", "ReceiveMigrationAnswer",
		"RunCandidateMigration", "SendMigrationGrant", "ServerProgramOrderReader", "MigrationFirstAttemptDeparted",
		"sendUpdateMigrationGrant", "waitUpdateNaturalExit", "observeUpdateMigrationExit"} {
		helpers[name] = true
	}
	helpers["BindingCommitment"] = true
	for _, name := range []string{"ProgressEvidence", "ProgressEvidenceKind", "DecodeProgressEvidence", "CommitProgress", "LandedProgress", "CopyProgress", "MigratedProgress", "ProgramsProgress", "HealthProgress"} {
		helpers[name] = true
	}
	for _, name := range []string{"HostMember", "EntryIdentity", "EntryText", "CustodyIdentifier", "ValidHealth"} {
		helpers[name] = true
	}
	helpers["FirstReference"] = true
	helpers["CustodyIdentifier"] = true
	helpers["ClassifyStageClaim"] = true
	helpers["StageAbsence"] = true
	helpers["SweepPlace"] = true
	helpers["ReserveAllocation"] = true
	helpers["ReserveLayout"] = true
	helpers["ReservePieces"] = true
	helpers["FundedRecoveryStarts"] = true
	helpers["CheckBudget"] = true
	helpers["ReadSQLEvidence"] = true
	helpers["SQLEvidence"] = true
	helpers["SQLReading"] = true
	helpers["SQLStart"] = true
	helpers["MoveSourceExact"] = true
	helpers["MoveSourceDiffers"] = true
	for _, name := range []string{"HandoffRow", "HandoffProjection", "HandoffMeaning", "HandoffSelection",
		"HandoffOld", "HandoffPreStaged", "HandoffOwnStaged", "HandoffActivating", "HandoffCommitted", "HandoffFaulted"} {
		helpers[name] = true
	}
	nextNames, err := updateNextDeclarations()
	if err != nil {
		violations = append(violations, "update/next.go: cannot read classifier declarations")
	}
	// The two checks are private interfaces, with no shipped selector.
	helpers["RevalidateHostSession"] = true
	helpers["RevalidateInstallation"] = true
	helpers["WithStartingUpdate"] = true
	for _, name := range []string{"ObserveNames", "LookIdleNames", "RestoreIdleNames", "SettleHandoff", "SettledHandoff", "SettleTrust"} {
		helpers[name] = true
	}
	isUpdateFile := func(name string) bool {
		switch name {
		case "update_record.go", "update_fence.go", "update_transaction.go", "update_selector.go", "update_log.go", "update_owner.go", "update_store.go",
			"update_admit_cold_linux.go", updateAdmissionSourceFile, "update_barrier.go", "update_budget_linux.go", "update_capacity.go", "update_claim.go", "update_cold.go", "update_cold_linux.go", "update_copy_linux.go", "update_plan.go", updatePreparationSourceFile, updateQuiesceSourceFile, updateCandidateSourceFile, "update_progress.go", "update_reap.go", "update_reference.go", "update_terminal.go", "update_permit.go", "update_process_linux.go", "update_reserve_linux.go", "update_exit_linux.go",
			"update_pgconfig.go", "update_postgres_linux.go", "update_pgstop_linux.go", "update_land_linux.go", "update_manifest_linux.go", "update_sql_linux.go", "update_prole_linux.go", "update_dispose_linux.go", "update_witness_linux.go", "update_evidence.go", "update_ticket_linux.go", "update_port_linux.go", "update_mark.go",
			"update_sql_history_linux.go", "update_attempts_linux.go", "update_health_linux.go", updatePrivatePGOriginFile, "update_event_linux.go", "update_pgdepart_linux.go", updateLandStepFile, "update_custody_linux.go", "update_target_linux.go", "update_forward_pg_linux.go",
			"update_recovery_source_linux.go", "update_context_linux.go", updateMigrationAttemptFile, "update_stage_port_linux.go", "update_copy_port_linux.go", "update_abort_linux.go", "update_remainder_linux.go", updateStartingHoldFile, updatePrefixFile, updatePhysicalSourceFile, updateSettlementSourceFile, updateForwardSourceFile, updateSwitchPortSourceFile, updateDiscardFile, updateStatusSourceFile, updateFinalFile, updateHelperEntryLinuxFile, updateHelperEntryOtherFile, "update_versions_linux.go":
			return true
		default:
			return false
		}
	}
	for name, source := range sourceText {
		if strings.HasSuffix(name, "_test.go") || !strings.HasSuffix(name, ".go") {
			continue
		}
		// Windows checkouts use CRLF. Normalize before any source contracts run.
		source = strings.ReplaceAll(source, "\r\n", "\n")
		file, err := row.admissionReadOnlyParse(name, source)
		if err != nil {
			violations = append(violations, name+": cannot parse local cell source")
			continue
		}
		sources[name] = file
		for _, imported := range file.Imports {
			path, _ := strconv.Unquote(imported.Path.Value)
			switch path {
			case updateProbeImport:
				if (name == "update_process_linux.go" || name == "update_health_linux.go") && imported.Name == nil {
					continue
				}
				violations = append(violations, name+": imports the private update probe")
			case "github.com/witwave-ai/witself/internal/localcell/trust",
				"github.com/witwave-ai/witself/internal/localcell/update/bridge":
				violations = append(violations, name+": imports update trust records")
			}
		}
		if !isUpdateFile(name) {
			continue
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				key := updateDeclarationKey{name, updateReceiverName(declaration), declaration.Name.Name}
				inventory[key] = true
				// These interface methods are reached through their private types.
				if key == (updateDeclarationKey{"update_barrier.go", "updateBarrierRecord", "UnmarshalJSON"}) ||
					key == (updateDeclarationKey{"update_process_linux.go", "updateProcessLog", "Write"}) ||
					key == (updateDeclarationKey{"update_versions_linux.go", "updateVersionOutput", "Write"}) ||
					key == (updateDeclarationKey{"update_prole_linux.go", "updateProofLogExec", "Exec"}) {
					continue
				}
				helpers[declaration.Name.Name] = true
				helperEntry := key.receiver == "" && key.name == updateHelperEntryName &&
					(key.file == updateHelperEntryLinuxFile || key.file == updateHelperEntryOtherFile)
				contextEntry := key == (updateDeclarationKey{"update_context_linux.go", "", "WithUpdateOperation"})
				commandEntry := false
				if key == (updateDeclarationKey{"update_port_linux.go", "Cell", updateCommandEntryName}) {
					_, commandEntry = declaration.Recv.List[0].Type.(*ast.StarExpr)
				}
				statusEntry := false
				if key == (updateDeclarationKey{updateStatusSourceFile, "Cell", "ReadUpdateStatus"}) {
					_, statusEntry = declaration.Recv.List[0].Type.(*ast.StarExpr)
				}
				startingEntry := key.file == updateStartingHoldFile && declaration.Recv != nil &&
					((key.name == "WithStartingUpdate" && types.ExprString(declaration.Recv.List[0].Type) == "*Cell") ||
						((key.name == "RevalidateInstallation" || key.name == "RevalidateHostSession") &&
							types.ExprString(declaration.Recv.List[0].Type) == "*startingUpdateHold"))
				if declaration.Name.IsExported() && !helperEntry && !commandEntry && !contextEntry && !startingEntry && !statusEntry {
					violations = append(violations, name+": update helper became public")
				}
				if declaration.Name.Name == "init" {
					violations = append(violations, name+": update foundations contain init")
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					var names []*ast.Ident
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						names = spec.Names
					case *ast.TypeSpec:
						names = []*ast.Ident{spec.Name}
					}
					for _, identifier := range names {
						inventory[updateDeclarationKey{name, "", identifier.Name}] = true
						helpers[identifier.Name] = true
						if identifier.IsExported() {
							violations = append(violations, name+": update declaration became public")
						}
					}
				}
			}
		}
	}
	if !isUpdateFilePresent(sources) {
		violations = append(violations, "update helper inventory is empty")
	}
	transitionClosureValid := len(maintenanceTransitionContract(sourceText)) == 0
	for name, file := range sources {
		nextRefs := updateNextReferences(name, file, nextNames)
		factRefs := updateBridgeFactReferences(file)
		// The parser resolves lexical bindings even for snippets without imports
		// or complete package types. Register declarations inside functions only;
		// a package variable alias is never mistaken for a permitted local.
		locals := make(map[ast.Node]bool)
		registerLocals := func(node ast.Node) {
			ast.Inspect(node, func(child ast.Node) bool {
				var identifiers []*ast.Ident
				switch child := child.(type) {
				case *ast.Field:
					identifiers = child.Names
				case *ast.ValueSpec:
					identifiers = child.Names
				case *ast.TypeSpec:
					identifiers = []*ast.Ident{child.Name}
				case *ast.AssignStmt:
					if child.Tok == token.DEFINE {
						for _, expression := range child.Lhs {
							if identifier, ok := expression.(*ast.Ident); ok {
								identifiers = append(identifiers, identifier)
							}
						}
					}
				case *ast.RangeStmt:
					if child.Tok == token.DEFINE {
						for _, expression := range []ast.Expr{child.Key, child.Value} {
							if identifier, ok := expression.(*ast.Ident); ok {
								identifiers = append(identifiers, identifier)
							}
						}
					}
				}
				for _, identifier := range identifiers {
					if identifier.Obj != nil {
						if declaration, ok := identifier.Obj.Decl.(ast.Node); ok {
							locals[declaration] = true
						}
					}
				}
				return true
			})
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncDecl:
				registerLocals(node)
			case *ast.FuncLit:
				registerLocals(node)
			case *ast.TypeSpec:
				reviewedPairHold := name == "update_hold_linux.go" && node.Name.Name == "UpdateHold" && !locals[node]
				if strings.HasPrefix(node.Name.Name, "Update") && !reviewedPairHold {
					violations = append(violations, name+": public update type was reintroduced")
				}
			}
			return true
		})
		inspect := func(node ast.Node, owner string, admissions map[ast.Node]bool, writerAdmission bool) {
			readingMark := name == markReader.file && owner == markReader.name
			ast.Inspect(node, func(child ast.Node) bool {
				if admissions[child] {
					return false
				}
				switch child := child.(type) {
				case *ast.SelectorExpr:
					if readingMark && child.Sel.Name == "readMaintenanceFence" {
						return false
					}
					if writerAdmission && (child.Sel.Name == "readMaintenanceFence" || child.Sel.Name == "updateLineAllows") {
						return false
					}
					if helpers[child.Sel.Name] {
						violations = append(violations, fmt.Sprintf("%s: %s selects update helper %s", name, owner, child.Sel.Name))
						if child.Sel.Name == "maintenanceFenceAllows" {
							for _, declaration := range file.Decls {
								fn, ok := declaration.(*ast.FuncDecl)
								if !ok || fn.Name.Name != owner {
									continue
								}
								invariant := ordinaryMaintenanceAdmissionOwner(name, fn)
								if invariant == "" {
									invariant = "literal_zero_direct_error_return"
								}
								violations = append(violations, owner+"_"+invariant)
							}
						}
					}
				case *ast.Ident:
					if readingMark && (child.Name == "updateMarkEntry" || child.Name == "updateMarkEntryNext" || nextRefs[child] &&
						updateNextMarkReference("internal/localcell/"+name, "(*Cell)."+owner, child.Name)) {
						return true
					}
					if writerAdmission && (child.Name == "errMaintenanceFenceActive" || child.Name == "ErrUpdateOpen" || child.Name == "MaintenanceCancelled") {
						return true
					}
					var declaration ast.Node
					if child.Obj != nil {
						declaration, _ = child.Obj.Decl.(ast.Node)
					}
					if (helpers[child.Name] || nextRefs[child] || factRefs[child]) && !locals[declaration] {
						violations = append(violations, fmt.Sprintf("%s: %s references update helper %s", name, owner, child.Name))
					}
				}
				return true
			})
		}
		for _, declaration := range file.Decls {
			violations = append(violations, updatePrivatePGOriginViolations(name, declaration, nextRefs)...)
			violations = append(violations, updateExitProofViolations(name, declaration)...)
			violations = append(violations, updateLandingProofViolations(name, declaration)...)
			violations = append(violations, updateLandingReceiptViolations(name, declaration)...)
			violations = append(violations, updateStartingHoldViolations(name, declaration)...)
			violations = append(violations, updateRemovalFoundationViolations(name, declaration)...)
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Name.Name == "Update" || declaration.Name.Name == "repairUpdate" {
					violations = append(violations, name+": public update or Repair bridge was reintroduced")
				}
				key := updateDeclarationKey{name, updateReceiverName(declaration), declaration.Name.Name}
				if key.name == opener.name && key != opener {
					violations = append(violations, name+": declares the update journal opener outside update_log.go on updateStore")
					continue
				}
				if inventory[key] && key != ordinaryWriter && key != markReader || key.file == updateWriterFile && key.receiver == "Cell" &&
					(key.name == "RemovalAllows" || key.name == "RemovalBegun") {
					continue
				}
				startReader := key == (updateDeclarationKey{"update_writer.go", "Cell", "updateLineAllows"})
				registration := key == (updateDeclarationKey{"update_writer.go", "Cell", "AdmitServiceRegistration"})
				startEffect := key == (updateDeclarationKey{"service_systemd_adapter.go", "systemdUserAdapter", "admitStartEffect"})
				if helpers[key.name] && !inventory[key] && !startReader && !registration && !startEffect {
					violations = append(violations, name+": non-inventoried declaration reuses update helper "+declaration.Name.Name)
				}
				if declaration.Body != nil {
					admissions := updateAllOrdinaryAdmissions(name, declaration)
					if declaration.Name.Name == "setServiceDesiredStateLocked" && !transitionClosureValid {
						admissions = nil
					}
					if startReader {
						admissions = updateStartOpenAnswer(declaration)
					}
					inspect(declaration.Body, declaration.Name.Name, admissions, key == ordinaryWriter)
				}
			case *ast.GenDecl:
				if isUpdateFile(name) {
					// A foundation initializer may bind a function value as a seam,
					// but a call there would run update code at package load with
					// no shipped reference for the checks below to find.
					for _, spec := range declaration.Specs {
						value, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for _, initializer := range value.Values {
							ast.Inspect(initializer, func(child ast.Node) bool {
								switch child.(type) {
								case *ast.FuncLit:
									return false
								case *ast.CallExpr:
									violations = append(violations, name+": update foundations run code at package initialization")
								}
								return true
							})
						}
					}
					continue
				}
				for _, spec := range declaration.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok {
						for _, initializer := range value.Values {
							inspect(initializer, "package initializer", nil, false)
						}
					}
				}
			}
		}
	}
	if sources["update_selector.go"] != nil {
		violations = append(violations, updateSwitchBindingViolations(sources)...)
	}
	if sources["update_exit_linux.go"] != nil && sources["update_attempts_linux.go"] != nil &&
		sources["update_process_linux.go"] != nil {
		violations = append(violations, updateMigrationEndViolations(sources)...)
	}
	sort.Strings(violations)
	return violations
}

// Count binding constructions across the product package, including literals
// and conversions through locally named types. The source comparison only
// reads the preceding installation's binding.
func updateSwitchBindingViolations(sources map[string]*ast.File) []string {
	type bindingAlias struct {
		file *ast.File
		spec *ast.TypeSpec
	}
	qualifiers := map[*ast.File][]string{}
	aliases := map[string][]bindingAlias{}
	for _, file := range sources {
		for _, imported := range file.Imports {
			if path, _ := strconv.Unquote(imported.Path.Value); path == updateNextImport {
				qualifier := "update"
				if imported.Name != nil {
					qualifier = imported.Name.Name
				}
				qualifiers[file] = append(qualifiers[file], qualifier)
			}
		}
		for name, object := range file.Scope.Objects {
			if spec, ok := object.Decl.(*ast.TypeSpec); ok {
				aliases[name] = append(aliases[name], bindingAlias{file, spec})
			}
		}
	}
	var isBinding func(*ast.File, ast.Expr, map[*ast.TypeSpec]bool) bool
	isBinding = func(file *ast.File, expression ast.Expr, visited map[*ast.TypeSpec]bool) bool {
		switch expression := ast.Unparen(expression).(type) {
		case *ast.SelectorExpr:
			prefix, ok := expression.X.(*ast.Ident)
			return ok && prefix.Obj == nil && expression.Sel.Name == "Binding" && slices.Contains(qualifiers[file], prefix.Name)
		case *ast.Ident:
			candidates := aliases[expression.Name]
			if expression.Obj != nil {
				spec, ok := expression.Obj.Decl.(*ast.TypeSpec)
				if !ok {
					return false
				}
				candidates = []bindingAlias{{file, spec}}
			} else if expression.Name == "Binding" && slices.Contains(qualifiers[file], ".") {
				return true
			}
			for _, candidate := range candidates {
				if !visited[candidate.spec] {
					visited[candidate.spec] = true
					if isBinding(candidate.file, candidate.spec.Type, visited) {
						return true
					}
				}
			}
		}
		return false
	}
	var violations []string
	var constructors int
	for name, file := range sources {
		for _, declaration := range file.Decls {
			referencesDeclarations(declaration, func(owner string, node ast.Node) {
				ast.Inspect(node, func(node ast.Node) bool {
					var target ast.Expr
					switch node := node.(type) {
					case *ast.BinaryExpr:
						if name == "update_transaction.go" && owner == "updateTxnSourceBindingMatches" &&
							admissionNodeText(node) == "previous == (update.Binding{})" {
							return false
						}
					case *ast.CompositeLit:
						target = node.Type
					case *ast.CallExpr:
						target = node.Fun
						if builtin, ok := target.(*ast.Ident); ok && builtin.Name == "new" && builtin.Obj == nil && len(node.Args) == 1 {
							target = node.Args[0]
						}
					}
					if target != nil && isBinding(file, target, map[*ast.TypeSpec]bool{}) {
						if name == "update_selector.go" && owner == "updateTxnSwitchBinding" {
							constructors++
						} else {
							violations = append(violations, name+": "+owner+" constructs a switch binding outside updateTxnSwitchBinding")
						}
					}
					return true
				})
			})
		}
	}
	if constructors != 1 {
		violations = append(violations, "update_selector.go: expected one switch binding construction in updateTxnSwitchBinding")
	}
	return violations
}

const (
	updateWriterFile           = "update_writer.go"
	updateLandStepFile         = "update_land_step_linux.go"
	updateLandStepOwner        = "(updateStore).landUpdateOperation"
	updateLandStepMark         = "s.cell.readUpdateMark(ctx)"
	updatePrefixFile           = "update_prefix_linux.go"
	updateDiscardFile          = "update_discard_linux.go"
	updateStatusSourceFile     = "update_status_linux.go"
	updateFinalFile            = "update_final_linux.go"
	updateOpeningMark          = "c.readUpdateMark(ctx)"
	updatePhysicalSourceFile   = "update_physical_read_linux.go"
	updatePhysicalObserveOwner = "(*updateCommandScope).observeCommandPhysical"
	updateSettlementSourceFile = "update_settle_linux.go"
	updateSettlementOwner      = "(*updateCommandScope).finishCommandUpdate"
	updateForwardSourceFile    = "update_forward_linux.go"
	updateForwardOwner         = "(*updateCommandScope).finishCommandForward"
	updateSwitchPortSourceFile = "update_switch_port_linux.go"
)

var updateRemovalNames = map[string]bool{
	"RemovalAllows": true, "ErrRemovalBlocked": true, "setServiceDesiredStateForRemoval": true,
	"WithGuardedRemoval": true, "guardedRemoval": true, "guardedRemovalKey": true,
	"RemovalBegun": true, "readUpdateMark": true,
}

// The ordinary line guard reads the operation journal and settles a finished
// update's closing line before it answers.
const updateLineAdmissionBody = `evidence := journalUpdateEvidence{ctx: ctx, prefix: sha256.New()}
progress, err := c.readJournal(ctx, &evidence)
if err != nil { return err }
if progress.pending != nil && progress.pending.Operation == "update" { return ErrUpdateOpen }
if evidence.closureLine != "" && evidence.closureEnd == progress.durableBytes { return c.settleUpdateJournalClosure(ctx, progress.readFile, &evidence) }
return ctx.Err()`

// These bodies connect an otherwise private update observation to removal. A
// body pin also prevents a caller through that observation reaching an update
// writer or taking a lock that its caller must already hold.
var updateRemovalBodyPins = map[updateDeclarationKey]string{
	{updateWriterFile, "Cell", "updateLineAllows"}: updateLineAdmissionBody,
	{updateWriterFile, "Cell", "RemovalAllows"}: `err := c.maintenanceFenceAllows(ctx, 0)
if err == nil { err = c.updateLineAllows(ctx) }
if errors.Is(err, errMaintenanceFenceActive) || errors.Is(err, ErrUpdateOpen) {
 if begun, markErr := c.RemovalBegun(ctx); markErr == nil && begun { return nil }
 return errors.Join(ErrRemovalBlocked, err)
}
return err`,
	{updateWriterFile, "Cell", "RemovalBegun"}: `mark, err := c.readUpdateMark(ctx)
return mark == update.NextExact, err`,
	{updateWriterFile, "", "WithGuardedRemoval"}: `return context.WithValue(ctx, guardedRemovalKey{}, true)`,
	{updateWriterFile, "", "guardedRemoval"}:     `return ctx.Value(guardedRemovalKey{}) == true`,
}

var updateRemovalCallPins = map[updateDeclarationKey][]string{
	{updateLandStepFile, "updateStore", "landUpdateOperation"}:            {updateLandStepMark},
	{updatePrefixFile, "Cell", "readUpdateOpening"}:                       {updateOpeningMark},
	{updateStatusSourceFile, "Cell", "readUpdateStatusOnce"}:              {updateOpeningMark},
	{"removal_hold.go", "Cell", "ReconcileRemovalBoot"}:                   {"c.RemovalAllows(ctx)"},
	{"removal_hold.go", "Cell", "StopInterruptedInstall"}:                 {"c.RemovalAllows(ctx)"},
	{"service_descriptor.go", "Cell", "setServiceDesiredStateForRemoval"}: {"guardedRemoval(ctx)", "c.RemovalAllows(ctx)"},
	{"service_descriptor.go", "Cell", "RepairService"}:                    {"c.setServiceDesiredStateForRemoval(ctx)", "guardedRemoval(ctx)", "c.RemovalAllows(ctx)"},
	{"service_control_exit.go", "Cell", "exitServiceHostForRemoval"}: {
		"c.setServiceDesiredStateForRemoval(ctx)",
		"guardedRemoval(ctx)", "c.RemovalAllows(ctx)",
		"guardedRemoval(ctx)", "c.RemovalAllows(ctx)",
	},
	{"service_systemd_adapter.go", "systemdUserAdapter", "Remove"}: {"errors.Is(err, ErrRemovalBlocked)", "guardedRemoval(ctx)", "cell.RemovalAllows(ctx)"},
}

func updateRemovalFoundationViolations(file string, declaration ast.Decl) []string {
	fn, _ := declaration.(*ast.FuncDecl)
	var expected []string
	var receiver *ast.Ident
	if fn != nil {
		key := updateDeclarationKey{file, updateReceiverName(fn), fn.Name.Name}
		if source := updateRemovalBodyPins[key]; source != "" {
			statements := admissionStatements(source)
			if fn.Body == nil || len(fn.Body.List) != len(statements) {
				return []string{file + ": changed removal admission body " + fn.Name.Name}
			}
			for index, want := range statements {
				if admissionNodeText(fn.Body.List[index]) != want {
					return []string{file + ": changed removal admission body " + fn.Name.Name}
				}
			}
			return nil
		}
		expected = updateRemovalCallPins[key]
		if key.receiver == "systemdUserAdapter" {
			receiver = maintenanceUnixAdapterCellBinding(fn)
		} else if fn.Recv != nil && len(fn.Recv.List[0].Names) == 1 {
			receiver = fn.Recv.List[0].Names[0]
		}
	}
	declarations := map[string]string{
		"ErrRemovalBlocked": `ErrRemovalBlocked = errors.New("local cell removal blocked")`,
		"guardedRemovalKey": "guardedRemovalKey struct{}",
	}
	var calls []string
	var violations []string
	admitted := map[ast.Node]bool{}
	ast.Inspect(declaration, func(node ast.Node) bool {
		if admitted[node] {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncDecl:
			if file == "update_mark.go" && updateReceiverName(node) == "Cell" && node.Name.Name == "readUpdateMark" {
				admitted[node.Name] = true
			}
			if slices.Contains(expected, "guardedRemoval(ctx)") && node.Name.Name == "setServiceDesiredStateForRemoval" {
				admitted[node.Name] = true
			}
		case *ast.ValueSpec:
			if file == updateWriterFile && len(node.Names) == 1 && admissionNodeText(node) == declarations[node.Names[0].Name] {
				return false
			}
		case *ast.TypeSpec:
			if file == updateWriterFile && admissionNodeText(node) == declarations[node.Name.Name] {
				return false
			}
		case *ast.CallExpr:
			var name string
			switch callee := node.Fun.(type) {
			case *ast.SelectorExpr:
				name = callee.Sel.Name
				if id, ok := callee.X.(*ast.Ident); len(expected) > 0 && name == "Is" && ok && id.Name == "errors" &&
					len(node.Args) == 2 && admissionNodeText(node.Args[1]) == "ErrRemovalBlocked" {
					const comparison = "errors.Is(err, ErrRemovalBlocked)"
					if slices.Contains(expected, comparison) && admissionNodeText(node) == comparison {
						admitted[node.Args[1]] = true
						calls = append(calls, comparison)
					}
				}
				on := callee.X
				if field, ok := on.(*ast.SelectorExpr); ok && slices.Contains(expected, updateLandStepMark) && admissionNodeText(node) == updateLandStepMark {
					on = field.X
				}
				binding, ok := on.(*ast.Ident)
				if !ok || receiver == nil || binding.Obj == nil || binding.Obj != receiver.Obj {
					return true
				}
			case *ast.Ident:
				name = callee.Name
			}
			if updateRemovalNames[name] && fn != nil && len(node.Args) > 0 && leaseWaitOwnContext(fn, node.Args[0]) {
				call := admissionNodeText(node)
				if slices.Contains(expected, call) {
					admitted[node.Fun] = true
					calls = append(calls, call)
				}
			}
		case *ast.SelectorExpr:
			if updateRemovalNames[node.Sel.Name] {
				violations = append(violations, file+": unexpected removal admission selector "+node.Sel.Name)
				return false
			}
		case *ast.Ident:
			if updateRemovalNames[node.Name] {
				violations = append(violations, file+": unexpected removal admission name "+node.Name)
			}
		}
		return true
	})
	if fn != nil && !slices.Equal(calls, expected) {
		violations = append(violations, file+": changed removal admission references "+fn.Name.Name)
	}
	if fn != nil && file == "service_control_exit.go" && fn.Name.Name == "exitServiceHostForRemoval" && !removalHostRequestOrder(fn) {
		violations = append(violations, file+": changed removal request admission order")
	}
	if fn != nil && file == "removal_hold.go" && len(expected) != 0 && !removalHoldAdmissionOrder(fn) {
		violations = append(violations, file+": changed removal hold admission order "+fn.Name.Name)
	}
	return violations
}

func removalHoldAdmissionOrder(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}
	const own = `lock, err := acquireLock(ctx, c.cfg.Root, false)
if err != nil { return err }
if lock == nil { return ErrCellNotStopped }
defer func() { _ = lock.Close() }()`
	var before, after string
	if fn.Name.Name == "StopInterruptedInstall" {
		before = `if err := c.validateRoot(false); err != nil { return err }`
		after = `if err := c.removalBoundary("before_interrupted_install_stop"); err != nil { return err }
if err := c.RemovalAllows(ctx); err != nil { return err }
progress, err := c.readJournal(ctx)`
	} else {
		before = `if observed.earlierBoot == "" { return nil }`
		after = `if err := c.removalBoundary("before_boot_reconciliation"); err != nil { return err }
if err := c.RemovalAllows(ctx); err != nil { return err }
boot, err := serviceBootID()`
	}
	want := admissionStatements(before + "\n" + own + "\n" + after)
	if len(fn.Body.List) < len(want) {
		return false
	}
	for i, statement := range want {
		if admissionNodeText(fn.Body.List[i]) != statement {
			return false
		}
	}
	return true
}

func removalHostRequestOrder(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}
	stopped := admissionStatements(`if err := c.setServiceDesiredStateForRemoval(ctx); err != nil { return err }`)[0]
	stop := admissionStatements(`if guardedRemoval(ctx) {
 if err := c.RemovalAllows(ctx); err != nil {
  if repeated { return errors.Join(ErrServiceRemovalFailed, err) }
  return err
 }
}
_, err := c.Control(ctx, "stop")`)
	exit := admissionStatements(`if guardedRemoval(ctx) {
 if err := c.RemovalAllows(ctx); err != nil { return errors.Join(ErrServiceRemovalFailed, err) }
}
session, err := c.startHostExitRequest(ctx, envelope)`)
	matches := func(statements []ast.Stmt, want []string) bool {
		return len(statements) >= 2 && admissionNodeText(statements[0]) == want[0] && admissionNodeText(statements[1]) == want[1]
	}
	hostless, stops, exits := 0, 0, 0
	for i, statement := range fn.Body.List {
		switch statement := statement.(type) {
		case *ast.IfStmt:
			if admissionNodeText(statement.Cond) == "!held" && len(statement.Body.List) > 0 &&
				admissionNodeText(statement.Body.List[0]) == stopped {
				hostless++
			}
			if matches(fn.Body.List[i:], exit) {
				exits++
			}
		case *ast.ForStmt:
			if statement.Init != nil && admissionNodeText(statement.Init) == "repeated := false" && statement.Cond == nil &&
				statement.Post != nil && admissionNodeText(statement.Post) == "repeated = true" && matches(statement.Body.List, stop) {
				stops++
			}
		}
	}
	return hostless == 1 && stops == 1 && exits == 1
}

func isUpdateFilePresent(sources map[string]*ast.File) bool {
	for _, name := range []string{"update_record.go", "update_fence.go"} {
		if file := sources[name]; file != nil && len(file.Decls) > 0 {
			return true
		}
	}
	return false
}

// Inspect the origin's members before the ordinary helper inventory exemption.
// The classifier name collector does not include fields.
func updatePrivatePGOriginViolations(name string, declaration ast.Decl, nextRefs map[*ast.Ident]bool) []string {
	var violations []string
	referencesDeclarations(declaration, func(owner string, node ast.Node) {
		_, function := node.(*ast.FuncDecl)
		origin := function && name == updatePrivatePGOriginFile && owner == updatePrivatePGOriginOwner
		physical := function && name == updatePhysicalSourceFile && owner == updatePhysicalObserveOwner
		setter := function && name == "update_process_linux.go" && owner == "launchUpdateProcess"
		originComparisons := updatePGDepartureOriginComparisons("internal/localcell/"+name, owner, node)
		var stampAccess, physicalFact *ast.Ident
		if spec, ok := node.(*ast.TypeSpec); ok && name == "update_hold_linux.go" && owner == "UpdateHold" {
			if fields, ok := spec.Type.(*ast.StructType); ok {
				for _, field := range fields.Fields.List {
					if len(field.Names) == 1 && field.Names[0].Name == "privatePGPermission" && types.ExprString(field.Type) == "string" {
						stampAccess = field.Names[0]
					}
				}
			}
		}
		ast.Inspect(node, func(child ast.Node) bool {
			if literal, ok := child.(*ast.CompositeLit); ok && literal.Type != nil && len(literal.Elts) != 0 &&
				types.ExprString(literal.Type) == "UpdateHold" {
				if _, keyed := literal.Elts[0].(*ast.KeyValueExpr); !keyed {
					violations = append(violations, name+": "+owner+" initializes an update hold positionally")
				}
			}
			if assignment, ok := child.(*ast.AssignStmt); ok && stampAccess == nil && len(assignment.Lhs) == 1 && len(assignment.Rhs) == 1 {
				var stamp ast.Expr
				switch {
				case setter && assignment.Tok == token.ASSIGN && types.ExprString(assignment.Rhs[0]) == "grant.Permission":
					stamp = assignment.Lhs[0]
				case origin && assignment.Tok == token.ASSIGN && types.ExprString(assignment.Lhs[0]) == "stamp":
					stamp = assignment.Rhs[0]
				}
				if stamp != nil && types.ExprString(stamp) == "s.hold.privatePGPermission" {
					stampAccess = referencesIdentifier(stamp)
				}
			}
			if assignment, ok := child.(*ast.AssignStmt); ok && physical && physicalFact == nil && assignment.Tok == token.ASSIGN &&
				len(assignment.Lhs) == 2 && len(assignment.Rhs) == 1 &&
				types.ExprString(assignment.Lhs[0]) == "facts.PGLaunchedHere" && types.ExprString(assignment.Lhs[1]) == "_" &&
				types.ExprString(assignment.Rhs[0]) == "store.updatePrivatePGOrigin(ctx, opening.subject, progress, attempts, retained)" {
				physicalFact = referencesIdentifier(assignment.Lhs[0])
			}
			if identifier, ok := child.(*ast.Ident); ok {
				switch {
				case identifier.Name == "privatePGPermission" && identifier != stampAccess:
					violations = append(violations, name+": "+owner+" uses the private PostgreSQL permission stamp outside its approved access")
				case identifier.Name == "PGLaunchedHere" && !origin && identifier != physicalFact:
					violations = append(violations, name+": "+owner+" uses the private PostgreSQL origin fact")
				case name == updatePrivatePGOriginFile && nextRefs[identifier] &&
					!updateNextPrivatePGReference("internal/localcell/"+name, owner, identifier.Name):
					violations = append(violations, name+": "+owner+" references classifier name "+identifier.Name)
				case name == updatePGDepartureFile && nextRefs[identifier] && !originComparisons[identifier]:
					violations = append(violations, name+": "+owner+" references classifier name "+identifier.Name)
				}
			}
			return true
		})
	})
	return violations
}

// Count type uses in each declaration so an alias cannot introduce a maker.
// The store only inspects the two interfaces and cannot construct this holder.
func updateStartingHoldViolations(name string, declaration ast.Decl) []string {
	const hold = "startingUpdateHold"
	var violations []string
	referencesDeclarations(declaration, func(owner string, node ast.Node) {
		var uses int
		for child := range ast.Preorder(node) {
			id, ok := child.(*ast.Ident)
			if !ok {
				continue
			}
			if id.Name == hold {
				uses++
			}
			if name == updateStartingHoldFile && (id.Name == "MeasureUpdateStage" || id.Name == "measureUpdateStage") {
				violations = append(violations, name+": "+owner+" reaches stage measurement "+id.Name)
			}
		}
		var allowed int
		switch name + ":" + owner {
		case updateStartingHoldFile + ":" + hold,
			updateStartingHoldFile + ":(*Cell).WithStartingUpdate",
			updateStartingHoldFile + ":(*startingUpdateHold).RevalidateInstallation",
			updateStartingHoldFile + ":(*startingUpdateHold).RevalidateHostSession":
			allowed = 1
		case "update_store.go:(updateStore).checkStartingHold":
			allowed = 2
		}
		if uses > allowed {
			violations = append(violations, name+": "+owner+" has an unreviewed starting hold type use")
		}
	})
	return violations
}

// Check the wait and receipt producers even in inventoried update functions.
func updateMigrationEndViolations(sources map[string]*ast.File) []string {
	const process, exit = "update_process_linux.go", "update_exit_linux.go"
	const prove = exit + ":(updateStore).proveUpdateExitWithMode"
	pins := map[string]map[string]string{
		process + ":updateLaunchedProcess": {
			"shared_completion": "completion *updateProcessCompletion",
		},
		process + ":launchUpdateProcess": {
			"one_completion_after_start": `if cmd.Start() != nil {
				closeLog()
				return p, errUpdateProcess
			}
			completion := &updateProcessCompletion{done: make(chan struct{})}
			p.completion = completion
			p.timeout = s.cell.cfg.Timeout
			p.PID = cmd.Process.Pid
			go func() {
				completion.err = cmd.Wait()
				closeLog()
				close(completion.done)
			}()`,
		},
		process + ":(updateLaunchedProcess).waitUpdateNaturalExit": {
			"wait_result": `select {
			case <-waitCtx.Done():
			case <-p.completion.done:
			}
			if err := waitCtx.Err(); err != nil {
				return err
			}
			if p.completion.err != nil {
				return errUpdateProcessNaturalExit
			}
			return nil`,
		},
		exit + ":validUpdateExitReason": {
			"active_reasons": "return reason == updateExitAbort || reason == updateExitCommit",
		},
		exit + ":validUpdateExitMode": {
			"active_modes": "return validUpdateExitReason(reason) && (mode <= updateExitFast || mode == updateExitHardAbort && reason == updateExitAbort)",
		},
		exit + ":validUpdateExitProofMode": {
			"observing_pair": "return validUpdateExitMode(reason, mode) || reason == updateExitMigration && mode == updateExitObserve",
		},
		exit + ":(updateStore).stopUpdateExitProcess": {
			"active_signal_gate": `if !validUpdateExitMode(reason, mode) {
				return updateExitUnknown
			}`,
		},
		prove: {
			"proof_entrance": `if !validUpdateExitProofMode(reason, mode) || s.cell == nil || s.hold == nil || !updateProcessHolds(ctx, s) {
				return updateExitResult{}
			}`,
			"observing_result": `firstMode := updateExitRestricted
			if observing {
				firstMode = mode
			}
			proof, ok := s.proveUpdateExitStage(ctx, attempts[:firstPG], permits, boot, reason, nil, &restricted, send, bound, firstMode)
			if !ok {
				return proof
			}
			if observing {
				return updateExitResult{migrationGone: ctx.Err() == nil}
			}
			if mode == updateExitRestricted {
				return updateExitResult{restrictedGone: true}
			}`,
			"active_departure": `proof, ok = s.proveUpdateExitStage(ctx, attempts[firstPG:], permits, boot, reason, final, &full, send, bound, mode)
			proof.restrictedGone = true
			if ok {
				proof.allGone = &updateAllGone{scope: scope, attempts: attempts, hold: s.hold, reason: reason, permits: permits}`,
		},
	}
	uses := map[string]map[string]int{
		prove:                      {"updateAllGone": 1, "allGone": 4, "restrictedGone": 2, "migrationGone": 1},
		exit + ":updateExitResult": {"migrationGone": 1},
		exit + ":(updateStore).observeUpdateMigrationExit": {"restrictedGone": 0, "allGone": 0},
		exit + ":(updateStore).proveUpdateExitStage":       {"restrictedGone": 0, "allGone": 0},
	}
	if sources[updateMigrationAttemptFile] != nil {
		pins[updateMigrationAttemptFile+":(updateStore).runUpdateMigration"] = map[string]string{
			"departure_source": `attempt, departed, err := s.proveUpdateMigrationDeparture(ctx, input)
			if err != nil {
				return updateMigrationProofLogin{}, err
			}`,
			"measured_departure": "update.MeasureMigration(input.pair, attempt.order, attempt.answer, departed)",
			"login_expiry":       "expires := time.Now().UTC().Add(updateMigrationProofLoginLifetime).Truncate(time.Microsecond)",
			"login_outcome": `password, err := s.createUpdateProofRole(loginCtx, input.start, attempt.postmaster, input.incarnation, expires)
			cancelLogin()
			if err != nil {
				return updateMigrationProofLogin{}, err
			}`,
			"measured_body":   "kind, body, err := update.MigratedProgress(attempt.postmaster.Attempt, attempt.migrator.Attempt, measured)",
			"published_body":  "s.appendHeldUpdateEvent(ctx, input.subject, &head, updateMigrating, updateTxnCompleted, kind, body)",
			"retained_expiry": "return updateMigrationProofLogin{password: password, expires: expires}, nil",
		}
		pins[updateMigrationAttemptFile+":updateMigrationProofLoginLifetime"] = map[string]string{
			"login_lifetime": "updateMigrationProofLoginLifetime = 10 * time.Minute",
		}
		pins[updateMigrationDepartureSite] = map[string]string{
			"retained_line":  "defer attempt.line.closeUpdateMigrationLine()",
			"retained_pidfd": "defer func() { _ = attempt.migrator.Handle.Close() }()",
		}
		uses[updateMigrationAttemptFile+":(updateStore).runUpdateMigration"] = map[string]int{"departed": 2}
		uses[updateMigrationAttemptFile+":(updateStore).proveUpdateMigrationDeparture"] = map[string]int{"migrationGone": 1}
	}
	var violations []string
	for name, file := range sources {
		for _, decl := range file.Decls {
			referencesDeclarations(decl, func(owner string, node ast.Node) {
				site := name + ":" + owner
				if rules := pins[site]; len(rules) != 0 {
					body := strings.Join(strings.Fields(admissionNodeText(node)), " ")
					for id, pin := range rules {
						if strings.Count(body, strings.Join(strings.Fields(pin), " ")) == 1 {
							delete(rules, id)
						}
					}
				}
				for child := range ast.Preorder(node) {
					id, ok := child.(*ast.Ident)
					if !ok {
						continue
					}
					if _, tracked := uses[site][id.Name]; tracked {
						uses[site][id.Name]--
					} else if id.Name == "migrationGone" {
						violations = append(violations, site+": observes or authors migration departure outside its producer")
					}
				}
			})
		}
	}
	for site, rules := range pins {
		for id := range rules {
			violations = append(violations, site+": "+id)
		}
	}
	for site, counts := range uses {
		for id, count := range counts {
			if count != 0 {
				violations = append(violations, site+": unexpected "+id+" use count")
			}
		}
	}
	if file := sources[process]; file != nil {
		waits := 0
		for node := range ast.Preorder(file) {
			if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == "Wait" {
				waits++
			}
		}
		if waits != 1 {
			violations = append(violations, process+": sole process waiter")
		}
	}
	sort.Strings(violations)
	return violations
}

// Only the attempt sweep can author a proof of departure. Its result may
// carry the proof's type, while every other use is refused.
func updateExitProofViolations(name string, declaration ast.Decl) []string {
	const file, proof = "update_exit_linux.go", "updateAllGone"
	var violations []string
	referencesDeclarations(declaration, func(owner string, node ast.Node) {
		var allowed ast.Node
		if name == file {
			switch node := node.(type) {
			case *ast.TypeSpec:
				switch owner {
				case proof:
					allowed = node.Name
				case "updateExitResult":
					allowed = node.Type
				}
			case *ast.FuncDecl:
				if owner == "(updateStore).proveUpdateExitWithMode" {
					return
				}
			}
		}
		postgresRecovery := name == "update_postgres_linux.go" && (owner == "(updateStore).recoverUpdatePostgres" || owner == "(updateStore).runUpdatePostgres")
		disposal := name == "update_dispose_linux.go" && (owner == "(*updateDisposalSession).publishUpdateDisposal" || owner == "(*updateDisposalSession).checkDisposalDeparture") ||
			name == "update_remainder_linux.go" && owner == "(*updateDisposalSession).settleUpdateRemainder"
		ticket := name == "update_ticket_linux.go" && (owner == "(updateStore).prepareUpdateMoveTicket" ||
			owner == "(updateStore).prepareUpdateMoveTicketAt" || owner == "(updateStore).proveUpdateTicket")
		if postgresRecovery || disposal || ticket {
			// These steps borrow the proof through one parameter. The return
			// type and body may never make one.
			for _, field := range node.(*ast.FuncDecl).Type.Params.List {
				pointer, ok := field.Type.(*ast.StarExpr)
				if !ok || len(field.Names) != 1 || field.Names[0].Name != "gone" {
					continue
				}
				if identifier, ok := pointer.X.(*ast.Ident); ok && identifier.Name == proof {
					allowed = identifier
				}
			}
		}
		ast.Inspect(node, func(child ast.Node) bool {
			if child == allowed {
				return false
			}
			if identifier, ok := child.(*ast.Ident); ok && identifier.Name == proof {
				violations = append(violations, name+": "+owner+" can author an update departure proof")
			}
			return true
		})
	})
	return violations
}

// A landing authors the proof. Publication can only borrow it as a parameter.
func updateLandingProofViolations(name string, declaration ast.Decl) []string {
	const store, proof = "update_store.go", "updateLandingProof"
	var violations []string
	referencesDeclarations(declaration, func(owner string, node ast.Node) {
		if name == store && owner == "(updateStore).landUpdateData" {
			return
		}
		var allowed ast.Node
		switch node := node.(type) {
		case *ast.TypeSpec:
			if name == store && owner == proof {
				allowed = node.Name
			}
			if name == "update_event_linux.go" && owner == "updateLandingPublicationReceipt" {
				if record, ok := node.Type.(*ast.StructType); ok {
					for _, field := range record.Fields.List {
						if pointer, ok := field.Type.(*ast.StarExpr); ok && len(field.Names) == 1 && field.Names[0].Name == "proof" {
							allowed = pointer.X
						}
					}
				}
			}
		case *ast.FuncDecl:
			if name == "update_manifest_linux.go" && (owner == "(updateStore).withUpdateLandingNames" || owner == "(updateStore).publishUpdateManifest") ||
				name == "update_reference.go" && owner == "(updateStore).publishUpdateReference" {
				for _, field := range node.Type.Params.List {
					if pointer, ok := field.Type.(*ast.StarExpr); ok && len(field.Names) == 1 && field.Names[0].Name == "proof" {
						allowed = pointer.X
					}
				}
			}
		}
		ast.Inspect(node, func(child ast.Node) bool {
			if id, ok := child.(*ast.Ident); ok && id.Name == proof && id != allowed {
				violations = append(violations, name+": "+owner+" can author an update landing proof")
			}
			return true
		})
	})
	return violations
}

// The landing step authors the receipt. The continuation borrows it, and the
// command scope keeps it in one member.
func updateLandingReceiptViolations(name string, declaration ast.Decl) []string {
	const file, receipt = "update_event_linux.go", "updateLandingPublicationReceipt"
	var violations []string
	referencesDeclarations(declaration, func(owner string, node ast.Node) {
		if name == updateLandStepFile && owner == updateLandStepOwner {
			return
		}
		var allowed ast.Node
		if scope, ok := node.(*ast.TypeSpec); ok && name == "update_port_linux.go" && owner == "updateCommandScope" {
			if record, ok := scope.Type.(*ast.StructType); ok {
				for _, field := range record.Fields.List {
					if pointer, ok := field.Type.(*ast.StarExpr); ok && len(field.Names) == 1 && field.Names[0].Name == "landing" {
						allowed = pointer.X
					}
				}
			}
		}
		if name == file {
			switch node := node.(type) {
			case *ast.TypeSpec:
				if owner == receipt {
					allowed = node.Name
				}
			case *ast.FuncDecl:
				if owner == "(updateStore).continueUpdateProgress" || owner == "(updateStore).readUpdateEventLanding" {
					for _, field := range node.Type.Params.List {
						if pointer, ok := field.Type.(*ast.StarExpr); ok && len(field.Names) == 1 {
							if id, ok := pointer.X.(*ast.Ident); ok && id.Name == receipt {
								allowed = id
							}
						}
					}
				}
			}
		}
		ast.Inspect(node, func(child ast.Node) bool {
			if id, ok := child.(*ast.Ident); ok && id.Name == receipt && id != allowed {
				violations = append(violations, name+": "+owner+" can author an update landing publication receipt")
			}
			return true
		})
	})
	return violations
}

// Keep update execution unreachable. Start gates may read the update journal at
// individually pinned sites under the existing holds.
func TestUpdateFoundationsRemainUnwired(t *testing.T) {
	sources := admissionReadSources(t)
	if failures := maintenanceAdmissionOwnerInventory(sources); len(failures) != 0 {
		t.Fatalf("update foundations are wired: %s", strings.Join(failures, "; "))
	}
	for _, ending := range []string{"LF", "CRLF"} {
		t.Run(ending, func(t *testing.T) {
			if ending == "CRLF" {
				for name, source := range sources {
					sources[name] = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\n", "\r\n")
				}
			}
			if violations := updateFoundationViolations(sources); len(violations) != 0 {
				t.Fatalf("update foundations are wired: %s", strings.Join(violations, "; "))
			}
		})
	}
}

func TestUpdateHelperFoundationFixtures(t *testing.T) {
	const dispatch = "package localcell\nfunc DispatchUpdateProcessHelper() {}\n"
	const process = "package localcell\nfunc buildUpdateProcessArgv() {}\nfunc validUpdateProcessPath() {}\n"
	for _, row := range []struct {
		name, file, addition, want string
	}{
		{"ordinary_dispatch", "shipped.go", "func shipped() { DispatchUpdateProcessHelper() }", "shipped references update helper DispatchUpdateProcessHelper"},
		{"ordinary_vector", "shipped.go", "func shipped() { buildUpdateProcessArgv() }", "shipped references update helper buildUpdateProcessArgv"},
		{"ordinary_path", "shipped.go", "func shipped() { validUpdateProcessPath() }", "shipped references update helper validUpdateProcessPath"},
		{"linux_other_export", updateHelperEntryLinuxFile, "func OtherHelper() {}", "update helper became public"},
		{"other_os_other_export", updateHelperEntryOtherFile, "func OtherHelper() {}", "update helper became public"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go":          "package localcell\ntype maintenanceFence struct{}\n",
				"update_process_linux.go":  process,
				updateHelperEntryLinuxFile: dispatch,
				updateHelperEntryOtherFile: dispatch,
				"shipped.go":               "package localcell\n",
			}
			sources[row.file] += row.addition + "\n"
			want := []string{row.file + ": " + row.want}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("helper foundation mutation with %q reported %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateSwitchBindingSourceContract(t *testing.T) {
	sources := admissionReadSources(t)
	for _, row := range []struct {
		name, file, before, after, want string
	}{
		{"shipped_builder", "commands.go", "", "\nvar borrowedSwitchBinding = updateTxnSwitchBinding\n",
			"commands.go: package initializer references update helper updateTxnSwitchBinding"},
		{"shipped_validator", "commands.go", "", "\nvar borrowedProgressValidator = validateUpdateProgressProof\n",
			"commands.go: package initializer references update helper validateUpdateProgressProof"},
		{"second_constructor", "update_selector.go", "\treturn update.Binding{", "\t_ = update.Binding{}\n\treturn update.Binding{",
			"update_selector.go: expected one switch binding construction in updateTxnSwitchBinding"},
		{"second_constructor_through_alias", "update_selector.go", "", "\ntype otherSwitchBinding = update.Binding\nfunc buildOtherSwitchBinding() otherSwitchBinding { return otherSwitchBinding{Intent: \"duplicate\"} }\n",
			"update_selector.go: buildOtherSwitchBinding constructs a switch binding outside updateTxnSwitchBinding"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				mutated := referencesEnding(sources, "\n")
				if row.before == "" {
					mutated[row.file] += row.after
				} else {
					if strings.Count(mutated[row.file], row.before) != 1 {
						t.Fatal("switch binding mutation boundary does not match once")
					}
					mutated[row.file] = strings.Replace(mutated[row.file], row.before, row.after, 1)
				}
				got := updateFoundationViolations(referencesEnding(mutated, ending))
				if !slices.Equal(got, []string{row.want}) {
					t.Fatalf("switch binding mutation with %q reported %v, want %s", ending, got, row.want)
				}
			}
		})
	}
}

func TestUpdateRemovalFoundationGuardFixtures(t *testing.T) {
	control := admissionReadSources(t)
	for _, row := range []struct {
		name, file, from, to, want string
	}{
		{"alias", "service_boot.go", "", `var removalAlias = (*Cell).RemovalAllows`, "unexpected removal admission selector RemovalAllows"},
		{"marker", "service_boot.go", "", `func qualify(ctx context.Context) { _ = WithGuardedRemoval(ctx) }`, "unexpected removal admission name WithGuardedRemoval"},
		{"other_foundation", "update_owner.go", "", `func (c *Cell) bad(ctx context.Context) { _ = c.RemovalAllows(ctx) }`, "unexpected removal admission selector RemovalAllows"},
		{"begun_alias", "service_boot.go", "", `var removalAlias = (*Cell).RemovalBegun`, "unexpected removal admission selector RemovalBegun"},
		{"mark_in_foundation", "update_owner.go", "", `func (c *Cell) bad(ctx context.Context) { _, _ = c.readUpdateMark(ctx) }`, "unexpected removal admission selector readUpdateMark"},
		{"second_landing_mark", updateLandStepFile, updateLandStepMark, updateLandStepMark + "; _, _ = " + updateLandStepMark, "changed removal admission references landUpdateOperation"},
		{"second_opening_mark", updatePrefixFile, updateOpeningMark, "func() (update.NextProof, error) { _, _ = " + updateOpeningMark + "; return " + updateOpeningMark + " }()", "changed removal admission references readUpdateOpening"},
		{"opening_mark_other_receiver", updatePrefixFile, updateOpeningMark, "other.readUpdateMark(ctx)", "changed removal admission references readUpdateOpening\nunexpected removal admission selector readUpdateMark"},
		{"mark_reader_write", "update_mark.go", "fence, err := c.readMaintenanceFence(ctx)", "_ = c.updateLineAllows(ctx); fence, err := c.readMaintenanceFence(ctx)", "readUpdateMark references update helper updateLineAllows\nreadUpdateMark selects update helper updateLineAllows"},
		{"mark_reader_next_facts", "update_mark.go", "fence, err := c.readMaintenanceFence(ctx)", "_ = update.NextFacts{}; fence, err := c.readMaintenanceFence(ctx)", "readUpdateMark references update helper NextFacts"},
		{"mark_comparison", updateWriterFile, "mark == update.NextExact", "mark == update.NextAbsent", "changed removal admission body RemovalBegun"},
		{"mark_refusal", updateWriterFile, "markErr == nil && begun", "markErr == nil || begun", "changed removal admission body RemovalAllows"},
		{"fence_order", updateWriterFile, "if err == nil {\n\t\terr = c.updateLineAllows(ctx)", "if err != nil {\n\t\terr = c.updateLineAllows(ctx)", "changed removal admission body RemovalAllows"},
		{"stop_retry_order", "service_control_exit.go", "repeated = true {", "repeated = false {", "changed removal request admission order"},
		{"operation_hold", "removal_hold.go", "acquireLock(ctx, c.cfg.Root, false)", "acquireLock(ctx, c.cfg.Root, true)", "changed removal hold admission order StopInterruptedInstall"},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := strings.ReplaceAll(control[row.file], "\r\n", "\n")
			mutant := source + "\n" + row.to + "\n"
			if row.from != "" {
				mutant = strings.Replace(source, row.from, row.to, 1)
				if mutant == source {
					t.Fatal("removal source mutation did not change its site")
				}
			}
			for _, ending := range []string{"\n", "\r\n"} {
				candidate := referencesEnding(map[string]string{
					"update_fence.go": "package localcell\ntype maintenanceFence struct{}",
					row.file:          mutant,
				}, ending)
				want := strings.Split(row.want, "\n")
				for i := range want {
					want[i] = row.file + ": " + want[i]
				}
				if got := updateFoundationViolations(candidate); !slices.Equal(got, want) {
					t.Fatalf("removal guard mutation with %q reported %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateFoundationsGuardFixtures(t *testing.T) {
	const foundation = `package localcell
type maintenanceFence struct{}
const updateGuardLimit = 1
func (c *Cell) maintenanceFenceAllows(generation int) error { return nil }
`
	cases := []struct {
		name, shipped, extraFoundation string
		flagged                        bool
	}{
		{"shipped_alias_M13", `var reviewFenceGate = (*Cell).maintenanceFenceAllows; func (c *Cell) Start() { _ = reviewFenceGate(c, 0) }`, "", true},
		{"foundation_alias_called_from_shipped", `func (c *Cell) Start() { _ = reviewFenceGate(c, 0) }`, `var reviewFenceGate = (*Cell).maintenanceFenceAllows`, true},
		{"free_valid_MV", `func valid(c *Cell) error { return c.maintenanceFenceAllows(0) }; func (c *Cell) Start() { _ = valid(c) }`, "", true},
		{"other_receiver_reuses_helper", `func (other Other) maintenanceFenceAllows(generation int) error { return nil }`, "", true},
		{"same_receiver_wrong_file", `func (c *Cell) readUpdateJournal() {}`, "", true},
		{"initializer_calls_helper", `var result = (&Cell{}).maintenanceFenceAllows(0)`, "", true},
		{"initializer_method_value", `var result = (&Cell{}).maintenanceFenceAllows`, "", true},
		{"initializer_function_literal", `var result = func(c *Cell) error { return c.maintenanceFenceAllows(0) }`, "", true},
		{"body_method_value", `func shipped(c *Cell) { result := c.maintenanceFenceAllows; _ = result }`, "", true},
		{"body_direct_call", `func shipped(c *Cell) { _ = c.maintenanceFenceAllows(0) }`, "", true},
		{"shipped_log_reader", `func shipped(c *Cell) { c.readUpdateLog() }`, "", true},
		{"shipped_physical_reserve_reader", `func shipped(s updateStore) { _ = s.readUpdatePhysicalReserve }`, "", true},
		{"shipped_update_line_guard", `var result = (*Cell).updateLineAllows`, "", true},
		{"shipped_update_closure_settlement", `func shipped(c *Cell) { _ = c.settleUpdateJournalClosure }`, "", true},
		{"shipped_held_census", `func shipped(s *processSurvey) { s.runWithHold(nil, nil) }`, "", true},
		{"shipped_update_launch", `func shipped() { _ = launchUpdateProcess }`, "", true},
		{"shipped_update_proof_peer", `func shipped(process updateLaunchedProcess) { _ = process.verifyUpdateProofPeer }`, "", true},
		{"shipped_update_proof_grant", `func shipped(process updateLaunchedProcess) { _ = process.sendUpdateProofGrant }`, "", true},
		{"shipped_update_proof_endpoint", `func shipped(process updateLaunchedProcess) { _ = process.checkUpdateProofEndpoint }`, "", true},
		{"shipped_update_health_check", `var proof = checkUpdateHealthProcesses`, "", true},
		{"shipped_update_exit", `func shipped(s updateStore) { _ = s.proveUpdateExit }`, "", true},
		{"shipped_update_cold_admission", `func shipped(s updateColdSource) { _ = s.admitUpdateSource }`, "", true},
		{"shipped_restricted_exit", `func shipped(s updateStore) { _ = s.proveUpdateRestrictedExit }`, "", true},
		{"shipped_update_pg_config", `var render = renderUpdatePGConfig`, "", true},
		{"shipped_update_pg_start", `func shipped(s updateStore) { _ = s.startUpdatePostgres }`, "", true},
		{"shipped_update_pg_recovery_layout", `var refusal = errUpdatePGRecoveryLayout`, "", true},
		{"shipped_update_pg_settings_remove", `func shipped(s updateStore) { _ = s.removeUpdatePGSettings }`, "", true},
		{"shipped_update_pg_stop", `func shipped(s updateStore) { s.stopUpdatePostgres() }`, "", true},
		{"shipped_update_pg_hard_abort", `var stop = updateStore.hardAbortUpdatePostgres`, "", true},
		{"shipped_update_sql", `func shipped(s updateStore) { _ = s.checkUpdateSQLShutdown }`, "", true},
		{"shipped_update_sql_catalog", `func shipped() { _ = verifyUpdateSQLCatalog }`, "", true},
		{"shipped_update_proof_create", `func shipped(s updateStore) { _ = s.createUpdateProofRole }`, "", true},
		{"shipped_update_proof_remove", `func shipped(s updateStore) { _ = s.removeUpdateProofRole }`, "", true},
		{"shipped_update_sql_evidence", `var read = update.ReadSQLEvidence`, "", true},
		{"shipped_update_pg_writer", `var write = (*updateProcessLog).Write`, "", true},
		{"shipped_update_version_writer", `var write = (*updateVersionOutput).Write`, "", true},
		{"shipped_update_census", `func shipped(s *processSurvey) { _ = s.runUpdatePass }`, "", true},
		{"shipped_update_namespace", `func shipped(s *processSurvey) { _ = s.updateNamespace }`, "", true},
		{"shipped_update_proc_view", `func shipped(s *processSurvey) { _ = s.unrestrictedUpdateProc }`, "", true},
		{"shipped_update_pg_exclusion", `func shipped(s *processSurvey) { _ = s.isUpdatePostgres }`, "", true},
		{"shipped_publication_author", `func shipped(h *UpdateHold) { h.MarkPublicationAttempted() }`, "", true},
		{"shipped_publication_query", `var result = (*UpdateHold).PublicationAttempted`, "", true},
		{"shipped_unproved_author", `func shipped(h *UpdateHold) { h.MarkPublicationUnproved() }`, "", true},
		{"shipped_unproved_query", `var result = (*UpdateHold).PublicationUnproved`, "", true},
		{"shipped_withdrawal_author", `func shipped(h *UpdateHold) { h.withdrawUpdatePublication() }`, "", true},
		{"shipped_withdrawal_query", `var result = (*UpdateHold).PublicationWithdrawn`, "", true},
		{"shipped_activation_intent", `func shipped(session any) { _ = session.PublishActivationIntent }`, "", true},
		{"shipped_activation_commit", `func shipped(session any) { _ = session.PublishActivationCommit }`, "", true},
		{"shipped_switch_gate", `func shipped() { _ = probe.NewSwitchGate }`, "", true},
		{"shipped_switch_proof", `var proof = update.NewSwitchProof`, "", true},
		{"shipped_update_identifier", `var result = update.ValidOperationIdentifier`, "", true},
		{"shipped_update_attempt", `var result = update.ValidAttemptIdentifier`, "", true},
		{"shipped_update_pid", `var result = update.ValidProcessNumber`, "", true},
		{"shipped_stage_claim_classifier", `var result = update.ClassifyStageClaim`, "", true},
		{"shipped_stage_claim_consumer", `var result = updateStore.consumeUpdateStageClaim`, `func (s updateStore) consumeUpdateStageClaim() {}`, true},
		{"shipped_stage_ticket_settlement", `var result = updateStore.settleUpdateStageTicket`, `func (s updateStore) settleUpdateStageTicket() {}`, true},
		{"shipped_update_operation_setter", `var result = WithUpdateOperation`, "", true},
		{"shipped_update_history_listing", `var result = readUpdateHistoryNames`, `func readUpdateHistoryNames() {}`, true},
		{"shipped_stage_ticket_place", `var result = update.StageTicket.SweepPlace`, "", true},
		{"shipped_probe_supplier_import", `import candidate "` + updateProbeImport + `"; var result = candidate.Dial`, "", true},
		{"shipped_update_set_validator", `var result = update.ValidSet`, "", true},
		{"shipped_update_binding_commitment", `var result = update.BindingCommitment`, "", true},
		{"shipped_progress_kind", `var result = update.ProgressEvidenceKind`, "", true},
		{"shipped_progress_decoder", `var result = update.DecodeProgressEvidence`, "", true},
		{"shipped_progress_evidence", `var result = update.ProgressEvidence{}`, "", true},
		{"shipped_copy_progress", `var result = update.CopyProgress`, "", true},
		{"shipped_programs_progress", `var result = update.ProgramsProgress`, "", true},
		{"shipped_health_progress", `var result = update.HealthProgress`, "", true},
		{"shipped_update_host_member", `var result = update.HostMember{}`, "", true},
		{"shipped_update_entry_identity", `var result = update.EntryIdentity`, "", true},
		{"shipped_update_entry_text", `func shipped(member any) { _ = member.EntryText }`, "", true},
		{"shipped_update_custody", `var result = update.CustodyIdentifier`, "", true},
		{"shipped_update_binding_health", `var result = update.Binding.ValidHealth`, "", true},
		{"shipped_migration_measurement", `var result = update.MeasureMigration`, "", true},
		{"shipped_next_update_step", `import candidate "` + updateNextImport + `"; var result = candidate.NextUpdateStep`, "", true},
		{"shipped_handoff_selection_fact", `import facts "` + updateFactImport + `"; var result = facts.Selection`, "", true},
		{"shipped_fact_through_selector", `import facts "` + updateFactImport + `"; var result = facts.Selection().Reason`, "", true},
		{"shipped_dot_import_selection", `import . "` + updateFactImport + `"; var result = Selection`, "", true},
		{"shipped_name_facts", `func shipped(session any) { _ = session.ObserveNames }`, "", true},
		{"shipped_idle_names_look", `func shipped(session any) { _ = session.LookIdleNames }`, "", true},
		{"shipped_idle_names_restore", `func shipped(session any) { _ = session.RestoreIdleNames }`, "", true},
		{"shipped_handoff_settlement", `func shipped(session any) { _ = session.SettleHandoff }`, "", true},
		{"shipped_trust_settlement", `func shipped(session any) { _ = session.SettleTrust }`, "", true},
		{"shipped_settled_handoff", `func shipped(observation any) { _ = observation.SettledHandoff }`, "", true},
		{"unrelated_fact_names", `func shipped(other any) { _, _ = other.Selection, other.Claims }`, "", false},
		{"unrelated_next_command", `import "` + updateNextImport + `"; var result = receipt.NextCommand`, "", false},
		{"shipped_update_custody_identifier", `var result = update.CustodyIdentifier`, "", true},
		{"shipped_cold_host_revalidation", `func shipped(s any) { _ = s.RevalidateHostSession(nil, "") }`, "", true},
		{"foundation_init", "", `func init() {}`, true},
		{"foundation_other_exported_writer", "", `type otherUpdateWriter struct{}; func (otherUpdateWriter) Write() {}`, true},
		{"foundation_initializer_call", "", `var ran = (&Cell{}).maintenanceFenceAllows(0)`, true},
		{"foundation_initializer_invoked_literal", "", `var ran = func() error { return nil }()`, true},
		{"package_constant_reference", `const shipped = updateGuardLimit`, "", true},
		{"package_type_reference", `func shipped() { _ = maintenanceFence{} }`, "", true},
		{"local_valid", `func shipped() bool { var valid bool; valid = true; return valid }`, "", false},
		{"helper_named_parameter", `func shipped(maintenanceFenceAllows func(int) error) error { return maintenanceFenceAllows(0) }`, "", false},
		{"initializer_local_parameter", `var result = func(maintenanceFenceAllows func(int) error) error { return maintenanceFenceAllows(0) }`, "", false},
		{"local_short_declaration", `func shipped() { maintenanceFenceAllows := func() {}; maintenanceFenceAllows() }`, "", false},
		{"helpers_call_helpers", "", `func privateHelper(c *Cell) error { return c.maintenanceFenceAllows(0) }`, false},
		{"foundation_seam_value", "", `var gate = (*Cell).maintenanceFenceAllows`, false},
		{"foundation_seam_literal", "", `var gate = func(c *Cell) error { return c.maintenanceFenceAllows(0) }`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go":          foundation + tc.extraFoundation,
				"update_cold_linux.go":     "package localcell\nfunc (updateColdSource) admitUpdateSource() {}\n",
				"update_context_linux.go":  "package localcell\nfunc WithUpdateOperation() {}\n",
				"update_log.go":            "package localcell\nfunc (c *Cell) readUpdateLog() {}\n",
				updatePhysicalSourceFile:   "package localcell\nfunc (updateStore) readUpdatePhysicalReserve() {}\n",
				"update_exit_linux.go":     "package localcell\nfunc (s updateStore) proveUpdateExit() {}\nfunc (s updateStore) proveUpdateRestrictedExit() {}\n",
				"update_process_linux.go":  "package localcell\nfunc launchUpdateProcess() {}\nfunc (updateLaunchedProcess) verifyUpdateProofPeer() {}\nfunc (updateLaunchedProcess) sendUpdateProofGrant() {}\nfunc (updateLaunchedProcess) checkUpdateProofEndpoint() {}\ntype updateProcessLog struct{}\nfunc (*updateProcessLog) Write(p []byte) (int, error) { return len(p), nil }\n",
				"update_versions_linux.go": "package localcell\ntype updateVersionOutput []byte\nfunc (*updateVersionOutput) Write(p []byte) (int, error) { return len(p), nil }\n",
				"update_health_linux.go":   "package localcell\nfunc checkUpdateHealthProcesses() {}\n",
				"update_pgconfig.go":       "package localcell\nfunc renderUpdatePGConfig() {}\n",
				"update_postgres_linux.go": "package localcell\nconst errUpdatePGRecoveryLayout = \"update_postgres_recovery_layout\"\nfunc (s updateStore) startUpdatePostgres() {}\nfunc (s updateStore) removeUpdatePGSettings() {}\n",
				"update_pgstop_linux.go":   "package localcell\nfunc (s updateStore) stopUpdatePostgres() {}\nfunc (s updateStore) hardAbortUpdatePostgres() {}\n",
				"update_sql_linux.go":      "package localcell\nfunc (s updateStore) checkUpdateSQLShutdown() {}\nfunc verifyUpdateSQLCatalog() {}\n",
				"update_prole_linux.go":    "package localcell\nfunc (s updateStore) createUpdateProofRole() {}\nfunc (s updateStore) removeUpdateProofRole() {}\n",
				"shipped.go":               "package localcell\n" + tc.shipped,
			}
			for _, ending := range []string{"LF", "CRLF"} {
				t.Run(ending, func(t *testing.T) {
					if ending == "CRLF" {
						for name, source := range sources {
							sources[name] = strings.ReplaceAll(source, "\n", "\r\n")
						}
					}
					violations := updateFoundationViolations(sources)
					// A fixture that does not parse would be flagged for the wrong reason.
					if strings.Contains(strings.Join(violations, "; "), "cannot parse") {
						t.Fatalf("fixture does not parse: %v", violations)
					}
					if got := len(violations) != 0; got != tc.flagged {
						t.Fatalf("flagged = %v, want %v: %v", got, tc.flagged, violations)
					}
				})
			}
		})
	}
}

func TestUpdateStageFoundationEntriesStayUnwired(t *testing.T) {
	for _, row := range []struct{ name, source, helper string }{
		{"stage_publication_call", `func shipped(session any) { session.PublishStage(nil, nil, nil) }`, "PublishStage"},
		{"stage_publication_value", `func shipped(session any) { _ = session.PublishStage }`, "PublishStage"},
		{"bound_fault_call", `func shipped(session any) { session.FaultBound(nil, nil, "", nil, nil, nil) }`, "FaultBound"},
		{"bound_fault_value", `func shipped(session any) { _ = session.FaultBound }`, "FaultBound"},
		{"private_bound_fault_value", `func shipped(session any) { _ = session.faultBound }`, "faultBound"},
		{"stage_measurement_call", `func shipped(session any) { session.MeasureUpdateStage() }`, "MeasureUpdateStage"},
		{"stage_measurement_private_call", `func shipped(session any) { session.measureUpdateStage() }`, "measureUpdateStage"},
		{"temporary_sweep_call", `func shipped(s updateStore) { s.sweepUpdateStageTemporary() }`, "sweepUpdateStageTemporary"},
		{"temporary_sweep_value", `func shipped(s updateStore) { _ = s.sweepUpdateStageTemporary }`, "sweepUpdateStageTemporary"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
				"update_claim.go": "package localcell\nfunc (updateStore) sweepUpdateStageTemporary() {}\n",
				"shipped.go":      "package localcell\n" + row.source + "\n",
			}
			want := []string{"shipped.go: shipped references update helper " + row.helper, "shipped.go: shipped selects update helper " + row.helper}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("shipped caller with %q yielded %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateSQLHistoryFoundationEntryStaysUnwired(t *testing.T) {
	sources := map[string]string{
		"update_fence.go":             "package localcell\nfunc maintenanceFixture() {}\n",
		"update_sql_history_linux.go": "package localcell\nfunc (updateStore) readUpdateFinalSQL() {}\n",
		"shipped.go":                  "package localcell\nfunc shipped(s updateStore) { _ = s.readUpdateFinalSQL }\n",
	}
	want := []string{"shipped.go: shipped references update helper readUpdateFinalSQL", "shipped.go: shipped selects update helper readUpdateFinalSQL"}
	for _, ending := range []string{"\n", "\r\n"} {
		if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
			t.Fatalf("shipped SQL history reference with %q yielded %v, want %v", ending, got, want)
		}
	}
}

func TestUpdateForwardPGFoundationEntriesStayUnwired(t *testing.T) {
	for _, row := range []struct{ file, name string }{
		{"update_forward_pg_linux.go", "recoverUpdateForwardPG"},
		{"update_forward_pg_linux.go", "withUpdateForwardPG"},
		{"update_forward_pg_linux.go", "persistUpdateForwardSQL"},
		{updatePrivatePGOriginFile, "updatePrivatePGLaunchedHere"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
				row.file:          "package localcell\nfunc (updateStore) " + row.name + "() {}\n",
				"shipped.go":      "package localcell\nfunc shipped(s updateStore) { _ = s." + row.name + " }\n",
			}
			want := []string{"shipped.go: shipped references update helper " + row.name, "shipped.go: shipped selects update helper " + row.name}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("shipped forward PostgreSQL reference with %q yielded %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateAttemptFoundationEntryStaysUnwired(t *testing.T) {
	const file = "update_attempts_linux.go"
	for _, row := range []struct {
		name, source string
		want         []string
	}{
		{"shipped_selector", "func shipped(s updateStore) { s.readUpdateAttempts() }", []string{
			"shipped.go: shipped references update helper readUpdateAttempts",
			"shipped.go: shipped selects update helper readUpdateAttempts",
		}},
		{"saved_method", "var shipped = updateStore.readUpdateAttempts", []string{
			"shipped.go: package initializer references update helper readUpdateAttempts",
			"shipped.go: package initializer selects update helper readUpdateAttempts",
		}},
		{"exported_reader", "", []string{file + ": update helper became public"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
				file:              "package localcell\nfunc (updateStore) readUpdateAttempts() {}\n",
				"shipped.go":      "package localcell\n" + row.source + "\n",
			}
			if row.name == "exported_reader" {
				sources[file] = strings.Replace(sources[file], "readUpdateAttempts", "ReadUpdateAttempts", 1)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, row.want) {
					t.Fatalf("reader foundation with %q yielded %v, want %v", ending, got, row.want)
				}
			}
		})
	}
}

func TestUpdatePGDepartureFoundationEntryStaysUnwired(t *testing.T) {
	for _, row := range []struct{ name, source, owner, helper string }{
		{"shipped_selector", "func shipped(s updateStore) { s.checkUpdatePGDeparture() }", "shipped", "checkUpdatePGDeparture"},
		{"saved_method", "var shipped = updateStore.checkUpdatePGDeparture", "package initializer", "checkUpdatePGDeparture"},
		{"shipped_active_departure", "func shipped(s updateStore) { s.departUpdatePostgres() }", "shipped", "departUpdatePostgres"},
		{"saved_active_departure", "var shipped = updateStore.departUpdatePostgres", "package initializer", "departUpdatePostgres"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go":     "package localcell\nfunc maintenanceFixture() {}\n",
				updatePGDepartureFile: "package localcell\nfunc (updateStore) " + row.helper + "() {}\n",
				"shipped.go":          "package localcell\n" + row.source + "\n",
			}
			want := []string{
				"shipped.go: " + row.owner + " references update helper " + row.helper,
				"shipped.go: " + row.owner + " selects update helper " + row.helper,
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("departure foundation with %q yielded %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardOrdinaryWriter(t *testing.T) {
	const writer = `package localcell
func (c *Cell) OrdinaryWriterAdvice(ctx context.Context) MaintenanceAdvice {
	_, _ = c.readMaintenanceFence(ctx)
	_ = c.updateLineAllows(ctx)
	return MaintenanceClear
}
func (c *Cell) updateLineAllows(ctx context.Context) error {
` + updateLineAdmissionBody + "\n}\n"
	sources := map[string]string{
		"update_writer.go": writer,
		"update_fence.go":  "package localcell\nfunc (c *Cell) readMaintenanceFence(context.Context) (any, error) { return nil, nil }\n",
		"update_log.go":    "package localcell\nfunc (c *Cell) changeUpdateLog() {}\n",
	}
	if got := updateFoundationViolations(sources); len(got) != 0 {
		t.Fatalf("ordinary read-only admission refused: %v", got)
	}
	for _, row := range []struct {
		name, file, source, refusal string
	}{
		{"write_from_ordinary_question", "update_writer.go", strings.Replace(writer, "return MaintenanceClear", "c.changeUpdateLog(); return MaintenanceClear", 1), "update_writer.go: OrdinaryWriterAdvice selects update helper changeUpdateLog"},
		{"alias_ordinary_question", "shipped.go", "package localcell\nvar admit = (*Cell).OrdinaryWriterAdvice\n", "shipped.go: package initializer selects update helper OrdinaryWriterAdvice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutated := maps.Clone(sources)
			mutated[row.file] = row.source
			if got := updateFoundationViolations(mutated); !slices.Contains(got, row.refusal) {
				t.Fatalf("want %q, got %v", row.refusal, got)
			}
		})
	}
}

func TestUpdateStartAdmissionGuardFixtures(t *testing.T) {
	const shipped = "unexpected.go"
	for _, row := range []struct {
		name, body, violation string
	}{
		{"health_borrows_reader", `func (c *Cell) health() { _ = c.updateLineAllows }`, "health selects update helper updateLineAllows"},
		{"repair_borrows_registration", `func (c *Cell) repair() { _ = c.AdmitServiceRegistration }`, "repair selects update helper AdmitServiceRegistration"},
		{"stop_borrows_adapter_admission", `func (a *systemdUserAdapter) stop() { _ = a.admitStartEffect }`, "stop selects update helper admitStartEffect"},
		{"status_borrows_open_answer", `func status() error { return ErrUpdateOpen }`, "status references update helper ErrUpdateOpen"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go": "package localcell\ntype maintenanceFence struct{}\n",
				shipped:           "package localcell\n" + row.body + "\n",
			}
			want := []string{shipped + ": " + row.violation}
			if strings.Contains(row.violation, " selects ") {
				reference := strings.Replace(row.violation, " selects ", " references ", 1)
				want = append([]string{shipped + ": " + reference}, want...)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("unexpected admission references %v, want %v", got, want)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardProbeImport(t *testing.T) {
	for _, row := range []struct{ name, path, alias, reference string }{
		{"default", "shipped.go", "", ""},
		{"renamed", "shipped.go", "private ", ""},
		{"dot", "shipped.go", ". ", ""},
		{"blank", "shipped.go", "_ ", ""},
		{"order_reader", "shipped.go", "private ", "var read = private.ProgramOrderReader\n"},
		{"order_writer", "shipped.go", "private ", "var launch = private.BuildProgramOrder\n"},
		{"address_fingerprint", "shipped.go", "private ", "var fingerprint = private.AddressFingerprint\n"},
		{"launcher_alias", "update_process_linux.go", "private ", ""},
		{"health_alias", "update_health_linux.go", "private ", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go": "package localcell\ntype maintenanceFence struct{}\n",
				row.path:          "package localcell\nimport " + row.alias + strconv.Quote(updateProbeImport) + "\n" + row.reference,
			}
			for _, ending := range []string{"\n", "\r\n"} {
				violations := updateFoundationViolations(referencesEnding(sources, ending))
				if !slices.Equal(violations, []string{row.path + ": imports the private update probe"}) {
					t.Fatalf("line ending %q: want the private probe import violation, got %v", ending, violations)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardEvidence(t *testing.T) {
	const packageLine = "package localcell\n"
	const evidence = "update_evidence.go"
	for _, row := range []struct{ name, file, source, want string }{
		{"read", "ordinary.go", "func Start(s updateStore) { s.readUpdateEvidence() }", "ordinary.go: Start selects update helper readUpdateEvidence"},
		{"observe", "ordinary.go", "var observe = (*Cell).observeUpdateEvidence", "ordinary.go: package initializer selects update helper observeUpdateEvidence"},
		{"join", "ordinary.go", "func Repair(c *Cell) { c.joinUpdateEvidence() }", "ordinary.go: Repair selects update helper joinUpdateEvidence"},
		{"selection", "ordinary.go", "var selection = update.HandoffSelection{}", "ordinary.go: package initializer selects update helper HandoffSelection"},
		{"trust", evidence, "import . \"github.com/witwave-ai/witself/internal/localcell/trust\"", evidence + ": imports update trust records"},
		{"bridge", evidence, "import _ \"github.com/witwave-ai/witself/internal/localcell/update/bridge\"", evidence + ": imports update trust records"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := map[string]string{
					"update_fence.go": packageLine + "type maintenanceFence struct{}\n",
					evidence: packageLine + "func (updateStore) readUpdateEvidence() {}\n" +
						"func (*Cell) observeUpdateEvidence() {}\nfunc (*Cell) joinUpdateEvidence() {}\n",
				}
				sources[row.file] = strings.Replace(sources[row.file], packageLine, "", 1)
				sources[row.file] = packageLine + row.source + "\n" + sources[row.file]
				violations := updateFoundationViolations(referencesEnding(sources, ending))
				// A selector also visits its name as an identifier.
				want := []string{row.want}
				if strings.Contains(row.want, " selects ") {
					want = []string{strings.Replace(row.want, " selects ", " references ", 1), row.want}
				}
				if !slices.Equal(violations, want) {
					t.Fatalf("line ending %q: got %v, want %v", ending, violations, want)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardPairHoldType(t *testing.T) {
	for _, row := range []struct {
		name, path, declaration string
		wantViolation           bool
	}{
		{"reviewed_hold", "update_hold_linux.go", "type UpdateHold struct{}", false},
		{"wrong_file", "shipped.go", "type UpdateHold struct{}", true},
		{"other_type", "update_hold_linux.go", "type UpdateBridge struct{}", true},
		{"local_type", "update_hold_linux.go", "func f() { type UpdateHold struct{} }", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := map[string]string{
					"update_fence.go": "package localcell\ntype maintenanceFence struct{}\n",
					row.path:          strings.ReplaceAll("package localcell\n"+row.declaration+"\n", "\n", ending),
				}
				violations := updateFoundationViolations(sources)
				if row.wantViolation {
					if len(violations) != 1 || violations[0] != row.path+": public update type was reintroduced" {
						t.Fatalf("want one public update type violation, got %v", violations)
					}
				} else if len(violations) != 0 {
					t.Fatalf("reviewed UpdateHold type was refused: %v", violations)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardPrivatePGOrigin(t *testing.T) {
	const stampViolation = " uses the private PostgreSQL permission stamp outside its approved access"
	const factViolation = " uses the private PostgreSQL origin fact"
	const reader = "package localcell\nimport \"" + updateNextImport + `"
func (s updateStore) updatePrivatePGOrigin() update.NextProof {
	var stamp string
	stamp = s.hold.privatePGPermission
	if stamp == "" { return update.NextAbsent }
	return update.NextExact
}
`
	const setter = `package localcell
func launchUpdateProcess(s updateStore, grant updateProcessGrant) {
	s.hold.privatePGPermission = grant.Permission
}
`
	const departure = "package localcell\nimport \"" + updateNextImport + `"
func (d updatePGDeparture) checkUpdatePGDepartureFinal() bool {
	origin, _ := d.store.updatePrivatePGOrigin()
	if origin != update.NextExact && origin != update.NextAbsent { return false }
	return origin == update.NextAbsent
}
`
	const otherOwner = "package localcell\nimport \"" + updateNextImport + `"
func (d updatePGDeparture) otherCheck() bool {
	origin, _ := d.store.updatePrivatePGOrigin()
	return origin == update.NextAbsent
}
`
	const physical = `package localcell
func (s *updateCommandScope) observeCommandPhysical() {
	facts.PGLaunchedHere, _ = store.updatePrivatePGOrigin(ctx, opening.subject, progress, attempts, retained)
}
`
	for _, row := range []struct{ name, file, source, want string }{
		{"admitted", updatePrivatePGOriginFile, reader, ""},
		{"departure_compares_origin", updatePGDepartureFile, departure, ""},
		{"departure_constructs_origin", updatePGDepartureFile, strings.Replace(departure, "return origin == update.NextAbsent", "_ = update.NextAbsent; return origin == update.NextAbsent", 1),
			updatePGDepartureFile + ": " + updatePGDepartureFinal + " references classifier name NextAbsent"},
		{"departure_origin_type", updatePGDepartureFile, strings.Replace(departure, "return origin == update.NextAbsent", "return update.NextProof(0) == 0", 1),
			updatePGDepartureFile + ": " + updatePGDepartureFinal + " references classifier name NextProof"},
		{"departure_origin_other_owner", updatePGDepartureFile, otherOwner,
			updatePGDepartureFile + ": (updatePGDeparture).otherCheck references classifier name NextAbsent"},
		{"second_setter", "update_permit.go", "package localcell\nfunc (s updateStore) writeUpdatePermit(grant updateProcessGrant) { s.hold.privatePGPermission = grant.Permission }",
			"update_permit.go: (updateStore).writeUpdatePermit" + stampViolation},
		{"same_setter_twice", "update_process_linux.go", strings.Replace(setter, "\n}", "\n\ts.hold.privatePGPermission = grant.Permission\n}", 1),
			"update_process_linux.go: launchUpdateProcess" + stampViolation},
		{"setter_in_reader", updatePrivatePGOriginFile, strings.Replace(reader, "\n\tstamp =", "\n\ts.hold.privatePGPermission = \"\"\n\tstamp =", 1),
			updatePrivatePGOriginFile + ": " + updatePrivatePGOriginOwner + stampViolation},
		{"stamp_literal", "update_permit.go", `package localcell; var forgedHold = &UpdateHold{privatePGPermission: "forged"}`,
			"update_permit.go: forgedHold" + stampViolation},
		{"positional_stamp_literal", "update_permit.go", `package localcell; var forgedHold = &UpdateHold{"forged"}`,
			"update_permit.go: forgedHold initializes an update hold positionally"},
		{"second_fact_producer", "update_permit.go", `package localcell; func (updateStore) writeUpdatePermit() { facts.PGLaunchedHere = proof }`,
			"update_permit.go: (updateStore).writeUpdatePermit" + factViolation},
		{"physical_forwards_origin", updatePhysicalSourceFile, physical, ""},
		{"physical_omits_process", updatePhysicalSourceFile, strings.Replace(physical, "attempts, retained", "attempts, nil", 1),
			updatePhysicalSourceFile + ": " + updatePhysicalObserveOwner + factViolation},
		{"physical_manufactures_origin", updatePhysicalSourceFile, strings.Replace(physical, ", _ = store.updatePrivatePGOrigin(ctx, opening.subject, progress, attempts, retained)", " = proof", 1),
			updatePhysicalSourceFile + ": " + updatePhysicalObserveOwner + factViolation},
		{"physical_uses_origin_twice", updatePhysicalSourceFile, strings.Replace(physical, "\n}", "\n\tfacts.PGLaunchedHere, _ = store.updatePrivatePGOrigin(ctx, opening.subject, progress, attempts, retained)\n}", 1),
			updatePhysicalSourceFile + ": " + updatePhysicalObserveOwner + factViolation},
		{"fact_literal", "update_permit.go", `package localcell; func (updateStore) writeUpdatePermit() { _ = update.NextFacts{PGLaunchedHere: proof} }`,
			"update_permit.go: (updateStore).writeUpdatePermit" + factViolation},
		{"another_reader_in_the_same_file", updatePrivatePGOriginFile, reader + "\nfunc (s updateStore) otherOrigin() update.NextProof { return 0 }\n",
			updatePrivatePGOriginFile + ": (updateStore).otherOrigin references classifier name NextProof"},
		{"other_classifier_name_in_reader", updatePrivatePGOriginFile, strings.Replace(reader, "return update.NextExact", "return update.NextHold", 1),
			updatePrivatePGOriginFile + ": " + updatePrivatePGOriginOwner + " references classifier name NextHold"},
		{"shipped_fact_selector", "shipped.go", `package localcell; func shipped() { _ = facts.PGLaunchedHere }`,
			"shipped.go: shipped" + factViolation},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go":         "package localcell\nfunc maintenanceFixture() {}\n",
				"update_hold_linux.go":    "package localcell\ntype UpdateHold struct{ privatePGPermission string }\n",
				"update_process_linux.go": setter,
				updatePrivatePGOriginFile: reader,
			}
			sources[row.file] = row.source
			var want []string
			if row.want != "" {
				want = []string{row.want}
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("origin guard with %q = %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardDepartureProof(t *testing.T) {
	const clean = `package localcell
type updateAllGone struct{}
type updateExitResult struct{ gone *updateAllGone }
func (s updateStore) proveUpdateExit() updateExitResult { return s.proveUpdateExitWithMode() }
func (s updateStore) proveUpdateExitWithMode() updateExitResult { return updateExitResult{gone: &updateAllGone{}} }
`
	for _, row := range []struct{ name, path, extra, want string }{
		{"sweep", "update_exit_linux.go", "", ""},
		{"same_file", "update_exit_linux.go", "\nfunc forged() { _ = &updateAllGone{} }\n", "update_exit_linux.go: forged can author an update departure proof"},
		{"restricted_only", "update_exit_linux.go", "\nfunc (updateStore) proveUpdateRestrictedExit() updateExitResult { return updateExitResult{gone: &updateAllGone{}} }\n", "update_exit_linux.go: (updateStore).proveUpdateRestrictedExit can author an update departure proof"},
		{"private_stop_constructor", "update_pgstop_linux.go", "package localcell\nfunc (updateStore) stopUpdatePostgres() { _ = new(updateAllGone) }\n", "update_pgstop_linux.go: (updateStore).stopUpdatePostgres can author an update departure proof"},
		{"direction_constructor", "update_pgdepart_linux.go", "package localcell\nfunc (updateStore) checkUpdatePGDeparture() { _ = new(updateAllGone) }\n", "update_pgdepart_linux.go: (updateStore).checkUpdatePGDeparture can author an update departure proof"},
		{"departure_constructor", "update_pgdepart_linux.go", "package localcell\nfunc (updateStore) departUpdatePostgres() { _ = new(updateAllGone) }\n", "update_pgdepart_linux.go: (updateStore).departUpdatePostgres can author an update departure proof"},
		{"other_foundation", "update_log.go", "package localcell\nfunc forged() { _ = new(updateAllGone) }\n", "update_log.go: forged can author an update departure proof"},
		{"recovery_consumer", "update_postgres_linux.go", "package localcell\nfunc (s updateStore) recoverUpdatePostgres(gone *updateAllGone) { s.runUpdatePostgres(gone) }\nfunc (s updateStore) runUpdatePostgres(gone *updateAllGone) {}\n", ""},
		{"recovery_constructor", "update_postgres_linux.go", "package localcell\nfunc (s updateStore) recoverUpdatePostgres(gone *updateAllGone) { _ = new(updateAllGone) }\n", "update_postgres_linux.go: (updateStore).recoverUpdatePostgres can author an update departure proof"},
		{"recovery_result", "update_postgres_linux.go", "package localcell\nfunc (s updateStore) runUpdatePostgres(gone *updateAllGone) *updateAllGone { return gone }\n", "update_postgres_linux.go: (updateStore).runUpdatePostgres can author an update departure proof"},
		{"disposal_consumer", "update_dispose_linux.go", "package localcell\nfunc (*updateDisposalSession) publishUpdateDisposal(gone *updateAllGone) {}\n", ""},
		{"disposal_constructor", "update_dispose_linux.go", "package localcell\nfunc (*updateDisposalSession) publishUpdateDisposal(gone *updateAllGone) { _ = new(updateAllGone) }\n", "update_dispose_linux.go: (*updateDisposalSession).publishUpdateDisposal can author an update departure proof"},
		{"disposal_result", "update_dispose_linux.go", "package localcell\nfunc (*updateDisposalSession) publishUpdateDisposal(gone *updateAllGone) *updateAllGone { return gone }\n", "update_dispose_linux.go: (*updateDisposalSession).publishUpdateDisposal can author an update departure proof"},
		{"disposal_departure_consumer", "update_dispose_linux.go", "package localcell\nfunc (*updateDisposalSession) checkDisposalDeparture(gone *updateAllGone) {}\n", ""},
		{"disposal_departure_constructor", "update_dispose_linux.go", "package localcell\nfunc (*updateDisposalSession) checkDisposalDeparture(gone *updateAllGone) { _ = new(updateAllGone) }\n", "update_dispose_linux.go: (*updateDisposalSession).checkDisposalDeparture can author an update departure proof"},
		{"remainder_consumer", "update_remainder_linux.go", "package localcell\nfunc (*updateDisposalSession) settleUpdateRemainder(gone *updateAllGone) {}\n", ""},
		{"remainder_other_parameter", "update_remainder_linux.go", "package localcell\nfunc (*updateDisposalSession) settleUpdateRemainder(proof *updateAllGone) {}\n", "update_remainder_linux.go: (*updateDisposalSession).settleUpdateRemainder can author an update departure proof"},
		{"remainder_constructor", "update_remainder_linux.go", "package localcell\nfunc (*updateDisposalSession) settleUpdateRemainder(gone *updateAllGone) { _ = new(updateAllGone) }\n", "update_remainder_linux.go: (*updateDisposalSession).settleUpdateRemainder can author an update departure proof"},
		{"remainder_result", "update_remainder_linux.go", "package localcell\nfunc (*updateDisposalSession) settleUpdateRemainder(gone *updateAllGone) *updateAllGone { return gone }\n", "update_remainder_linux.go: (*updateDisposalSession).settleUpdateRemainder can author an update departure proof"},
		{"backout_constructor", "update_remainder_linux.go", "package localcell\nfunc (updateStore) backOutUpdate() { _ = new(updateAllGone) }\n", "update_remainder_linux.go: (updateStore).backOutUpdate can author an update departure proof"},
		{"ticket_consumer", "update_ticket_linux.go", "package localcell\nfunc (updateStore) proveUpdateTicket(gone *updateAllGone) {}\n", ""},
		{"ticket_constructor", "update_ticket_linux.go", "package localcell\nfunc (updateStore) proveUpdateTicket(gone *updateAllGone) { _ = new(updateAllGone) }\n", "update_ticket_linux.go: (updateStore).proveUpdateTicket can author an update departure proof"},
		{"custody_constructor", "update_custody_linux.go", "package localcell\nfunc (updateStore) settleUpdateCustody(stop updatePGStopResult) { _ = new(updateAllGone) }\n", "update_custody_linux.go: (updateStore).settleUpdateCustody can author an update departure proof"},
		{"target_constructor", "update_target_linux.go", "package localcell\nfunc (updateStore) withUpdateTargetPostgres() { _ = new(updateAllGone) }\n", "update_target_linux.go: (updateStore).withUpdateTargetPostgres can author an update departure proof"},
		{"forward_pg_constructor", "update_forward_pg_linux.go", "package localcell\nfunc (updateStore) recoverUpdateForwardPG(stop updatePGStopResult) { _ = new(updateAllGone) }\n", "update_forward_pg_linux.go: (updateStore).recoverUpdateForwardPG can author an update departure proof"},
		{"forward_sql_constructor", "update_forward_pg_linux.go", "package localcell\nfunc (updateStore) persistUpdateForwardSQL() { _ = new(updateAllGone) }\n", "update_forward_pg_linux.go: (updateStore).persistUpdateForwardSQL can author an update departure proof"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{"update_fence.go": "package localcell\ntype maintenanceFence struct{}\n", "update_exit_linux.go": clean}
			sources[row.path] += row.extra
			var want []string
			if row.want != "" {
				want = []string{row.want}
			}
			for _, ending := range []string{"\n", "\r\n"} {
				violations := updateFoundationViolations(referencesEnding(sources, ending))
				if !slices.Equal(violations, want) {
					t.Fatalf("want departure proof guard findings %v, got %v", want, violations)
				}
			}
		})
	}
}

func TestUpdateMigrationEndFoundationContract(t *testing.T) {
	const process, exit = "update_process_linux.go", "update_exit_linux.go"
	const prove = exit + ":(updateStore).proveUpdateExitWithMode"
	all := admissionReadSources(t)
	sources := map[string]string{
		process:                    all[process],
		exit:                       all[exit],
		"update_attempts_linux.go": all["update_attempts_linux.go"],
		"update_fence.go":          all["update_fence.go"],
		"shipped.go":               "package localcell\n",
	}
	sources = referencesEnding(sources, "\n")
	for _, row := range []struct {
		name, file, before, after string
		want                      []string
	}{
		{"second_waiter", process, "\n\t_ = proofFile.Close()\n\t_ = input.Close()",
			"\n\tgo cmd.Wait()\n\t_ = proofFile.Close()\n\t_ = input.Close()",
			[]string{process + ": sole process waiter"}},
		{"active_result_on_observation", exit, "return updateExitResult{migrationGone: ctx.Err() == nil}",
			"return updateExitResult{migrationGone: ctx.Err() == nil, restrictedGone: true}",
			[]string{prove + ": observing_result", prove + ": unexpected restrictedGone use count"}},
		{"extra_departure_producer", exit, "", "\nfunc forgedMigrationEnd() updateExitResult { return updateExitResult{migrationGone: true} }\n",
			[]string{exit + ":forgedMigrationEnd: observes or authors migration departure outside its producer"}},
		{"shipped_wait_selector", "shipped.go", "", "func shipped(p any) { _ = p.waitUpdateNaturalExit }\n",
			[]string{"shipped.go: shipped references update helper waitUpdateNaturalExit", "shipped.go: shipped selects update helper waitUpdateNaturalExit"}},
		{"shipped_observation_selector", "shipped.go", "", "func shipped(s any) { _ = s.observeUpdateMigrationExit }\n",
			[]string{"shipped.go: shipped references update helper observeUpdateMigrationExit", "shipped.go: shipped selects update helper observeUpdateMigrationExit"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.before != "" && strings.Count(sources[row.file], row.before) != 1 {
				t.Fatal("migration end mutation anchor must match once")
			}
			mutant := maps.Clone(sources)
			if row.before == "" {
				mutant[row.file] += row.after
			} else {
				mutant[row.file] = strings.Replace(mutant[row.file], row.before, row.after, 1)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(mutant, ending)); !slices.Equal(got, row.want) {
					t.Fatalf("migration end mutation with %q reported %v, want %v", ending, got, row.want)
				}
			}
		})
	}
}

func TestUpdateMigrationAttemptFoundationContract(t *testing.T) {
	all := admissionReadSources(t)
	for _, row := range []struct{ name, expression, helper string }{
		{"shipped_attempt_selector", "s.runUpdateMigrationAttempt(ctx, input)", "runUpdateMigrationAttempt"},
		{"shipped_saved_admission", "_ = s.checkHeldUpdateProgress", "checkHeldUpdateProgress"},
		{"shipped_saved_answer", "_ = line.receiveUpdateMigrationAnswer", "receiveUpdateMigrationAnswer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const shipped = "shipped.go"
			sources := map[string]string{
				"update_fence.go":          all["update_fence.go"],
				"update_process_linux.go":  all["update_process_linux.go"],
				updateMigrationAttemptFile: all[updateMigrationAttemptFile],
				shipped:                    "package localcell\nfunc shipped() { " + row.expression + " }\n",
			}
			want := []string{shipped + ": shipped references update helper " + row.helper, shipped + ": shipped selects update helper " + row.helper}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("line ending %q reported %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateMigrationJoinFoundationContract(t *testing.T) {
	const join = updateMigrationAttemptFile + ":(updateStore).runUpdateMigration"
	const shipped = "shipped.go"
	all := admissionReadSources(t)
	sources := referencesEnding(map[string]string{
		updateMigrationAttemptFile: all[updateMigrationAttemptFile],
		"update_exit_linux.go":     all["update_exit_linux.go"],
		"update_attempts_linux.go": all["update_attempts_linux.go"],
		"update_process_linux.go":  all["update_process_linux.go"],
		"update_prole_linux.go":    all["update_prole_linux.go"],
		"update_fence.go":          all["update_fence.go"],
		shipped:                    "package localcell\n",
	}, "\n")
	for _, row := range []struct {
		name, file, before, after string
		want                      []string
	}{
		{"literal_departure", updateMigrationAttemptFile, "attempt.answer, departed)", "attempt.answer, 1)",
			[]string{join + ": measured_departure", join + ": unexpected departed use count"}},
		{"ignored_login_error", updateMigrationAttemptFile, "cancelLogin()\n\tif err != nil {", "cancelLogin()\n\tif err != nil && false {",
			[]string{join + ": login_outcome"}},
		{"wrong_login_expiry_operand", updateMigrationAttemptFile, "attempt.postmaster, input.incarnation, expires)", "attempt.postmaster, input.incarnation, time.Now())",
			[]string{join + ": login_outcome"}},
		{"untruncated_login_expiry", updateMigrationAttemptFile, ".Add(updateMigrationProofLoginLifetime).Truncate(time.Microsecond)", ".Add(updateMigrationProofLoginLifetime)",
			[]string{join + ": login_expiry"}},
		{"wrong_login_lifetime", updateMigrationAttemptFile, "10 * time.Minute", "9 * time.Minute",
			[]string{updateMigrationAttemptFile + ":updateMigrationProofLoginLifetime: login_lifetime"}},
		{"different_retained_expiry", updateMigrationAttemptFile, "password: password, expires: expires", "password: password, expires: expires.Add(time.Minute)",
			[]string{join + ": retained_expiry"}},
		{"fixed_measured_bytes", updateMigrationAttemptFile, "attempt.migrator.Attempt, measured)", `attempt.migrator.Attempt, []byte("fixed historical evidence"))`,
			[]string{join + ": measured_body"}},
		{"different_published_body", updateMigrationAttemptFile, "updateMigrating, updateTxnCompleted, kind, body)", "updateMigrating, updateTxnCompleted, kind, append(body, '\\n'))",
			[]string{join + ": published_body"}},
		{"early_line_close", updateMigrationAttemptFile, "defer attempt.line.closeUpdateMigrationLine()", "attempt.line.closeUpdateMigrationLine()",
			[]string{updateMigrationDepartureSite + ": retained_line"}},
		{"early_pidfd_close", updateMigrationAttemptFile, "defer func() { _ = attempt.migrator.Handle.Close() }()", "_ = attempt.migrator.Handle.Close()",
			[]string{updateMigrationDepartureSite + ": retained_pidfd"}},
		{"shipped_join", shipped, "", "func shipped(s updateStore) { _ = s.runUpdateMigration }\n",
			[]string{shipped + ": shipped references update helper runUpdateMigration", shipped + ": shipped selects update helper runUpdateMigration"}},
		{"shipped_departure", shipped, "", "var saved = (updateStore).proveUpdateMigrationDeparture\n",
			[]string{shipped + ": package initializer references update helper proveUpdateMigrationDeparture", shipped + ": package initializer selects update helper proveUpdateMigrationDeparture"}},
		{"shipped_sessions", shipped, "", "func shipped(s updateStore) { _ = s.waitUpdateMigrationSessions }\n",
			[]string{shipped + ": shipped references update helper waitUpdateMigrationSessions", shipped + ": shipped selects update helper waitUpdateMigrationSessions"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutant := maps.Clone(sources)
			if row.before == "" {
				mutant[row.file] += row.after
			} else {
				if strings.Count(mutant[row.file], row.before) != 1 {
					t.Fatal("migration join mutation anchor must match once")
				}
				mutant[row.file] = strings.Replace(mutant[row.file], row.before, row.after, 1)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(mutant, ending)); !slices.Equal(got, row.want) {
					t.Fatalf("line ending %q reported %v, want %v", ending, got, row.want)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardLandingProof(t *testing.T) {
	const store = `package localcell
type updateStore struct{}
type updateLandingProof struct{}
func (updateStore) landUpdateData() *updateLandingProof { return &updateLandingProof{} }
`
	for _, row := range []struct{ name, file, source, want string }{
		{"manifest_consumer", "update_manifest_linux.go", "func (updateStore) publishUpdateManifest(proof *updateLandingProof) {}", ""},
		{"reference_consumer", "update_reference.go", "func (updateStore) publishUpdateReference(proof *updateLandingProof) {}", ""},
		{"manifest_forge", "update_manifest_linux.go", "func (updateStore) publishUpdateManifest(proof *updateLandingProof) { _ = &updateLandingProof{} }",
			"update_manifest_linux.go: (updateStore).publishUpdateManifest can author an update landing proof"},
		{"reference_forge", "update_reference.go", "func (updateStore) publishUpdateReference(proof *updateLandingProof) { _ = new(updateLandingProof) }",
			"update_reference.go: (updateStore).publishUpdateReference can author an update landing proof"},
		{"other_dark_author", "update_land_linux.go", "func forge() { _ = new(updateLandingProof) }",
			"update_land_linux.go: forge can author an update landing proof"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := referencesEnding(map[string]string{
					"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
					"update_store.go": store,
					row.file:          "package localcell\n" + row.source + "\n",
				}, ending)
				var want []string
				if row.want != "" {
					want = []string{row.want}
				}
				if got := updateFoundationViolations(sources); !slices.Equal(got, want) {
					t.Fatalf("line ending %q: got %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardDisposal(t *testing.T) {
	for _, row := range []struct{ path, receiver, name string }{
		{"update_abort_linux.go", "updateStore", "decideUpdateAbort"},
		{"update_store.go", "updateStore", "recordUpdateAbort"},
		{"update_dispose_linux.go", "updateStore", "withUpdateDisposal"},
		{"update_dispose_linux.go", "*updateDisposalSession", "publishUpdateDisposal"},
		{"update_dispose_linux.go", "*updateDisposalSession", "checkDisposalDeparture"},
		{"update_dispose_linux.go", "*updateDisposalSession", "settleUpdateDisposal"},
		{"update_remainder_linux.go", "*updateDisposalSession", "settleUpdateRemainder"},
		{"update_remainder_linux.go", "updateStore", "backOutUpdate"},
		{"update_remainder_linux.go", "updateStore", "disposeUpdateAbortReserve"},
		{"update_dispose_linux.go", "*updateDisposalSession", "readUpdateDisposal"},
		{"update_dispose_linux.go", "*updateDisposalSession", "projectUpdateDisposal"},
		{"update_dispose_linux.go", "*updateDisposalSession", "proveDisposalSource"},
		{"update_dispose_linux.go", "*updateDisposalSession", "recheckDisposalSource"},
		{"update_dispose_linux.go", "", "walkUpdateDisposalChildren"},
	} {
		t.Run(row.name, func(t *testing.T) {
			receiver, reference := "", row.name
			if row.receiver != "" {
				receiver = "(" + row.receiver + ") "
				reference = "(" + row.receiver + ")." + row.name
			}
			sources := map[string]string{
				"update_fence.go": "package localcell\ntype maintenanceFence struct{}\n",
				row.path:          "package localcell\nfunc " + receiver + row.name + "() {}\n",
				"shipped.go":      "package localcell\nvar leaked = " + reference,
			}
			want := []string{"shipped.go: package initializer references update helper " + row.name}
			if row.receiver != "" {
				want = append(want, "shipped.go: package initializer selects update helper "+row.name)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("want only the shipped disposal reference refused, got %v", got)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardOwnerStore(t *testing.T) {
	for _, path := range []string{"update_owner.go", "update_store.go", "update_progress.go", "update_admit_cold_linux.go", "update_barrier.go", "update_budget_linux.go", "update_capacity.go", "update_claim.go", "update_plan.go", "update_reap.go", "update_reference.go", "update_terminal.go", "update_permit.go", "update_process_linux.go", "update_reserve_linux.go", "update_copy_linux.go", "update_land_linux.go", "update_manifest_linux.go", "update_port_linux.go", "update_stage_port_linux.go", "update_copy_port_linux.go", "update_context_linux.go", "update_event_linux.go", updateStartingHoldFile, updateLandStepFile, updatePrefixFile, updatePhysicalSourceFile, updateSettlementSourceFile, updateForwardSourceFile, updateSwitchPortSourceFile, updateDiscardFile, updateCandidateSourceFile, updateStatusSourceFile, updateFinalFile} {
		t.Run(path, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := map[string]string{
					"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
					path: strings.Join([]string{
						"package localcell",
						"func retainedUpdateFixture() {}",
					}, ending),
					"shipped.go": "package localcell\nfunc shipped() { retainedUpdateFixture() }\n",
				}
				violations := updateFoundationViolations(sources)
				if len(violations) != 1 || violations[0] != "shipped.go: shipped references update helper retainedUpdateFixture" {
					t.Fatalf("want only the shipped call refused, got %v", violations)
				}
			}
		})
	}
}

func TestUpdateContinuationFoundationGuard(t *testing.T) {
	const event, port = "update_event_linux.go", "update_port_linux.go"
	for _, row := range []struct{ name, file, change, want string }{
		{"shipped_reference", "commands.go", "func shipped(s updateStore) { _ = s.continueUpdateProgress }", "commands.go: shipped selects update helper continueUpdateProgress"},
		{"receipt_maker", event, "func makeReceipt() { _ = &updateLandingPublicationReceipt{} }", event + ": makeReceipt can author an update landing publication receipt"},
		{"receipt_forge_in_consumer", event, "func (updateStore) readUpdateEventLanding(r *updateLandingPublicationReceipt) { _ = new(updateLandingPublicationReceipt) }", event + ": (updateStore).readUpdateEventLanding can author an update landing publication receipt"},
		{"receipt_forge_in_reference", "update_reference.go", "func (updateStore) publishUpdateReference(proof *updateLandingProof) { _ = &updateLandingPublicationReceipt{} }", "update_reference.go: (updateStore).publishUpdateReference can author an update landing publication receipt"},
		{"receipt_forge_in_landing", "update_store.go", "func (updateStore) landUpdateData() { _ = &updateLandingPublicationReceipt{} }", "update_store.go: (updateStore).landUpdateData can author an update landing publication receipt"},
		{"receipt_forge_beside_step", updateLandStepFile, "func makeReceipt() { _ = &updateLandingPublicationReceipt{} }", updateLandStepFile + ": makeReceipt can author an update landing publication receipt"},
		{"receipt_member", port, "type updateCommandScope struct { landing *updateLandingPublicationReceipt }", ""},
		{"receipt_second_member", port, "type updateCommandScope struct { landing, spare *updateLandingPublicationReceipt }", port + ": updateCommandScope can author an update landing publication receipt"},
		{"receipt_member_beside", port, "type updateCommandScope struct { landing *updateLandingPublicationReceipt; spare *updateLandingPublicationReceipt }", port + ": updateCommandScope can author an update landing publication receipt"},
		{"receipt_member_by_value", port, "type updateCommandScope struct { landing updateLandingPublicationReceipt }", port + ": updateCommandScope can author an update landing publication receipt"},
		{"receipt_other_member", port, "type updateCommandScope struct { spare *updateLandingPublicationReceipt }", port + ": updateCommandScope can author an update landing publication receipt"},
		{"receipt_other_struct", port, "type otherScope struct { landing *updateLandingPublicationReceipt }", port + ": otherScope can author an update landing publication receipt"},
		{"receipt_other_file", updatePhysicalSourceFile, "type updateCommandScope struct { landing *updateLandingPublicationReceipt }", updatePhysicalSourceFile + ": updateCommandScope can author an update landing publication receipt"},
		{"receipt_forge_in_physical", updatePhysicalSourceFile, "func makeReceipt() { _ = &updateLandingPublicationReceipt{} }", updatePhysicalSourceFile + ": makeReceipt can author an update landing publication receipt"},
		{"landing_proof_forged_in_receipt", event, "func makeProof() { _ = &updateLandingProof{} }", event + ": makeProof can author an update landing proof"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const base = "package localcell\n"
			for _, ending := range []string{"\n", "\r\n"} {
				sources := map[string]string{
					"update_fence.go": base + "func maintenanceFixture() {}\n",
					"update_store.go": base + "type updateStore struct{}\ntype updateLandingProof struct{}\n",
					event:             base + "type updateLandingPublicationReceipt struct { proof *updateLandingProof }\nfunc (updateStore) continueUpdateProgress(r *updateLandingPublicationReceipt) {}\n",
					updateLandStepFile: base + `func (s updateStore) landUpdateOperation(ctx context.Context) *updateLandingPublicationReceipt {
						_, _ = s.cell.readUpdateMark(ctx)
						return &updateLandingPublicationReceipt{}
					}
`,
				}
				if sources[row.file] == "" {
					sources[row.file] = base
				}
				sources[row.file] += row.change + "\n"
				got := updateFoundationViolations(referencesEnding(sources, ending))
				want := []string{row.want}
				if row.want == "" {
					want = nil
				}
				if row.name == "shipped_reference" {
					want = []string{strings.Replace(row.want, " selects ", " references ", 1), row.want}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("line ending %q reported %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateRecoverySourceFoundationGuard(t *testing.T) {
	const method = "readUpdateRecoverySource"
	for _, row := range []struct{ name, source, owner string }{
		{"shipped_call", "func Start(s *updateCommandScope) { s." + method + "() }", "Start"},
		{"saved_method", "var retainedReader = (*updateCommandScope)." + method, "package initializer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go":                 "package localcell\nfunc maintenanceFixture() {}\n",
				"update_recovery_source_linux.go": "package localcell\nfunc (*updateCommandScope) " + method + "() {}\n",
				"shipped.go":                      "package localcell\n" + row.source + "\n",
			}
			want := []string{
				"shipped.go: " + row.owner + " references update helper " + method,
				"shipped.go: " + row.owner + " selects update helper " + method,
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("line ending %q: recovery source reference findings = %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateOpenFoundationEntryStaysUnwired(t *testing.T) {
	const declaration = "func (*updateStore) openUpdateLog() {}"
	for _, row := range []struct {
		name, file, source string
		want               []string
	}{
		{"held_opener", "update_log.go", declaration, nil},
		{"moved_opener", "update_store.go", declaration, []string{
			"update_store.go: declares the update journal opener outside update_log.go on updateStore",
		}},
		{"shipped_call", "shipped.go", "func start(s *updateStore) { s.openUpdateLog() }", []string{
			"shipped.go: start references update helper openUpdateLog",
			"shipped.go: start selects update helper openUpdateLog",
		}},
		{"saved_method", "shipped.go", "var opener = (*updateStore).openUpdateLog", []string{
			"shipped.go: package initializer references update helper openUpdateLog",
			"shipped.go: package initializer selects update helper openUpdateLog",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
				"update_log.go":   "package localcell\n",
				row.file:          "package localcell\n" + row.source + "\n",
			}
			if row.file == "shipped.go" {
				sources["update_log.go"] += declaration + "\n"
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, row.want) {
					t.Fatalf("line ending %q: update journal opener findings = %v, want %v", ending, got, row.want)
				}
			}
		})
	}
}

func TestUpdateBudgetFoundationGuard(t *testing.T) {
	for _, row := range []struct{ name, use, owner, method string }{
		{"shipped_selector", "func Start(s *updateCommandScope) { s.measureUpdateBudget() }", "Start", "measureUpdateBudget"},
		{"saved_method", "var measure = (*updateCommandScope).measureUpdateBudget", "package initializer", "measureUpdateBudget"},
		{"estimate_shipped_selector", "func Start(s updateStore) { s.estimateUpdatePreparationRecordBytes() }", "Start", "estimateUpdatePreparationRecordBytes"},
		{"estimate_saved_method", "var estimate = (updateStore).estimateUpdatePreparationRecordBytes", "package initializer", "estimateUpdatePreparationRecordBytes"},
		{"approve_shipped_selector", "func Start(s *updateCommandScope) { s.approveUpdateBudget() }", "Start", "approveUpdateBudget"},
		{"approve_saved_method", "var approve = (*updateCommandScope).approveUpdateBudget", "package initializer", "approveUpdateBudget"},
		{"room_shipped_selector", "func Start(s updateStore) { s.readUpdateSettlementRoom() }", "Start", "readUpdateSettlementRoom"},
		{"room_saved_method", "var readRoom = (updateStore).readUpdateSettlementRoom", "package initializer", "readUpdateSettlementRoom"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
				"update_budget_linux.go": "package localcell\nfunc (*updateCommandScope) measureUpdateBudget() {}\nfunc (updateStore) estimateUpdatePreparationRecordBytes() {}\n" +
					"func (*updateCommandScope) approveUpdateBudget() {}\nfunc (updateStore) readUpdateSettlementRoom() {}\n",
				"shipped.go": "package localcell\n" + row.use + "\n",
			}
			want := []string{
				"shipped.go: " + row.owner + " references update helper " + row.method,
				"shipped.go: " + row.owner + " selects update helper " + row.method,
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("line ending %q: budget reference findings = %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateBudgetFoundationImports(t *testing.T) {
	const file = "update_budget_linux.go"
	for _, imported := range []string{"trust", "update/bridge"} {
		sources := map[string]string{
			"update_fence.go": "package localcell\ntype maintenanceFence struct{}\n",
			file:              "package localcell\nimport _ \"github.com/witwave-ai/witself/internal/localcell/" + imported + "\"\n",
		}
		for _, ending := range []string{"\n", "\r\n"} {
			if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, []string{file + ": imports update trust records"}) {
				t.Fatalf("line ending %q: budget %s import findings = %v", ending, imported, got)
			}
		}
	}
}

func TestUpdateCommandFoundationDeclarations(t *testing.T) {
	for _, row := range []struct{ name, declaration, want string }{
		{"entry", "func (*Cell) WithCommandUpdate() {}", ""},
		{"public_member", "func (*Cell) OtherCommandUpdate() {}", "update_port_linux.go: update helper became public"},
		{"value_receiver", "func (Cell) WithCommandUpdate() {}", "update_port_linux.go: update helper became public"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const file = "update_port_linux.go"
			sources := map[string]string{
				"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
				file:              "package localcell\n" + row.declaration + "\n",
			}
			for _, ending := range []string{"\n", "\r\n"} {
				got := updateFoundationViolations(referencesEnding(sources, ending))
				if row.want == "" && len(got) == 0 || slices.Equal(got, []string{row.want}) {
					continue
				}
				t.Fatalf("line ending %q: want only %q, got %v", ending, row.want, got)
			}
		})
	}
}

func TestUpdateStartingFoundationDeclarations(t *testing.T) {
	const holder = "type startingUpdateHold struct{}\n"
	const entry = "func (*Cell) WithStartingUpdate() { _ = &startingUpdateHold{} }\n"
	const installation = "func (*startingUpdateHold) RevalidateInstallation() {}\n"
	const host = "func (*startingUpdateHold) RevalidateHostSession() {}\n"
	const public = updateStartingHoldFile + ": update helper became public"
	const typeUse = " has an unreviewed starting hold type use"
	for _, row := range []struct {
		name, declarations, shipped string
		want                        []string
	}{
		{"reviewed", holder + entry + installation + host, "", nil},
		{"value_entrance", holder + "func (Cell) WithStartingUpdate() {}", "", []string{public}},
		{"wrong_installation_receiver", holder + "func (*Cell) RevalidateInstallation() {}", "", []string{public}},
		{"wrong_host_receiver", holder + "func (*Cell) RevalidateHostSession() {}", "", []string{public}},
		{"other_public_method", holder + "func (*Cell) NewStartingUpdate() {}", "", []string{public}},
		{"second_maker", holder + entry + "func makeAnotherHold() { _ = new(startingUpdateHold) }", "",
			[]string{updateStartingHoldFile + ": makeAnotherHold" + typeUse}},
		{"second_maker_in_entry", holder + "func (*Cell) WithStartingUpdate() { _ = &startingUpdateHold{}; _ = new(startingUpdateHold) }", "",
			[]string{updateStartingHoldFile + ": (*Cell).WithStartingUpdate" + typeUse}},
		{"stage_measurement_call", holder + "func (*Cell) WithStartingUpdate(s any) { _ = &startingUpdateHold{}; s.MeasureUpdateStage() }", "",
			[]string{updateStartingHoldFile + ": (*Cell).WithStartingUpdate reaches stage measurement MeasureUpdateStage"}},
		{"stage_measurement_private_value", holder + "func (*Cell) WithStartingUpdate(s any) { _ = &startingUpdateHold{}; _ = s.measureUpdateStage }", "",
			[]string{updateStartingHoldFile + ": (*Cell).WithStartingUpdate reaches stage measurement measureUpdateStage"}},
		{"alias", holder + entry + "type otherHold = startingUpdateHold", "", []string{updateStartingHoldFile + ": otherHold" + typeUse}},
		{"shipped_call", holder + entry, "func shipped(c *Cell) { c.WithStartingUpdate() }", []string{
			"shipped.go: shipped references update helper WithStartingUpdate",
			"shipped.go: shipped selects update helper WithStartingUpdate",
		}},
		{"shipped_value", holder + entry, "var startingUpdate = (*Cell).WithStartingUpdate", []string{
			"shipped.go: package initializer references update helper WithStartingUpdate",
			"shipped.go: package initializer selects update helper WithStartingUpdate",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go":      "package localcell\nfunc maintenanceFixture() {}\n",
				updateStartingHoldFile: "package localcell\n" + row.declarations + "\n",
				"shipped.go":           "package localcell\n" + row.shipped + "\n",
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, row.want) {
					t.Fatalf("line ending %q yielded %v, want %v", ending, got, row.want)
				}
			}
		})
	}
}

func TestUpdateColdAdmissionFoundationGuard(t *testing.T) {
	for _, row := range []struct{ name, expression, helper string }{
		{"shipped_selector", "scope.admitCommandCold()", "admitCommandCold"},
		{"saved_method", "_ = scope.recheckCommandCold", "recheckCommandCold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkUpdateAdmissionFoundationReference(t, "update_admit_cold_linux.go", row.expression, row.helper)
		})
	}
}

func TestUpdateSourceAdmissionFoundationGuard(t *testing.T) {
	checkUpdateAdmissionFoundationReference(t, updateAdmissionSourceFile, "_ = scope.readUpdateSource", "readUpdateSource")
}

func TestUpdateCommandColdAdmissionFoundationGuard(t *testing.T) {
	for _, helper := range []string{"admitUpdateCold", "readUpdateServiceArtifacts", "reapCommandPreparations"} {
		t.Run(helper, func(t *testing.T) {
			checkUpdateAdmissionFoundationReference(t, updateAdmissionSourceFile, "_ = scope."+helper, helper)
		})
	}
}

func TestUpdateCommandPreparationFoundationGuard(t *testing.T) {
	for _, helper := range []string{"readCommandRoom", "estimateCommandPreparation", "prepareCommandUpdate", "openCommandUpdate", "withCommandEffect", "answerCommandEffect"} {
		t.Run(helper, func(t *testing.T) {
			checkUpdateAdmissionFoundationReference(t, updatePreparationSourceFile, "_ = scope."+helper, helper)
		})
	}
	for _, helper := range []string{"keptCommandPreparation", "appendCommandEvent", "beginCommandUpdate", "quiesceCommandUpdate"} {
		t.Run(helper, func(t *testing.T) {
			checkUpdateAdmissionFoundationReference(t, updateQuiesceSourceFile, "_ = scope."+helper, helper)
		})
	}
}

func TestUpdateCommandCandidateFoundationGuard(t *testing.T) {
	for _, helper := range []string{"keptCommandCold", "measureCommandTarget", "startCommandCandidate", "closeCommandCandidate", "migrateCommandCandidate", "readCommandMigrationCopy"} {
		t.Run(helper, func(t *testing.T) {
			checkUpdateAdmissionFoundationReference(t, updateCandidateSourceFile, "_ = scope."+helper, helper)
		})
	}
}

func checkUpdateAdmissionFoundationReference(t *testing.T, file, expression, helper string) {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("cannot read admission source: %v", err)
	}
	sources := map[string]string{
		"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
		file:              string(source),
		"shipped.go":      "package localcell\nfunc Start(scope *updateCommandScope) { " + expression + " }\n",
	}
	want := []string{"shipped.go: Start references update helper " + helper, "shipped.go: Start selects update helper " + helper}
	for _, ending := range []string{"\n", "\r\n"} {
		if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
			t.Fatalf("line ending %q: want the shipped admission reference refused, got %v", ending, got)
		}
	}
}

func TestUpdateFoundationGuardReserveProof(t *testing.T) {
	for _, helper := range []string{"updateReserveVolume", "updateReserveExtent", "updateReserveAllocation"} {
		t.Run(helper, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := referencesEnding(map[string]string{
					"update_fence.go":        "package localcell\nfunc maintenanceFixture() {}\n",
					"drill_reserve_linux.go": "package localcell\nfunc " + helper + "() {}\n",
					"shipped.go":             "package localcell\nfunc shipped() { " + helper + "() }\n",
				}, ending)
				violations := updateFoundationViolations(sources)
				if !slices.Equal(violations, []string{"shipped.go: shipped references update helper " + helper}) {
					t.Fatalf("want only the shipped proof call refused, got %v", violations)
				}
			}
		})
	}
}

func TestUpdateFoundationGuardReserveLayout(t *testing.T) {
	for _, row := range []struct{ name, expression string }{
		{"ReserveAllocation", "update.ReserveAllocation"},
		{"ReserveLayout", "update.ReserveLayout{}"},
		{"ReservePieces", "update.ReservePieces"},
		{"FundedRecoveryStarts", "update.FundedRecoveryStarts"},
		{"CheckBudget", "update.CheckBudget"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := referencesEnding(map[string]string{
					"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
					"shipped.go":      "package localcell\nfunc shipped() { _ = " + row.expression + " }\n",
				}, ending)
				want := []string{
					"shipped.go: shipped references update helper " + row.name,
					"shipped.go: shipped selects update helper " + row.name,
				}
				if got := updateFoundationViolations(sources); !slices.Equal(got, want) {
					t.Fatalf("want only the shipped reserve reference refused, got %v", got)
				}
			}
		})
	}
}

func TestUpdateWitnessFoundationGuard(t *testing.T) {
	for _, row := range []struct{ file, receiver, name string }{
		{"update_witness_linux.go", "updateStore", "publishUpdateCopyWitness"},
		{"update_witness_linux.go", "*updateCopySession", "compareAdmittedCopyMembers"},
		{"update_witness_linux.go", "updateStore", "verifyUpdateCopyBytes"},
		{"update_witness_linux.go", "updateStore", "verifyUpdateSourceBytes"},
		{"update_cold_linux.go", "updateStore", "rebuildUpdateCopyPlan"},
		{"update_cold_linux.go", "updateStore", "checkUpdateColdBeforeSwitch"},
		{"update_store.go", "*updateCopySession", "writeUpdateCopyWitness"},
		{"update_ticket_linux.go", "updateStore", "prepareUpdateMoveTicket"},
		{"update_custody_linux.go", "updateStore", "settleUpdateCustody"},
		{"update_store.go", "updateStore", "underUpdateTarget"},
		{"update_target_linux.go", "updateStore", "withUpdateTargetPostgres"},
		{"update_target_linux.go", "*updateCommandScope", "useCommandTarget"},
		{"update_cold_linux.go", "*Cell", "verifyUpdateTicketCold"},
		{"update_store.go", "updateStore", "saveUpdatePrivateRecord"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := referencesEnding(map[string]string{
					"update_fence.go": "package localcell\nfunc maintenanceFixture() {}\n",
					row.file:          "package localcell\nfunc (" + row.receiver + ") " + row.name + "() {}\n",
					"shipped.go":      "package localcell\nfunc Start(s " + row.receiver + ") { _ = s." + row.name + " }\n",
				}, ending)
				want := []string{"shipped.go: Start references update helper " + row.name, "shipped.go: Start selects update helper " + row.name}
				if got := updateFoundationViolations(sources); !slices.Equal(got, want) {
					t.Fatalf("want the shipped witness reference refused, got %v", got)
				}
			}
		})
	}
}

func TestUpdateTicketEvidenceFoundationGuard(t *testing.T) {
	for _, row := range []struct{ name, receiver, reference string }{
		{"checkExistingUpdateMoveTicket", "(updateStore) ", "s.checkExistingUpdateMoveTicket"},
		{"readUpdateTicketProgress", "(updateStore) ", "s.readUpdateTicketProgress"},
		{"checkUpdateTicketProgress", "", "checkUpdateTicketProgress"},
		{"updateTicketSQLTargetMatches", "", "updateTicketSQLTargetMatches"},
		{"updateTicketWitnessMatches", "", "updateTicketWitnessMatches"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sources := map[string]string{
				"update_fence.go":        "package localcell\nfunc maintenanceFixture() {}\n",
				"update_ticket_linux.go": "package localcell\nfunc " + row.receiver + row.name + "() {}\n",
				"shipped.go":             "package localcell\nfunc Start(s updateStore) { _ = " + row.reference + " }\n",
			}
			want := []string{"shipped.go: Start references update helper " + row.name}
			if row.receiver != "" {
				want = append(want, "shipped.go: Start selects update helper "+row.name)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateFoundationViolations(referencesEnding(sources, ending)); !slices.Equal(got, want) {
					t.Fatalf("line ending %q: ticket evidence references = %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateLandTreeFoundationGuard(t *testing.T) {
	for _, name := range []string{"digestUpdateLandTree", "walkUpdateTree"} {
		t.Run(name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				sources := referencesEnding(map[string]string{
					"update_fence.go":      "package localcell\nfunc maintenanceFixture() {}\n",
					"update_land_linux.go": "package localcell\nfunc " + name + "() {}\n",
					"shipped.go":           "package localcell\nfunc Start() { " + name + "() }\n",
				}, ending)
				want := []string{"shipped.go: Start references update helper " + name}
				if got := updateFoundationViolations(sources); !slices.Equal(got, want) {
					t.Fatalf("want only the shipped tree read refused, got %v", got)
				}
			}
		})
	}
}

var updateProgressWriteEffects = []string{
	"continueUpdateProgress", "appendUpdateProgress", "ensureUpdateStoreRecord", "settleUpdateStoreRecord", "writeUpdateStoreRecord", "writeUpdateDerived",
	"reapUpdatePreparations", "publishUpdatePreparation", "publishUpdatePrivateRecord", "publishUpdateMaintenance", "advanceUpdateTerminal", "removePrivateFile",
	"settleUpdateLog", "settleUpdateProgress", "closeUpdateLog", "changeUpdateLog", "openUpdateLog", "appendUpdateJournalEntry",
	"writeUpdateJournalBytes", "writeUpdateOpenBytes", "openRegularWriter", "writeAtomicBytes", "writeAtomicBytesOnce", "writeAtomicRecord",
	"removeUpdateCounterPending", "syncUpdateReapDirectory",
	"spendUpdateGeneration",
	"writeUpdateStageClaim", "writeUpdateStageTicket", "advanceUpdateStageTicket", "consumeUpdateStageClaim", "ensureUpdateStageDir", "removeUpdateStageRecord", "advanceUpdateStageRecords",
	"sweepUpdateStageTemporary", "PublishStage", "FaultBound", "faultBound",
	"settleUpdateStageTicket", "settleUpdateStageOpener",
	"writeCommandStageClaim", "issueCommandStageTicket", "settleCommandStageTicket",
	"sweepCommandStageRecord", "consumeCommandStageClaim", "advanceCommandStageTicket",
	"startCommandCopy", "copyCommandCold", "finishCommandCopy",
	"measureCommandTarget", "startCommandCandidate", "migrateCommandCandidate", "proveCommandCandidate",
	"syncFile", "syncDirectory", "syncUpdateJournalDirectory", "syncUpdateStoreDirectory", "removeUpdateReap", "syncUpdateReap", "HoldUpdate", "HoldUpdateForStart",
	"updateTxnEvaluate", "updateTxnSelect", "updateTxnSelectObserved",
}

// The package reference inventory pins the lower-level filesystem calls. This
// walk also follows new helpers, method values, and aliases in the update files.
func updateProgressObservationReferences(t *testing.T, sources map[string]string, root string) (map[string]bool, []string) {
	t.Helper()
	var row sourceParses
	defer row.close()
	bodies := map[string][]ast.Node{}
	// readUpdateFinalSQL admits no new record. Leave its file out of this
	// bare-name walk, which would otherwise follow the writing branch of useUpdateSQL.
	for _, name := range []string{"update_progress.go", "update_event_linux.go", "update_claim.go", "update_log.go", "update_store.go", "update_record.go", "update_transaction.go", "update_reap.go", "update_reference.go", "update_terminal.go", "update_owner.go", "update_plan.go", "update_evidence.go", "update_fence.go", "update_selector.go", "update_barrier.go", "update_port_linux.go", updateAdmissionSourceFile, updatePreparationSourceFile, "update_budget_linux.go", updatePrefixFile, updatePhysicalSourceFile, updateSettlementSourceFile, updateForwardSourceFile, updateSwitchPortSourceFile, "update_dispose_linux.go", updateDiscardFile, updateCandidateSourceFile, updateFinalFile, "update_ticket_linux.go", "update_pgstop_linux.go", "update_recovery_source_linux.go", "update_custody_linux.go", "update_land_linux.go", "update_manifest_linux.go", "update_target_linux.go", "update_witness_linux.go", "update_postgres_linux.go", "update_cold_linux.go", "update_process_linux.go", "update_reserve_linux.go", "update_mark.go", "update_permit.go", updateStatusSourceFile} {
		if _, ok := sources[name]; !ok {
			continue
		}
		file, err := row.admissionReadOnlyParse(name, sources[name])
		if err != nil {
			t.Fatalf("cannot parse observation source %s: %v", name, err)
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Body != nil {
					name := declaration.Name.Name
					bodies[name] = append(bodies[name], declaration.Body)
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok {
						for _, name := range value.Names {
							for _, expression := range value.Values {
								bodies[name.Name] = append(bodies[name.Name], expression)
							}
						}
					}
				}
			}
		}
	}
	references := map[string]bool{}
	var effects []string
	var walk func(string)
	walk = func(name string) {
		if references[name] {
			return
		}
		references[name] = true
		if slices.Contains(updateProgressWriteEffects, name) {
			effects = append(effects, name)
			return
		}
		for _, body := range bodies[name] {
			ast.Inspect(body, func(node ast.Node) bool {
				if identifier, ok := node.(*ast.Ident); ok {
					walk(identifier.Name)
				}
				return true
			})
		}
	}
	walk(root)
	sort.Strings(effects)
	return references, effects
}

var updateAbortStagingEntries = []string{
	"ClassifyStageClaim", "StageAbsence",
	"readUpdateStageClaims", "readUpdateStageNames", "readUpdateStageMembers", "readUpdateStageTemporary", "readUpdateStageTickets",
	"updateStageClaimPath", "updateStageObligations", "updateStageWriteView",
	"ensureUpdateStageDir", "writeUpdateStageClaim", "settleUpdateStageOpener", "writeUpdateStageTicket", "settleUpdateStageTicket",
	"removeUpdateStageRecord", "consumeUpdateStageClaim", "advanceUpdateStageTicket", "advanceUpdateStageRecords", "sweepUpdateStageTemporary",
	"writeCommandStageClaim", "issueCommandStageTicket", "settleCommandStageTicket",
	"sweepCommandStageRecord", "consumeCommandStageClaim", "advanceCommandStageTicket",
	"WriteStageClaim", "IssueStageTicket", "SettleStageTicket", "SweepStageRecord", "ConsumeStageClaim", "AdvanceStageTicket",
	"ObserveStages", "observeStages", "stageCensus", "stageFolderNames", "openStageName", "openStageParent", "stageNames",
	"inspectStage", "openStageSite", "stageTree", "observeStageObject", "stageMetadata", "checkStageInventory",
	"Sweep", "sweepStage", "sweepUpdateStage", "StageUpdate", "stageUpdate", "GenerationCapacity", "generationCapacity",
	"MeasureUpdateStage", "measureUpdateStage",
	"PublishStage", "publishStage", "publishHandoff", "FaultBound", "faultBound",
	"ReadMembers", "WriteClaim", "StageRecord", "advanceStageTrust", "buildUpdateStage", "introduceUpdateStage",
	"stageEffect", "stageSync", "syncStageAbsence", "openStageIssuer", "moveStage", "deleteStage", "removeStageNode",
	"AcquireExisting", "AcquireFirstUse", "acquireSessionFences", "acquireSessionFencesWith", "withUpdatePublication",
	"MeasureTarget", "StartCandidate", "MigrateCandidate", "ProveCandidate",
}

func updateAbortPackageSources(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("cannot inventory abort source package %s: %v", dir, err)
	}
	sources := map[string]string{}
	for _, entry := range entries {
		name := filepath.Join(dir, entry.Name())
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("cannot read abort source %s: %v", name, err)
		}
		sources[filepath.ToSlash(name)] = strings.ReplaceAll(string(data), "\r\n", "\n")
		retainSource(filepath.ToSlash(name), sources[filepath.ToSlash(name)])
	}
	return sources
}

// Resolve methods and aliases in the Linux sources that implement staging.
// This avoids following unrelated methods with common names such as Lock.
func updateAbortTypedSources(t *testing.T, dir string, replacements ...map[string]string) ([]*ast.File, *types.Info) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-json=ImportPath,Dir,GoFiles,ImportMap", dir)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	cmd.Stderr = io.Discard
	world := referencesWorld{}
	world.admit(cmd.Output())
	if world.failed {
		t.Fatalf("cannot list sources for abort package %s", dir)
	}
	// Keep this directory's listing, import map and self-import refusal.
	// All three directories resolve dependencies in the same linux/amd64,
	// cgo-off module graph. Only share the checked imports, under its lock.
	linux := &referencesWorlds[slices.Index(referencesSystems[:], "linux")]
	linux.Lock()
	linux.initImports()
	world.fset, world.packages = linux.fset, linux.packages
	linux.Unlock()
	listed := world.listed[world.self]
	var row sourceParses
	t.Cleanup(row.close) // The caller walks the returned files.
	var files []*ast.File
	for _, name := range listed.GoFiles {
		path := filepath.Join(listed.Dir, name)
		var source string
		var replaced bool
		for _, replacement := range replacements {
			if text, ok := replacement[name]; ok {
				source, replaced = text, true
			}
		}
		var file *ast.File
		var err error
		if replaced {
			file, err = row.parse(path, source, parser.SkipObjectResolution)
		} else {
			file, err = row.parseDisk(path, parser.SkipObjectResolution)
		}
		if err != nil {
			t.Fatalf("cannot parse abort package %s: %v", dir, err)
		}
		files = append(files, file)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	config := types.Config{Importer: linux.locked(world.importer(listed.ImportMap, listed.Dir)), Sizes: types.SizesFor("gc", "amd64")}
	if _, err := config.Check(world.self, sourceFileSet, files, info); err != nil {
		t.Fatalf("cannot resolve abort package %s: %v", dir, err)
	}
	return files, info
}

type updateAbortSourceIndex struct {
	bodies map[types.Object]ast.Node
	roots  map[string][]types.Object
	uses   map[*ast.Ident]types.Object
}

func indexUpdateAbortSources(files []*ast.File, info *types.Info) updateAbortSourceIndex {
	index := updateAbortSourceIndex{map[types.Object]ast.Node{}, map[string][]types.Object{}, info.Uses}
	for _, file := range files {
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Body != nil {
					object := info.Defs[declaration.Name]
					name := object.Name()
					index.roots[name] = append(index.roots[name], object)
					index.bodies[object] = declaration.Body
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok && len(value.Values) != 0 {
						for _, name := range value.Names {
							index.bodies[info.Defs[name]] = value
						}
					}
				}
			}
		}
	}
	return index
}

func (index updateAbortSourceIndex) reachable(root string, forbidden []string) (map[string]bool, []string) {
	references, effects, _ := index.reachableObjects(root, forbidden)
	return references, effects
}

func (index updateAbortSourceIndex) reachableObjects(root string, forbidden []string) (map[string]bool, []string, map[types.Object]bool) {
	references := map[string]bool{}
	effects := map[string]bool{}
	visited := map[types.Object]bool{}
	var walk func(types.Object)
	walk = func(object types.Object) {
		if fn, ok := object.(*types.Func); ok {
			object = fn.Origin()
		}
		if object == nil || visited[object] {
			return
		}
		visited[object] = true
		name := object.Name()
		references[name] = true
		if slices.Contains(forbidden, name) {
			effects[name] = true
			return
		}
		if body := index.bodies[object]; body != nil {
			ast.Inspect(body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.Ident:
					walk(index.uses[node])
				case *ast.BasicLit:
					if node.Kind == token.STRING {
						text, err := strconv.Unquote(node.Value)
						// The host uses this descriptor to locate its existing
						// lifetime lock. Acquiring a lock is checked separately.
						if name == "InstallationFenceLocations" && text == ".handoff.lock" {
							return true
						}
						if literal := strconv.Quote(text); err == nil && slices.Contains(forbidden, literal) {
							effects[literal] = true
						}
					}
				}
				return true
			})
		}
	}
	for _, object := range index.roots[root] {
		walk(object)
	}
	return references, slices.Sorted(maps.Keys(effects)), visited
}

func TestUpdateHealthProcessReachability(t *testing.T) {
	const file, root = "update_health_linux.go", "checkUpdateHealthProcesses"
	const effect = "updateProcessHolds"
	forbidden := []string{"checkUpdateStore", "checkReadUpdateStore", effect, "RevalidatePair", "RevalidateInstallation", "RevalidateHostSession"}
	source := admissionReadSources(t)[file]
	var parses sourceParses
	defer parses.close()
	parsed, err := parses.parse(file, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range parsed.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != root {
			continue
		}
		at := sourceFileSet.Position(fn.Body.Lbrace).Offset + 1
		mutant := source[:at] + "\n\t_ = updateProcessHolds(ctx, updateStore{})\n" + source[at:]
		for _, ending := range []string{"\n", "\r\n"} {
			files, info := updateAbortTypedSources(t, ".", referencesEnding(map[string]string{file: source}, ending))
			references, effects := indexUpdateAbortSources(files, info).reachable(root, forbidden)
			if len(effects) != 0 || !references["processIdentity"] || !references["processWorksIn"] || !references["updateSQLLive"] {
				t.Fatalf("health process check with %q lost a kernel check or reached forbidden authority %v", ending, effects)
			}
			files, info = updateAbortTypedSources(t, ".", referencesEnding(map[string]string{file: mutant}, ending))
			_, effects = indexUpdateAbortSources(files, info).reachable(root, forbidden)
			if !slices.Equal(effects, []string{effect}) {
				t.Fatalf("health process check with %q reached %v, want only %s", ending, effects, effect)
			}
		}
		return
	}
	t.Fatalf("cannot find %s in %s", root, file)
}

func TestUpdateHealthGateProcessCallback(t *testing.T) {
	const root = "bindUpdateHealthProcesses"
	const effect = "updateProcessHolds"
	forbidden := []string{"checkUpdateStore", "checkReadUpdateStore", effect, "RevalidatePair", "RevalidateInstallation", "RevalidateHostSession"}
	source := strings.ReplaceAll(admissionReadSources(t)[updateHealthFile], "\r\n", "\n")
	var parses sourceParses
	defer parses.close()
	parse := func(t *testing.T, raw string) *ast.File {
		t.Helper()
		file, err := parses.parse(updateHealthFile, raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	gateCallback := func(file *ast.File) ast.Expr {
		var callback ast.Expr
		for node := range ast.Preorder(file) {
			call, ok := node.(*ast.CallExpr)
			if !ok || admissionNodeText(call.Fun) != "probe.NewSwitchGate" {
				continue
			}
			if len(call.Args) != 7 || callback != nil {
				return nil
			}
			callback = call.Args[6]
		}
		if bound, ok := callback.(*ast.CallExpr); ok {
			if name, ok := bound.Fun.(*ast.Ident); ok && name.Name == root && name.Obj != nil {
				if fn, ok := name.Obj.Decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == root {
					return callback
				}
			}
		}
		return nil
	}
	file := parse(t, source)
	callback := gateCallback(file)
	if callback == nil {
		t.Fatal("switch gate must take its process callback from bindUpdateHealthProcesses")
	}
	start, end := sourceFileSet.Position(callback.Pos()).Offset, sourceFileSet.Position(callback.End()).Offset
	unbound := source[:start] + "func(context.Context) error { return nil }" + source[end:]
	var body *ast.BlockStmt
	for _, declaration := range file.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == root {
			for node := range ast.Preorder(fn.Body) {
				if closure, ok := node.(*ast.FuncLit); ok {
					body = closure.Body
					break
				}
			}
		}
	}
	if body == nil {
		t.Fatal("missing bound health process callback")
	}
	at := sourceFileSet.Position(body.Lbrace).Offset + 1
	withHold := source[:at] + "\n\t\t_ = updateProcessHolds(ctx, updateStore{})\n" + source[at:]
	for _, ending := range []string{"\n", "\r\n"} {
		if gateCallback(parse(t, strings.ReplaceAll(source, "\n", ending))) == nil ||
			gateCallback(parse(t, strings.ReplaceAll(unbound, "\n", ending))) != nil {
			t.Fatalf("switch gate with %q did not pin its bound process callback", ending)
		}
		files, info := updateAbortTypedSources(t, ".", referencesEnding(map[string]string{updateHealthFile: source}, ending))
		references, effects := indexUpdateAbortSources(files, info).reachable(root, forbidden)
		if !references["checkUpdateHealthProcesses"] || len(effects) != 0 {
			t.Fatalf("health callback with %q lost its kernel check or reached forbidden authority %v", ending, effects)
		}
		files, info = updateAbortTypedSources(t, ".", referencesEnding(map[string]string{updateHealthFile: withHold}, ending))
		_, effects = indexUpdateAbortSources(files, info).reachable(root, forbidden)
		if !slices.Equal(effects, []string{effect}) {
			t.Fatalf("health callback with %q reached %v, want only %s", ending, effects, effect)
		}
	}
}

func TestUpdateAbortStagingReachability(t *testing.T) {
	// A raw staging path in the store gives a generic I/O helper staging
	// authority, even when the helper only syncs. The trust side can use
	// payload and trust paths for its scoped handoff and trust records.
	hostForbidden := append(slices.Clone(updateAbortStagingEntries), `"claims"`, `"tickets"`, `"build"`, `"sweep"`, `".handoff.lock"`)
	storeForbidden := append(slices.Clone(hostForbidden), `"payload"`, `"trust"`)
	// The driver of a new update stages and switches. What recovers after it must not.
	runForbidden := append(slices.Clone(storeForbidden), "StageTarget", "recordStageStep", "StageCandidate", "MigrateTarget", "CommitTarget")
	// The retained reference is proved against the journal inventory, which reads
	// the staging records and changes none.
	reads := map[string][]string{"finishCommandForward": {`"tickets"`, "readUpdateStageMembers"}}
	for _, group := range []struct {
		name, dir string
		forbidden []string
		roots     [][]string
	}{
		{"decision", "./update", storeForbidden, [][]string{{"nextAbort", "NextRecordAbort", "NextSettleRemainder"}, {"nextSettlement", "nextAbort", "NextDisposeReserve"}}},
		{"run", "./update/run", runForbidden, [][]string{
			{"reconcile", "DecideAbort", "BackOut", "DisposeAbortReserve"}, {"Reconcile", "reconcile"}, {"RecoverStart", "reconcile"},
		}},
		{"store", ".", storeForbidden, [][]string{
			{"decideCommandAbort", "withCommandAbortStep", "decideUpdateAbort"},
			{"backOutCommandAbort", "withCommandAbortStep", "backOutUpdate"},
			{"releaseCommandAbort", "withCommandAbortStep", "disposeUpdateAbortReserve"},
			{"decideUpdateAbort", "settleUpdateProgress", "recordUpdateAbort"},
			{"recordUpdateAbort", "writeUpdateDisposalRecord", "saveUpdatePrivateRecord"},
			{"readUpdateDisposal", "syncUpdateDisposalRecord", "readUpdateDisposalRecords"},
			{"publishUpdateDisposal", "writeUpdateDisposalRecord", "walkUpdateDisposal"},
			{"settleUpdateDisposal", "syncDisposalRecord", "disposalEffect"},
			{"settleUpdateRemainder", "checkDisposalDeparture", "readUpdateDisposal", "proveDisposalSource", "disposalEffect"},
			{"backOutUpdate", "settleUpdateAbortFacts", "departUpdatePostgres", "settleUpdateRemainder"},
			{"disposeUpdateAbortReserve", "settleUpdateAbortFacts", "checkUpdatePGDeparture", "readUpdateDisposal", "disposeUpdateReserve"},
			{"advanceUpdateTerminal", "writeUpdateStoreRecord", "closeUpdateLog", "syncUpdateJournalDirectory"},
			{"finishCommandForward", "landUpdateOperation", "settleUpdateCustody"},
		}},
		{"host", "./trust", hostForbidden, [][]string{{"WithUpdateHost", "withUpdateHost", "readUpdateTrust", "settleObservedUpdateRecord", "readUpdateNames"}}},
	} {
		t.Run(group.name, func(t *testing.T) {
			index := indexUpdateAbortSources(updateAbortTypedSources(t, group.dir))
			for _, row := range group.roots {
				root, required := row[0], row[1:]
				t.Run(root, func(t *testing.T) {
					references, effects := index.reachable(root, group.forbidden)
					if !slices.Equal(effects, reads[root]) {
						t.Fatalf("%s reaches staging entries %v, want %v", root, effects, reads[root])
					}
					for _, name := range required {
						if !references[name] {
							t.Fatalf("%s lost its allowed reference to %s", root, name)
						}
					}
				})
			}
		})
	}
	for _, row := range []struct{ name, imported, call, effect string }{
		{"reconcile_with_staging", "trust", "_, _ = (trust.UpdateSession{}).PublishStage(trust.UpdateObservation{}, trust.HandoffAnchor{}, nil)", "PublishStage"},
		{"reconcile_with_target", "", "_ = StageTarget", "StageTarget"},
		{"reconcile_with_stage_step", "", "_ = recordStageStep", "recordStageStep"},
		{"reconcile_with_candidate", "", "_ = StageCandidate", "StageCandidate"},
		{"reconcile_with_migration", "", "_ = MigrateTarget", "MigrateTarget"},
		{"reconcile_with_commit", "", "_ = CommitTarget", "CommitTarget"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const dir, file = "./update/run", "reconcile.go"
			const root = "func reconcile(ctx context.Context, calls reconcileCalls) (Reconciled, error) {"
			data, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			source := strings.ReplaceAll(string(data), "\r\n", "\n")
			if strings.Count(source, root) != 1 {
				t.Fatal("reversal must match the reconcile declaration")
			}
			mutant := strings.Replace(source, root, root+"\n\t"+row.call, 1)
			if row.imported != "" {
				mutant = strings.Replace(mutant, "import (", "import (\n\t\"github.com/witwave-ai/witself/internal/localcell/"+row.imported+"\"", 1)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				index := indexUpdateAbortSources(updateAbortTypedSources(t, dir, referencesEnding(map[string]string{file: mutant}, ending)))
				_, effects := index.reachable("reconcile", runForbidden)
				if !slices.Equal(effects, []string{row.effect}) {
					t.Fatalf("reconcile with line ending %q reached %v, want only %s", ending, effects, row.effect)
				}
			}
		})
	}
	const effect = "settleUpdateStageOpener"
	sources := admissionReadSources(t)
	for _, row := range []struct {
		name, file, receiver, function, call string
		roots                                []string
	}{
		{"abort_step_with_staging", "update_abort_linux.go", "updateStore", "decideUpdateAbort", `s.settleUpdateStageOpener(ctx, "")`, []string{"decideUpdateAbort", "decideCommandAbort"}},
		{"remainder_with_staging", "update_remainder_linux.go", "updateDisposalSession", "settleUpdateRemainder", `d.store.settleUpdateStageOpener(d.ctx, "")`, []string{"settleUpdateRemainder", "backOutCommandAbort"}},
		{"abort_departure_with_staging", "update_remainder_linux.go", "updateDisposalSession", "readUpdateAbortDeparture", `d.store.settleUpdateStageOpener(d.ctx, "")`, []string{"backOutUpdate", "disposeUpdateAbortReserve", "backOutCommandAbort", "releaseCommandAbort"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := strings.ReplaceAll(sources[row.file], "\r\n", "\n")
			var parses sourceParses
			defer parses.close()
			parsed, err := parses.parse(row.file, source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, declaration := range parsed.Decls {
				fn, ok := declaration.(*ast.FuncDecl)
				if !ok || updateReceiverName(fn) != row.receiver || fn.Name.Name != row.function {
					continue
				}
				at := sourceFileSet.Position(fn.Body.Lbrace).Offset + 1
				mutant := source[:at] + "\n\t_ = " + row.call + "\n" + source[at:]
				for _, ending := range []string{"\n", "\r\n"} {
					index := indexUpdateAbortSources(updateAbortTypedSources(t, ".", referencesEnding(map[string]string{row.file: mutant}, ending)))
					for _, root := range row.roots {
						_, effects := index.reachable(root, storeForbidden)
						if !slices.Equal(effects, []string{effect}) {
							t.Fatalf("%s with line ending %q reached %v, want only %s", root, ending, effects, effect)
						}
					}
				}
				return
			}
			t.Fatalf("cannot find %s in %s", row.function, row.file)
		})
	}
}

func TestUpdateAbortStagePublicationEffects(t *testing.T) {
	const fixture = `package localcell
type updateStore struct{}
func (updateStore) sweepUpdateStageTemporary() {}
type updateCommandScope struct{}
func (*updateCommandScope) writeCommandStageClaim() {}
func (*updateCommandScope) issueCommandStageTicket() {}
func (*updateCommandScope) settleCommandStageTicket() {}
func (*updateCommandScope) sweepCommandStageRecord() {}
func (*updateCommandScope) consumeCommandStageClaim() {}
func (*updateCommandScope) advanceCommandStageTicket() {}
type Local struct {
	WriteStageClaim, IssueStageTicket, SettleStageTicket, SweepStageRecord, ConsumeStageClaim, AdvanceStageTicket func()
	MeasureTarget, StartCandidate, MigrateCandidate, ProveCandidate func()
}
type UpdateSession struct { PublishStage, FaultBound, MeasureUpdateStage func() }
func (*UpdateSession) publishStage() {}
func (*UpdateSession) publishHandoff() {}
func (*UpdateSession) faultBound() {}
func (*UpdateSession) measureUpdateStage() {}
`
	for _, row := range []struct{ effect, expression string }{
		{"sweepUpdateStageTemporary", "updateStore.sweepUpdateStageTemporary"},
		{"writeCommandStageClaim", "(*updateCommandScope).writeCommandStageClaim"},
		{"issueCommandStageTicket", "(*updateCommandScope).issueCommandStageTicket"},
		{"settleCommandStageTicket", "(*updateCommandScope).settleCommandStageTicket"},
		{"sweepCommandStageRecord", "(*updateCommandScope).sweepCommandStageRecord"},
		{"consumeCommandStageClaim", "(*updateCommandScope).consumeCommandStageClaim"},
		{"advanceCommandStageTicket", "(*updateCommandScope).advanceCommandStageTicket"},
		{"WriteStageClaim", "(Local{}).WriteStageClaim"},
		{"IssueStageTicket", "(Local{}).IssueStageTicket"},
		{"SettleStageTicket", "(Local{}).SettleStageTicket"},
		{"SweepStageRecord", "(Local{}).SweepStageRecord"},
		{"ConsumeStageClaim", "(Local{}).ConsumeStageClaim"},
		{"AdvanceStageTicket", "(Local{}).AdvanceStageTicket"},
		{"MeasureTarget", "(Local{}).MeasureTarget"},
		{"StartCandidate", "(Local{}).StartCandidate"},
		{"MigrateCandidate", "(Local{}).MigrateCandidate"},
		{"ProveCandidate", "(Local{}).ProveCandidate"},
		{"PublishStage", "(UpdateSession{}).PublishStage"},
		{"publishStage", "(*UpdateSession).publishStage"},
		{"publishHandoff", "(*UpdateSession).publishHandoff"},
		{"FaultBound", "(UpdateSession{}).FaultBound"},
		{"faultBound", "(*UpdateSession).faultBound"},
		{"MeasureUpdateStage", "(UpdateSession{}).MeasureUpdateStage"},
		{"measureUpdateStage", "(*UpdateSession).measureUpdateStage"},
	} {
		t.Run(row.effect, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				source := strings.ReplaceAll(fixture+"func abort() { _ = "+row.expression+" }\n", "\n", ending)
				fset := token.NewFileSet()
				file, err := parser.ParseFile(fset, "abort.go", source, parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				files := []*ast.File{file}
				info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
				if _, err := new(types.Config).Check("localcell", fset, files, info); err != nil {
					t.Fatal(err)
				}
				_, effects := indexUpdateAbortSources(files, info).reachable("abort", updateAbortStagingEntries)
				if !slices.Equal(effects, []string{row.effect}) {
					t.Fatalf("abort reached staging effects %v, want %s with %q", effects, row.effect, ending)
				}
			}
		})
	}
}

func updateRemovedStagingReferences(t *testing.T, sources map[string]string) []string {
	t.Helper()
	var row sourceParses
	defer row.close()
	var violations []string
	for name, source := range sources {
		file, err := row.admissionReadOnlyParse(name, source)
		if err != nil {
			t.Fatalf("cannot parse staging declaration source %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			id, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			switch id.Name {
			case "consumeUpdateStageClaimOnAbort", "NextSyncClaims", "NextSettleClaims", "NextUnsynced", "nextClaims":
			case "Claims":
				if name != "update/next.go" && name != "update/bridge/bridge.go" {
					return true
				}
			case "Actor":
				if name != "update/claim.go" && name != "update_claim.go" {
					return true
				}
			default:
				return true
			}
			violations = append(violations, name+": restored staging name "+id.Name)
			return true
		})
	}
	sort.Strings(violations)
	return violations
}

func TestUpdateAbortStagingDeclarationsStayRemoved(t *testing.T) {
	sources := updateAbortPackageSources(t, ".")
	for _, dir := range []string{"update", "update/bridge", "trust"} {
		maps.Copy(sources, updateAbortPackageSources(t, dir))
	}
	if violations := updateRemovedStagingReferences(t, sources); len(violations) != 0 {
		t.Fatalf("removed abort staging declarations or references: %v", violations)
	}

	for _, row := range []struct{ file, name, source string }{
		{"update/next.go", "Claims", "package update\ntype NextFacts struct { Claims int }\n"},
		{"update/next.go", "NextSyncClaims", "package update\nconst NextSyncClaims = 1\n"},
		{"update/next.go", "NextSettleClaims", "package update\nconst NextSettleClaims = 1\n"},
		{"update/next.go", "NextUnsynced", "package update\nconst NextUnsynced = 1\n"},
		{"update/next.go", "nextClaims", "package update\nconst nextClaims = 1\n"},
		{"update/bridge/bridge.go", "Claims", "package bridge\nfunc Claims() int { return 0 }\n"},
		{"update/claim.go", "Actor", "package update\ntype StageObservation struct { Actor string }\n"},
		{"update_claim.go", "consumeUpdateStageClaimOnAbort", "package localcell\ntype updateStore struct{}\nfunc (updateStore) consumeUpdateStageClaimOnAbort() {}\n"},
	} {
		t.Run(row.file+"/"+row.name, func(t *testing.T) {
			input := map[string]string{row.file: row.source}
			want := []string{row.file + ": restored staging name " + row.name}
			for _, ending := range []string{"\n", "\r\n"} {
				if got := updateRemovedStagingReferences(t, referencesEnding(input, ending)); !slices.Equal(got, want) {
					t.Fatalf("restored declaration with %q: got %v, want %v", ending, got, want)
				}
			}
		})
	}
}

func TestUpdateObservationReachability(t *testing.T) {
	sources := admissionReadSources(t)
	for _, ending := range []string{"\n", "\r\n"} {
		ended := referencesEnding(sources, ending)
		references, effects := updateProgressObservationReferences(t, ended, "observeUpdateProgress")
		for _, required := range []string{"checkUpdateDerived", "matchesUpdatePreparation", "readUpdatePreparationSet", "readUpdateStoreBytes", "decodeUpdatePlan", "updateTxnScanPrefix", "validateUpdateProgressProof", "DecodeProgressEvidence"} {
			if !references[required] {
				t.Fatalf("progress observer does not reach %s", required)
			}
		}
		if len(effects) != 0 {
			t.Fatalf("progress observer reaches forbidden effects %v", effects)
		}
	}
	for _, row := range []struct{ name, reference, helper, effect string }{
		{"append_value", "updateStore.appendUpdateProgress", "", "appendUpdateProgress"},
		{"preparation_writer", "(*updateStore).publishUpdatePreparation", "", "publishUpdatePreparation"},
		{"store_helper", "progressEffectProbe", "\nfunc progressEffectProbe() { _ = updateStore.ensureUpdateStoreRecord }\n", "ensureUpdateStoreRecord"},
		{"store_sync_value", "syncUpdateStoreDirectory", "", "syncUpdateStoreDirectory"},
		{"reap_value", "updateStore.reapUpdatePreparations", "", "reapUpdatePreparations"},
		{"reap_sync_value", "syncUpdateReap", "", "syncUpdateReap"},
		{"settled_progress", "(*Cell).settleUpdateProgress", "", "settleUpdateProgress"},
		{"open_log_value", "(*updateStore).openUpdateLog", "", "openUpdateLog"},
		{"open_log_writer", "writeUpdateOpenBytes", "", "writeUpdateOpenBytes"},
		{"stage_ticket_advance_value", "updateStore.advanceUpdateStageTicket", "", "advanceUpdateStageTicket"},
		{"derived_writer", "updateStore.writeUpdateDerived", "", "writeUpdateDerived"},
		{"terminal_writer", "updateStore.advanceUpdateTerminal", "", "advanceUpdateTerminal"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const file, boundary = "update_progress.go", "var seen updateProgressObservation"
			for _, ending := range []string{"\n", "\r\n"} {
				ended := referencesEnding(sources, ending)
				if !strings.Contains(ended[file], boundary) {
					t.Fatal("progress observer mutation boundary is missing")
				}
				ended[file] = strings.Replace(ended[file], boundary, "_ = "+row.reference+ending+"\t"+boundary, 1) +
					strings.ReplaceAll(row.helper, "\n", ending)
				_, effects := updateProgressObservationReferences(t, ended, "observeUpdateProgress")
				if !slices.Equal(effects, []string{row.effect}) {
					t.Fatalf("observer reversal reached %v, want only %s", effects, row.effect)
				}
			}
		})
	}
}

// The settling step writes only through the terminal writer, and its reading
// only settles the log.
func TestUpdateSettlementReachability(t *testing.T) {
	const root, body = "finishCommandUpdate", "	settlement := port.Settlement{Cause: physical.Cause}\n"
	want := []string{"advanceUpdateTerminal", "settleUpdateProgress"}
	sources := admissionReadSources(t)
	for _, planted := range []string{"", "closeUpdateLog", "removePrivateFile"} {
		t.Run("planted_"+planted, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				changed, effects := maps.Clone(sources), slices.Clone(want)
				if planted != "" {
					source := strings.ReplaceAll(sources[updateSettlementSourceFile], "\r\n", "\n")
					if strings.Count(source, body) != 1 {
						t.Fatal("settlement mutation boundary is missing")
					}
					changed[updateSettlementSourceFile] = strings.Replace(source, body, body+"	_ = "+planted+"\n", 1)
					effects = append(effects, planted)
					slices.Sort(effects)
				}
				references, got := updateProgressObservationReferences(t, referencesEnding(changed, ending), root)
				if references["persistUpdateForwardSQL"] || references["recoverUpdateForwardPG"] {
					t.Fatalf("line ending %q: settlement reaches private PostgreSQL forward effects", ending)
				}
				if !references["observeCommandPhysical"] || !references["disposeUpdateReserve"] || !slices.Equal(got, effects) {
					t.Fatalf("line ending %q: the settling step reaches %v, want %v", ending, got, effects)
				}
			}
		})
	}
}

// The forward step appends the events and never the end of the operation. Its
// private files are the ticket and the names that the landing publishes.
func TestUpdateForwardReachability(t *testing.T) {
	const root, body = "finishCommandForward", "	forwarded := port.Forwarded{Cause: physical.Cause}\n"
	want := []string{"continueUpdateProgress", "publishUpdatePrivateRecord", "settleUpdateProgress", "syncFile"}
	sources := admissionReadSources(t)
	for _, planted := range []string{"", "advanceUpdateTerminal", "closeUpdateLog", "publishUpdateMaintenance"} {
		t.Run("planted_"+planted, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				changed, effects := maps.Clone(sources), slices.Clone(want)
				if planted != "" {
					source := strings.ReplaceAll(sources[updateForwardSourceFile], "\r\n", "\n")
					if strings.Count(source, body) != 1 {
						t.Fatal("forward mutation boundary is missing")
					}
					changed[updateForwardSourceFile] = strings.Replace(source, body, body+"	_ = "+planted+"\n", 1)
					effects = append(effects, planted)
					slices.Sort(effects)
				}
				references, got := updateProgressObservationReferences(t, referencesEnding(changed, ending), root)
				if !references["persistUpdateForwardSQL"] || !references["recoverUpdateForwardPG"] {
					t.Fatalf("line ending %q: forward step omits private PostgreSQL forward effects", ending)
				}
				if !references["observeCommandPhysical"] || !references["landUpdateOperation"] || !slices.Equal(got, effects) {
					t.Fatalf("line ending %q: the forward step reaches %v, want %v", ending, got, effects)
				}
			}
		})
	}
}

func TestUpdateEvidenceObservationReachability(t *testing.T) {
	sources := admissionReadSources(t)
	for _, ending := range []string{"\n", "\r\n"} {
		ended := referencesEnding(sources, ending)
		for _, root := range []string{"observeUpdateEvidence", "joinUpdateEvidence", "ReadUpdateStatus"} {
			references, effects := updateProgressObservationReferences(t, ended, root)
			if !references["currentUpdateReference"] || len(effects) != 0 {
				t.Fatalf("%s: want retained reference observation with no effects, got effects %v", root, effects)
			}
		}
	}

	t.Run("status_settling_callback", func(t *testing.T) {
		const file = "update_evidence.go"
		const original = "seen, err := c.observeUpdateProgress(ctx, log, subject)\n\t\treturn seen, log, err"
		const mutated = "return c.settleUpdateProgress(ctx, nil, log, subject, nil)"
		if strings.Count(strings.ReplaceAll(sources[file], "\r\n", "\n"), original) != 1 {
			t.Fatal("status observation callback must occur once")
		}
		for _, ending := range []string{"\n", "\r\n"} {
			ended := referencesEnding(sources, ending)
			ended[file] = strings.Replace(ended[file], strings.ReplaceAll(original, "\n", ending), mutated, 1)
			_, effects := updateProgressObservationReferences(t, ended, "observeUpdateEvidence")
			if !slices.Equal(effects, []string{"settleUpdateProgress"}) {
				t.Fatalf("status callback reversal with %q reached %v, want only settleUpdateProgress", ending, effects)
			}
		}
	})

	const evidenceFile = "update_evidence.go"
	for _, row := range []struct{ name, file, root, helper, effect string }{
		{"status_settlement", evidenceFile, "observeUpdateEvidence", "(*Cell).settleUpdateProgress", "settleUpdateProgress"},
		{"joined_write", evidenceFile, "joinUpdateEvidence", "updateStore.writeUpdateStoreRecord", "writeUpdateStoreRecord"},
		{"joined_directory", evidenceFile, "joinUpdateEvidence", "updateStore.ensureUpdateStageDir", "ensureUpdateStageDir"},
		{"joined_decision", evidenceFile, "joinUpdateEvidence", "updateTxnEvaluate", "updateTxnEvaluate"},
		{"passive_settlement", updateStatusSourceFile, "ReadUpdateStatus", "(*Cell).settleUpdateProgress", "settleUpdateProgress"},
		{"passive_fence", updateStatusSourceFile, "ReadUpdateStatus", "updateStore.publishUpdateMaintenance", "publishUpdateMaintenance"},
		{"passive_hold", updateStatusSourceFile, "ReadUpdateStatus", "(*Cell).HoldUpdate", "HoldUpdate"},
		{"passive_decision", updateStatusSourceFile, "ReadUpdateStatus", "updateTxnEvaluate", "updateTxnEvaluate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := row.file
			source := strings.ReplaceAll(sources[file], "\r\n", "\n")
			var parses sourceParses
			defer parses.close()
			parsed, err := parses.parse(file, source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal("cannot parse evidence reader")
			}
			for _, declaration := range parsed.Decls {
				fn, ok := declaration.(*ast.FuncDecl)
				if !ok || fn.Name.Name != row.root {
					continue
				}
				offset := sourceFileSet.Position(fn.Body.Lbrace).Offset + 1
				mutated := source[:offset] + "\n\tupdateEvidenceEffectProbe()\n" + source[offset:] +
					"\nfunc updateEvidenceEffectProbe() { _ = " + row.helper + " }\n"
				for _, ending := range []string{"\n", "\r\n"} {
					ended := referencesEnding(sources, ending)
					ended[file] = strings.ReplaceAll(mutated, "\n", ending)
					_, effects := updateProgressObservationReferences(t, ended, row.root)
					if !slices.Equal(effects, []string{row.effect}) {
						t.Fatalf("line ending %q: got effects %v, want %s", ending, effects, row.effect)
					}
				}
				return
			}
			t.Fatalf("cannot find evidence reader %s", row.root)
		})
	}
}

func TestUpdateCommandObservationReachability(t *testing.T) {
	const portFile = "update_port_linux.go"
	sources := admissionReadSources(t)
	for _, row := range []struct{ file, root, reader, receiver, writer string }{
		{portFile, "readCommandPrefix", "readUpdateLog", "*Cell", "settleUpdateLog"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "updateStore", "writeUpdateStageClaim"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "updateStore", "sweepUpdateStageTemporary"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "UpdateSession", "PublishStage"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "UpdateSession", "FaultBound"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateSession", "faultBound"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "writeCommandStageClaim"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "issueCommandStageTicket"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "settleCommandStageTicket"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "sweepCommandStageRecord"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "consumeCommandStageClaim"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "advanceCommandStageTicket"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "startCommandCopy"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "copyCommandCold"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "finishCommandCopy"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "measureCommandTarget"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "startCommandCandidate"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "migrateCommandCandidate"},
		{portFile, "readCommandClaims", "readUpdateStageClaims", "*updateCommandScope", "proveCommandCandidate"},
		{portFile, "readCommandVolume", "observeUpdateCapacityVolume", "*updateStore", "spendUpdateGeneration"},
		{updateAdmissionSourceFile, "readUpdateSource", "currentUpdateReference", "updateStore", "reapUpdatePreparations"},
		{updatePreparationSourceFile, "readCommandRoom", "readUpdateStageClaims", "updateStore", "sweepUpdateStageTemporary"},
		{updatePreparationSourceFile, "readCommandRoom", "approveUpdateBudget", "*updateStore", "spendUpdateGeneration"},
		{updatePrefixFile, "readUpdateOpening", "observeUpdateProgressPrefix", "*Cell", "settleUpdateProgress"},
		{updateDiscardFile, "readCommandSwitch", "observeUpdateProgressPrefix", "*Cell", "settleUpdateProgress"},
	} {
		t.Run(row.root+"/"+row.writer, func(t *testing.T) {
			source := strings.ReplaceAll(sources[row.file], "\r\n", "\n")
			var parses sourceParses
			defer parses.close()
			parsed, err := parses.parse(row.file, source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			var boundary int
			for _, declaration := range parsed.Decls {
				if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == row.root {
					boundary = sourceFileSet.Position(fn.Body.Lbrace).Offset + 1
					break
				}
			}
			if boundary == 0 {
				t.Fatalf("missing observation %s", row.root)
			}
			for _, ending := range []string{"\n", "\r\n"} {
				ended := referencesEnding(sources, ending)
				references, effects := updateProgressObservationReferences(t, ended, row.root)
				if !references[row.reader] || len(effects) != 0 {
					t.Fatalf("line ending %q: want %s with no effects, got %v", ending, row.reader, effects)
				}
				mutated := source[:boundary] + "\n\tcommandWriteProbe()\n" + source[boundary:] +
					"\nfunc commandWriteProbe() { _ = (" + row.receiver + ")." + row.writer + " }\n"
				ended[row.file] = strings.ReplaceAll(mutated, "\n", ending)
				_, effects = updateProgressObservationReferences(t, ended, row.root)
				if !slices.Equal(effects, []string{row.writer}) {
					t.Fatalf("line ending %q: reader reached effects %v, want only %s", ending, effects, row.writer)
				}
			}
		})
	}
}

func TestUpdatePhysicalObservationReachability(t *testing.T) {
	const root, settlement, names = "observeCommandPhysical", "settleUpdateProgress", "update_manifest_linux.go"
	sources := admissionReadSources(t)
	var parses sourceParses
	defer parses.close()
	boundaries := map[string]int{}
	for _, file := range []string{updatePhysicalSourceFile, names} {
		parsed, err := parses.parse(file, strings.ReplaceAll(sources[file], "\r\n", "\n"), parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range parsed.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				boundaries[fn.Name.Name] = sourceFileSet.Position(fn.Body.Lbrace).Offset + 1
			}
		}
	}
	for _, row := range []struct{ name, ending string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(row.name, func(t *testing.T) {
			ended := referencesEnding(sources, row.ending)
			references, effects := updateProgressObservationReferences(t, ended, root)
			for _, reader := range []string{"projectUpdateDisposal", "readPhysicalUpdateMoveTicket", "observeUpdateRecoverySource", "readUpdatePostgresStopState", "readUpdateFinalSQL", "readUpdateCustody", "currentUpdateReference", "readUpdateLandingNames", "withUpdateLandingNames", "readUpdatePhysicalReserve", "observeReserve"} {
				if !references[reader] {
					t.Errorf("physical observation must reach %s", reader)
				}
			}
			if !slices.Equal(effects, []string{settlement}) {
				t.Fatalf("want only %s, got effects %v", settlement, effects)
			}
			for _, probe := range []struct{ file, owner, writer, effect string }{
				{updatePhysicalSourceFile, root, "writeUpdateStoreRecord", "writeUpdateStoreRecord"},
				{updatePhysicalSourceFile, "readUpdatePhysicalLayout", "saveUpdatePrivateRecord", "publishUpdatePrivateRecord"},
				{names, "withUpdateLandingNames", "writeUpdateStoreRecord", "writeUpdateStoreRecord"},
			} {
				t.Run(probe.owner+"/"+probe.writer, func(t *testing.T) {
					boundary := boundaries[probe.owner]
					if boundary == 0 {
						t.Fatalf("missing observation %s", probe.owner)
					}
					source, planted := strings.ReplaceAll(sources[probe.file], "\r\n", "\n"), maps.Clone(ended)
					mutated := source[:boundary] + "\n\t_ = (updateStore)." + probe.writer + "\n" + source[boundary:]
					planted[probe.file] = strings.ReplaceAll(mutated, "\n", row.ending)
					_, effects := updateProgressObservationReferences(t, planted, root)
					want := []string{probe.effect, settlement}
					slices.Sort(want)
					if !slices.Equal(effects, want) {
						t.Fatalf("writer mutant reached %v, want %v", effects, want)
					}
				})
			}
		})
	}
}

func TestUpdateFinalObservationReachability(t *testing.T) {
	const root, settlement, writer = "readCommandFinal", "settleUpdateProgress", "writeUpdateStoreRecord"
	sources := admissionReadSources(t)
	source := strings.ReplaceAll(sources[updateFinalFile], "\r\n", "\n")
	const entrance = "\t\tc := s.store.cell\n"
	if strings.Count(source, entrance) != 1 {
		t.Fatalf("missing observation %s", root)
	}
	for _, row := range []struct{ name, ending string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(row.name, func(t *testing.T) {
			ended := referencesEnding(sources, row.ending)
			references, effects := updateProgressObservationReferences(t, ended, root)
			for _, reader := range []string{"readUpdateOpening", "observeUpdateStoppedProcesses", "readClosedUpdateDirection", "readUpdateTerminal", "readCommandSwitchPreparation"} {
				if !references[reader] {
					t.Errorf("final observation must reach %s", reader)
				}
			}
			if !slices.Equal(effects, []string{settlement}) {
				t.Fatalf("want only %s, got effects %v", settlement, effects)
			}
			mutated := strings.Replace(source, entrance, entrance+"\t\t_ = (updateStore)."+writer+"\n", 1)
			ended[updateFinalFile] = strings.ReplaceAll(mutated, "\n", row.ending)
			if _, effects := updateProgressObservationReferences(t, ended, root); !slices.Equal(effects, []string{settlement, writer}) {
				t.Fatalf("writer mutant reached %v, want %s and %s", effects, settlement, writer)
			}
		})
	}
}

var updateAttemptObservationEffects = slices.Concat(updateProgressWriteEffects, []string{
	"PidfdSendSignal", "Kill", "Signal", "Wait", "Start", "Command", "CommandContext", "Exec",
	"acquireLock", "AcquireExisting", "AcquireFirstUse", "MarkPublicationAttempted", "withdrawUpdatePublication",
	"stopUpdateExitProcess", "waitUpdateExitProcess", "observeUpdateExitAttempt",
	"proveUpdateRestrictedExit", "proveUpdateExit", "proveUpdateDeparture", "proveUpdateExitWithMode", "proveUpdateExitStage",
	"updateAllGone", "restrictedGone",
	"beginUpdatePermit", "writeUpdatePermit", "reapUpdatePermit", "launchUpdateProcess",
	"sendUpdateProofGrant", "SendGrant", "sendUpdateMigrationGrant", "SendMigrationGrant", "waitUpdateNaturalExit",
	"withUpdateHealth", "exchangeUpdateHealth", "ReceiveAnswer", "NewSwitchGate",
	"runUpdateMigrationAttempt", "buildUpdateMigrationOrder", "receiveUpdateMigrationAnswer", "takeUpdateMigrationTurn",
	"runUpdateMigration", "proveUpdateMigrationDeparture", "waitUpdateMigrationSessions", "pollUpdateMigrationSessions",
	"observeUpdateMigrationExit", "migrationGone", "connectUpdatePG", "dialUpdatePG", "withUpdatePGSession",
	"readUpdateFinalSQL", "observeUpdateSQL", "useUpdateSQL", "publishUpdateSQL",
})

// The owner read reaches two shared helpers that also support writes. The
// retry invokes its supplied reader, and directory validation passes false
// for creation. Cut only those helper edges before checking reachability.
func updateAttemptReadOnlyBranches(t *testing.T, index updateAbortSourceIndex) {
	t.Helper()
	for _, row := range []struct{ owner, branch, effect string }{
		{"retryPublish", "h = h.defaults()", "defaults"},
		{"privateDir", "created", "syncPrivateDirParent"},
	} {
		count := 0
		for _, object := range index.roots[row.owner] {
			ast.Inspect(index.bodies[object], func(node ast.Node) bool {
				switch statement := node.(type) {
				case *ast.IfStmt:
					if admissionNodeText(statement.Cond) != row.branch {
						return true
					}
				case *ast.AssignStmt:
					if admissionNodeText(statement) != row.branch {
						return true
					}
				default:
					return true
				}
				ast.Inspect(node, func(child ast.Node) bool {
					if id, ok := child.(*ast.Ident); ok && index.uses[id] != nil && index.uses[id].Name() == row.effect {
						delete(index.uses, id)
						count++
					}
					return true
				})
				return false
			})
		}
		if count != 1 {
			t.Fatalf("expected one reference to %s in the audited %s branch, got %d", row.effect, row.owner, count)
		}
	}
}

func updateAttemptPrivateDirectoryCalls(t *testing.T, index updateAbortSourceIndex, visited map[types.Object]bool) {
	t.Helper()
	for object := range visited {
		body := index.bodies[object]
		if body == nil {
			continue
		}
		allowed := map[*ast.Ident]bool{}
		ast.Inspect(body, func(node ast.Node) bool {
			switch item := node.(type) {
			case *ast.CallExpr:
				id := referencesIdentifier(item.Fun)
				if id != nil && len(item.Args) != 0 {
					last := admissionNodeText(item.Args[len(item.Args)-1])
					allowed[id] = last == "false" || id.Name == "privateDir" && object.Name() == "validateRoot" && last == "create"
				}
			case *ast.Ident:
				if ref := index.uses[item]; ref != nil && (ref.Name() == "validateRoot" || ref.Name() == "privateDir") && !allowed[item] {
					t.Errorf("attempt reader reaches %s with an unproved directory mode in %s", ref.Name(), object.Name())
				}
			}
			return true
		})
	}
}

func TestUpdateAttemptObservationReachability(t *testing.T) {
	files, info := updateAbortTypedSources(t, ".")
	index := indexUpdateAbortSources(files, info)
	updateAttemptReadOnlyBranches(t, index)
	references, effects, visited := index.reachableObjects("readUpdateAttempts", updateAttemptObservationEffects)
	if len(effects) != 0 {
		t.Fatalf("attempt reader reaches forbidden effects or authority %v", effects)
	}
	updateAttemptPrivateDirectoryCalls(t, index, visited)
	for _, required := range []string{
		"updateTxnScan", "withUpdateOperation", "readUpdatePreparationSet", "readUpdatePermits",
		"compareUpdateExitExpectations", "updateProcessHolds", "openUpdateExitProcess", "runUpdatePass",
	} {
		if !references[required] {
			t.Fatalf("attempt reader does not reach %s", required)
		}
	}
}

func TestUpdateAttemptObservationEffectReversals(t *testing.T) {
	const file, boundary = "update_attempts_linux.go", "return s.readUpdateAttemptsWith(ctx,"
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Count(source, boundary) != 1 {
		t.Fatal("attempt reader mutation boundary is not unique")
	}
	for _, row := range []struct{ name, statement, effect string }{
		{"direct_sender", "_ = unix.PidfdSendSignal(0, 0, nil, 0)", "PidfdSendSignal"},
		{"saved_writer", "_ = s.writeUpdatePermit", "writeUpdatePermit"},
		{"active_departure_proof", "s.proveUpdateRestrictedExit(ctx, updatePermitScope{}, updateExitAbort, nil)", "proveUpdateRestrictedExit"},
		{"restricted_authority", "_ = updateExitResult{restrictedGone: true}", "restrictedGone"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutated := strings.Replace(source, boundary, row.statement+"\n\t"+boundary, 1)
			for _, ending := range []string{"\n", "\r\n"} {
				files, info := updateAbortTypedSources(t, ".", map[string]string{file: strings.ReplaceAll(mutated, "\n", ending)})
				index := indexUpdateAbortSources(files, info)
				updateAttemptReadOnlyBranches(t, index)
				_, got := index.reachable("readUpdateAttempts", updateAttemptObservationEffects)
				if !slices.Equal(got, []string{row.effect}) {
					t.Fatalf("attempt reader with %q reached %v, want only %s", ending, got, row.effect)
				}
			}
		})
	}
}

// Clean progress originates only in the held settlement step. The scanner
// compares that value so all other observations fail at its boundary.
func updateCleanTailSourceViolations(t *testing.T, sources map[string]string) []string {
	t.Helper()
	var row sourceParses
	defer row.close()
	var violations []string
	var assignments int
	for name, source := range sources {
		file, err := row.admissionReadOnlyParse(name, source)
		if err != nil {
			t.Fatalf("cannot parse clean tail source %s: %v", name, err)
		}
		for _, declaration := range file.Decls {
			fn, _ := declaration.(*ast.FuncDecl)
			settlement := fn != nil && name == "update_progress.go" && updateReceiverName(fn) == "Cell" && fn.Name.Name == "settleUpdateProgress"
			scan := fn != nil && name == "update_transaction.go" && fn.Recv == nil && fn.Name.Name == "updateTxnScan"
			group, isGroup := declaration.(*ast.GenDecl)
			ast.Inspect(declaration, func(node ast.Node) bool {
				switch expression := node.(type) {
				case *ast.ValueSpec:
					if name == "update_transaction.go" && isGroup && group.Tok == token.CONST &&
						len(expression.Names) == 1 && expression.Names[0].Name == "updateTxnCleanTail" {
						return false
					}
				case *ast.BinaryExpr:
					if scan && admissionNodeText(expression) == "progress.tail == updateTxnCleanTail" {
						return false
					}
				case *ast.AssignStmt:
					if settlement && admissionNodeText(expression) == "seen.progress.tail = updateTxnCleanTail" &&
						slices.Contains(fn.Body.List, ast.Stmt(expression)) {
						assignments++
						return false
					}
				case *ast.Ident:
					if expression.Name == "updateTxnCleanTail" {
						violations = append(violations, name+": clean tail used outside held settlement or scan")
					}
				}
				return true
			})
		}
	}
	if assignments != 1 {
		violations = append(violations, "expected one clean tail assignment in held settlement")
	}
	sort.Strings(violations)
	return violations
}

func TestUpdateCleanTailSourceContract(t *testing.T) {
	sources := admissionReadSources(t)
	for _, ending := range []string{"\n", "\r\n"} {
		ended := referencesEnding(sources, ending)
		if violations := updateCleanTailSourceViolations(t, ended); len(violations) != 0 {
			t.Fatalf("clean tail source violates its contract: %v", violations)
		}

		const file, boundary = "update_progress.go", "var seen updateProgressObservation"
		source := ended[file]
		if !strings.Contains(source, boundary) {
			t.Fatal("progress observer mutation boundary is missing")
		}
		ended[file] = strings.Replace(ended[file], boundary, boundary+ending+"\tseen.progress.tail = updateTxnCleanTail", 1)
		want := []string{file + ": clean tail used outside held settlement or scan"}
		if violations := updateCleanTailSourceViolations(t, ended); !slices.Equal(violations, want) {
			t.Fatalf("observer assignment reversal reported %v, want %v", violations, want)
		}
		const assignment = "seen.progress.tail = updateTxnCleanTail"
		if strings.Count(source, assignment) != 1 {
			t.Fatal("held settlement assignment must occur once")
		}
		ended[file] = strings.Replace(source, assignment, assignment+ending+"\t"+assignment, 1)
		want = []string{"expected one clean tail assignment in held settlement"}
		if violations := updateCleanTailSourceViolations(t, ended); !slices.Equal(violations, want) {
			t.Fatalf("extra settlement assignment reversal reported %v, want %v", violations, want)
		}
	}
}

// updateOrdinaryAdmissions supplies the fence nodes for the separate fence
// contracts, which count these admissions independent of journal reads.
func updateOrdinaryAdmissions(file string, fn *ast.FuncDecl) map[*ast.SelectorExpr]bool {
	fences := make(map[*ast.SelectorExpr]bool)
	for node := range updateAllOrdinaryAdmissions(file, fn) {
		if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "maintenanceFenceAllows" {
			fences[selector] = true
		}
	}
	return fences
}

// updateAllOrdinaryAdmissions exempts the pinned fence and, for a start owner,
// its immediately following journal admission. It never exempts the body itself.
func updateAllOrdinaryAdmissions(file string, fn *ast.FuncDecl) map[ast.Node]bool {
	key := updateDeclarationKey{file, updateReceiverName(fn), fn.Name.Name}
	if key == (updateDeclarationKey{"update_writer.go", "Cell", "AdmitServiceRegistration"}) {
		return updateStartHelperAdmissions(fn, maintenanceReleasedAdmissionStatement+`
if err := c.updateLineAllows(ctx); err != nil { return err }
return nil`, "c")
	}
	if key == (updateDeclarationKey{"service_systemd_adapter.go", "systemdUserAdapter", "admitStartEffect"}) {
		return updateStartHelperAdmissions(fn, `
if a.beforeStartEffect != nil { a.beforeStartEffect(effect) }
if err := cell.maintenanceFenceAllows(ctx, 0); err != nil { return err }
return cell.updateLineAllows(ctx)`, "cell")
	}
	if ordinaryMaintenanceAdmissionOwner(file, fn) != "" {
		return nil
	}
	ownerBinding := fn.Recv.List[0].Names[0]
	if receiver := updateReceiverName(fn); receiver == "systemdUserAdapter" || receiver == "launchdAgentAdapter" {
		ownerBinding = maintenanceUnixAdapterCellBinding(fn)
		if ownerBinding == nil {
			return nil
		}
	}
	if updateReceiverName(fn) == "windowsLogonTaskAdapter" {
		ownerBinding = maintenanceAdapterCellBinding(fn)
		if ownerBinding == nil {
			return nil
		}
	}
	var fenceIndex int
	var fence *ast.SelectorExpr
	statements := fn.Body.List
	if fn.Name.Name == "setServiceDesiredStateLocked" {
		// Only the full setter predicate permits this one nested path.
		statements = fn.Body.List[3].(*ast.IfStmt).Body.List
	}
	if fn.Name.Name == "RepairService" {
		for _, statement := range fn.Body.List {
			branch, ok := statement.(*ast.IfStmt)
			if ok && admissionNodeText(branch.Cond) == "guardedRemoval(ctx)" {
				statements = []ast.Stmt{branch.Else}
				break
			}
		}
	}
	for index, statement := range statements {
		conditional, ok := statement.(*ast.IfStmt)
		if !ok || conditional.Else != nil || len(conditional.Body.List) != 1 {
			continue
		}
		assignment, ok := conditional.Init.(*ast.AssignStmt)
		if !ok || assignment.Tok != token.DEFINE || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
			continue
		}
		errIdent, ok := assignment.Lhs[0].(*ast.Ident)
		if !ok || errIdent.Name != "err" || errIdent.Obj == nil {
			continue
		}
		call, ok := assignment.Rhs[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 2 || call.Ellipsis.IsValid() || !maintenanceFenceContext(fn, call.Args[0]) {
			continue
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "maintenanceFenceAllows" {
			continue
		}
		owner, ok := selector.X.(*ast.Ident)
		if !ok || owner.Obj == nil || owner.Obj != ownerBinding.Obj {
			continue
		}
		generation, ok := call.Args[1].(*ast.BasicLit)
		if !ok || generation.Kind != token.INT || generation.Value != "0" {
			continue
		}
		condition, ok := conditional.Cond.(*ast.BinaryExpr)
		if !ok || condition.Op != token.NEQ {
			continue
		}
		left, leftOK := condition.X.(*ast.Ident)
		right, rightOK := condition.Y.(*ast.Ident)
		returned, returnOK := conditional.Body.List[0].(*ast.ReturnStmt)
		if !leftOK || !rightOK || left.Obj != errIdent.Obj || right.Name != "nil" || right.Obj != nil || !returnOK {
			continue
		}
		results := returned.Results
		if maintenanceSystemdRepair(fn) && len(results) == 2 && admissionNodeText(results[0]) == "false" {
			results = results[1:]
		}
		if len(results) != 1 {
			continue
		}
		result, ok := results[0].(*ast.Ident)
		if !ok || result.Obj != errIdent.Obj {
			continue
		}
		if fence != nil {
			return nil
		}
		fenceIndex, fence = index, selector
	}
	if fence == nil {
		return nil
	}
	admissions := map[ast.Node]bool{fence: true}
	if fenceIndex+1 >= len(statements) {
		return admissions
	}
	switch key {
	case updateDeclarationKey{"service_binding.go", "Cell", "AdmitServicePreparation"}:
		addUpdateStartSelectors(admissions, fn, statements[fenceIndex+1], "c", "updateLineAllows",
			`if err := c.updateLineAllows(ctx); err != nil { return err }`)
	case updateDeclarationKey{"service_descriptor.go", "Cell", "PrepareService"},
		updateDeclarationKey{"service_descriptor.go", "Cell", "setServiceDesiredStateLocked"}:
		addUpdateStartSelectors(admissions, fn, statements[fenceIndex+1], "c", "updateLineAllows",
			`if runtime.GOOS == "linux" { if err := c.updateLineAllows(ctx); err != nil { return err } }`)
	case updateDeclarationKey{"service_boot.go", "Cell", "reconcileServiceBootLocked"}:
		statement := statements[fenceIndex+1]
		addUpdateStartSelectors(admissions, fn, statement, "c", "updateLineAllows", linuxBootUpdateLineAdmissionStatement)
		if admissionNodeText(statement) == admissionStatements(linuxBootUpdateLineAdmissionStatement)[0] {
			// The pinned statement compares with the open answer once.
			ast.Inspect(statement, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok && id.Name == "ErrUpdateOpen" {
					admissions[id] = true
				}
				return true
			})
		}
	case updateDeclarationKey{"service_systemd_adapter.go", "systemdUserAdapter", "Apply"}:
		addUpdateStartSelectors(admissions, fn, statements[fenceIndex+1], "cell", "updateLineAllows",
			`if err := cell.updateLineAllows(ctx); err != nil { return err }`)
		collectUpdateStartEffects(admissions, fn, ownerBinding)
	case updateDeclarationKey{"service_systemd_adapter.go", "systemdUserAdapter", "RepairEnablement"}:
		addUpdateStartSelectors(admissions, fn, statements[fenceIndex+1], "cell", "updateLineAllows",
			`if err := cell.updateLineAllows(ctx); err != nil { return false, err }`)
		collectUpdateStartEffects(admissions, fn, ownerBinding)
	}
	return admissions
}

func updateStartOpenAnswer(fn *ast.FuncDecl) map[ast.Node]bool {
	admissions := make(map[ast.Node]bool)
	want := admissionStatements(`
if progress.pending != nil && progress.pending.Operation == "update" { return ErrUpdateOpen }`)[0]
	for _, statement := range fn.Body.List {
		if admissionNodeText(statement) == want {
			conditional := statement.(*ast.IfStmt)
			admissions[conditional.Body.List[0].(*ast.ReturnStmt).Results[0]] = true
		}
	}
	return admissions
}

func updateStartHelperAdmissions(fn *ast.FuncDecl, body, receiver string) map[ast.Node]bool {
	want := admissionStatements(body)
	if len(fn.Body.List) != len(want) {
		return nil
	}
	admissions := make(map[ast.Node]bool)
	for index, statement := range fn.Body.List {
		if admissionNodeText(statement) != want[index] {
			return nil
		}
		addUpdateStartSelectors(admissions, fn, statement, receiver, "maintenanceFenceAllows", "")
		addUpdateStartSelectors(admissions, fn, statement, receiver, "updateLineAllows", "")
	}
	return admissions
}

func addUpdateStartSelectors(admissions map[ast.Node]bool, fn *ast.FuncDecl, statement ast.Stmt, receiver, name, shape string) {
	if shape != "" && admissionNodeText(statement) != admissionStatements(shape)[0] {
		return
	}
	ast.Inspect(statement, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 || !leaseWaitOwnContext(fn, call.Args[0]) {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if ok && selector.Sel.Name == name && admissionNodeText(selector.X) == receiver {
			admissions[selector] = true
		}
		return true
	})
}

// The adapter's source contract pins every effect and its refusal. This
// inventory only grants direct calls on the admitted adapter and cell.
func collectUpdateStartEffects(admissions map[ast.Node]bool, fn *ast.FuncDecl, cell *ast.Ident) {
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure {
			return false
		}
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 3 || !leaseWaitOwnContext(fn, call.Args[0]) {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "admitStartEffect" {
			return true
		}
		adapter, adapterOK := selector.X.(*ast.Ident)
		bound, boundOK := call.Args[1].(*ast.Ident)
		effect, effectOK := call.Args[2].(*ast.BasicLit)
		if adapterOK && adapter.Obj == fn.Recv.List[0].Names[0].Obj && boundOK && bound.Obj == cell.Obj &&
			effectOK && effect.Kind == token.STRING {
			admissions[selector] = true
		}
		return true
	})
}

// Only released checkpoint owners and the context-aware service admissions pass their own context.
func maintenanceFenceContext(fn *ast.FuncDecl, argument ast.Expr) bool {
	if _, unixAdapter := maintenanceUnixAdapterFiles[updateReceiverName(fn)]; unixAdapter && (fn.Name.Name == "Apply" || fn.Name.Name == "Remove" || maintenanceSystemdRepair(fn)) {
		return leaseWaitOwnContext(fn, argument)
	}
	switch fn.Name.Name {
	case "ServiceHealth":
		// The admission prelude pins the first statement to c.deadline(parent).
		id, ok := argument.(*ast.Ident)
		return ok && id.Name == "ctx" && id.Obj != nil && id.Obj.Decl == fn.Body.List[0]
	case "Checkpoint", "DeleteCheckpoint", "PrepareService", "RepairService", "reconcileServiceBootLocked", "setServiceDesiredStateLocked", "serviceMaintenanceObservation", "drillMaintenanceAdmission", "AdmitServicePreparation":
		return leaseWaitOwnContext(fn, argument) && admissionNodeText(argument) == "ctx"
	default:
		return admissionNodeText(argument) == "context.Background()"
	}
}
