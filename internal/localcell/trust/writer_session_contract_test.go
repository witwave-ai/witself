//go:build linux

package trust

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Follow package functions, package-level aliases, and methods of the scopes
// and readers used by each admission. Inspect references as well as calls so
// a closure or a function value cannot hide an effect. Follow methods through
// selectors so the create parameter of a reader does not lead to a creator.
func updateObservationReferences(files map[string]*ast.File, entry string) map[string]bool {
	idleRead := entry == "lookIdleNames" || entry == "measureUpdateStage"
	methodOwners := []string{"installationView", "unixPrivateRecordOps", "updateObservedRecordOps", "UpdateObservation"}
	switch entry {
	case "observe", "lookIdleNames":
		methodOwners = append(methodOwners, "updateSession", "writerSession", "InstallationHold", "sessionFences")
	case "readUpdateInput":
		methodOwners = []string{"updateSession", "writerSession", "InstallationHold", "sessionFences", "updateInputDirectory"}
	case "readUpdateSelection":
		methodOwners = append(methodOwners, "updateSession", "writerSession", "InstallationHold", "sessionFences", "Verifier", "MemoryState")
	case "measureUpdateStage":
		methodOwners = append(methodOwners, "updateSession", "writerSession", "InstallationHold", "sessionFences",
			"Verifier", "MemoryState", "stageSite", "idleServiceBinding", "contextReader")
	default:
		methodOwners = append(methodOwners, "managedRecordSite", "managedRecordTarget", "managedPublicationProbe")
	}
	bodies := map[string][]ast.Node{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Body == nil {
					continue
				}
				name := declaration.Name.Name
				if declaration.Recv != nil {
					receiver := declaration.Recv.List[0].Type
					if pointer, ok := receiver.(*ast.StarExpr); ok {
						receiver = pointer.X
					}
					if !slices.Contains(methodOwners, entrySourceName(receiver)) {
						continue
					}
					name = "." + name
				}
				bodies[name] = append(bodies[name], declaration.Body)
				if name == "privateDirectory" && idleRead {
					// The ordinary readers pass false to the directory validator.
					// Follow its remaining statements, including any effects outside
					// the conditional creation branch.
					for _, statement := range declaration.Body.List {
						branch, ok := statement.(*ast.IfStmt)
						if ok && branch.Init == nil && branch.Else == nil && entrySourceName(branch.Cond) == "create" {
							continue
						}
						bodies["privateDirectory(false)"] = append(bodies["privateDirectory(false)"], statement)
					}
				}
				if name == "WithUpdateSession" {
					for _, statement := range declaration.Body.List {
						assignment, ok := statement.(*ast.AssignStmt)
						if ok && len(assignment.Lhs) == 1 && len(assignment.Rhs) == 1 && entrySourceName(assignment.Lhs[0]) == "checkOuter" {
							bodies[".checkOuter"] = append(bodies[".checkOuter"], assignment.Rhs[0])
						}
					}
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok {
						for _, name := range value.Names {
							for _, initializer := range value.Values {
								bodies[name.Name] = append(bodies[name.Name], initializer)
							}
						}
					}
				}
			}
		}
	}
	references := map[string]bool{}
	visited := map[string]bool{}
	const selection = "readUpdateSelection"
	const createDirectory = `if create {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ReasonStateIO
	}
}`
	var inspect func(ast.Node) bool
	walk := func(key string) {
		if visited[key] {
			return
		}
		visited[key] = true
		name := strings.TrimPrefix(key, ".")
		references[name] = true
		// Both set intake verifier calls supply explicit state. The constructor's
		// fallback applies to callers without a state.
		if updateObservationEffect(entry, name) != "" || entry == "readUpdateInput" && name == "NewVerifier" {
			return
		}
		for _, body := range bodies[key] {
			if block, ok := body.(*ast.BlockStmt); entry == selection && key == "privateDirectory" && ok {
				// Only literal read calls reach this helper. Keep following the
				// read path and require its creation branch to stay separate.
				for _, statement := range block.List {
					if handoffGuardSyntax(statement) != createDirectory {
						ast.Inspect(statement, inspect)
					}
				}
				continue
			}
			ast.Inspect(body, inspect)
		}
	}
	inspect = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			if idleRead && entrySourceName(node.Fun) == "privateDirectory" && len(node.Args) == 2 && entrySourceName(node.Args[1]) == "false" {
				walk("privateDirectory(false)")
				ast.Inspect(node.Args[0], inspect)
				return false
			}
			if entry == selection && entrySourceName(ast.Unparen(node.Fun)) == "privateDirectory" {
				if len(node.Args) != 2 || entrySourceName(ast.Unparen(node.Args[1])) != "false" {
					references["directoryCreation"] = true
				}
				walk("privateDirectory")
				for _, argument := range node.Args {
					ast.Inspect(argument, inspect)
				}
				return false
			}
		case *ast.SelectorExpr:
			walk("." + node.Sel.Name)
			ast.Inspect(node.X, inspect)
			return false
		case *ast.Ident:
			if entry == selection && node.Name == "privateDirectory" {
				references["directoryCreation"] = true
			}
			walk(node.Name)
		}
		return true
	}
	if entry == "observe" || entry == "readUpdateInput" || idleRead || entry == "readUpdateSelection" {
		walk("." + entry)
	} else {
		walk(entry)
	}
	return references
}

func updateObservationEffect(entry, name string) string {
	switch name {
	case "saveHandoff", "writeRecord", "writeRecordBytes", "writeJSONRecord", "writeJSONBytesRecord", "writeProducedRecord", "writePrivateRecord", "writeGuardedPrivateRecord", "writePrivateRecordWithCheck", "persistGenerationTrust",
		"WriteFile", "Write", "WriteAt", "WriteString", "Truncate", "Create", "CreateTemp", "Rename", "Unlink", "Unlinkat", "Remove", "RemoveAll", "Link", "Symlink",
		"O_WRONLY", "O_RDWR", "O_CREAT", "O_CREATE", "O_TRUNC", "O_APPEND",
		"MarkPublicationAttempted", "MarkPublicationUnproved":
		return "save"
	case "Chtimes", "Utimes", "UtimesNano", "UtimesNanoAt":
		return "set time"
	case "publishRecord":
		return "publication primitive"
	case "publishUpdateRecord", "publishUpdateRecordWith":
		return "publication"
	case "PublishActivationIntent", "publishActivationIntent":
		return "activation intent"
	case "PublishActivationCommit", "publishActivationCommit":
		return "activation commit"
	case "switchActivation", "publishHandoff":
		return "activation switch"
	case "FaultBound", "faultBound":
		return "bound intent fault"
	case "StageUpdate", "stageUpdate", "PublishStage", "publishStage", "advanceStageTrust":
		return "generation staging"
	case "ReadUpdateInput", "readUpdateInput":
		if entry != "readUpdateInput" {
			return "set intake"
		}
	case "ReadUpdateSelection", "readUpdateSelection":
		if entry != "readUpdateSelection" {
			return "selection read"
		}
	case "MeasureUpdateStage", "measureUpdateStage", "measureStageCensus":
		if entry != "measureUpdateStage" || name == "MeasureUpdateStage" {
			return "stage measurement"
		}
	case "settleUpdateRecord":
		return "settle"
	case "SettleTrust", "settleTrust":
		return "trust settlement"
	case "withUpdatePublication":
		return "publication session"
	case "checkPublicationEffect":
		if entry != "readUpdateInput" && entry != "readUpdateSelection" {
			return "publication holds"
		}
	case "MeasureUpdateHandoff", "MeasureUpdateTrust":
		if entry != "measureUpdateStage" {
			return "budget computation"
		}
	case "ProjectEntry", "projectEntry", "writeInstallationEntry":
		return "entry projection"
	case "ProjectBinding", "projectBinding", "publishServiceBinding":
		return "binding projection"
	case "RestoreIdleNames", "restoreIdleNames":
		return "idle names restoration"
	case "ObserveStages", "observeStages", "Sweep", "sweepStage", "sweepUpdateStage", "stageEffect", "deleteStage":
		return "stage sweep"
	case "GenerationCapacity", "generationCapacity", "readGenerationCapacity":
		return "generation capacity"
	case "reconcileHandoff", "inspectHandoff", "activate", "checkActivation", "republishInstallationEntry", "removeGeneration":
		return "reconcile"
	case "WithUpdateSession", "withWriterSession", "openWriterSession", "openWriterSessionWith", "openWriterSessionLooking", "openWriterSessionView", "acquireSessionFences", "acquireSessionFencesWith", "AcquireExisting", "AcquireFirstUse", "Flock":
		return "session"
	}
	if entry == "observe" || entry == "ObserveUpdateStatus" || entry == "readUpdateNames" || entry == "readUpdateInput" || entry == "readUpdateSelection" {
		switch name {
		case "WithUpdateHost", "withUpdateHost", "openUpdateRecordTarget", "settleManagedUpdateRecord", "settleObservedUpdateRecord", "SettleHandoff", "settleHandoff", "updateSettlementProbe", "managedSettlementBeforeFileSync", "Sync", "syncDirectory":
			return "host settlement"
		}
	}
	if entry == "readUpdateInput" {
		switch name {
		case "ReadInstallationTrust", "NewMemoryState":
			return "other verification state"
		}
	}
	if entry == "lookIdleNames" || entry == "measureUpdateStage" {
		switch name {
		case "WithUpdateHost", "withUpdateHost":
			return "session"
		case "settleProjection", "settleManagedUpdateRecord", "settleObservedUpdateRecord", "SettleHandoff", "settleHandoff":
			return "settle"
		case "Sync", "Fsync", "Fdatasync", "syncFile", "syncDirectory", "syncInstallationDirectory":
			return "sync"
		case "Mkdir", "MkdirAll", "Mkdirat", "Renameat", "Linkat", "Symlinkat", "Chmod", "Fchmod", "Fchmodat", "Chown", "Fchown", "Fchownat":
			return "save"
		}
	}
	if entry == "measureUpdateStage" {
		switch name {
		case "AcceptSet", "Transact", "WriteChannelReceipt":
			return "trust mutation"
		case "CheckRoom", "StageRecord", "WriteClaim":
			return "stage callback"
		case "RevalidateHostSession":
			return "nested session read"
		}
	}
	if entry == "readUpdateSelection" || entry == "DecodeSavedHandoff" {
		switch name {
		case "AcceptSet", "Transact", "WriteChannelReceipt":
			return "trust mutation"
		case "HoldInstallation", "HoldUpdate", "HoldUpdateForStart", "Acquire", "openLock":
			return "acquisition"
		case "StageGeneration", "stageGeneration", "extractGeneration", "InstallGeneration":
			return "generation staging"
		case "PublishUpdateRecord", "publishInstallationEntry":
			return "publication"
		case "SettleUpdateRecord":
			return "settle"
		case "directoryCreation", "Mkdir", "MkdirAll", "Mkdirat":
			return "directory creation"
		case "Chmod", "Chown", "Fchmod", "Fchown":
			return "metadata mutation"
		case "Command", "CommandContext", "StartProcess", "Exec":
			return "process launch"
		}
	}
	if entry == "WithUpdateHost" {
		switch name {
		case "writerSession", "updateSession", "UpdateSession", "sessionFences":
			return "session"
		case "readHostStartRecords":
			return "start decision"
		}
	}
	return ""
}

