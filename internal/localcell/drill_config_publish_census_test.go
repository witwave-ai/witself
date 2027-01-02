package localcell

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

const drillPublishFile = "drill_config_publish.go"

var drillPublishDecls = []string{
	`import ( "context" "crypto/rand" "encoding/base32" "io" "net" "os" "path/filepath" "runtime" "slices" )`,
	`var ( drillConfigWrite = (*os.File).Write drillConfigSync = (*os.File).Sync drillConfigClose = (*os.File).Close drillConfigRenameFault func(*os.Root) error drillConfigReopenFault func(*os.Root) error )`,
	`type drillStartupHandoff struct { ctx context.Context lock *operationLock state *drillCopyState profile drillProfile args []string guard *drillPortGuard }`,
}

func drillPublishText(node ast.Node) string {
	var printed strings.Builder
	_ = printer.Fprint(&printed, token.NewFileSet(), node)
	return strings.Join(strings.Fields(printed.String()), " ")
}

func drillPublishPins(file *ast.File, failures map[string]bool) map[ast.Node]bool {
	pinned, seen := map[ast.Node]bool{}, map[string]bool{}
	var declarations []string
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			declarations = append(declarations, drillPublishText(decl))
			for node := range ast.Preorder(decl) {
				if selector, ok := node.(*ast.SelectorExpr); ok && types.ExprString(selector) == "(*os.File).Write" {
					pinned[selector] = true
				}
			}
		case *ast.FuncDecl:
			name := decl.Name.Name
			expected, known := drillPublishCalls[name]
			var matched []string
			for node := range ast.Preorder(decl.Body) {
				if loop, ok := node.(*ast.RangeStmt); ok && name == "drillProfileNamesMatch" {
					matched = append(matched, "range "+drillPublishText(loop.X))
				}
				if call, ok := node.(*ast.CallExpr); ok {
					text := drillPublishText(call)
					if index := len(matched); index < len(expected) && text == expected[index] {
						pinned[call.Fun], pinned[referencesIdentifier(call.Fun)] = true, true
						for _, id := range call.Args {
							if types.ExprString(id) == "listenDrillCandidate" {
								pinned[id] = true
							}
						}
					}
					matched = append(matched, text)
				}
			}
			failures["publish_calls:"+name] = !known || seen[name] || !slices.Equal(expected, matched)
			seen[name] = true
		}
	}
	failures["publish_declarations"] = !slices.Equal(declarations, drillPublishDecls) || len(seen) != len(drillPublishCalls)
	return pinned
}

