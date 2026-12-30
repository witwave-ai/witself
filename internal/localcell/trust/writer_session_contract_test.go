//go:build linux

package trust

import (
	"encoding/json"
	"go/ast"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Follow package functions, package-level aliases, and methods of the scopes
// and readers used by each admission. Inspect references as well as calls so
// a closure or a function value cannot hide an effect. Follow methods through
// selectors so the create parameter of a reader does not lead to a creator.
func updateObservationReferences(files map[string]*ast.File, entry string) map[string]bool {
	methodOwners := []string{"installationView", "unixPrivateRecordOps", "updateObservedRecordOps"}
	if entry == "observe" {
		methodOwners = append(methodOwners, "updateSession", "writerSession", "InstallationHold", "sessionFences")
	} else {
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
	var inspect func(ast.Node) bool
	walk := func(key string) {
		if visited[key] {
			return
		}
		visited[key] = true
		name := strings.TrimPrefix(key, ".")
		references[name] = true
		if updateObservationEffect(entry, name) != "" {
			return
		}
		for _, body := range bodies[key] {
			ast.Inspect(body, inspect)
		}
	}
	inspect = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			walk("." + node.Sel.Name)
			ast.Inspect(node.X, inspect)
			return false
		case *ast.Ident:
			walk(node.Name)
		}
		return true
	}
	if entry == "observe" {
		walk(".observe")
	} else {
		walk(entry)
	}
	return references
}