func updateObservationEffects(files map[string]*ast.File, entry string) []string {
	var found []string
	for name := range updateObservationReferences(files, entry) {
		if effect := updateObservationEffect(entry, name); effect != "" {
			found = append(found, effect)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func TestUpdateObservationReachability(t *testing.T) {
	files := entrySourceFiles(t)
	for _, entry := range []string{"observe", "WithUpdateHost", "lookIdleNames", "measureUpdateStage", "ObserveUpdateStatus"} {
		t.Run(entry, func(t *testing.T) {
			references := updateObservationReferences(files, entry)
			required := []string{"readUpdateTrust", "readObservedUpdateRecord", "decodeInstalledHandoff", "decodeObservedUpdateTrust",
				"admitInstalledRows", "HandoffAnchorAdmitted", "ReadChannelReceipt"}
			if entry == "WithUpdateHost" {
				required = append(required, "withUpdateHost", "openInstallationView", "InstallationFenceLocations", "RevalidateAt",
					"revalidateUpdateJournal", "loadHandoff", "PublicationAttempted", "openUpdateRecordTarget", "settleManagedUpdateRecord",
					"verifySource", "Sync", "syncDirectory")
				hostFile := files["update_host_linux.go"]
				if hostFile == nil {
					t.Fatal("WithUpdateHost source is missing")
				}
				host := entrySourceFunc(hostFile, entry)
				if host == nil || host.Type.Params.NumFields() != 6 {
					t.Fatal("WithUpdateHost callback declaration changed")
				}
				parameters := host.Type.Params.List
				if got := types.ExprString(parameters[len(parameters)-1].Type); got != "func(UpdateObservation, func(HandoffJournal) error, func(UpdatePublicationRecord) UpdatePublicationEvidence) error" {
					t.Fatalf("WithUpdateHost callback capabilities changed: %s", got)
				}
			}
			if entry == "ObserveUpdateStatus" {
				required = append(required, "observeUpdateStatus", "viewUpdateStatus", "readUpdateNames", "openInstallationView", "checkInstallationLocks")
			}
			if entry == "lookIdleNames" {
				required = []string{"use", "readIdleNames", "projectionCheck", "revalidateUpdateJournal", "loadHandoff", "check",
					"checkOuter", "RevalidateInstallation", "revalidateUpdateOperationPair", "RevalidatePair", "revalidate",
					"LoadGeneration", "installationEntryText", "installationEntryShape", "readInstallationEntry", "readIdleServiceBinding",
					"judgeServiceBinding", "readServiceBinding", "readServiceDescriptor"}
			}
			if entry == "measureUpdateStage" {
				required = append(required, "use", "issueSwitchObservation", "sameUpdateSelectionObservation",
					"readIdleNames", "stageCensus", "examineStageCensus", "checkStageInput", "checkStage",
					"checkStageInventory", "LoadGeneration", "stageDescriptor", "stageRevisions",
					"HandoffSignedHost", "stagedUpdateRow", "sameStagedUpdateGeneration", "checkOuter", "RevalidatePair",
					"MeasureUpdateHandoff", "MeasureUpdateTrust", "measureUpdateStageTree", "encodeStageMetadata")
			}
			for _, name := range required {
				if !references[name] {
					t.Fatalf("%s does not reach %s", entry, name)
				}
			}
			if got := updateObservationEffects(files, entry); len(got) != 0 {
				var names []string
				for name := range references {
					if updateObservationEffect(entry, name) != "" {
						names = append(names, name)
					}
				}
				slices.Sort(names)
				t.Fatalf("%s reaches forbidden effects %q through %q", entry, got, names)
			}
		})
	}

	// Mutate reachable bodies under both line endings, including function
	// values, method expressions, helpers and closures.
	const trustRead = "rootID, err := updateReadIdentity(view.dir)"
	const journalDecode = "if handoffVersionProbe(b) {"
	const idleLook = "func (s *updateSession) lookIdleNames(expected HandoffJournal) (exact bool, err error) {"
	const idleRead = "func (s *updateSession) readIdleNames(expected HandoffJournal) (names idleNames, err error) {"
	const statusView = "view, err := openInstallationView(root, lstat)"
	for _, row := range []struct{ entry, name, file, boundary, replacement, helper string }{
		{"ObserveUpdateStatus", "session", "update_status_linux.go", statusView, "_ = openWriterSessionView\n\t" + statusView, ""},
		{"ObserveUpdateStatus", "host settlement", "update_status_linux.go", statusView, "_ = settleManagedUpdateRecord\n\t" + statusView, ""},
		{"ObserveUpdateStatus", "save", "update_status_linux.go", statusView, "_ = saveHandoff\n\t" + statusView, ""},
		{"ObserveUpdateStatus", "publication primitive", "update_status_linux.go", statusView, "_ = (*managedRecordTarget).publishRecord\n\t" + statusView, ""},
		{"observe", "save", "update_read.go", trustRead, "_ = saveHandoff\n\t" + trustRead, ""},
		{"observe", "save", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = saveHandoff", ""},
		{"observe", "reconcile", "handoff.go", journalDecode, "observeReversal()\n\t" + journalDecode, "\nfunc observeReversal() { _ = reconcileHandoff }\n"},
		{"observe", "session", "update_read.go", trustRead, "func() { _ = openWriterSessionView }()\n\t" + trustRead, ""},
		{"observe", "publication primitive", "update_read.go", trustRead, "_ = (*managedRecordTarget).publishRecord\n\t" + trustRead, ""},
		{"observe", "publication", "update_read.go", trustRead, "_ = (*updateSession).publishUpdateRecord\n\t" + trustRead, ""},
		{"observe", "publication", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = (*updateSession).publishUpdateRecordWith", ""},
		{"observe", "trust settlement", "update_read.go", trustRead, "_ = (*updateSession).settleTrust\n\t" + trustRead, ""},
		{"WithUpdateHost", "trust settlement", "update_host_linux.go", "view, err := openInstallationView(", "_ = hostTrustSettlementReversal\n\tview, err := openInstallationView(", "\nfunc hostTrustSettlementReversal(s any) { _ = s.SettleTrust }\n"},
		{"observe", "activation intent", "update_read.go", trustRead, "_ = (*updateSession).publishActivationIntent\n\t" + trustRead, ""},
		{"observe", "activation switch", "update_read.go", trustRead, "_ = (*updateSession).switchActivation\n\t" + trustRead, ""},
		{"observe", "activation switch", "update_read.go", trustRead, "_ = (*updateSession).publishHandoff\n\t" + trustRead, ""},
		{"observe", "bound intent fault", "update_read.go", trustRead, "_ = (*updateSession).faultBound\n\t" + trustRead, ""},
		{"observe", "bound intent fault", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = (UpdateSession{}).FaultBound", ""},
		{"observe", "generation staging", "update_read.go", trustRead, "_ = (*updateSession).stageUpdate\n\t" + trustRead, ""},
		{"observe", "generation staging", "update_read.go", trustRead, "_ = (*updateSession).publishStage\n\t" + trustRead, ""},
		{"observe", "generation staging", "update_read.go", trustRead, "_ = (UpdateSession{}).PublishStage\n\t" + trustRead, ""},
		{"observe", "set intake", "update_read.go", trustRead, "_ = (*updateSession).readUpdateInput\n\t" + trustRead, ""},
		{"observe", "settle", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = (*updateSession).settleUpdateRecord", ""},
		{"observe", "publication session", "update_read.go", trustRead, "_ = (*updateSession).withUpdatePublication\n\t" + trustRead, ""},
		{"observe", "publication holds", "update_read.go", trustRead, "_ = (*updateSession).checkPublicationEffect\n\t" + trustRead, ""},
		{"observe", "budget computation", "update_read.go", trustRead, "_ = MeasureUpdateHandoff\n\t" + trustRead, ""},
		{"observe", "stage measurement", "update_read.go", trustRead, "_ = (UpdateSession{}).MeasureUpdateStage\n\t" + trustRead, ""},
		{"observe", "entry projection", "update_read.go", trustRead, "_ = (*updateSession).projectEntry\n\t" + trustRead, ""},
		{"observe", "binding projection", "update_read.go", trustRead, "_ = (*updateSession).projectBinding\n\t" + trustRead, ""},
		{"observe", "idle names restoration", "update_read.go", trustRead, "_ = (*updateSession).restoreIdleNames\n\t" + trustRead, ""},
		{"observe", "stage sweep", "update_read.go", trustRead, "_ = (*updateSession).sweepStage\n\t" + trustRead, ""},
		{"observe", "generation capacity", "update_read.go", trustRead, "_ = readGenerationCapacity\n\t" + trustRead, ""},
		{"observe", "host settlement", "update_read.go", trustRead, "_ = settleManagedUpdateRecord\n\t" + trustRead, ""},
		{"observe", "entry projection", "handoff.go", journalDecode, "_ = writeInstallationEntry\n\t" + journalDecode, ""},
		{"observe", "binding projection", "handoff.go", journalDecode, "_ = publishServiceBinding\n\t" + journalDecode, ""},
		{"WithUpdateHost", "save", "update_read.go", "actual, err := loadHandoff(root)", "_ = saveHandoff\n\tactual, err := loadHandoff(root)", ""},
		{"WithUpdateHost", "session", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal() { _ = openWriterSessionView }\n"},
		{"WithUpdateHost", "start decision", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal() { _ = readHostStartRecords }\n"},
		{"WithUpdateHost", "publication", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ publishUpdateRecord() }) { s.publishUpdateRecord() }\n"},
		{"WithUpdateHost", "activation commit", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ PublishActivationCommit() }) { _ = s.PublishActivationCommit }\n"},
		{"WithUpdateHost", "generation staging", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ StageUpdate() }) { _ = s.StageUpdate }\n"},
		{"WithUpdateHost", "generation staging", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s UpdateSession) { _ = s.PublishStage }\n"},
		{"WithUpdateHost", "generation staging", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ publishStage() }) { _ = s.publishStage }\n"},
		{"WithUpdateHost", "activation switch", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ publishHandoff() }) { _ = s.publishHandoff }\n"},
		{"WithUpdateHost", "bound intent fault", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal(nil)\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ FaultBound() }) { _ = s.FaultBound }\n"},
		{"WithUpdateHost", "bound intent fault", "update_read.go", "actual, err := loadHandoff(root)", "hostFaultReversal(nil)\n\tactual, err := loadHandoff(root)", "\nfunc hostFaultReversal(s interface{ faultBound() }) { _ = s.faultBound }\n"},
		{"WithUpdateHost", "set intake", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ ReadUpdateInput() }) { _ = s.ReadUpdateInput }\n"},
		{"WithUpdateHost", "selection read", "update_host_linux.go", "view, err := openInstallationView(", "hostSelectionReversal()\n\tview, err := openInstallationView(", "\nfunc hostSelectionReversal(s interface{ ReadUpdateSelection() }) { _ = s.ReadUpdateSelection }\n"},
		{"WithUpdateHost", "budget computation", "update_host_linux.go", "view, err := openInstallationView(", "_ = MeasureUpdateTrust\n\tview, err := openInstallationView(", ""},
		{"WithUpdateHost", "stage measurement", "update_host_linux.go", "view, err := openInstallationView(", "_ = hostStageMeasurementReversal\n\tview, err := openInstallationView(", "\nfunc hostStageMeasurementReversal(s interface{ measureUpdateStage() }) { _ = s.measureUpdateStage }\n"},
		{"WithUpdateHost", "stage measurement", "update_host_linux.go", "view, err := openInstallationView(", "_ = hostStageMeasurementMemberReversal\n\tview, err := openInstallationView(", "\nfunc hostStageMeasurementMemberReversal(s interface{ MeasureUpdateStage() }) { _ = s.MeasureUpdateStage }\n"},
		{"WithUpdateHost", "entry projection", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ ProjectEntry() }) { _ = s.ProjectEntry }\n"},
		{"WithUpdateHost", "binding projection", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ ProjectBinding() }) { _ = s.ProjectBinding }\n"},
		{"WithUpdateHost", "idle names restoration", "update_host_linux.go", "view, err := openInstallationView(", "_ = hostIdleNamesReversal\n\tview, err := openInstallationView(", "\nfunc hostIdleNamesReversal(s UpdateSession) { _ = s.RestoreIdleNames }\n"},
		{"WithUpdateHost", "entry projection", "update_read.go", "actual, err := loadHandoff(root)", "hostProjectionReversal()\n\tactual, err := loadHandoff(root)", "\nfunc hostProjectionReversal(s interface{ projectEntry() }) { _ = s.projectEntry }\n"},
		{"WithUpdateHost", "binding projection", "update_read.go", "actual, err := loadHandoff(root)", "hostProjectionReversal()\n\tactual, err := loadHandoff(root)", "\nfunc hostProjectionReversal(s interface{ projectBinding() }) { _ = s.projectBinding }\n"},
		{"WithUpdateHost", "stage sweep", "update_host_linux.go", "view, err := openInstallationView(", "hostSweepReversal()\n\tview, err := openInstallationView(", "\nfunc hostSweepReversal(s interface{ sweepStage() }) { _ = s.sweepStage }\n"},
		{"WithUpdateHost", "generation capacity", "update_host_linux.go", "view, err := openInstallationView(", "_ = readGenerationCapacity\n\tview, err := openInstallationView(", ""},
		{"WithUpdateHost", "save", "update_session_linux.go", "if syncFile(file) != nil {", "_, _ = file.Write(nil)\n\tif syncFile(file) != nil {", ""},
		{"lookIdleNames", "entry projection", "update_idle_names_linux.go", idleRead, idleRead + "\n\t_ = writeInstallationEntry", ""},
		{"lookIdleNames", "sync", "update_idle_names_linux.go", idleLook, idleLook + "\n\t_ = s.writer.dir.Sync", ""},
		{"lookIdleNames", "set time", "update_idle_names_linux.go", idleLook, idleLook + "\n\t_ = os.Chtimes", ""},
		{"lookIdleNames", "session", "update_idle_names_linux.go", idleLook, idleLook + "\n\t_ = WithUpdateSession", ""},
		{"lookIdleNames", "settle", "update_idle_names_linux.go", idleLook, idleLook + "\n\t_ = settleProjection", ""},
		{"lookIdleNames", "save", "payload.go", "privateDirectory(root, false)", "privateDirectory(root, true)", ""},
		{"lookIdleNames", "idle names restoration", "update_idle_names_linux.go", idleLook, idleLook + "\n\tidleRestoreReversal(s)", "\nfunc idleRestoreReversal(s *updateSession) { _ = s.restoreIdleNames }\n"},
		{"measureUpdateStage", "save", "update_idle_names_linux.go", idleRead, idleRead + "\n\t_ = os.MkdirAll", ""},
		{"measureUpdateStage", "sync", "update_idle_names_linux.go", idleRead, idleRead + "\n\t_ = s.writer.dir.Sync", ""},
		{"measureUpdateStage", "settle", "update_idle_names_linux.go", idleRead, idleRead + "\n\t_ = settleProjection", ""},
		{"measureUpdateStage", "nested session read", "update_idle_names_linux.go", idleRead, idleRead + "\n\t_ = s.RevalidateHostSession", ""},
		{"measureUpdateStage", "stage sweep", "update_sweep_linux.go", "hash := sha256.New()", "_ = (*updateSession).sweepUpdateStage\n\thash := sha256.New()", ""},
		{"measureUpdateStage", "save", "update_stage_linux.go", "func encodeStageMetadata(g Generation) ([]byte, error) {", "func encodeStageMetadata(g Generation) ([]byte, error) {\n\t_ = os.WriteFile", ""},
	} {
		t.Run("reversal/"+row.entry+"/"+row.name+"/"+row.file, func(t *testing.T) {
			raw, err := os.ReadFile(row.file)
			requireInstallationPublishFixture(t, err)
			source := strings.ReplaceAll(string(raw), "\r\n", "\n")
			if !strings.Contains(source, row.boundary) {
				t.Fatal("mutation boundary missing")
			}
			source = strings.Replace(source, row.boundary, row.replacement, 1) + row.helper
			for _, eol := range []string{"\n", "\r\n"} {
				mutant := maps.Clone(files)
				mutant[row.file] = entrySourceParse(t, row.file, strings.ReplaceAll(source, "\n", eol))
				if got := updateObservationEffects(mutant, row.entry); !slices.Equal(got, []string{row.name}) {
					t.Fatalf("%s effect reversal reached %q, want only %s", row.entry, got, row.name)
				}
			}
		})
	}
}