var drillPublishCalls = map[string][]string{
	"close": {
		"h.guard.release()", "h.state.close()",
	},
	"prepareDrillStartupLocked": {
		"c.prepareDrillStartupWithSource(stepCtx, lock, drillID, checkpointID, op, allowance, listenDrillCandidate)",
	},
	"prepareDrillStartupWithSource": {
		"c.admitDrillLaunchLocked(stepCtx, lock, drillID, checkpointID, op, allowance)", "bindOperation(stepCtx)",
		"func() { if handoff == nil { _ = h.close() } }()", "h.close()", "filepath.Join(c.recoveryDir(), s.record.DrillID)", "c.recoveryDir()",
		"filepath.Join(profileDir, drillReserveClone, \"pg\")", "drillProfilePathsFit(profileDir, pgDir)",
		"drillStartupRefusal(ctx, \"path_too_long\")", "allocateDrillPort(ctx, s.livePorts, s.keptPorts, source)", "rand.Read(nonce[:])",
		"parseDrillMarker(\"drill-\" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(nonce[:]))",
		"base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(nonce[:])", "base32.StdEncoding.WithPadding(base32.NoPadding)",
		"drillStartupRefusal(ctx, \"profile_io\")", "renderDrillProfile(h.guard.endpoint.Port(), marker)", "h.guard.endpoint.Port()",
		"drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)", "drillRootNames(s.drill)", "slices.Sort(names)",
		"slices.Equal(names, []string{drillReserveAllowance, drillReserveClone, drillRootRecordName})",
		"drillStartupRefusal(ctx, \"target_exists\")", "c.publishDrillConfig(ctx, s, profile)", "drillLaunchArgs(profileDir, pgDir)",
		"drillCopyContextResult(ctx)",
	},
	"drillProfilePathsFit": {
		"drillProfileLeafFits(profileDir, name)", "checkpointPathFits(pgDir, true)",
	},
	"drillProfileLeafFits": {
		"checkpointPathFits(filepath.Join(profileDir, name), false)", "filepath.Join(profileDir, name)",
	},
	"stageDrillConfig": {
		"drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)",
		"drillPlatformCreate(c, s.recovery, s.drill, s.record.DrillID, name)", "drillStartupRefusal(ctx, \"profile_io\")",
		"func() { if staged == nil { _ = drillConfigClose(writer) } }()", "drillConfigClose(writer)", "drillCopyContextResult(ctx)",
		"drillConfigWrite(writer, data)", "len(data)", "drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)",
		"drillConfigSync(writer)", "drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)",
		"drillCopySameName(ctx, s.drill, name, writer)", "drillStartupRefusal(ctx, \"profile_rebound\")",
		"drillCopyOpen(ctx, s.drill, name, false)", "drillStartupRefusal(ctx, \"profile_rebound\")", "read.Stat()",
		"drillReserveSame(writer, info, err)", "drillCopySingleLink(read)", "drillProfileBytesMatch(ctx, read, data)", "read.Close()",
		"drillStartupRefusal(ctx, \"profile_io\")", "drillStartupRefusal(ctx, \"profile_rebound\")",
	},
	"drillProfileBytesMatch": {
		"io.NewSectionReader(f, 0, int64(len(expected))+1)", "int64(len(expected))", "len(expected)",
		"io.ReadAll(checkpointContextReader{ctx, reader})", "slices.Equal(data, expected)",
	},
	"publishDrillConfig": {
		"func() { for _, f := range [...]*os.File{published, staged, ident, hba} { if f != nil { if err := drillConfigClose(f); err != nil && result == nil { result = drillStartupRefusal(ctx, \"profile_io\") } } } if err := drillCopyContextResult(ctx); err != nil { result = err } }()",
		"drillConfigClose(f)", "drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)",
		"c.stageDrillConfig(ctx, s, drillLaunchHBA, profile.hba)", "c.stageDrillConfig(ctx, s, drillLaunchIdent, profile.ident)",
		"c.stageDrillConfig(ctx, s, drillLaunchPending, profile.main)", "c.checkDrillProfileRecord(ctx, s)", "drillRootNames(s.drill)",
		"slices.Sort(names)",
		"slices.Equal(names, []string{drillLaunchPending, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchHBA, drillLaunchIdent})",
		"drillStartupRefusal(ctx, \"profile_rebound\")", "drillProfileNamesMatch(ctx, s, hba, ident, staged)",
		"drillStartupRefusal(ctx, \"profile_rebound\")", "drillCopyContextResult(ctx)", "drillRootSync(s.drill)",
		"drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)", "drillConfigRenameFault(s.drill)",
		"drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)", "s.drill.Rename(drillLaunchPending, drillLaunchConfig)",
		"drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)", "drillConfigReopenFault(s.drill)",
		"drillStartupRefusal(ctx, \"profile_io\")", "drillCopyOpen(ctx, s.drill, drillLaunchConfig, false)",
		"drillStartupRefusal(ctx, \"profile_rebound\")", "published.Stat()", "drillReserveSame(staged, info, err)",
		"drillCopySingleLink(published)", "drillProfileBytesMatch(ctx, published, profile.main)",
		"drillStartupRefusal(ctx, \"profile_rebound\")", "c.checkDrillProfileRecord(ctx, s)",
		"drillProfileNamesMatch(ctx, s, hba, ident)", "drillStartupRefusal(ctx, \"profile_rebound\")",
		"drillCopyContextResult(ctx)", "drillRootSync(s.drill)", "drillStartupRefusal(ctx, \"profile_io\")", "drillCopyContextResult(ctx)",
	},
	"drillProfileNamesMatch": {
		"range []string{drillLaunchHBA, drillLaunchIdent, drillLaunchPending}[:len(writers)]", "len(writers)", "drillCopySameName(ctx, s.drill, name, writers[i])",
	},
	"checkDrillProfileRecord": {
		"c.checkCopyRecord(ctx, s)", "drillStartupRefusal(ctx, \"profile_rebound\")", "drillReadHeldRecord(ctx, s.recordFile)",
		"drillStartupRefusal(ctx, \"profile_rebound\")", "drillCopyContextResult(ctx)",
	},
}

var drillPublishDark = strings.Fields("prepareDrillStartupLocked prepareDrillStartupWithSource publishDrillConfig stageDrillConfig checkDrillProfileRecord drillStartupHandoff drillProfilePathsFit drillProfileLeafFits drillProfileNamesMatch drillProfileBytesMatch drillConfigWrite drillConfigSync drillConfigClose drillConfigRenameFault drillConfigReopenFault")

func drillPublishUncalled(sources map[string]string) []string {
	var parses sourceParses
	defer parses.close()
	var failures []string
	for name, source := range sources {
		if name == drillPublishFile {
			continue
		}
		file, err := parses.parse(name, source, 0)
		if err != nil {
			failures = append(failures, "publication darkness source does not parse")
			continue
		}
		pins := map[ast.Node]bool{}
		if name == drillProcessAdmissionFile {
			pins = drillProcessPins(name, file, map[string]bool{})
		}
		for node := range ast.Preorder(file) {
			if id, ok := node.(*ast.Ident); ok && slices.Contains(drillPublishDark, id.Name) &&
				(!pins[id] || !slices.Contains([]string{"drillStartupHandoff", "checkDrillProfileRecord", "drillProfileBytesMatch"}, id.Name)) {
				failures = append(failures, "publication has an outside reference to "+id.Name)
			}
		}
	}
	slices.Sort(failures)
	return failures
}

