package operationinventory

import (
	"fmt"
	"go/ast"
	gotoken "go/token"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
)

const hookSurface Surface = "hook"
const (
	hookClass   = "testdata/hooks.classes"
	hookFile    = "internal/transcriptcapture/hooks.go"
	hookConfig  = "internal/transcriptcapture/config.go"
	inspectFile = "internal/transcriptcapture/dsh_owned_hooks.go"
	restoreFile = "cmd/witself/dsh_hook_ownership.go"
)

func hookKey(runtime, event string, at Site) (string, error) {
	for _, part := range []string{runtime, event} {
		if part == "" || strings.Contains(part, "/") {
			return "", fatal("hook key part", "hook key part %q is empty or contains a separator at %s", part, at)
		}
	}
	return runtime + "/" + event, nil
}

type hookCensus struct {
	modes          map[string]evidence
	keys, runtimes evidence
}

func (s sourceTree) installedHooks() (hookCensus, error) {
	out := hookCensus{map[string]evidence{"messages": {}, "raw": {}, "trace": {}}, evidence{}, evidence{}}
	values := map[string]string{}
	for _, v := range descendants[*ast.ValueSpec](s.read(hookConfig)) {
		if len(v.Values) == 1 {
			if value, err := literal(v.Values[0]); err == nil {
				values[v.Names[0].Name] = value
			}
		}
	}
	for _, list := range descendants[*ast.CompositeLit](s.function(hookConfig, "SupportedRuntimes")) {
		for _, id := range list.Elts {
			runtime, at := values[spelling(id)], s.cite(id)
			if _, err := hookKey(runtime, "event", at); err != nil {
				return out, err
			}
			if err := claim(out.runtimes, hookSurface, runtime, at); err != nil {
				return out, err
			}
		}
	}
	fn := s.function(hookFile, "hookEvents")
	if err := s.hookAliases(fn, "events"); err != nil {
		return out, err
	}
	if len(fn.Body.List) != 4 || sourceForm(fn.Body.List[2]) != "trace := mode == ModeTrace || mode == ModeRaw" {
		return out, fatal("hook mode guard", "unrecognized trace mode definition at %s", s.cite(fn))
	}
	if sourceForm(fn.Body.List[0]) != "var events []string" {
		return out, fatal("hook event assignment", "unrecognized installer event assignment at %s", s.cite(fn.Body.List[0]))
	}
	if _, ok := fn.Body.List[1].(*ast.SwitchStmt); !ok {
		return out, fatal("hook dispatch", "unrecognized installer switch at %s", s.cite(fn.Body.List[1]))
	}
	if _, ok := fn.Body.List[3].(*ast.SwitchStmt); !ok {
		return out, fatal("hook dispatch", "unrecognized installer switch at %s", s.cite(fn.Body.List[3]))
	}
	switches := descendants[*ast.SwitchStmt](fn)
	if len(switches)+len(descendants[*ast.TypeSwitchStmt](fn)) != 2 {
		return out, fatal("hook dispatch", "unrecognized installer switch count at %s", s.cite(fn))
	}
	for index, stmt := range switches {
		if stmt.Init != nil {
			return out, fatal("hook dispatch", "unrecognized installer switch initializer at %s", s.cite(stmt))
		}
		if spelling(stmt.Tag) != "runtime" {
			return out, fatal("hook dispatch", "unrecognized installer switch at %s", s.cite(stmt))
		}
		for _, branch := range stmt.Body.List {
			branch := branch.(*ast.CaseClause)
			if branch.List == nil {
				if index == 0 || index == 1 &&
					(len(branch.Body) != 1 || sourceForm(branch.Body[len(branch.Body)-1]) != "return events") {
					return out, fatal("hook dispatch", "unrecognized installer default at %s", s.cite(branch))
				}
				continue
			}
			for _, id := range branch.List {
				runtime := values[spelling(id)]
				if _, ok := out.runtimes[runtime]; !ok {
					return out, fatal("hook dispatch", "unsupported installer runtime %q at %s", runtime, s.cite(id))
				}
				for _, step := range branch.Body {
					if err := s.recordHookStep(out, runtime, step, index == 0); err != nil {
						return out, err
					}
				}
			}
		}
	}
	return out, nil
}
func (s sourceTree) recordHookStep(out hookCensus, runtime string, step ast.Stmt, initial bool) error {
	guard, trace := step.(*ast.IfStmt)
	if trace {
		if guard.Init != nil || spelling(guard.Cond) != "trace" || guard.Else != nil || len(guard.Body.List) != 1 {
			return fatal("hook mode guard", "unrecognized event guard at %s", s.cite(step))
		}
		step = guard.Body.List[0]
	}
	var values []ast.Expr
	switch stmt := step.(type) {
	case *ast.AssignStmt:
		if stmt.Tok == gotoken.ASSIGN && len(stmt.Lhs) == 1 && spelling(stmt.Lhs[0]) == "events" && len(stmt.Rhs) == 1 {
			values = hookEventValues(stmt.Rhs[0], initial)
		}
	case *ast.ReturnStmt:
		if !initial && len(stmt.Results) == 1 {
			if spelling(stmt.Results[0]) == "events" {
				return nil
			}
			values = hookEventValues(stmt.Results[0], false)
		}
	}
	if values == nil {
		return fatal("hook event assignment", "unrecognized installer event assignment at %s", s.cite(step))
	}
	for _, expr := range values {
		event, err := literal(expr)
		if err != nil {
			return fatal("hook event assignment", "unrecognized installer event at %s", s.cite(expr))
		}
		at := s.cite(expr)
		key, err := hookKey(runtime, event, at)
		if err != nil {
			return err
		}
		if err := claim(out.keys, hookSurface, key, at); err != nil {
			return err
		}
		for mode, events := range out.modes {
			if !trace || mode != "messages" {
				events[key] = at
			}
		}
	}
	return nil
}