func TestUpdateWriterSessionOpeners(t *testing.T) {
	files := entrySourceFiles(t)
	const opener = "openWriterSessionView"
	want := []string{"update_session_linux.go WithUpdateSession", "writer_session_unix.go openWriterSessionLooking"}
	if got := bindingSourceUsers(files, opener); !slices.Equal(got, want) {
		t.Fatalf("%s users %q, want %q", opener, got, want)
	}
	files["extra.go"] = entrySourceParse(t, "extra.go", "package trust; var extra = "+opener)
	want = append([]string{"extra.go a declaration outside functions"}, want...)
	if got := bindingSourceUsers(files, opener); !slices.Equal(got, want) {
		t.Fatalf("session opener reversal yielded %q, want %q", got, want)
	}
}

const (
	writerCensusTrust   = "github.com/witwave-ai/witself/internal/localcell/trust"
	writerCensusHarness = "internal/tools/localcellharness/trust.go"
	writerCensusInstall = "internal/localcell/install/"
	writerCensusRepair  = writerCensusInstall + "repair_linux_amd64.go"
)

type sessionOpenerClass string

const (
	sessionBootstrap sessionOpenerClass = "bootstrap"
	sessionScan      sessionOpenerClass = "scan only"
	sessionOrdinary  sessionOpenerClass = "ordinary writer"
	sessionUpdate    sessionOpenerClass = "update"
)

