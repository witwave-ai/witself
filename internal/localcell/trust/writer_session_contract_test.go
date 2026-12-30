//go:build linux

package trust

import (
	"go/ast"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// Follow package functions, package-level aliases, and the methods of the
// owned session, its guards, and the private record reader. Inspect references
// as well as calls so a closure or a function value cannot hide an effect.
func updateObservationReferences(files map[string]*ast.File) map[string]bool {
	methodOwners := []string{"updateSession", "writerSession", "InstallationHold", "installationView", "sessionFences", "unixPrivateRecordOps"}
	bodies := map[string][]ast.Node{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Body == nil {
					continue
				}
				if declaration.Recv != nil {
					receiver := declaration.Recv.List[0].Type
					if pointer, ok := receiver.(*ast.StarExpr); ok {
						receiver = pointer.X
					}
					if !slices.Contains(methodOwners, entrySourceName(receiver)) {
						continue
					}
				}
				name := declaration.Name.Name
				bodies[name] = append(bodies[name], declaration.Body)
				if name == "WithUpdateSession" {
					for _, statement := range declaration.Body.List {
						assignment, ok := statement.(*ast.AssignStmt)
						if ok && len(assignment.Lhs) == 1 && len(assignment.Rhs) == 1 && entrySourceName(assignment.Lhs[0]) == "checkOuter" {
							bodies["checkOuter"] = append(bodies["checkOuter"], assignment.Rhs[0])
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
	var walk func(string)
	walk = func(name string) {
		if references[name] {
			return
		}
		references[name] = true
		if updateObservationEffect(name) != "" {
			return
		}
		for _, body := range bodies[name] {
			ast.Inspect(body, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok {
					walk(id.Name)
				}
				return true
			})
		}
	}
	walk("observe")
	return references
}

func updateObservationEffect(name string) string {
	switch name {
	case "saveHandoff", "writeRecord", "writeRecordBytes", "writeJSONRecord", "writeJSONBytesRecord", "writeProducedRecord", "writePrivateRecord", "persistGenerationTrust", "WriteFile", "Create", "Rename":
		return "save"
	case "publishRecord":
		return "publication primitive"
	case "publishUpdateRecord":
		return "publication"
	case "settleUpdateRecord":
		return "settle"
	case "withUpdatePublication":
		return "publication session"
	case "checkUpdatePublicationHolds":
		return "publication holds"
	case "reconcileHandoff", "inspectHandoff", "activate", "checkActivation", "republishInstallationEntry", "removeGeneration":
		return "reconcile"
	case "WithUpdateSession", "withWriterSession", "openWriterSession", "openWriterSessionWith", "openWriterSessionLooking", "openWriterSessionView", "acquireSessionFences", "acquireSessionFencesWith", "AcquireExisting":
		return "session"
	}
	return ""
}

func updateObservationEffects(files map[string]*ast.File) []string {
	var found []string
	for name := range updateObservationReferences(files) {
		if effect := updateObservationEffect(name); effect != "" {
			found = append(found, effect)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func TestUpdateObservationReachability(t *testing.T) {
	files := entrySourceFiles(t)
	references := updateObservationReferences(files)
	for _, required := range []string{"readUpdateTrust", "loadHandoff", "loadTrustState", "admitInstalledRows", "HandoffAnchorAdmitted", "ReadChannelReceipt"} {
		if !references[required] {
			t.Fatalf("Observe does not reach %s", required)
		}
	}
	if got := updateObservationEffects(files); len(got) != 0 {
		t.Fatalf("Observe reaches forbidden effects %q", got)
	}

	// Mutate real reachable bodies under both line endings, including function
	// values, method expressions, helpers and closures.
	for _, row := range []struct{ name, file, boundary, replacement, helper string }{
		{"save", "update_read.go", "journal, err := loadHandoff(view.root)", "_ = saveHandoff\n\tjournal, err := loadHandoff(view.root)", ""},
		{"save", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = saveHandoff", ""},
		{"publication primitive", "update_read.go", "journal, err := loadHandoff(view.root)", "_ = (*managedRecordTarget).publishRecord\n\tjournal, err := loadHandoff(view.root)", ""},
		{"reconcile", "handoff.go", "var j HandoffJournal", "observeReversal()\n\tvar j HandoffJournal", "\nfunc observeReversal() { _ = reconcileHandoff }\n"},
		{"session", "update_read.go", "journal, err := loadHandoff(view.root)", "func() { _ = openWriterSessionView }()\n\tjournal, err := loadHandoff(view.root)", ""},
		{"publication", "update_read.go", "journal, err := loadHandoff(view.root)", "_ = (*updateSession).publishUpdateRecord\n\tjournal, err := loadHandoff(view.root)", ""},
		{"settle", "update_session_linux.go", "checkOuter := func(ctx context.Context) error {", "checkOuter := func(ctx context.Context) error {\n\t\t_ = (*updateSession).settleUpdateRecord", ""},
		{"publication session", "update_read.go", "journal, err := loadHandoff(view.root)", "_ = (*updateSession).withUpdatePublication\n\tjournal, err := loadHandoff(view.root)", ""},
		{"publication holds", "update_read.go", "journal, err := loadHandoff(view.root)", "_ = (*updateSession).checkUpdatePublicationHolds\n\tjournal, err := loadHandoff(view.root)", ""},
	} {
		t.Run(row.name+"/"+row.file, func(t *testing.T) {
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
				if got := updateObservationEffects(mutant); !slices.Equal(got, []string{row.name}) {
					t.Fatalf("Observe effect reversal reached %q, want only %s", got, row.name)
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
					if _, ok := field.Type.(*ast.FuncType); ok && len(field.Names) == 1 {
						fields = append(fields, field.Names[0].Name)
					} else {
						fields = append(fields, "unexpected field")
					}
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
	wantFields := []string{"Observe", "Revalidate"}
	wantWiring := []string{"Observe=s.observe", "Revalidate=s.revalidate"}
	fields, wiring := updateSessionCallbackCapabilities(entrySourceParse(t, name, source))
	if !slices.Equal(fields, wantFields) || !slices.Equal(wiring, wantWiring) {
		t.Fatalf("callback capabilities fields=%q wiring=%q", fields, wiring)
	}
	for _, row := range []struct {
		name, before, after string
	}{
		{"second_capability", "type UpdateSession struct {", "type UpdateSession struct {\n\tSave func() error"},
		{"unreviewed_observer", "Observe: s.observe", "Observe: s.uncheckedObservation"},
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