func hookEventValues(expr ast.Expr, initial bool) []ast.Expr {
	switch x := expr.(type) {
	case *ast.CompositeLit:
		if initial && spelling(x.Type) == "[]string" {
			return x.Elts
		}
	case *ast.CallExpr:
		if !initial && spelling(x.Fun) == "append" && len(x.Args) > 1 && spelling(x.Args[0]) == "events" && !x.Ellipsis.IsValid() {
			return x.Args[1:]
		}
	}
	return nil
}

func hookMembership(got hookCensus, baseline map[string]binding, at Site) error {
	for _, mode := range []string{"messages", "raw", "trace"} {
		want := evidence{}
		for key := range baseline {
			switch key {
			case "claude-code/Notification", "grok-build/Notification", "cursor/afterAgentThought":
				if mode == "messages" {
					continue
				}
			}
			want[key] = at
		}
		if err := difference("mode membership", "hook "+mode, want, got.modes[mode]); err != nil {
			return err
		}
	}
	return nil
}

func (s sourceTree) dshLegacy(file, function string) (evidence, Site, error) {
	fn := s.function(file, function)
	for _, stmt := range descendants[*ast.RangeStmt](fn) {
		if spelling(stmt.Value) == "event" {
			list, ok := stmt.X.(*ast.CompositeLit)
			if !ok || spelling(list.Type) != "[]string" {
				return nil, Site{}, fatal("legacy shape", "DSH cleanup membership cannot be accounted for at %s", s.cite(stmt))
			}
			events := evidence{}
			for _, expr := range list.Elts {
				event, err := literal(expr)
				if err != nil {
					return nil, Site{}, fatal("legacy shape", "DSH cleanup membership cannot be accounted for at %s", s.cite(expr))
				}
				if err := claim(events, hookSurface, event, s.cite(expr)); err != nil {
					return nil, Site{}, err
				}
			}
			return events, s.cite(list), nil
		}
	}
	return nil, Site{}, fatal("legacy shape", "DSH cleanup membership cannot be accounted for at %s", s.cite(fn))
}
func (s sourceTree) ownership(got hookCensus) error {
	inspect, inspectAt, err := s.dshLegacy(inspectFile, "inspectDSHBareLegacyHooks")
	if err != nil {
		return err
	}
	restore, restoreAt, err := s.dshLegacy(restoreFile, "validateDSHLegacyRestoreDocument")
	if err != nil {
		return err
	}
	if err := difference("legacy compatibility", "DSH restore compatibility list at "+restoreAt.String(), inspect, restore); err != nil {
		return err
	}
	for _, mode := range slices.Sorted(maps.Keys(got.modes)) {
		extra := maps.Clone(inspect)
		for _, key := range slices.Sorted(maps.Keys(got.modes[mode])) {
			event, isDSH := strings.CutPrefix(key, "dsh/")
			if !isDSH {
				continue
			}
			if _, ok := inspect[event]; !ok {
				return fatal("legacy containment", "DSH legacy lists exclude installer %q for %s at %s", event, mode, got.modes[mode][key])
			}
			delete(extra, event)
		}
		if len(extra) == 0 {
			return fatal("legacy strict subset", "DSH %s installer must be a strict subset of the legacy lists at %s", mode, inspectAt)
		}
		if err := difference("legacy cleanup", "DSH "+mode+" cleanup-only", evidence{"SubagentStart": inspectAt, "SubagentStop": inspectAt}, extra); err != nil {
			return err
		}
	}
	return nil
}

func (s sourceTree) matcherDialect() error {
	if err := s.matcherPredicate(); err != nil {
		return err
	}
	for _, producer := range []struct {
		name, events, append string
		matchers             int
	}{
		{"addWitselfHandlersWithWindowsCommand", "hookEvents(runtime, mode)", "append(groups, group)", 1},
		{"addCursorWitselfHandlers", "hookEvents(RuntimeCursor, mode)", "append(handlers, handler)", 0},
	} {
		fn := s.function(hookFile, producer.name)
		if err := s.hookAliases(fn, "hooks"); err != nil {
			return err
		}
		loops, writes := descendants[*ast.RangeStmt](fn), hookWrites(fn)
		if len(loops) != 1 || len(writes) != 1 {
			return fatal("producer shape", "unexpected hook producer shape at %s", s.cite(fn))
		}
		loop, write := loops[0], writes[0]
		if spelling(loop.Key) != "_" || spelling(loop.Value) != "event" || loop.Tok != gotoken.DEFINE ||
			spelling(loop.X) != producer.events || !slices.Contains(loop.Body.List, ast.Stmt(write)) ||
			sourceForm(write) != "hooks[event] = "+producer.append {
			return fatal("producer shape", "unexpected hook producer shape at %s", s.cite(write))
		}
		gated := false
		for _, step := range loop.Body.List {
			gated = gated || sourceForm(step) == "if eventNeedsToolMatcher(event) {\n\tgroup[\"matcher\"] = \"*\"\n}"
		}
		if gated != (producer.matchers == 1) || strings.Count(sourceForm(fn.Body), "[\"matcher\"]") != producer.matchers {
			return fatal("producer shape", "unexpected hook producer shape at %s", s.cite(loop))
		}
	}
	return s.additionalHookProducers()
}

func (s sourceTree) matcherPredicate() error {
	fn := s.function(hookFile, "eventNeedsToolMatcher")
	if len(fn.Body.List) != 1 {
		return fatal("matcher predicate", "unrecognized hook matcher predicate at %s", s.cite(fn))
	}
	result, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(result.Results) != 1 {
		return fatal("matcher predicate", "unrecognized hook matcher predicate at %s", s.cite(fn.Body.List[0]))
	}
	have := evidence{}
	if err := s.matcherOperands(result.Results[0], have); err != nil {
		return err
	}
	want := evidence{}
	for _, event := range strings.Fields("PreToolUse PermissionRequest PermissionDenied PostToolUse PostToolUseFailure") {
		want[event] = s.cite(fn)
	}
	return difference("matcher dialect", "standard hook matcher", want, have)
}