// Count the capability reference at the caller, including every reference
// inside closures. A function value can otherwise open a session indirectly.
type writerCensusSite struct {
	name, file, owner, form string
}

var trustWriterCensus = []struct {
	name, file, opens string
	class             sessionOpenerClass
	requiresCheck     bool
	callers           [][2]string
}{
	{"CreateInstallation", "installation_create_unix.go", "createInstallation", sessionBootstrap, false, [][2]string{
		{writerCensusInstall + "install_linux_amd64.go", "install"}, {writerCensusHarness, "runInstallationCreate"},
	}},
	{"InstallGeneration", "install_linux_amd64.go", "withWriterSession", sessionBootstrap, false, [][2]string{
		{writerCensusInstall + "install_linux_amd64.go", "install"},
	}},
	{"ReadActivatedGeneration", "payload.go", "withWriterSession", sessionScan, false, [][2]string{
		{"internal/localcell/hostentry/start_linux.go", "Prepare"},
		{writerCensusInstall + "remove_linux.go", "removeStopInstall"},
		{writerCensusInstall + "service_linux_amd64.go", "serviceLaunch.prepareLaunch"},
	}},
	{"Republish", "entry_unix.go", "withWriterSession", sessionOrdinary, true, [][2]string{{writerCensusRepair, "republishRepairEntry"}}},
	{"WriteChannelReceipt", "channel.go", "withWriterSession", sessionOrdinary, false, [][2]string{{writerCensusHarness, "runChannelTrustCommand"}}},
	{"StageGeneration", "payload.go", "stageGeneration", sessionOrdinary, false, [][2]string{{writerCensusHarness, "runPayloadTrustCommand"}}},
	{"Activate", "activation.go", "withWriterSession", sessionOrdinary, false, [][2]string{{writerCensusHarness, "runPayloadTrustCommand"}}},
	{"InspectHandoff", "handoff.go", "withWriterSession", sessionOrdinary, false, [][2]string{{writerCensusHarness, "runPayloadTrustCommand"}}},
	{"DiscardPendingActivation", "handoff.go", "withWriterSession", sessionOrdinary, false, [][2]string{{writerCensusHarness, "runPayloadTrustCommand"}}},
	{"Retire", "handoff.go", "withWriterSession", sessionOrdinary, false, [][2]string{{writerCensusHarness, "runPayloadTrustCommand"}}},
	{"WithUpdateSession", "update_session_linux.go", "openWriterSessionView", sessionUpdate, false, [][2]string{
		{writerCensusInstall + "update_linux_amd64.go", "withHeldUpdate"},
	}},
}

// Pin the private edges too, so a new exported wrapper cannot reach an
// existing opener via a helper, alias, or callback.
var trustWriterCensusInternals = []writerCensusSite{
	{"withWriterSession", "payload.go", "stageGeneration", "call"},
	{"openWriterSession", "installation.go", "withWriterSession", "call"},
	{"openWriterSessionWith", "writer_session_unix.go", "openWriterSession", "call"},
	{"openWriterSessionLooking", "writer_session_unix.go", "openWriterSessionWith", "call"},
	{"openWriterSessionView", "writer_session_unix.go", "openWriterSessionLooking", "call"},
	{"acquireSessionFences", "writer_session_unix.go", "openWriterSession", "argument to openWriterSessionWith"},
	{"acquireSessionFences", "update_session_linux.go", "WithUpdateSession", "argument to openWriterSessionView"},
	{"acquireSessionFencesWith", "session_fences_unix.go", "acquireSessionFences", "call"},
	{"acquireSessionFencesWith", "installation_create_unix.go", "createInstallation", "call"},
	{"sessionFences", "session_fences_unix.go", "acquireSessionFencesWith", "constructor"},
	{"writerSession", "writer_session_unix.go", "openWriterSessionView", "constructor"},
}

func trustWriterImport(file *ast.File) string {
	for _, imported := range file.Imports {
		if name, _ := strconv.Unquote(imported.Path.Value); name == writerCensusTrust {
			if imported.Name == nil {
				return "trust"
			}
			return imported.Name.Name
		}
	}
	return ""
}

func writerCensusProductFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	root := filepath.Join("..", "..", "..")
	files := map[string]*ast.File{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "secrets" || path == filepath.Join(root, "internal", "localcell", "trust")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		imports, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly|parser.SkipObjectResolution)
		if err != nil || trustWriterImport(imports) == "" {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(name)] = entrySourceParse(t, path, nil)
		return nil
	})
	requireInstallationPublishFixture(t, err)
	return files
}

func writerCensusReferences(files map[string]*ast.File, names map[string]bool, inside bool) []writerCensusSite {
	var sites []writerCensusSite
	for path, file := range files {
		alias := trustWriterImport(file)
		if strings.HasSuffix(path, "_test.go") || (!inside && (alias == "" || alias == "_")) {
			continue
		}
		for _, declaration := range file.Decls {
			owner, node := "initializer", ast.Node(declaration)
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				owner, node = fn.Name.Name, fn.Body
				if fn.Recv != nil {
					receiver := fn.Recv.List[0].Type
					if pointer, ok := receiver.(*ast.StarExpr); ok {
						receiver = pointer.X
					}
					owner = entrySourceName(receiver) + "." + owner
				}
			}
			ast.PreorderStack(node, nil, func(node ast.Node, stack []ast.Node) bool {
				var name, form string
				switch node := node.(type) {
				case *ast.CompositeLit:
					if inside {
						name = entrySourceName(node.Type)
						if name == "writerSession" || name == "sessionFences" {
							form = "constructor"
						}
					}
				case *ast.Ident:
					if inside || alias == "." {
						name = node.Name
						if len(stack) > 0 {
							if selector, ok := stack[len(stack)-1].(*ast.SelectorExpr); ok && selector.Sel == node {
								return true
							}
						}
					}
				case *ast.SelectorExpr:
					if !inside && entrySourceName(node.X) == alias {
						name = node.Sel.Name
					}
				}
				if form != "constructor" && (!names[name] || name == "writerSession" || name == "sessionFences") {
					return true
				}
				if form == "" {
					form = writerCensusReferenceForm(node, stack, !inside && name == "Republish")
				}
				sites = append(sites, writerCensusSite{name, path, owner, form})
				return true
			})
		}
	}
	return sites
}

