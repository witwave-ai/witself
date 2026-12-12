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
	if len(fn.Body.List) != 4 || sourceForm(fn.Body.List[2]) != "trace := mode == ModeTrace || mode == ModeRaw" {
		return out, fatal("hook mode guard", "unrecognized trace mode definition at %s", s.cite(fn))
	}
	if sourceForm(fn.Body.List[0]) != "var events []string" {
		return out, fatal("hook event assignment", "unrecognized installer event assignment at %s", s.cite(fn.Body.List[0]))
	}
	for _, stmt := range descendants[*ast.SwitchStmt](fn) {
		if spelling(stmt.Tag) != "runtime" {
			return out, fatal("hook dispatch", "unrecognized installer switch at %s", s.cite(stmt))
		}
		for _, branch := range stmt.Body.List {
			branch := branch.(*ast.CaseClause)
			for _, id := range branch.List {
				runtime := values[spelling(id)]
				if _, ok := out.runtimes[runtime]; !ok {
					return out, fatal("hook dispatch", "unsupported installer runtime %q at %s", runtime, s.cite(id))
				}
				for _, step := range branch.Body {
					if err := s.recordHookStep(out, runtime, step, stmt == fn.Body.List[1]); err != nil {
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
	fn := s.function(hookFile, "eventNeedsToolMatcher")
	want, have := evidence{}, evidence{}
	for _, event := range strings.Fields("PreToolUse PermissionRequest PermissionDenied PostToolUse PostToolUseFailure") {
		want[event] = s.cite(fn)
	}
	for _, check := range descendants[*ast.BinaryExpr](fn) {
		switch {
		case check.Op == gotoken.LOR:
		case check.Op == gotoken.EQL && spelling(check.X) == "event":
			event, err := literal(check.Y)
			mustCensus(s.t, err)
			if err := claim(have, hookSurface, event, s.cite(check.Y)); err != nil {
				return err
			}
		default:
			return fatal("matcher predicate", "unrecognized hook matcher predicate at %s", s.cite(check))
		}
	}
	if err := difference("matcher dialect", "standard hook matcher", want, have); err != nil {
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
	for _, fn := range s.functions("internal/transcriptcapture") {
		if fn.Recv == nil {
			at := s.cite(fn)
			switch fn.Name.Name {
			case "addWitselfHandlersWithWindowsCommand", "addCursorWitselfHandlers", "removeWitselfHandlers":
				if at.File == hookFile {
					continue
				}
			case "removeExactOwnedHookSet":
				if at.File == "internal/transcriptcapture/owned_hooks.go" {
					continue
				}
			}
		}
		if writes := hookWrites(fn); len(writes) != 0 {
			return fatal("producer site", "unexpected hook producer at %s", s.cite(writes[0]))
		}
	}
	return nil
}

func hookWrites(fn *ast.FuncDecl) []*ast.AssignStmt {
	var writes []*ast.AssignStmt
	for _, stmt := range descendants[*ast.AssignStmt](fn) {
		if slices.ContainsFunc(stmt.Lhs, func(lhs ast.Expr) bool {
			return strings.HasPrefix(spelling(lhs), "hooks[")
		}) {
			writes = append(writes, stmt)
		}
	}
	return writes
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