func (s sourceTree) matcherOperands(expr ast.Expr, have evidence) error {
	if check, ok := expr.(*ast.BinaryExpr); ok {
		switch {
		case check.Op == gotoken.LOR:
			if err := s.matcherOperands(check.X, have); err != nil {
				return err
			}
			return s.matcherOperands(check.Y, have)
		case check.Op == gotoken.EQL && spelling(check.X) == "event":
			event, err := literal(check.Y)
			if err == nil {
				return claim(have, hookSurface, event, s.cite(check.Y))
			}
		}
	}
	return fatal("matcher predicate", "unrecognized hook matcher predicate at %s", s.cite(expr))
}

func (s sourceTree) additionalHookProducers() error {
	for _, file := range s.files("internal/transcriptcapture") {
		for _, decl := range file.Decls {
			roots := []ast.Node{decl}
			if s.declaredHookWriter(decl) {
				// The declared writer accounts for its own writes only.
				roots = nil
				for _, nested := range descendants[*ast.FuncLit](decl) {
					roots = append(roots, nested)
				}
			}
			for _, root := range roots {
				if writes := hookWrites(root); len(writes) != 0 {
					return fatal("producer site", "unexpected hook producer at %s", s.cite(writes[0]))
				}
			}
		}
	}
	return nil
}

func (s sourceTree) declaredHookWriter(decl ast.Decl) bool {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || fn.Recv != nil {
		return false
	}
	switch fn.Name.Name {
	case "addWitselfHandlersWithWindowsCommand", "addCursorWitselfHandlers", "removeWitselfHandlers":
		return s.cite(fn).File == hookFile
	case "removeExactOwnedHookSet":
		return s.cite(fn).File == "internal/transcriptcapture/owned_hooks.go"
	default:
		return false
	}
}

func hookWrites(root ast.Node) []*ast.AssignStmt {
	var writes []*ast.AssignStmt
	for _, stmt := range descendants[*ast.AssignStmt](root) {
		if slices.ContainsFunc(stmt.Lhs, func(lhs ast.Expr) bool {
			return strings.HasPrefix(spelling(lhs), "hooks[")
		}) {
			writes = append(writes, stmt)
		}
	}
	return writes
}

func (s sourceTree) hookAliases(fn *ast.FuncDecl, name string) error {
	var refusal error
	ast.PreorderStack(fn.Body, nil, func(node ast.Node, parents []ast.Node) bool {
		if refusal != nil {
			return false
		}
		id, ok := node.(*ast.Ident)
		if !ok || id.Name != name {
			return true
		}
		parent := parents[len(parents)-1]
		if selector, ok := parent.(*ast.SelectorExpr); ok && selector.Sel == id {
			return true
		}
		captured := slices.ContainsFunc(parents, func(n ast.Node) bool {
			_, ok := n.(*ast.FuncLit)
			return ok
		})
		if !captured && directHookUse(id, parent, parents[:len(parents)-1]) {
			return true
		}
		refusal = fatal("hook alias", "unsupported hook %s alias at %s", name, s.cite(id))
		return false
	})
	return refusal
}

func directHookUse(id *ast.Ident, parent ast.Node, ancestors []ast.Node) bool {
	switch p := parent.(type) {
	case *ast.ValueSpec:
		return id.Name == "events" && slices.Contains(p.Names, id)
	case *ast.AssignStmt:
		return id.Name == "events" && slices.Contains(p.Lhs, ast.Expr(id))
	case *ast.ReturnStmt:
		return id.Name == "events" && len(p.Results) == 1
	case *ast.CallExpr:
		if len(p.Args) == 0 || p.Args[0] != id {
			return false
		}
		if id.Name == "hooks" {
			return spelling(p.Fun) == "addWitselfHandlersWithWindowsCommand" || spelling(p.Fun) == "addCursorWitselfHandlers"
		}
		if spelling(p.Fun) == "append" {
			switch stmt := ancestors[len(ancestors)-1].(type) {
			case *ast.AssignStmt:
				return slices.Contains(stmt.Rhs, ast.Expr(p))
			case *ast.ReturnStmt:
				return len(stmt.Results) == 1
			}
		}
	case *ast.IndexExpr:
		if id.Name == "hooks" && p.X == id {
			switch use := ancestors[len(ancestors)-1].(type) {
			case *ast.AssignStmt:
				return slices.Contains(use.Lhs, ast.Expr(p))
			case *ast.TypeAssertExpr:
				stmt, ok := ancestors[len(ancestors)-2].(*ast.AssignStmt)
				if ok {
					form := sourceForm(stmt)
					return form == "groups, _ := hooks[event].([]any)" || form == "handlers, _ := hooks[event].([]any)"
				}
			}
		}
	}
	return false
}

type cleanupUse struct {
	file, function, role, event string
}

func (s sourceTree) cleanupSites() error {
	remaining := map[cleanupUse]bool{}
	var ordered []cleanupUse
	declarations := map[[2]string]Site{}
	for _, site := range []cleanupUse{
		{"internal/transcriptcapture/capture.go", "enqueueHook", "case operand", ""},
		{"internal/transcriptcapture/skipped.go", "canonicalSkippedHookEvent", "case operand", ""},
		{"internal/transcriptcapture/capture.go", "setEventContent", "case operand", ""},
		{"internal/transcriptcapture/capture.go", "canonicalHookEvent", "return value", ""},
	} {
		for _, name := range []string{"SubagentStart", "SubagentStop"} {
			site.event = name
			remaining[site] = true
			ordered = append(ordered, site)
		}
	}
	for _, dir := range []string{"internal/transcriptcapture", "cmd/witself"} {
		for _, file := range s.files(dir) {
			for _, decl := range file.Decls {
				at := s.cite(decl)
				var name string
				var list *ast.CompositeLit
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
					name = fn.Name.Name
					declarations[[2]string{at.File, name}] = at
					if (at.File == inspectFile && name == "inspectDSHBareLegacyHooks") ||
						(at.File == restoreFile && name == "validateDSHLegacyRestoreDocument") {
						if err := s.legacyHookAliases(fn, at.File == restoreFile); err != nil {
							return err
						}
						for _, loop := range descendants[*ast.RangeStmt](fn) {
							if spelling(loop.Value) == "event" {
								list, _ = loop.X.(*ast.CompositeLit)
								break
							}
						}
					}
				}
				if err := s.scanCleanup(decl, at.File, name, list, remaining); err != nil {
					return err
				}
			}
		}
	}
	for _, site := range ordered {
		if !remaining[site] {
			continue
		}
		at, ok := declarations[[2]string{site.file, site.function}]
		if !ok {
			at.File = site.file
		}
		return fatal("stale cleanup exclusion", "stale DSH cleanup exclusion %q (%s) in %s at %s", site.event, site.role, site.function, at)
	}
	return nil
}