func writerCensusReferenceForm(node ast.Node, stack []ast.Node, needsCheck bool) string {
	prefix := ""
	for _, ancestor := range stack {
		if _, nested := ancestor.(*ast.FuncLit); nested {
			prefix = "nested "
			break
		}
	}
	for i := len(stack) - 1; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *ast.ParenExpr:
			node = parent
			continue
		case *ast.CallExpr:
			if parent.Fun != node {
				return prefix + "argument to " + entrySourceName(parent.Fun)
			}
			if needsCheck {
				if len(parent.Args) != 4 || entrySourceName(ast.Unparen(parent.Args[3])) == "nil" {
					return prefix + "unchecked call"
				}
				return prefix + "checked call"
			}
			return prefix + "call"
		}
		break
	}
	return prefix + "value"
}

func writerCensusDiff(got, want []writerCensusSite) []string {
	counts := map[writerCensusSite]int{}
	for _, site := range got {
		counts[site]++
	}
	for _, site := range want {
		counts[site]--
	}
	var diff []string
	for site, count := range counts {
		for i := 0; i < count; i++ {
			diff = append(diff, "+ "+site.name+" "+site.file+" "+site.owner+" "+site.form)
		}
		for i := 0; i > count; i-- {
			diff = append(diff, "- "+site.name+" "+site.file+" "+site.owner+" "+site.form)
		}
	}
	slices.Sort(diff)
	return diff
}

func TestTrustWriterCensus(t *testing.T) {
	packageFiles, productFiles := entrySourceFiles(t), writerCensusProductFiles(t)
	insideNames, outsideNames := map[string]bool{}, map[string]bool{}
	wantInside, wantOutside := slices.Clone(trustWriterCensusInternals), []writerCensusSite{}
	for _, row := range trustWriterCensus {
		insideNames[row.name], insideNames[row.opens], outsideNames[row.name] = true, true, true
		wantInside = append(wantInside, writerCensusSite{row.opens, row.file, row.name, "call"})
		if row.requiresCheck {
			for _, file := range []string{row.file, "entry_unsupported.go"} {
				fn := entrySourceFunc(packageFiles[file], row.name)
				if fn == nil || fn.Type.Params.NumFields() != 4 || types.ExprString(fn.Type.Params.List[len(fn.Type.Params.List)-1].Type) != "func(context.Context) error" {
					t.Fatalf("%s in %s must require the context check as its last parameter", row.name, file)
				}
			}
		}
		for _, caller := range row.callers {
			form := "call"
			if row.class == sessionOrdinary {
				if row.requiresCheck {
					form = "checked call"
				} else if !strings.HasPrefix(caller[0], "internal/tools/localcellharness/") {
					t.Fatalf("unchecked ordinary writer %s has product caller %s", row.name, caller[0])
				}
			}
			wantOutside = append(wantOutside, writerCensusSite{row.name, caller[0], caller[1], form})
		}
	}
	for _, site := range trustWriterCensusInternals {
		insideNames[site.name] = true
	}
	check := func(packageFiles, productFiles map[string]*ast.File) []string {
		inside := writerCensusDiff(writerCensusReferences(packageFiles, insideNames, true), wantInside)
		outside := writerCensusDiff(writerCensusReferences(productFiles, outsideNames, false), wantOutside)
		return append(inside, outside...)
	}
	if diff := check(packageFiles, productFiles); len(diff) != 0 {
		t.Fatalf("writer session census: %q", diff)
	}
	for _, row := range []struct {
		name, file, source, want string
		inside                   bool
	}{
		{"opener", "extra.go", `package trust
func Extra() { stageGeneration() }`, "+ stageGeneration extra.go Extra call", true},
		{"caller", "internal/localcell/extra.go", `package localcell
import . "` + writerCensusTrust + `"
func extra() { Activate() }`, "+ Activate internal/localcell/extra.go extra call", false},
		{"alias", "extra.go", `package trust
var opener = openWriterSessionView`, "+ openWriterSessionView extra.go initializer value", true},
		{"callback", "internal/localcell/extra.go", `package localcell
import other "` + writerCensusTrust + `"
func extra() { use(func() { use(other.WriteChannelReceipt) }) }`, "+ WriteChannelReceipt internal/localcell/extra.go extra nested argument to use", false},
		{"test_callback", "internal/localcell/extra_test.go", `package localcell
import "` + writerCensusTrust + `"
func extra() { use(trust.WriteChannelReceipt) }`, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			inside, outside := maps.Clone(packageFiles), maps.Clone(productFiles)
			to := outside
			if row.inside {
				to = inside
			}
			to[row.file] = entrySourceParse(t, row.file, row.source)
			var want []string
			if row.want != "" {
				want = []string{row.want}
			}
			if diff := check(inside, outside); !slices.Equal(diff, want) {
				t.Fatalf("census reversal produced %q, want %q", diff, want)
			}
		})
	}
}

func updateSessionCallbackCapabilities(file *ast.File) (fields, wiring []string) {
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.TypeSpec:
			if shape, ok := node.Type.(*ast.StructType); ok && node.Name.Name == "UpdateSession" {
				for _, field := range shape.Fields.List {
					if len(field.Names) != 1 {
						fields = append(fields, "unexpected field")
						continue
					}
					name := field.Names[0].Name
					if _, callable := field.Type.(*ast.FuncType); !callable || name == "PublishActivationIntent" || name == "PublishActivationCommit" || name == "StageUpdate" {
						name += " " + types.ExprString(field.Type)
					} else if name == "ProjectEntry" || name == "ProjectBinding" || name == "ObserveStages" || name == "Sweep" || name == "GenerationCapacity" || name == "ObserveNames" || name == "SettleHandoff" || name == "SettleTrust" || name == "ReadUpdateInput" || name == "LookIdleNames" || name == "RestoreIdleNames" || name == "ReadUpdateSelection" || name == "MeasureUpdateStage" || name == "PublishStage" || name == "FaultBound" {
						name += " " + handoffGuardSyntax(field.Type)
					}
					fields = append(fields, name)
				}
			}
		case *ast.CompositeLit:
			if entrySourceName(node.Type) != "UpdateSession" {
				return true
			}
			for _, field := range node.Elts {
				if field, ok := field.(*ast.KeyValueExpr); ok {
					wiring = append(wiring, entrySourceName(field.Key)+"="+entrySourceName(field.Value))
				} else {
					wiring = append(wiring, "unexpected initializer")
				}
			}
		}
		return true
	})
	return fields, wiring
}

func TestUpdateNamesReadOnlyReachability(t *testing.T) {
	const entry = "readUpdateNames"
	files := entrySourceFiles(t)
	references := updateObservationReferences(files, entry)
	for _, name := range []string{"checkUpdateHandoff", "readObservedUpdateRecord", "decodeInstalledHandoff",
		"projectionPair", "readInstallationEntry", "projectionEntryState", "projectionBindingState", "readServiceBinding", "readServiceDescriptor"} {
		if !references[name] {
			t.Errorf("%s does not reach %s", entry, name)
		}
	}
	if got := updateObservationEffects(files, entry); len(got) != 0 {
		t.Fatalf("%s reaches forbidden effects %q", entry, got)
	}
	const file = "update_names_linux.go"
	raw, err := os.ReadFile(file)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	const read = "if err := expected.checkUpdateHandoff(view.root); err != nil {"
	for _, row := range []struct{ name, effect, want string }{
		{"write", "_ = saveHandoff", "save"},
		{"sync", "_ = syncDirectory", "host settlement"},
		{"time", "_ = os.Chtimes", "set time"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutant := strings.Replace(source, read, row.effect+"\n\t"+read, 1)
			if mutant == source {
				t.Fatal("names read boundary is missing")
			}
			for _, ending := range []string{"\n", "\r\n"} {
				mutated := maps.Clone(files)
				mutated[file] = entrySourceParse(t, file, strings.ReplaceAll(mutant, "\n", ending))
				if got := updateObservationEffects(mutated, entry); !slices.Equal(got, []string{row.want}) {
					t.Fatalf("names mutation effects = %q, want %q", got, row.want)
				}
			}
		})
	}
}