func TestDrillPublishSourceCensus(t *testing.T) {
	sources := admissionReadSources(t)
	source := strings.ReplaceAll(sources[drillPublishFile], "\r\n", "\n")
	t.Run("publish_uncalled", func(t *testing.T) {
		drillAssert(t, len(drillPublishUncalled(sources)) == 0, "publication has an outside reference")
		for _, name := range drillPublishDark {
			t.Run(name, func(t *testing.T) {
				fixture := maps.Clone(sources)
				fixture["planted.go"] = "package localcell\nvar _ = " + name
				want := "publication has an outside reference to " + name
				drillAssert(t, slices.Equal(drillPublishUncalled(fixture), []string{want}), want)
			})
		}
		const call = "drillProfileBytesMatch(ctx, f, expected)"
		for _, row := range []struct{ name, file, old, new, reason string }{
			{"extra", drillProcessAdmissionFile, call, call + " && " + call, "drillProfileBytesMatch"},
			{"alias", drillProcessAdmissionFile, "ctx := h.ctx", "_ = drillProfileBytesMatch; ctx := h.ctx", "drillProfileBytesMatch"},
			{"other", drillProcessAdmissionFile, "ctx := h.ctx", "_ = drillProfilePathsFit; ctx := h.ctx", "drillProfilePathsFit"},
			{"platform", drillProcessLinuxFile, "package localcell", "package localcell", "drillProfileBytesMatch"},
		} {
			t.Run(row.name, func(t *testing.T) {
				fixture := maps.Clone(sources)
				fixture[row.file] = strings.Replace(fixture[row.file], row.old, row.new, 1)
				if row.name == "platform" {
					fixture[row.file] += "\nvar _ = drillProfileBytesMatch\n"
				}
				want := "publication has an outside reference to " + row.reason
				drillAssert(t, slices.Contains(drillPublishUncalled(fixture), want), "publication grant accepted "+row.name)
			})
		}
		fixture := maps.Clone(sources)
		fixture["planted.go"] = "package localcell\n)"
		drillAssert(t, slices.Equal(drillPublishUncalled(fixture), []string{"publication darkness source does not parse"}), "publication darkness source does not parse")
	})
	t.Run("one_allocator_caller", func(t *testing.T) {
		const call = "allocateDrillPort(ctx, s.livePorts, s.keptPorts, source)"
		const want = "port allocator has an outside reference"
		for file, planted := range map[string]string{
			drillPublishFile: strings.Replace(source, call, call+"\n\t_, _ = "+call, 1),
			"planted.go":     "package localcell\nfunc probe() { _, _ = " + call + " }",
		} {
			fixture := maps.Clone(sources)
			fixture[file] = planted
			drillAssert(t, slices.Equal(drillPortsUncalled(fixture), []string{want}), want)
		}
	})
	for _, row := range []struct{ name, from, to, key string }{
		{"alias", "writer, err := drillPlatformCreate", "alias := drillPlatformCreate\n\twriter, err := alias", "publish_calls:stageDrillConfig"},
		{"detach", "c.publishDrillConfig(ctx, s, profile)", "c.publishDrillConfig(context.Background(), s, profile)", "publish_calls:prepareDrillStartupWithSource"},
		{"rename", "if s.drill.Rename(", "s.drill.Rename(drillLaunchPending, drillLaunchConfig)\n\tif s.drill.Rename(", "publish_calls:publishDrillConfig"},
		{"extra_writer", "close() error {", "close() error {\n\tos.Create(\"foreign\")", "publish_calls:close"},
		{"launcher", "h.profile = profile", "h.profile = profile\n\tc.startPostgres(ctx)", "publish_calls:prepareDrillStartupWithSource"},
		{"sibling_range", "drillLaunchIdent, drillLaunchPending}", "drillLaunchPending}", "publish_calls:drillProfileNamesMatch"},
		{"declarations", "type drillStartupHandoff", "var inserted int\n\ntype drillStartupHandoff", "publish_declarations"},
	} {
		t.Run(row.name, func(t *testing.T) {
			drillAssert(t, strings.Count(source, row.from) == 1, "publication census fixture changed")
			for _, ending := range []string{"\n", "\r\n"} {
				file, err := parser.ParseFile(token.NewFileSet(), drillPublishFile, strings.ReplaceAll(strings.Replace(source, row.from, row.to, 1), "\n", ending), 0)
				drillAssert(t, err == nil, "publication mutation source does not parse")
				failures := map[string]bool{}
				drillPublishPins(file, failures)
				drillAssert(t, failures[row.key], "publication census accepted "+row.key)
			}
		})
	}
}