func (s sourceTree) legacyHookAliases(fn *ast.FuncDecl, restore bool) error {
	var refusal error
	ast.PreorderStack(fn.Body, nil, func(node ast.Node, parents []ast.Node) bool {
		if refusal != nil {
			return false
		}
		switch use := node.(type) {
		case *ast.CallExpr:
			if spelling(use.Fun) == "hookEvents" {
				refusal = fatal("hook alias", "unsupported hook legacy event list alias at %s", s.cite(use))
			}
		case *ast.Ident:
			if use.Name == "root" && !legacyRootUse(parents, restore) {
				refusal = fatal("hook alias", "unsupported hook legacy root alias at %s", s.cite(use))
			}
		}
		return refusal == nil
	})
	return refusal
}

func legacyRootUse(parents []ast.Node, restore bool) bool {
	if slices.ContainsFunc(parents, func(node ast.Node) bool {
		_, nested := node.(*ast.FuncLit)
		return nested
	}) {
		return false
	}
	last := len(parents) - 1
	switch parent := parents[last].(type) {
	case *ast.ValueSpec:
		return restore && sourceForm(parent) == "root map[string]json.RawMessage"
	case *ast.UnaryExpr:
		return restore && sourceForm(parents[last-1]) == "json.Unmarshal(snapshot.raw, &root)"
	case *ast.IndexExpr:
		form := sourceForm(parents[last-1])
		if restore {
			return form == `_, wrapped := root["hooks"]` || form == "value := root[event]"
		}
		return form == "value, exists := root[event]"
	}
	return false
}

func (s sourceTree) scanCleanup(decl ast.Decl, file, name string, legacy *ast.CompositeLit, remaining map[cleanupUse]bool) error {
	var refusal error
	ast.PreorderStack(decl, nil, func(node ast.Node, parents []ast.Node) bool {
		if refusal != nil {
			return false
		}
		lit, ok := node.(*ast.BasicLit)
		if !ok || lit.Kind != gotoken.STRING {
			return true
		}
		event, _ := literal(lit)
		if event != "SubagentStart" && event != "SubagentStop" {
			return true
		}
		parent := parents[len(parents)-1]
		if legacy != nil && parent == legacy && spelling(legacy.Type) == "[]string" {
			return true
		}
		if file == hookFile && name == "hookEvents" && installerCleanupEntry(decl.(*ast.FuncDecl), lit, parents) {
			return true
		}
		role := "other role"
		switch parent.(type) {
		case *ast.CaseClause:
			role = "case operand"
		case *ast.ReturnStmt:
			role = "return value"
		case *ast.CompositeLit:
			role = "list literal"
		}
		site := cleanupUse{file, name, role, event}
		if remaining[site] && !slices.ContainsFunc(parents, func(n ast.Node) bool {
			_, ok := n.(*ast.FuncLit)
			return ok
		}) {
			delete(remaining, site)
			return true
		}
		if list, ok := parent.(*ast.CompositeLit); ok && spelling(list.Type) == "[]string" &&
			((file == inspectFile && name == "inspectDSHBareLegacyHooks") ||
				(file == restoreFile && name == "validateDSHLegacyRestoreDocument")) {
			refusal = fatal("hook alias", "unsupported hook legacy event list alias at %s", s.cite(list))
		} else {
			refusal = fatal("unlisted cleanup site", "unlisted DSH cleanup-only event %q (%s) at %s", event, role, s.cite(lit))
		}
		return false
	})
	return refusal
}

func installerCleanupEntry(fn *ast.FuncDecl, lit *ast.BasicLit, parents []ast.Node) bool {
	if len(fn.Body.List) < 2 || len(parents) < 3 {
		return false
	}
	initial, isSwitch := fn.Body.List[1].(*ast.SwitchStmt)
	branch, inCase := parents[len(parents)-3].(*ast.CaseClause)
	stmt, assigned := parents[len(parents)-2].(*ast.AssignStmt)
	if !isSwitch || !inCase || !slices.Contains(initial.Body.List, ast.Stmt(branch)) ||
		!assigned || stmt.Tok != gotoken.ASSIGN || len(stmt.Rhs) != 1 || len(stmt.Lhs) != 1 || spelling(stmt.Lhs[0]) != "events" {
		return false
	}
	var runtimes []string
	for _, id := range branch.List {
		runtimes = append(runtimes, spelling(id))
	}
	return (slices.Equal(runtimes, []string{"RuntimeCodex"}) || slices.Equal(runtimes, []string{"RuntimeClaudeCode", "RuntimeGrokBuild"})) &&
		slices.Contains(hookEventValues(stmt.Rhs[0], true), ast.Expr(lit))
}