func TestUpdateInputReadOnlyReachability(t *testing.T) {
	const entry = "readUpdateInput"
	files := entrySourceFiles(t)
	references := updateObservationReferences(files, entry)
	for _, name := range []string{"checkPublicationEffect", "check", "openUpdateInput", "readSetDirectory", "verifySetDirectory", "verifyBundleAuthorities", "AcceptSet", "verifyArchiveBytes"} {
		if !references[name] {
			t.Errorf("%s does not reach %s", entry, name)
		}
	}
	if got := updateObservationEffects(files, entry); len(got) != 0 {
		t.Fatalf("%s reaches forbidden effects %q", entry, got)
	}
	const file = "set_directory.go"
	raw, err := os.ReadFile(file)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	const boundary = "opts.State = state"
	for _, row := range []struct{ name, effect, want string }{
		{"durable_trust_read", "_ = ReadInstallationTrust", "other verification state"},
		{"empty_bootstrap", "_ = NewMemoryState", "other verification state"},
		{"writer_session", "_ = openWriterSessionView", "session"},
		{"write", "_ = saveHandoff", "save"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutant := strings.Replace(source, boundary, row.effect+"\n\t"+boundary, 1)
			if mutant == source {
				t.Fatal("set verification boundary is missing")
			}
			for _, ending := range []string{"\n", "\r\n"} {
				mutated := maps.Clone(files)
				mutated[file] = entrySourceParse(t, file, strings.ReplaceAll(mutant, "\n", ending))
				if got := updateObservationEffects(mutated, entry); !slices.Equal(got, []string{row.want}) {
					t.Fatalf("set intake mutation effects = %q, want %q", got, row.want)
				}
			}
		})
	}
}

func TestUpdateSelectionReadOnlyReachability(t *testing.T) {
	const file = "update_selection_linux.go"
	const entry = "readUpdateSelection"
	files := entrySourceFiles(t)
	references := updateObservationReferences(files, entry)
	for _, name := range []string{"use", "checkPublicationEffect", "issueSwitchObservation", "collectUpdateSelection", "readUpdateTrust",
		"admitInstalledRows", "settledHostActivation", "LoadGeneration", "validateGeneration", "AcceptForOfflineStart", "RecheckGeneration",
		"HandoffAnchorAdmitted", "HandoffSignedHost", "HandoffReceiptMatches", "HandoffReceiptIdentity", "HandoffCanonical",
		"EntryIdentity", "installationEntryText", "prospectiveHandoffAnchor", "installedCommitment"} {
		if !references[name] {
			t.Errorf("%s does not reach %s", entry, name)
		}
	}
	if got := updateObservationEffects(files, entry); len(got) != 0 {
		var names []string
		for name := range references {
			if updateObservationEffect(entry, name) != "" {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		t.Fatalf("%s reaches forbidden effects %q through %q", entry, got, names)
	}
	raw, err := os.ReadFile(file)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	const boundary = "s.use(func() error {"
	for _, row := range []struct{ name, expression, declaration, want string }{
		{"writer_alias", "selectionAlias", "var selectionAlias = saveHandoff", "save"},
		{"acquisition_alias", "selectionAlias", "var selectionAlias = AcquireExisting", "session"},
		{"publish", "(*updateSession).publishUpdateRecord", "", "publication"},
		{"settle", "(*updateSession).settleHandoff", "", "host settlement"},
		{"stage", "(*updateSession).stageUpdate", "", "generation staging"},
		{"directory_creation", "privateDirectory(\"\", true)", "", "directory creation"},
		{"directory_alias", "privateDirectory", "", "directory creation"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutant := strings.Replace(source, boundary, boundary+"\n\t\t_ = "+row.expression, 1)
			if mutant == source {
				t.Fatal("selection read boundary is missing")
			}
			for _, ending := range []string{"\n", "\r\n"} {
				mutated := maps.Clone(files)
				mutated[file] = entrySourceParse(t, file, strings.ReplaceAll(mutant, "\n", ending))
				if row.declaration != "" {
					const extraFile = "selection_unavailable.go"
					mutated[extraFile] = entrySourceParse(t, extraFile, strings.ReplaceAll("//go:build plan9\n\npackage trust\n"+row.declaration+"\n", "\n", ending))
				}
				if got := updateObservationEffects(mutated, entry); !slices.Equal(got, []string{row.want}) {
					t.Fatalf("selection mutation effects = %q, want %q", got, row.want)
				}
			}
		})
	}
}

func TestUpdateStageMeasurementWorkBoundary(t *testing.T) {
	const stage, sweep = "update_stage_linux.go", "update_sweep_linux.go"
	for _, row := range []struct {
		file, owner, callee string
		calls               int
	}{
		{stage, "measureUpdateStage", "s.measureStageCensus", 1},
		{stage, "measureStageCensus", "s.stageCensus", 1},
		{stage, "measureStageCensus", "examineStageCensus", 1},
		{stage, "measureStageCensus", "measureUpdateStageTree", 1},
		{sweep, "stageCensus", "s.inspectStage", 1},
		{sweep, "inspectStage", "observeStageObject", 1},
		{sweep, "observeStageObject", "stageTree", 2},
		{sweep, "observeStageObject", "checkStageInventory", 1},
	} {
		t.Run(row.callee, func(t *testing.T) {
			raw, err := os.ReadFile(row.file)
			requireInstallationPublishFixture(t, err)
			source := strings.ReplaceAll(string(raw), "\r\n", "\n")
			arguments := func(text string) []string {
				fn := entrySourceFunc(entrySourceParse(t, row.file, text), row.owner)
				if fn == nil {
					t.Fatalf("missing measuring owner %s", row.owner)
				}
				var contexts []string
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok && entrySourceName(call.Fun) == row.callee && len(call.Args) != 0 {
						contexts = append(contexts, types.ExprString(call.Args[0]))
					}
					return true
				})
				return contexts
			}
			want := slices.Repeat([]string{"work"}, row.calls)
			for _, ending := range []string{"\n", "\r\n"} {
				if got := arguments(strings.ReplaceAll(source, "\n", ending)); !slices.Equal(got, want) {
					t.Fatalf("%s first arguments = %q, want %q", row.callee, got, want)
				}
				for _, replacement := range []string{"s.ctx", "context.WithoutCancel(work)"} {
					mutant := strings.Replace(source, row.callee+"(work,", row.callee+"("+replacement+",", 1)
					reversed := append([]string{replacement}, want[1:]...)
					if got := arguments(strings.ReplaceAll(mutant, "\n", ending)); !slices.Equal(got, reversed) {
						t.Fatalf("%s reversal first arguments = %q, want %q", row.callee, got, reversed)
					}
				}
			}
		})
	}
}

func TestSavedUpdateHandoffReadOnlyReachability(t *testing.T) {
	const entry = "DecodeSavedHandoff"
	files := entrySourceFiles(t)
	references := updateObservationReferences(files, entry)
	for _, name := range []string{"decodeHandoffJournal", "decodeHandoffV2", "HandoffCanonical", "encodeHandoffV2"} {
		if !references[name] {
			t.Errorf("%s does not reach %s", entry, name)
		}
	}
	if got := updateObservationEffects(files, entry); len(got) != 0 {
		t.Fatalf("%s reaches forbidden effects %q", entry, got)
	}
	const file = "handoff_bridge.go"
	raw, err := os.ReadFile(file)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	const boundary = "journal, err := decodeHandoffJournal([]byte(saved))"
	mutant := strings.Replace(source, boundary, "_ = saveHandoff\n\t"+boundary, 1)
	for _, ending := range []string{"\n", "\r\n"} {
		mutated := maps.Clone(files)
		mutated[file] = entrySourceParse(t, file, strings.ReplaceAll(mutant, "\n", ending))
		if got := updateObservationEffects(mutated, entry); !slices.Equal(got, []string{"save"}) {
			t.Fatalf("saved handoff mutation effects = %q, want [save]", got)
		}
	}
}

func updateSelectionInputFields(file *ast.File) []string {
	var fields []string
	ast.Inspect(file, func(node ast.Node) bool {
		decl, ok := node.(*ast.TypeSpec)
		if !ok || decl.Name.Name != "UpdateSelectionInput" {
			return true
		}
		shape, ok := decl.Type.(*ast.StructType)
		if !ok || decl.Assign.IsValid() {
			return false
		}
		for _, field := range shape.Fields.List {
			if len(field.Names) != 1 {
				fields = append(fields, "unexpected field")
				continue
			}
			fields = append(fields, field.Names[0].Name+" "+types.ExprString(field.Type))
		}
		return false
	})
	return fields
}