func updateObservationEffect(entry, name string) string {
	switch name {
	case "saveHandoff", "writeRecord", "writeRecordBytes", "writeJSONRecord", "writeJSONBytesRecord", "writeProducedRecord", "writePrivateRecord", "persistGenerationTrust",
		"WriteFile", "Write", "WriteAt", "WriteString", "Truncate", "Create", "CreateTemp", "Rename", "Unlink", "Unlinkat", "Remove", "RemoveAll", "Link", "Symlink",
		"O_WRONLY", "O_RDWR", "O_CREAT", "O_CREATE", "O_TRUNC", "O_APPEND",
		"MarkPublicationAttempted":
		return "save"
	case "publishRecord":
		return "publication primitive"
	case "publishUpdateRecord", "publishUpdateRecordWith":
		return "publication"
	case "PublishActivationIntent", "publishActivationIntent":
		return "activation intent"
	case "PublishActivationCommit", "publishActivationCommit":
		return "activation commit"
	case "switchActivation":
		return "activation switch"
	case "settleUpdateRecord":
		return "settle"
	case "withUpdatePublication":
		return "publication session"
	case "checkPublicationEffect":
		return "publication holds"
	case "MeasureUpdateHandoff", "MeasureUpdateTrust":
		return "budget computation"
	case "ProjectEntry", "projectEntry", "writeInstallationEntry":
		return "entry projection"
	case "ProjectBinding", "projectBinding", "publishServiceBinding":
		return "binding projection"
	case "ObserveStages", "observeStages", "Sweep", "sweepStage", "stageEffect", "deleteStage":
		return "stage sweep"
	case "GenerationCapacity", "generationCapacity", "readGenerationCapacity":
		return "generation capacity"
	case "reconcileHandoff", "inspectHandoff", "activate", "checkActivation", "republishInstallationEntry", "removeGeneration":
		return "reconcile"
	case "WithUpdateSession", "withWriterSession", "openWriterSession", "openWriterSessionWith", "openWriterSessionLooking", "openWriterSessionView", "acquireSessionFences", "acquireSessionFencesWith", "AcquireExisting", "AcquireFirstUse", "Flock":
		return "session"
	}
	if entry == "observe" {
		switch name {
		case "WithUpdateHost", "withUpdateHost", "openUpdateRecordTarget", "settleManagedUpdateRecord", "updateSettlementProbe", "managedSettlementBeforeFileSync", "Sync", "syncDirectory":
			return "host settlement"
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
	for _, entry := range []string{"observe", "WithUpdateHost"} {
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
	for _, row := range []struct{ entry, name, file, boundary, replacement, helper string }{
		{"observe", "save", "update_read.go", trustRead, "_ = saveHandoff\n\t" + trustRead, ""},
		{"observe", "save", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = saveHandoff", ""},
		{"observe", "reconcile", "handoff.go", journalDecode, "observeReversal()\n\t" + journalDecode, "\nfunc observeReversal() { _ = reconcileHandoff }\n"},
		{"observe", "session", "update_read.go", trustRead, "func() { _ = openWriterSessionView }()\n\t" + trustRead, ""},
		{"observe", "publication primitive", "update_read.go", trustRead, "_ = (*managedRecordTarget).publishRecord\n\t" + trustRead, ""},
		{"observe", "publication", "update_read.go", trustRead, "_ = (*updateSession).publishUpdateRecord\n\t" + trustRead, ""},
		{"observe", "publication", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = (*updateSession).publishUpdateRecordWith", ""},
		{"observe", "activation intent", "update_read.go", trustRead, "_ = (*updateSession).publishActivationIntent\n\t" + trustRead, ""},
		{"observe", "activation switch", "update_read.go", trustRead, "_ = (*updateSession).switchActivation\n\t" + trustRead, ""},
		{"observe", "settle", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = (*updateSession).settleUpdateRecord", ""},
		{"observe", "publication session", "update_read.go", trustRead, "_ = (*updateSession).withUpdatePublication\n\t" + trustRead, ""},
		{"observe", "publication holds", "update_read.go", trustRead, "_ = (*updateSession).checkPublicationEffect\n\t" + trustRead, ""},
		{"observe", "budget computation", "update_read.go", trustRead, "_ = MeasureUpdateHandoff\n\t" + trustRead, ""},
		{"observe", "entry projection", "update_read.go", trustRead, "_ = (*updateSession).projectEntry\n\t" + trustRead, ""},
		{"observe", "binding projection", "update_read.go", trustRead, "_ = (*updateSession).projectBinding\n\t" + trustRead, ""},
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
		{"WithUpdateHost", "budget computation", "update_host_linux.go", "view, err := openInstallationView(", "_ = MeasureUpdateTrust\n\tview, err := openInstallationView(", ""},
		{"WithUpdateHost", "entry projection", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ ProjectEntry() }) { _ = s.ProjectEntry }\n"},
		{"WithUpdateHost", "binding projection", "update_host_linux.go", "view, err := openInstallationView(", "hostObservationReversal()\n\tview, err := openInstallationView(", "\nfunc hostObservationReversal(s interface{ ProjectBinding() }) { _ = s.ProjectBinding }\n"},
		{"WithUpdateHost", "entry projection", "update_read.go", "actual, err := loadHandoff(root)", "hostProjectionReversal()\n\tactual, err := loadHandoff(root)", "\nfunc hostProjectionReversal(s interface{ projectEntry() }) { _ = s.projectEntry }\n"},
		{"WithUpdateHost", "binding projection", "update_read.go", "actual, err := loadHandoff(root)", "hostProjectionReversal()\n\tactual, err := loadHandoff(root)", "\nfunc hostProjectionReversal(s interface{ projectBinding() }) { _ = s.projectBinding }\n"},
		{"WithUpdateHost", "stage sweep", "update_host_linux.go", "view, err := openInstallationView(", "hostSweepReversal()\n\tview, err := openInstallationView(", "\nfunc hostSweepReversal(s interface{ sweepStage() }) { _ = s.sweepStage }\n"},
		{"WithUpdateHost", "generation capacity", "update_host_linux.go", "view, err := openInstallationView(", "_ = readGenerationCapacity\n\tview, err := openInstallationView(", ""},
		{"WithUpdateHost", "save", "update_session_linux.go", "if syncFile(file) != nil {", "_, _ = file.Write(nil)\n\tif syncFile(file) != nil {", ""},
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
					if _, callable := field.Type.(*ast.FuncType); !callable || name == "PublishActivationIntent" || name == "PublishActivationCommit" {
						name += " " + types.ExprString(field.Type)
					} else if name == "ObserveStages" || name == "Sweep" || name == "GenerationCapacity" {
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

func TestUpdateSessionCallbackCapabilities(t *testing.T) {
	const name = "update_session_linux.go"
	raw, err := os.ReadFile(name)
	requireInstallationPublishFixture(t, err)
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	const switchSignature = "func(UpdateObservation, HandoffPredecessor, string, string, func() error, func() error) UpdateSwitchResult"
	const singleCheckSignature = "func(UpdateObservation, HandoffPredecessor, string, string, func() error) UpdateSwitchResult"
	wantFields := []string{"HostSession UpdateHostSession", "Observe", "Revalidate", "ProjectEntry", "ProjectBinding",
		"ObserveStages func(operations []string, members map[string]update.StageMember) (map[string]update.StageObservation, error)",
		"Sweep func(object string, read func() (update.StageMember, error), abort bool) (update.StageForm, update.StageStep, update.StageObservation, error)",
		"GenerationCapacity func(next Generation, budget uint64) (PayloadCapacity, error)",
		"PublishActivationIntent " + switchSignature, "PublishActivationCommit " + switchSignature}
	wantWiring := []string{"HostSession=s", "Observe=s.observe", "Revalidate=s.revalidate", "ProjectEntry=s.projectEntry", "ProjectBinding=s.projectBinding",
		"PublishActivationIntent=s.publishActivationIntent", "PublishActivationCommit=s.publishActivationCommit",
		"ObserveStages=s.observeStages", "Sweep=s.sweepStage", "GenerationCapacity=s.generationCapacity"}
	fields, wiring := updateSessionCallbackCapabilities(entrySourceParse(t, name, source))
	if !slices.Equal(fields, wantFields) || !slices.Equal(wiring, wantWiring) {
		t.Fatalf("callback capabilities fields=%q wiring=%q", fields, wiring)
	}
	for _, row := range []struct {
		name, before, after string
	}{
		{"second_capability", "type UpdateSession struct {", "type UpdateSession struct {\n\tSave func() error"},
		{"untyped_host_session", "UpdateHostSession\n", "any\n"},
		{"unreviewed_observer", "s.observe,", "s.uncheckedObservation,"},
		{"entry_wired_to_binding", "s.projectEntry", "s.projectBinding"},
		{"binding_wired_to_entry", "s.projectBinding", "s.projectEntry"},
		{"intent_wired_to_commit", "s.publishActivationIntent", "s.publishActivationCommit"},
		{"commit_wired_to_intent", "s.publishActivationCommit", "s.publishActivationIntent"},
		{"intent_single_check", "PublishActivationIntent " + switchSignature, "PublishActivationIntent " + singleCheckSignature},
		{"commit_single_check", "PublishActivationCommit " + switchSignature, "PublishActivationCommit " + singleCheckSignature},
		{"caller_supplies_receipt", "PublishActivationCommit " + switchSignature,
			"PublishActivationCommit func(UpdateObservation, HandoffPredecessor, string, string, ActivationReceipt, func() error, func() error) UpdateSwitchResult"},
		{"unreviewed_stage_observer", "s.observeStages", "s.uncheckedStageObservation"},
		{"unreviewed_sweep", "s.sweepStage", "s.uncheckedSweep"},
		{"unreviewed_generation_capacity", "s.generationCapacity", "s.uncheckedGenerationCapacity"},
		{"unchecked_sweep_records", "read func() (update.StageMember, error)", "member update.StageMember"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutant := strings.Replace(source, row.before, row.after, 1)
			for _, eol := range []string{"\n", "\r\n"} {
				fields, wiring := updateSessionCallbackCapabilities(entrySourceParse(t, name, strings.ReplaceAll(mutant, "\n", eol)))
				if slices.Equal(fields, wantFields) && slices.Equal(wiring, wantWiring) {
					t.Fatal("callback capabilities accepted an unreviewed exposure")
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