func hookCleanupWitnesses(tree sourceTree) {
	const capture, skipped = "internal/transcriptcapture/capture.go", "internal/transcriptcapture/skipped.go"
	const both = `case "PreToolUse", "PostToolUse", "PostToolUseFailure", "SubagentStart", "SubagentStop", "PreCompact", "PostCompact":`
	const skipping = "func canonicalSkippedHookEvent(event string) string {"
	const canonical = "func canonicalHookEvent(event string) string {"
	const returned = `return "SubagentStart"`
	tree.t.Run("cleanup-sites/unchanged", func(t *testing.T) {
		mustCensus(t, newSourceTree(t).cleanupSites())
	})
	tree.witness("cleanup-sites/same-role", capture, both, strings.TrimSuffix(both, ":")+`, "SubagentStart":`,
		"unlisted cleanup site", `unlisted DSH cleanup-only event "SubagentStart" (case operand) at `+tree.line(capture, both).String(), sourceTree.cleanupSites)
	tree.witness("cleanup-sites/other-role", skipped, skipping, skipping+` _ = "SubagentStart";`,
		"unlisted cleanup site", `unlisted DSH cleanup-only event "SubagentStart" (other role) at `+tree.line(skipped, skipping).String(), sourceTree.cleanupSites)
	tree.witness("cleanup-sites/stale", capture, returned, `return "DifferentEvent"`,
		"stale cleanup exclusion", `stale DSH cleanup exclusion "SubagentStart" (return value) in canonicalHookEvent at `+tree.line(capture, canonical).String(), sourceTree.cleanupSites)
	const stopped = `return "SubagentStop"`
	tree.witness("cleanup-sites/nested-return", capture, stopped, `return func() string { return "SubagentStop" }()`,
		"unlisted cleanup site", `unlisted DSH cleanup-only event "SubagentStop" (return value) at `+tree.line(capture, stopped).String(), sourceTree.cleanupSites)
	const codex = "events = []string{\n\t\t\t\"SessionStart\", \"UserPromptSubmit\", \"Stop\",\n\t\t\t\"SubagentStart\""
	tree.witness("cleanup-sites/discarded-installer-list", hookFile, codex,
		"_ = []string{\"SubagentStart\"}\n\t\t"+codex,
		"unlisted cleanup site", `unlisted DSH cleanup-only event "SubagentStart" (list literal) at `+tree.line(hookFile, codex).String(), sourceTree.cleanupSites)
	for _, row := range []struct{ name, file, old string }{
		{"additional-capture-list", inspectFile, "func inspectDSHBareLegacyHooks("},
		{"additional-cli-list", restoreFile, "func validateDSHLegacyRestoreDocument("},
	} {
		tree.witness("cleanup-sites/"+row.name, row.file, row.old, `var extraEvents = []string{"SubagentStop"}`+"\n"+row.old,
			"unlisted cleanup site", `unlisted DSH cleanup-only event "SubagentStop" (list literal) at `+tree.line(row.file, row.old).String(), sourceTree.cleanupSites)
	}
}