func TestUpdateSelectionInputCarriesValues(t *testing.T) {
	const file = "update_selection_linux.go"
	raw, err := os.ReadFile(file)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	want := []string{"Generation Generation", "PostgreSQLVersion string", "CoreSchemaTarget uint64", "Host HandoffHostMember",
		"ExpectedEntryText string", "Journal HandoffJournal", "Canonical string", "Rows map[string]update.HandoffRow", "TargetAnchor *HandoffAnchor"}
	if got := updateSelectionInputFields(entrySourceParse(t, file, source)); !slices.Equal(got, want) {
		t.Fatalf("selection result fields = %q, want %q", got, want)
	}
	const result = "type UpdateSelectionInput struct {"
	for _, row := range []struct{ name, field string }{
		{"writer", "Writer *writerSession"},
		{"callback", "Resume func() error"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutant := strings.Replace(source, result, result+"\n\t"+row.field, 1)
			for _, ending := range []string{"\n", "\r\n"} {
				got := updateSelectionInputFields(entrySourceParse(t, file, strings.ReplaceAll(mutant, "\n", ending)))
				if !slices.Equal(got, append([]string{row.field}, want...)) {
					t.Fatalf("selection result reversal saw %q without the added field %q", got, row.field)
				}
			}
		})
	}
}

func TestUpdateSessionCallbackCapabilities(t *testing.T) {
	const name = "update_session_linux.go"
	raw, err := os.ReadFile(name)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	const switchSignature = "func(UpdateObservation, HandoffPredecessor, string, string, update.SwitchProof) UpdateSwitchResult"
	const singleCheckSignature = "func(UpdateObservation, HandoffPredecessor, string, string, func() error) UpdateSwitchResult"
	const projectionSignature = " func(expected HandoffJournal, source, target string, side update.ProjectionSide, member ...update.HostMember) error"
	const intakeSignature = "func(directory string, roots []PublicKey, clock Clock, expectedTag, targetOS, arch string) (SetBundle, error)"
	const idleLookSignature = "func(expected HandoffJournal) (exact bool, err error)"
	const idleRestoreSignature = "func(expected HandoffJournal) error"
	const selectionSignature = "func(UpdateObservation) (UpdateSelectionInput, error)"
	const measurementSignature = "func(work context.Context, expected UpdateObservation, r UpdateStageMeasurementRequest) (UpdateStageMeasurement, error)"
	const trustSettlementSignature = "func(UpdateObservation) error"
	const handoffField = "SettleHandoff    func(UpdateObservation) UpdateHandoffSettlement"
	const trustField = "SettleTrust      " + trustSettlementSignature
	const stageSignature = "func(expected UpdateObservation, anchor HandoffAnchor, read func() (map[string]update.StageMember, error)) (UpdateSwitchResult, error)"
	const faultParameters = "(expected UpdateObservation, source HandoffPredecessor, target string, operation update.DiscardOperation, binding update.Binding, consent update.DiscardConsent)"
	const faultSignature = "func" + faultParameters + " (UpdateSwitchResult, error)"
	wantFields := []string{"HostSession UpdateHostSession", "Observe",
		"ObserveNames func(expected UpdateObservation, source, target string, member update.HostMember) (update.NextVersion, update.NextVersion, error)",
		"LookIdleNames " + idleLookSignature, "RestoreIdleNames " + idleRestoreSignature,
		"SettleHandoff func(UpdateObservation) UpdateHandoffSettlement", "SettleTrust " + trustSettlementSignature, "Revalidate", "ProjectEntry" + projectionSignature, "ProjectBinding" + projectionSignature,
		"ObserveStages func(operations []string, members map[string]update.StageMember) (map[string]update.StageObservation, error)",
		"Sweep func(object string, read func() (update.StageMember, error), abort bool) (update.StageForm, update.StageStep, update.StageObservation, error)",
		"GenerationCapacity func(next Generation, budget uint64) (PayloadCapacity, error)",
		"ReadUpdateInput " + intakeSignature,
		"ReadUpdateSelection " + selectionSignature,
		"MeasureUpdateStage " + measurementSignature,
		"StageUpdate func(UpdateStageRequest) (Generation, error)",
		"PublishStage " + stageSignature,
		"PublishActivationIntent " + switchSignature, "PublishActivationCommit " + switchSignature, "FaultBound " + faultSignature}
	wantWiring := []string{"HostSession=s", "Observe=s.observe", "ObserveNames=s.observeNames", "Revalidate=s.revalidate",
		"LookIdleNames=s.lookIdleNames", "RestoreIdleNames=s.restoreIdleNames", "SettleHandoff=s.settleHandoff", "SettleTrust=s.settleTrust",
		"ProjectEntry=s.projectEntry", "ProjectBinding=s.projectBinding",
		"PublishActivationIntent=s.publishActivationIntent", "PublishActivationCommit=s.publishActivationCommit", "FaultBound=s.faultBound",
		"ObserveStages=s.observeStages", "Sweep=s.sweepStage", "GenerationCapacity=s.generationCapacity", "ReadUpdateInput=s.readUpdateInput",
		"ReadUpdateSelection=s.readUpdateSelection", "MeasureUpdateStage=s.measureUpdateStage", "StageUpdate=s.stageUpdate", "PublishStage=s.publishStage"}
	fields, wiring := updateSessionCallbackCapabilities(entrySourceParse(t, name, source))
	if !slices.Equal(fields, wantFields) || !slices.Equal(wiring, wantWiring) {
		t.Fatalf("callback capabilities fields=%q wiring=%q", fields, wiring)
	}
	const faultFile = "update_fault_linux.go"
	fault := entrySourceFunc(entrySourceParse(t, faultFile, nil), "faultBound")
	if fault == nil || handoffGuardSyntax(fault.Type) != faultSignature || fault.Recv.NumFields() != 1 ||
		types.ExprString(fault.Recv.List[0].Type) != "*updateSession" {
		t.Fatal("bound fault method declaration changed")
	}
	for _, row := range []struct {
		name, before, after string
	}{
		{"second_capability", "type UpdateSession struct {", "type UpdateSession struct {\n\tSave func() error"},
		{"untyped_host_session", "UpdateHostSession\n", "any\n"},
		{"unreviewed_observer", "s.observe,", "s.uncheckedObservation,"},
		{"unreviewed_names_observer", "s.observeNames", "s.uncheckedNames"},
		{"idle_look_wiring", "s.lookIdleNames", "func(expected HandoffJournal) (bool, error) { return s.lookIdleNames(expected) }"},
		{"idle_restore_wiring", "s.restoreIdleNames", "s.revalidate"},
		{"idle_look_without_result_names", idleLookSignature, "func(expected HandoffJournal) (bool, error)"},
		{"idle_restore_without_parameter_name", idleRestoreSignature, "func(HandoffJournal) error"},
		{"unreviewed_handoff_settlement", "s.settleHandoff", "s.uncheckedSettlement"},
		{"changed_trust_settlement_signature", trustSettlementSignature, "func(UpdateObservation) UpdateHandoffSettlement"},
		{"named_trust_settlement_parameter", trustSettlementSignature, "func(observed UpdateObservation) error"},
		{"reordered_trust_settlement_field", handoffField + "\n\t" + trustField, trustField + "\n\t" + handoffField},
		{"trust_settlement_other_receiver", "s.settleTrust", "other.settleTrust"},
		{"substituted_trust_settlement_wiring", "s.settleTrust", "s.revalidate"},
		{"reordered_trust_settlement_wiring", "SettleHandoff: s.settleHandoff, SettleTrust: s.settleTrust", "SettleTrust: s.settleTrust, SettleHandoff: s.settleHandoff"},
		{"entry_wired_to_binding", "s.projectEntry", "s.projectBinding"},
		{"binding_wired_to_entry", "s.projectBinding", "s.projectEntry"},
		{"entry_without_member", "ProjectEntry      " + projectionSignature, "ProjectEntry func(HandoffJournal, string, string, update.ProjectionSide) error"},
		{"binding_without_member", "ProjectBinding    " + projectionSignature, "ProjectBinding func(HandoffJournal, string, string, update.ProjectionSide) error"},
		{"intent_wired_to_commit", "s.publishActivationIntent", "s.publishActivationCommit"},
		{"commit_wired_to_intent", "s.publishActivationCommit", "s.publishActivationIntent"},
		{"intent_single_check", "PublishActivationIntent " + switchSignature, "PublishActivationIntent " + singleCheckSignature},
		{"commit_single_check", "PublishActivationCommit " + switchSignature, "PublishActivationCommit " + singleCheckSignature},
		{"intent_two_loose_checks", "PublishActivationIntent " + switchSignature,
			"PublishActivationIntent func(UpdateObservation, HandoffPredecessor, string, string, func() error, func() error) UpdateSwitchResult"},
		{"caller_supplies_receipt", "PublishActivationCommit " + switchSignature,
			"PublishActivationCommit func(UpdateObservation, HandoffPredecessor, string, string, ActivationReceipt, update.SwitchProof) UpdateSwitchResult"},
		{"unreviewed_stage_observer", "s.observeStages", "s.uncheckedStageObservation"},
		{"unreviewed_sweep", "s.sweepStage", "s.uncheckedSweep"},
		{"unreviewed_generation_capacity", "s.generationCapacity", "s.uncheckedGenerationCapacity"},
		{"unreviewed_set_intake", "s.readUpdateInput", "s.uncheckedSetIntake"},
		{"set_intake_without_tag", intakeSignature, "func(directory string, roots []PublicKey, clock Clock, targetOS, arch string) (SetBundle, error)"},
		{"selection_without_observation", selectionSignature, "func() (UpdateSelectionInput, error)"},
		{"unreviewed_selection", "s.readUpdateSelection", "s.uncheckedSelection"},
		{"unreviewed_generation_staging", "s.stageUpdate", "s.uncheckedStageUpdate"},
		{"saved_stage_measurement", "s.measureUpdateStage", "savedMeasurement"},
		{"stage_measurement_without_work", measurementSignature, "func(expected UpdateObservation, r UpdateStageMeasurementRequest) (UpdateStageMeasurement, error)"},
		{"stage_measurement_other_receiver", "s.measureUpdateStage", "other.measureUpdateStage"},
		{"stage_publication_wired_to_build", "s.publishStage", "s.stageUpdate"},
		{"missing_stage_publication", "PublishStage: s.publishStage,", ""},
		{"stage_publication_without_read", stageSignature, "func(expected UpdateObservation, anchor HandoffAnchor) (UpdateSwitchResult, error)"},
		{"stage_publication_with_snapshot", stageSignature, "func(expected UpdateObservation, anchor HandoffAnchor, read map[string]update.StageMember) (UpdateSwitchResult, error)"},
		{"stage_publication_unnamed_parameters", stageSignature, "func(UpdateObservation, HandoffAnchor, func() (map[string]update.StageMember, error)) (UpdateSwitchResult, error)"},
		{"bound_fault_without_operation", faultSignature, strings.Replace(faultSignature, "operation update.DiscardOperation, ", "", 1)},
		{"bound_fault_with_boolean_consent", faultSignature, strings.Replace(faultSignature, "consent update.DiscardConsent", "consent bool", 1)},
		{"bound_fault_unnamed_parameters", faultSignature,
			"func(UpdateObservation, HandoffPredecessor, string, update.DiscardOperation, update.Binding, update.DiscardConsent) (UpdateSwitchResult, error)"},
		{"bound_fault_wired_to_commit", "s.faultBound", "s.publishActivationCommit"},
		{"unchecked_sweep_records", "read func() (update.StageMember, error)", "member update.StageMember"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutant := strings.Replace(source, row.before, row.after, 1)
			if mutant == source {
				t.Fatal("callback capability mutation did not change its site")
			}
			for _, eol := range []string{"\n", "\r\n"} {
				fields, wiring := updateSessionCallbackCapabilities(entrySourceParse(t, name, strings.ReplaceAll(mutant, "\n", eol)))
				if slices.Equal(fields, wantFields) && slices.Equal(wiring, wantWiring) {
					t.Fatal("callback capabilities accepted an unreviewed exposure")
				}
			}
		})
	}
}