func TestStandaloneHookOperations(t *testing.T) {
	tree := newSourceTree(t)
	policy, err := ReadPolicy(tree.root)
	mustCensus(t, err)
	data := censusBytes(t, ".", hookClass)
	assignments, _ := readClassRows(data, policy)
	discover := func(src sourceTree) hookCensus {
		got, err := src.installedHooks()
		mustCensus(src.t, err)
		return got
	}
	t.Run("classification", func(t *testing.T) {
		events := discover(newSourceTree(t)).keys
		var ops []Operation
		for _, key := range slices.Sorted(maps.Keys(events)) {
			ops = append(ops, Operation{key, []Site{events[key]}})
		}
		requireBindings(t, ops, policy, hookClass, data, hookSurface)
	})
	decl := tree.cite(tree.function(hookFile, "hookEvents"))
	membership := func(src sourceTree) error { return hookMembership(discover(src), assignments, decl) }
	ownership := func(src sourceTree) error { return src.ownership(discover(src)) }
	if !t.Run("mode-membership", func(t *testing.T) { mustCensus(t, membership(newSourceTree(t))) }) ||
		!t.Run("legacy-ownership", func(t *testing.T) { mustCensus(t, ownership(newSourceTree(t))) }) ||
		!t.Run("producer-dialect", func(t *testing.T) { mustCensus(t, tree.matcherDialect()) }) {
		return
	}
	const legacy = "for _, event := range []string{\"SessionStart\", \"UserPromptSubmit\", \"PreToolUse\", \"PostToolUse\", \"Stop\", \"SubagentStart\", \"SubagentStop\"} {"
	inspect, restore := tree.line(inspectFile, legacy), tree.line(restoreFile, legacy)
	for _, row := range []struct {
		name, file, change, detail string
		at                         Site
	}{
		{"", restoreFile, strings.Replace(legacy, ", \"SubagentStop\"", "", 1), "missing \"SubagentStop\"", inspect},
		{"/inspect", inspectFile, strings.Replace(legacy, ", \"SubagentStart\"", "", 1), "unexpected \"SubagentStart\"", restore},
		{"/far", restoreFile, strings.Replace(legacy, "} {", ", \"FarCleanup\"} {", 1), "unexpected \"FarCleanup\"", restore},
	} {
		tree.witness("independent-dsh-lists"+row.name, row.file, legacy, row.change, "legacy compatibility", fmt.Sprintf("DSH restore compatibility list at %s %s at %s", restore, row.detail, row.at), ownership)
	}
	const dsh = "events = []string{\"SessionStart\", \"UserPromptSubmit\", \"Stop\"}"
	tree.witness("independent-dsh-lists/equal", hookFile, dsh, strings.TrimSuffix(dsh, "}")+", \"SubagentStart\", \"SubagentStop\"}", "legacy strict subset", "DSH messages installer must be a strict subset of the legacy lists at "+inspect.String(), ownership)
	tree.witness("independent-dsh-lists/containment", hookFile, dsh, strings.TrimSuffix(dsh, "}")+", \"ForeignLiveEvent\"}", "legacy containment", "DSH legacy lists exclude installer \"ForeignLiveEvent\" for messages at "+tree.line(hookFile, dsh).String(), ownership)
	const matcher = "event == \"PermissionRequest\" || "
	matchAt := tree.line(hookFile, matcher)
	tree.witness("matcher", hookFile, matcher, "", "matcher dialect", "standard hook matcher missing \"PermissionRequest\" at "+tree.cite(tree.function(hookFile, "eventNeedsToolMatcher")).String(), sourceTree.matcherDialect)
	for _, event := range []string{"PreCompact", "FarToolEvent"} {
		tree.witness("matcher/"+event, hookFile, matcher, matcher+"event == "+fmt.Sprintf("%q", event)+" || ", "matcher dialect", fmt.Sprintf("standard hook matcher unexpected %q at %s", event, matchAt), sourceTree.matcherDialect)
	}
	const predicate = `event == "PreToolUse" || event == "PermissionRequest" || event == "PermissionDenied" ||` +
		"\n\t\t" + `event == "PostToolUse" || event == "PostToolUseFailure"`
	for _, row := range []struct{ name, wrapper string }{
		{"negated", "!(%s)"},
		{"parenthesized", "(%s)"},
	} {
		tree.witness("matcher/"+row.name, hookFile, predicate, fmt.Sprintf(row.wrapper, predicate),
			"matcher predicate", "unrecognized hook matcher predicate at "+tree.line(hookFile, "return "+predicate).String(), sourceTree.matcherDialect)
	}
	tree.witness("matcher/conjunction", hookFile, predicate, strings.Replace(predicate, " || ", " && ", 1),
		"matcher predicate", "unrecognized hook matcher predicate at "+tree.line(hookFile, "return "+predicate).String(), sourceTree.matcherDialect)
	const note = "\t\t\t\"PostToolUse\", \"PostToolUseFailure\",\n\t\t)\n\t\tif trace {\n\t\t\tevents = append(events, \"Notification\")\n\t\t}"
	const guard = "\t\tif trace {\n\t\t\tevents = append(events, \"Notification\")\n\t\t}"
	noteAt := tree.line(hookFile, note)
	tree.witness("trace", hookFile, note, strings.Replace(note, guard, "\t\tevents = append(events, \"Notification\")", 1), "mode membership", fmt.Sprintf("hook messages unexpected \"claude-code/Notification\" at %s:%d", hookFile, noteAt.Line+2), membership)
	tree.witness("trace/missing", hookFile, note, strings.Replace(note, guard, "", 1), "mode membership", "hook raw missing \"claude-code/Notification\" at "+decl.String(), membership)
	tree.witness("trace/far", hookFile, note, strings.Replace(note, "\"Notification\"", "\"Notification\", \"FarTraceEvent\"", 1), "mode membership", fmt.Sprintf("hook raw unexpected \"claude-code/FarTraceEvent\" at %s:%d", hookFile, noteAt.Line+3), membership)
	const extraProducer = "func hookEvents("
	tree.witness("producer_site", hookFile, extraProducer, "func other(hooks map[string]any) { hooks[\"ExtraEvent\"] = nil }\n"+extraProducer, "producer site", "unexpected hook producer at "+decl.String(), sourceTree.matcherDialect)
	tree.witness("producer_site/second-target", hookFile, extraProducer, "func other(hooks map[string]any) { _, hooks[\"ExtraEvent\"] = 0, nil }\n"+extraProducer, "producer site", "unexpected hook producer at "+decl.String(), sourceTree.matcherDialect)
	tree.witness("producer_site/same-name-method", hookFile, extraProducer, "func (_ UserHooksOptions) removeWitselfHandlers(hooks map[string]any) { hooks[\"ExtraEvent\"] = nil }\n"+extraProducer, "producer site", "unexpected hook producer at "+decl.String(), sourceTree.matcherDialect)
	tree.witness("producer_site/additional-producer", hookFile, extraProducer,
		"func extra(hooks map[string]any) { for _, event := range hookEvents(RuntimeCursor, ModeRaw) { hooks[event] = append([]any{}, nil) } }\n"+extraProducer,
		"producer site", "unexpected hook producer at "+decl.String(), sourceTree.matcherDialect)
	tree.witness("producer_site/package-literal", hookFile, extraProducer,
		"var extra = func(hooks map[string]any) { for _, event := range hookEvents(RuntimeCursor, ModeRaw) { hooks[event] = append([]any{}, nil) } }\n"+extraProducer,
		"producer site", "unexpected hook producer at "+decl.String(), sourceTree.matcherDialect)
	const prunerFile, pruner = "internal/transcriptcapture/owned_hooks.go", "func removeExactOwnedHookSet("
	pruneAt := tree.line(prunerFile, pruner)
	tree.witness("producer_site/additional-pruning-writer", prunerFile, pruner,
		"func removeWitselfHandlers(hooks map[string]any, event string, kept []any) { if len(kept) == 0 { delete(hooks, event) } else { hooks[event] = kept } }\n"+pruner,
		"producer site", "unexpected hook producer at "+pruneAt.String(), sourceTree.matcherDialect)
	tree.witness("producer_site/owned-pruner-in-standard-file", hookFile, extraProducer,
		"func removeExactOwnedHookSet(hooks map[string]any, event string, kept []any) { if len(kept) == 0 { delete(hooks, event) } else { hooks[event] = kept } }\n"+extraProducer,
		"producer site", "unexpected hook producer at "+decl.String(), sourceTree.matcherDialect)
	tree.witness("producer_site/first-write", hookFile, extraProducer,
		"func extra(hooks map[string]any) { hooks[\"First\"] = nil\n hooks[\"Second\"] = nil }\n"+extraProducer,
		"producer site", "unexpected hook producer at "+decl.String(), sourceTree.matcherDialect)
	for _, row := range []struct{ name, file, declaration string }{
		{"nested-standard-pruner", hookFile, "func removeWitselfHandlers(hooks map[string]any) {"},
		{"nested-owned-pruner", prunerFile, "func removeExactOwnedHookSet(hooks map[string]any, opts UserHooksOptions, rejectForeignMarkers bool) (int, error) {"},
	} {
		at := tree.line(row.file, row.declaration)
		at.Line++
		tree.witness("producer_site/"+row.name, row.file, row.declaration,
			row.declaration+"\n\t_ = func() { hooks[\"Stop\"] = nil }",
			"producer site", "unexpected hook producer at "+at.String(), sourceTree.matcherDialect)
	}
	t.Run("producer_site/look-alike", func(t *testing.T) {
		src := tree
		src.t, src.file, src.old, src.replacement = t, hookFile, extraProducer,
			"func other(hooks, scratch map[string]any) { scratch[\"Stop\"] = hooks[\"Stop\"] }\n"+extraProducer
		mustCensus(t, src.matcherDialect())
	})
	for _, row := range []struct{ name, old, change, marker string }{
		{"standard-assignment", "hooks[event] = append(groups, group)", "hooks[\"Stop\"] = append(groups, group)", "hooks[event] = append(groups, group)"},
		{"cursor-assignment", "hooks[event] = append(handlers, handler)", "hooks[event] = handlers", "hooks[event] = append(handlers, handler)"},
		{"standard-guard", "if eventNeedsToolMatcher(event) {\n\t\t\tgroup[\"matcher\"]", "if !eventNeedsToolMatcher(event) {\n\t\t\tgroup[\"matcher\"]", "for _, event := range hookEvents(runtime, mode) {\n\t\thandler :="},
		{"cursor-matcher", "hooks[event] = append(handlers, handler)", "handler[\"matcher\"] = \"*\"\n\t\t" + "hooks[event] = append(handlers, handler)", "for _, event := range hookEvents(RuntimeCursor, mode)"},
	} {
		tree.witness("producer-dialect/"+row.name, hookFile, row.old, row.change, "producer shape", "unexpected hook producer shape at "+tree.line(hookFile, row.marker).String(), sourceTree.matcherDialect)
	}
	installer := func(src sourceTree) error { _, err := src.installedHooks(); return err }
	hookBytes := tree.sourceBytes(hookFile)
	switchText := func(stmt ast.Stmt) string {
		file := tree.File(stmt.Pos())
		return strings.Join(fixtureLines(hookBytes[file.Offset(stmt.Pos()):file.Offset(stmt.End())]), "\n")
	}
	body := tree.function(hookFile, "hookEvents").Body.List
	first, second := switchText(body[1]), switchText(body[3])
	const fallback = "default:\n\t\treturn events"
	firstDefault := tree.line(hookFile, first)
	firstDefault.Line += strings.Count(first, "\n")
	for _, row := range []struct{ name, old, change, detail string }{
		{"default-append", fallback, `default: return append(events, "FarDefaultEvent")`, "default at " + tree.line(hookFile, fallback).String()},
		{"default-assign", fallback, "default: events = append(events, \"FarDefaultEvent\")\n\t\treturn events", "default at " + tree.line(hookFile, fallback).String()},
		{"first-default", first, strings.TrimSuffix(first, "\n\t}") + "\n\tdefault: events = []string{\"FarFirstEvent\"}\n\t}", "default at " + firstDefault.String()},
		{"wrapped-second", second, "{ events = append(events, \"FarWrappedEvent\"); " + second + " }", "switch at " + tree.line(hookFile, second).String()},
		{"wrapped-first", first, "{ " + first + " }", "switch at " + tree.line(hookFile, first).String()},
		{"extra-switch", fallback, "default: switch runtime {}; return events", "switch count at " + decl.String()},
		{"initializer", second, strings.Replace(second, "switch runtime", `switch events = append(events, "FarInitEvent"); runtime`, 1), "switch initializer at " + tree.line(hookFile, second).String()},
	} {
		tree.witness("dispatch/"+row.name, hookFile, row.old, row.change, "hook dispatch", "unrecognized installer "+row.detail, installer)
	}
	t.Run("hook-alias/unchanged", func(t *testing.T) {
		src := newSourceTree(t)
		mustCensus(t, installer(src))
		mustCensus(t, src.matcherDialect())
		mustCensus(t, src.ownership(discover(src)))
	})
	const producerWrite = "hooks[event] = append(handlers, handler)"
	const declaration = "var events []string"
	tree.witness("hook-alias/producer", hookFile, producerWrite, "alias := hooks\n\t\t"+producerWrite,
		"hook alias", "unsupported hook hooks alias at "+tree.line(hookFile, producerWrite).String(), sourceTree.matcherDialect)
	tree.witness("hook-alias/installer", hookFile, declaration, declaration+"; alias := events",
		"hook alias", "unsupported hook events alias at "+tree.line(hookFile, declaration).String(), installer)
	for _, row := range []struct{ name, old, change, operand string }{
		{"producer-argument", producerWrite, "expose(hooks); " + producerWrite, "hooks"},
		{"producer-return", producerWrite, producerWrite + "; return hooks", "hooks"},
		{"installer-capture", declaration, declaration + "; _ = func() []string { return events }", "events"},
		{"installer-multi-return", "return events\n\tcase RuntimeGrokBuild:", "return events, nil\n\tcase RuntimeGrokBuild:", "events"},
		{"installer-callee", "return append(events, \"PreToolUse\", \"PermissionRequest\", \"PostToolUse\")", "return other(events)", "events"},
	} {
		check := installer
		if row.operand == "hooks" {
			check = sourceTree.matcherDialect
		}
		tree.witness("hook-alias/"+row.name, hookFile, row.old, row.change, "hook alias",
			"unsupported hook "+row.operand+" alias at "+tree.line(hookFile, row.old).String(), check)
	}
	for _, file := range []string{inspectFile, restoreFile} {
		change := strings.Replace(legacy, "for _, event := range ", "events := ", 1)
		change = strings.TrimSuffix(change, " {") + "; for _, event := range events {"
		tree.witness("hook-alias/"+path.Base(file), file, legacy, change, "hook alias",
			"unsupported hook legacy event list alias at "+tree.line(file, legacy).String(), sourceTree.cleanupSites)
	}
	tree.witness("legacy-alias/inspect-event-list", inspectFile, legacy,
		"list := hookEvents(RuntimeDSH, ModeRaw); _ = list\n\t"+legacy,
		"hook alias", "unsupported hook legacy event list alias at "+inspect.String(), sourceTree.cleanupSites)
	for _, row := range []struct {
		name string
		at   Site
	}{
		{"inspect-root", inspect},
		{"restore-root", restore},
	} {
		tree.witness("legacy-alias/"+row.name, row.at.File, legacy, "copyRoot := root; _ = copyRoot\n\t"+legacy,
			"hook alias", "unsupported hook legacy root alias at "+row.at.String(), sourceTree.cleanupSites)
	}
	hookCleanupWitnesses(tree)
	for _, row := range []struct{ name, old, change, marker string }{
		{"extra-range", producerWrite, producerWrite + "\n\t\tfor range []string{} {}", "func addCursorWitselfHandlers("},
		{"extra-write", producerWrite, producerWrite + "\n\t\t" + producerWrite, "func addCursorWitselfHandlers("},
		{"range-key", "for _, event := range hookEvents(RuntimeCursor, mode)", "for key, event := range hookEvents(RuntimeCursor, mode)", producerWrite},
		{"range-value", "for _, event := range hookEvents(RuntimeCursor, mode)", "for _, other := range hookEvents(RuntimeCursor, mode)", producerWrite},
		{"range-assignment", "for _, event := range hookEvents(RuntimeCursor, mode)", "for _, event = range hookEvents(RuntimeCursor, mode)", producerWrite},
		{"range-expression", "range hookEvents(RuntimeCursor, mode)", "range otherEvents(RuntimeCursor, mode)", producerWrite},
		{"nested-write", producerWrite, "if true { " + producerWrite + " }", producerWrite},
	} {
		tree.witness("producer-dialect/"+row.name, hookFile, row.old, row.change, "producer shape",
			"unexpected hook producer shape at "+tree.line(hookFile, row.marker).String(), sourceTree.matcherDialect)
	}
	for _, row := range []struct{ name, change, detail string }{
		{"initial-return", "return events", "assignment"},
		{"initial-append", "events = append(events, \"EarlyEvent\")", "assignment"},
		{"nonliteral", "events = []string{foreignEvent}", ""},
	} {
		tree.witness("installer-shape/"+row.name, hookFile, dsh, row.change, "hook event assignment",
			strings.TrimSpace("unrecognized installer event "+row.detail)+" at "+tree.line(hookFile, dsh).String(), installer)
	}
	for _, row := range []struct{ name, old, change string }{
		{"declaration", declaration, "var events []any"},
		{"append-empty", note, strings.Replace(note, `append(events, "Notification")`, "append(events)", 1)},
		{"append-foreign", note, strings.Replace(note, `append(events, "Notification")`, `append(other, "Notification")`, 1)},
		{"append-ellipsis", note, strings.Replace(note, `append(events, "Notification")`, `append(events, "Notification"...)`, 1)},
	} {
		at := tree.line(hookFile, row.old)
		if row.old == note {
			at.Line += 3
		}
		tree.witness("installer-shape/"+row.name, hookFile, row.old, row.change, "hook event assignment",
			"unrecognized installer event assignment at "+at.String(), installer)
	}
	for _, row := range []struct{ name, file, change string }{
		{"inspect-nonliteral", inspectFile, strings.Replace(legacy, `"SessionStart"`, "foreignEvent", 1)},
		{"restore-list-type", restoreFile, strings.Replace(legacy, "[]string", "[...]string", 1)},
	} {
		tree.witness("legacy-shape/"+row.name, row.file, legacy, row.change, "legacy shape",
			"DSH cleanup membership cannot be accounted for at "+tree.line(row.file, legacy).String(), ownership)
	}
	tree.witness("installer-assignment", hookFile, note, strings.Replace(note, "events = append", "unused = append", 1), "hook event assignment",
		fmt.Sprintf("unrecognized installer event assignment at %s:%d", hookFile, noteAt.Line+3), installer)
	tree.witness("installer-assignment/replaces-events", hookFile, note, strings.Replace(note, `append(events, "Notification")`, `[]string{"Notification"}`, 1), "hook event assignment",
		fmt.Sprintf("unrecognized installer event assignment at %s:%d", hookFile, noteAt.Line+3), installer)
	tree.witness("installer-guard", hookFile, note, strings.Replace(note, "if trace", "if !trace", 1), "hook mode guard",
		fmt.Sprintf("unrecognized event guard at %s:%d", hookFile, noteAt.Line+2), installer)
	tree.witness("installer-mode", hookFile, "trace := mode == ModeTrace || mode == ModeRaw", "trace := mode == ModeTrace", "hook mode guard",
		"unrecognized trace mode definition at "+decl.String(), installer)
	for _, mode := range []string{"messages", "trace", "raw"} {
		t.Run("missing-mode/"+mode, func(t *testing.T) {
			want := map[string]binding{"codex/Stop": {}}
			events := evidence{"codex/Stop": decl}
			got := hookCensus{modes: map[string]evidence{"messages": events, "trace": events, "raw": events}}
			mustCensus(t, hookMembership(got, want, decl))
			delete(got.modes, mode)
			expectKind(t, "mode membership", "mode membership", fmt.Sprintf("operation inventory: hook %s missing \"codex/Stop\" at %s", mode, decl), hookMembership(got, want, decl))
		})
	}
	for _, file := range []string{inspectFile, restoreFile} {
		at := tree.line(file, legacy)
		tree.witness("independent-dsh-lists/duplicate-"+path.Base(file), file, legacy, strings.Replace(legacy, "\"SubagentStop\"", "\"SubagentStart\"", 1), "ambiguous",
			fmt.Sprintf("ambiguous hook \"SubagentStart\" at %s\nfirst declared at %s", at, at), ownership)
	}
	t.Run("literal_hook", func(t *testing.T) { literalBindings(t, hookSurface, "codex/Stop", "cursor/stop", decl) })
	t.Run("separator_in_part", func(t *testing.T) {
		key, err := hookKey("codex", "Stop", decl)
		mustCensus(t, err)
		literalBindings(t, hookSurface, key, "cursor/stop", decl)
		for _, row := range []struct{ runtime, event, part string }{{"", "Stop", ""}, {"codex", "", ""}, {"co/dex", "Stop", "co/dex"}, {"codex", "Sto/p", "Sto/p"}} {
			_, err := hookKey(row.runtime, row.event, decl)
			expectKind(t, "hook key parts", "hook key part", fmt.Sprintf("operation inventory: hook key part %q is empty or contains a separator at %s", row.part, decl), err)
		}
	})
}