func TestStageMetadataCloseResult(t *testing.T) {
	const name = "update_stage_linux.go"
	const opened = `file := os.NewFile(uintptr(fd), "generation.json")`
	const checked = `defer func() {
		if file.Close() != nil && result == nil {
			result = ReasonStateIO
		}
	}()`
	const synced = `return s.stageMutation("sync metadata", file.Sync)`
	const discarded = `defer func() { _ = file.Close() }()`
	fixture := entrySourceParse(t, name, "package trust\nfunc closeMetadata() { "+checked+" }")
	checkedSyntax := handoffGuardSyntax(fixture.Decls[0].(*ast.FuncDecl).Body.List[0])
	raw, err := os.ReadFile(name)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.Count(source, checked) != 1 {
		t.Fatal("metadata close result reversal needs the checked close")
	}
	for _, row := range []struct {
		name, source string
		accepted     bool
	}{
		{"checked", source, true},
		{"discarded", strings.Replace(source, checked, discarded, 1), false},
		{"masks_earlier_failure", strings.Replace(source, checked, strings.Replace(checked, " && result == nil", "", 1), 1), false},
		{"second_close", strings.Replace(source, checked, checked+"\n\t_ = file.Close()", 1), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				file := entrySourceParse(t, name, strings.ReplaceAll(row.source, "\n", ending))
				var accepted bool
				for _, decl := range file.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Name.Name != "writeStageMetadata" {
						continue
					}
					body := fn.Body.List
					results := fn.Type.Results.List
					if len(results) != 1 || len(results[0].Names) != 1 || results[0].Names[0].Name != "result" || handoffGuardSyntax(results[0].Type) != "error" {
						break
					}
					closes := 0
					ast.Inspect(fn.Body, func(node ast.Node) bool {
						if selector, ok := node.(*ast.SelectorExpr); ok && entrySourceName(selector) == "file.Close" {
							closes++
						}
						return true
					})
					for i := 0; i+1 < len(body); i++ {
						if closes == 1 && handoffGuardSyntax(body[i]) == opened && handoffGuardSyntax(body[i+1]) == checkedSyntax && handoffGuardSyntax(body[len(body)-1]) == synced {
							accepted = true
							break
						}
					}
				}
				if accepted != row.accepted {
					t.Fatalf("metadata close result accepted = %t, want %t with %q", accepted, row.accepted, ending)
				}
			}
		})
	}
}

func TestStagePublicationRequiresStagedCapacity(t *testing.T) {
	const name = "update_stage_linux.go"
	const condition = "!capacity.Staged || !capacity.Fits"
	raw, err := os.ReadFile(name)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.Count(source, condition) != 1 {
		t.Fatal("capacity reversal needs one staging capacity check")
	}
	for _, row := range []struct {
		name, condition string
		accepted        bool
	}{
		{"staged_and_fits", condition, true},
		{"fits_only", "!capacity.Fits", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, ending := range []string{"\n", "\r\n"} {
				candidate := strings.Replace(source, condition, row.condition, 1)
				file := entrySourceParse(t, name, strings.ReplaceAll(candidate, "\n", ending))
				var checks int
				for _, decl := range file.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Name.Name != "publishStage" {
						continue
					}
					ast.Inspect(fn.Body, func(node ast.Node) bool {
						check, ok := node.(*ast.IfStmt)
						if ok && handoffGuardSyntax(check.Cond) == condition && len(check.Body.List) == 1 &&
							handoffGuardSyntax(check.Body.List[0]) == `return "", "", ReasonPayloadBudget` {
							checks++
						}
						return true
					})
				}
				if (checks == 1) != row.accepted {
					t.Fatalf("staging capacity check present = %t, want %t with %q", checks == 1, row.accepted, ending)
				}
			}
		})
	}
}

func TestUpdateHoldRolesAreDistinct(t *testing.T) {
	dir := t.TempDir()
	packageDir, err := os.Getwd()
	requireInstallationPublishFixture(t, err)
	negative := filepath.Join(dir, "wrong_update_hold.go")
	requireInstallationPublishFixture(t, os.WriteFile(negative, []byte(`package trust

import "context"

func wrongUpdateHold(ctx context.Context, pair UpdateOperationPair, host UpdateHostSession,
	installation *InstallationHold, bare func(context.Context, string) error) {
	var _ UpdateHostSession = pair
	var _ UpdateHostSession = installation
	_ = WithUpdateSession(ctx, installation, host, "", nil)
	_ = WithUpdateSession(ctx, installation, installation, "", nil)
	_ = WithUpdateHost(ctx, nil, bare, "", "", nil)
}
`), 0o600))
	overlay, err := json.Marshal(struct{ Replace map[string]string }{
		Replace: map[string]string{filepath.Join(packageDir, "wrong_update_hold_test.go"): negative},
	})
	requireInstallationPublishFixture(t, err)
	overlayFile := filepath.Join(dir, "overlay.json")
	requireInstallationPublishFixture(t, os.WriteFile(overlayFile, overlay, 0o600))
	command := exec.CommandContext(t.Context(), "go", "test", "-overlay", overlayFile, "-run", "^$", ".")
	command.Env = append(command.Environ(), "WITSELF_HOME="+t.TempDir(), "DSH_HOME="+t.TempDir())
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatal("compiler accepted the substituted update holds")
	}
	for _, row := range []struct{ name, value, target string }{
		{"pair-as-host-session", "pair", "UpdateHostSession"},
		{"installation-as-host-session", "installation", "UpdateHostSession"},
		{"host-session-as-pair", "host", "UpdateOperationPair"},
		{"installation-as-pair", "installation", "UpdateOperationPair"},
		{"bare-function-as-pair", "bare", "UpdateOperationPair"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for line := range strings.Lines(string(output)) {
				if strings.Contains(line, "cannot use "+row.value+" (") && strings.Contains(line, " as "+row.target+" value") {
					return
				}
			}
			t.Fatalf("compiler did not reject %s as %s: %v", row.value, row.target, err)
		})
	}
}
