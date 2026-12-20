package operationinventory

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// CLI identifies the public command spellings and the closed verb inventory.
const CLI Surface = "CLI"

type cliSource struct {
	file      *ast.File
	positions *token.FileSet
}

func parseCLI(file string, source []byte) (cliSource, error) {
	positions := token.NewFileSet()
	parsed, err := parser.ParseFile(positions, file, source, 0)
	return cliSource{parsed, positions}, err
}

func (s cliSource) site(pos token.Pos) Site {
	position := s.positions.PositionFor(pos, false)
	return Site{File: position.Filename, Line: position.Line}
}

func (s cliSource) functions(name string) []*ast.FuncDecl {
	var declarations []*ast.FuncDecl
	for _, declaration := range s.file.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == name && fn.Recv == nil && fn.Body != nil {
			declarations = append(declarations, fn)
		}
	}
	return declarations
}

func cliExpression(expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	var rendered strings.Builder
	_ = printer.Fprint(&rendered, token.NewFileSet(), expr)
	return rendered.String()
}

func cliSwitches(body []ast.Stmt, selector string) []*ast.SwitchStmt {
	var result []*ast.SwitchStmt
	for _, statement := range body {
		if sw, ok := statement.(*ast.SwitchStmt); ok && cliExpression(sw.Tag) == selector {
			result = append(result, sw)
		}
	}
	return result
}

func cliCases(sw *ast.SwitchStmt) []ast.Expr {
	var result []ast.Expr
	for _, statement := range sw.Body.List {
		result = append(result, statement.(*ast.CaseClause).List...)
	}
	return result
}

// CLIRun discovers the direct switch on args[0] in the package-level run.
func CLIRun(file string, source []byte) ([]Operation, error) {
	parsed, err := parseCLI(file, source)
	if err != nil {
		return nil, err
	}
	var switches []*ast.SwitchStmt
	for _, run := range parsed.functions("run") {
		switches = append(switches, cliSwitches(run.Body.List, "args[0]")...)
	}
	switch len(switches) {
	case 0:
		return nil, errors.New("missing run switch args[0]")
	case 1:
		literals := cliCases(switches[0])
		if len(literals) == 0 {
			return nil, errors.New("empty run dispatch switch")
		}
		return parsed.operations(cliView{}, literals)
	default:
		return nil, errors.New("multiple run dispatch switches")
	}
}

type cliView struct {
	function string
	prefix   string
	selector string
	scope    string
	op       token.Token
}

var cliViews = []struct {
	file string
	cliView
}{
	{"account_route.go", cliView{"accountRouteCmd", "account route", "args[0]", "", token.NEQ}},
	{"avatar.go", cliView{"avatarCmd", "avatar", "args[0]", "", token.ILLEGAL}},
	{"avatar.go", cliView{"avatarGenerationCmd", "avatar generation", "args[0]", "", token.NEQ}},
	{"avatar.go", cliView{"avatarOperatorCmd", "avatar operator", "args[0]", "", token.ILLEGAL}},
	{"avatar.go", cliView{"avatarOperatorStyleCmd", "avatar operator style", "args[0]", "", token.ILLEGAL}},
	{"avatar.go", cliView{"avatarSelfStyleCmd", "avatar style", "args[0]", "", token.NEQ}},
	{"billing.go", cliView{"billingCmd", "billing", "args[0]", "", token.ILLEGAL}},
	{"dashboard.go", cliView{"dashboardCmd", "dashboard", "args[0]", "", token.ILLEGAL}},
	{"email.go", cliView{"emailAddressCmd", "email address", "args[0]", "", token.NEQ}},
	{"email.go", cliView{"emailCmd", "email", "args[0]", "", token.ILLEGAL}},
	{"email.go", cliView{"emailOperatorCmd", "email operator", "args[0]", "", token.NEQ}},
	{"email.go", cliView{"emailOperatorReceiveCmd", "email operator receive", "args[0]", "", token.NEQ}},
	{"email_domain.go", cliView{"emailDomainCmd", "email-domain", "args[0]", "", token.ILLEGAL}},
	{"email_outbound.go", cliView{"emailOperatorSendCmd", "email operator send", "args[0]", "", token.NEQ}},
	{"integration.go", cliView{"integrationCmd", "integration", "args[0]", "", token.NEQ}},
	{"local_checkpoint_adapter.go", cliView{"localCheckpointNamespace", "local", "args[0]", "", token.NEQ}},
	{"local_checkpoint_command.go", cliView{"localCheckpointVerb", "local checkpoint", "op", "", token.EQL}},
	{"main.go", cliView{"accountCmd", "account", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"accountPlacementCmd", "account placement", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"accountSupportCmd", "account support", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"agentCmd", "agent", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"authCmd", "auth", "args[0]", "", token.NEQ}},
	{"main.go", cliView{"factCmd", "fact", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"factSubjectCmd", "fact subject", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"localCmd", "local", "verb", "", token.ILLEGAL}},
	{"main.go", cliView{"operatorCmd", "operator", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"realmCmd", "realm", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"selfCmd", "self", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"tokenCmd", "token", "args[0]", "", token.ILLEGAL}},
	{"main.go", cliView{"transcriptCmd", "transcript", "args[0]", "", token.ILLEGAL}},
	{"managed_hooks.go", cliView{"managedHooksCmd", "_managed-hooks", "args[0]", "", token.NEQ}},
	{"mcp.go", cliView{"mcpCmd", "mcp", "args[0]", "", token.NEQ}},
	{"memory.go", cliView{"memoryCmd", "memory", "args[0]", "", token.ILLEGAL}},
	{"memory.go", cliView{"memoryEvidence", "memory evidence", "args[0]", "", token.NEQ}},
	{"memory_acceptance.go", cliView{"memoryAcceptance", "memory acceptance", "args[0]", "", token.ILLEGAL}},
	{"memory_curation.go", cliView{"memoryCurate", "memory curate", "args[0]", "", token.ILLEGAL}},
	{"memory_curator_auto.go", cliView{"memoryCurateAuto", "memory curate auto", "args[0]", "", token.ILLEGAL}},
	{"memory_curator_service.go", cliView{"memoryCurateAutoService", "memory curate auto service", "command", "", token.ILLEGAL}},
	{"memory_vector.go", cliView{"memoryVector", "memory vector", "args[0]", "", token.EQL}},
	{"memory_vector.go", cliView{"memoryVector", "memory vector profile", "args[1]", "args[0] == \"profile\"", token.ILLEGAL}},
	{"message.go", cliView{"messageCmd", "message", "args[0]", "", token.ILLEGAL}},
	{"message_request.go", cliView{"messageRequestCmd", "message request", "args[0]", "", token.ILLEGAL}},
	{"message_runner_cleanup.go", cliView{"messageRunnerCmd", "message runner", "args[0]", "", token.NEQ}},
	{"password.go", cliView{"passwordCmd", "password", "args[0]", "", token.NEQ}},
	{"plan.go", cliView{"planCmd", "plan", "args[0]", "", token.ILLEGAL}},
	{"realm_email_alias.go", cliView{"realmEmailAliasCmd", "realm email-alias", "args[0]", "", token.ILLEGAL}},
	{"secret.go", cliView{"secretCmd", "secret", "args[0]", "", token.ILLEGAL}},
	{"secret.go", cliView{"vaultCmd", "vault", "args[0]", "", token.NEQ}},
	{"secret.go", cliView{"vaultCmd", "vault key", "args[1]", "", token.ILLEGAL}},
	{"totp.go", cliView{"totpCmd", "totp", "args[0]", "", token.ILLEGAL}},
	{"vault_key_lifecycle.go", cliView{"vaultKeyEnroll", "vault key enroll", "args[0]", "", token.ILLEGAL}},
	{"vault_key_lifecycle.go", cliView{"vaultKeyRecovery", "vault key recovery", "args[0]", "", token.ILLEGAL}},
	{"vault_key_lifecycle.go", cliView{"vaultKeyRotation", "vault key rotation", "args[0]", "command == \"rotation\"", token.NEQ}},
}

// CLIVerbs reads the manifest's declarations and their dispatch expressions.
func CLIVerbs(read func(string) ([]byte, error)) ([]Operation, error) {
	sources := make(map[string]cliSource)
	var result []Operation
	for _, entry := range cliViews {
		file := "cmd/witself/" + entry.file
		source, ok := sources[file]
		if !ok {
			data, err := read(file)
			if err != nil {
				return nil, err
			}
			source, err = parseCLI(file, data)
			if err != nil {
				return nil, err
			}
			sources[file] = source
		}
		declarations := source.functions(entry.function)
		if len(declarations) != 1 {
			return nil, fatal("dispatcher declaration", "CLI dispatcher %s has %d declarations in %s, want one", entry.function, len(declarations), file)
		}
		declaration := declarations[0]
		verbs, err := source.verbs(entry.cliView, declaration)
		if err != nil {
			return nil, err
		}
		if len(verbs) == 0 {
			site := source.site(declaration.Pos())
			return nil, fatal("empty dispatcher row", "CLI dispatcher %s found no verbs for prefix %q and selector %q at %s:%d",
				entry.function, entry.prefix, entry.selector, site.File, site.Line)
		}
		result = append(result, verbs...)
	}
	return result, nil
}

// CLIDispatcher locates a function that dispatches on CLI spellings.
type CLIDispatcher struct {
	Function string
	Site     Site
}

type cliDispatchID struct{ file, function string }

var cliDispatchExclusions = []cliDispatchID{
	{"command_usage.go", "commandHelpRequested"},              // Shared help recognition.
	{"dsh_composed_config.go", "dshExecutableInclude"},        // Recognizes a directive in configuration.
	{"legal.go", "legalKnownSlug"},                            // Validates the document operand.
	{"main.go", "main"},                                       // Selects startup behavior before run.
	{"main.go", "localCellInvocation"},                        // Exempts local cell operations from cleanup.
	{"main.go", "applyStartupWitselfHome"},                    // Selects a home during startup.
	{"message_runner_cleanup.go", "legacyRunnerServeRuntime"}, // Matches arguments of retired processes.
}

// CLIDispatchers checks package functions across the cmd/witself Go files.
// It finds tagged switches and ==/!= comparisons with a nonempty, nonflag
// string literal and args[integer], a local assigned that expression (possibly
// via strings.TrimSpace), or the sole string parameter of a bool predicate.
// It cannot follow calls, other transformations, or variable scopes.
func CLIDispatchers(read func(string) ([]byte, error), files []string) ([]CLIDispatcher, error) {
	const dir = "cmd/witself/"
	var found []CLIDispatcher
	for _, file := range files {
		data, err := read(file)
		if err != nil {
			return nil, err
		}
		source, err := parseCLI(file, data)
		if err != nil {
			return nil, err
		}
		for _, decl := range source.file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil && cliDispatches(fn) {
				found = append(found, CLIDispatcher{fn.Name.Name, source.site(fn.Pos())})
			}
		}
	}
	listed := []cliDispatchID{{"main.go", "run"}}
	for _, entry := range cliViews {
		listed = append(listed, cliDispatchID{entry.file, entry.function})
	}
	return found, checkCLIDispatchers(dir, found, listed, cliDispatchExclusions)
}

func checkCLIDispatchers(dir string, found []CLIDispatcher, listed, exclusions []cliDispatchID) error {
	var failures []error
	seen := make(map[cliDispatchID]bool)
	for _, dispatcher := range found {
		id := cliDispatchID{strings.TrimPrefix(dispatcher.Site.File, dir), dispatcher.Function}
		seen[id] = true
		if !slices.Contains(listed, id) && !slices.Contains(exclusions, id) {
			failures = append(failures, fatal("unlisted dispatcher", "unlisted CLI dispatcher %s at %s:%d", id.function, dispatcher.Site.File, dispatcher.Site.Line))
		}
	}
	for _, id := range exclusions {
		switch {
		case slices.Contains(listed, id):
			failures = append(failures, fatal("overlapping dispatcher", "CLI dispatcher %s in %s%s is both listed and excluded", id.function, dir, id.file))
		case !seen[id]:
			failures = append(failures, fatal("stale dispatcher exclusion", "stale CLI dispatcher exclusion for %s in %s%s", id.function, dir, id.file))
		}
	}
	for _, id := range listed {
		if !seen[id] {
			failures = append(failures, fatal("undiscovered dispatcher", "CLI dispatcher %s in %s%s has no recognized dispatch", id.function, dir, id.file))
			seen[id] = true
		}
	}
	return errors.Join(failures...)
}

func cliDispatches(fn *ast.FuncDecl) bool {
	operands := make(map[string]bool)
	params, results := fn.Type.Params.List, fn.Type.Results
	if len(params) == 1 && len(params[0].Names) == 1 && cliExpression(params[0].Type) == "string" &&
		results.NumFields() == 1 && cliExpression(results.List[0].Type) == "bool" {
		operands[params[0].Names[0].Name] = true
	}
	for node := range ast.Preorder(fn.Body) {
		switch decl := node.(type) {
		case *ast.AssignStmt:
			for i, rhs := range decl.Rhs {
				if i < len(decl.Lhs) && cliArgument(rhs) {
					if id, ok := ast.Unparen(decl.Lhs[i]).(*ast.Ident); ok {
						operands[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for i, rhs := range decl.Values {
				if i < len(decl.Names) && cliArgument(rhs) {
					operands[decl.Names[i].Name] = true
				}
			}
		}
	}
	isSelector := func(expr ast.Expr) bool {
		expr = ast.Unparen(expr)
		if id, ok := expr.(*ast.Ident); ok {
			return operands[id.Name]
		}
		return cliArgIndex(expr)
	}
	for node := range ast.Preorder(fn.Body) {
		switch expr := node.(type) {
		case *ast.SwitchStmt:
			if isSelector(expr.Tag) && slices.ContainsFunc(cliCases(expr), cliVerbLiteral) {
				return true
			}
		case *ast.BinaryExpr:
			if (expr.Op == token.EQL || expr.Op == token.NEQ) &&
				((isSelector(expr.X) && cliVerbLiteral(expr.Y)) || (isSelector(expr.Y) && cliVerbLiteral(expr.X))) {
				return true
			}
		}
	}
	return false
}

func cliArgument(expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 && cliExpression(call.Fun) == "strings.TrimSpace" {
		expr = ast.Unparen(call.Args[0])
	}
	return cliArgIndex(expr)
}

func cliArgIndex(expr ast.Expr) bool {
	if index, ok := expr.(*ast.IndexExpr); ok && cliExpression(ast.Unparen(index.X)) == "args" {
		part, ok := ast.Unparen(index.Index).(*ast.BasicLit)
		return ok && part.Kind == token.INT
	}
	return false
}

func cliVerbLiteral(expr ast.Expr) bool {
	if lit, ok := ast.Unparen(expr).(*ast.BasicLit); ok && lit.Kind == token.STRING {
		text, _ := strconv.Unquote(lit.Value)
		return text != "" && !strings.HasPrefix(text, "-")
	}
	return false
}

func (s cliSource) verbs(view cliView, fn *ast.FuncDecl) ([]Operation, error) {
	body := fn.Body.List
	if view.scope != "" {
		body = cliScope(body, view.scope)
	}
	switch view.function {
	case "accountRouteCmd":
		// The earlier comparisons configure flags. Route actions follow account resolution.
		actions := cliComparisons(cliAfterAccount(body), "verb", token.EQL)
		return s.mirrored(view, cliComparisons(body, view.selector, view.op), actions)
	case "managedHooksCmd":
		return s.mirrored(view, cliComparisons(body, view.selector, view.op), cliSwitchCases(body, "action"))
	case "memoryCurateAutoService":
		switches := cliSwitches(body, view.selector)
		if len(switches) != 2 {
			site := s.site(fn.Pos())
			return nil, fatal("dispatcher shape", "CLI dispatcher %s requires an acceptance switch and an action switch at %s:%d", view.function, site.File, site.Line)
		}
		return s.mirrored(view, cliCases(switches[0]), cliCases(switches[1]))
	}
	if view.op == token.ILLEGAL {
		return s.operations(view, cliSwitchCases(body, view.selector))
	}
	return s.operations(view, cliComparisons(body, view.selector, view.op))
}

func cliScope(body []ast.Stmt, condition string) []ast.Stmt {
	for _, statement := range body {
		if branch, ok := statement.(*ast.IfStmt); ok && cliExpression(branch.Cond) == condition {
			return branch.Body.List
		}
	}
	return nil
}

func cliAfterAccount(body []ast.Stmt) []ast.Stmt {
	for i, statement := range body {
		if assignment, ok := statement.(*ast.AssignStmt); ok && slices.ContainsFunc(assignment.Lhs, func(lhs ast.Expr) bool {
			return cliExpression(lhs) == "acct"
		}) {
			return body[i+1:]
		}
	}
	return nil
}

func cliSwitchCases(body []ast.Stmt, selector string) []ast.Expr {
	var result []ast.Expr
	for _, sw := range cliSwitches(body, selector) {
		result = append(result, cliCases(sw)...)
	}
	return result
}

func cliComparisons(body []ast.Stmt, selector string, op token.Token) []ast.Expr {
	var result []ast.Expr
	for _, statement := range body {
		switch statement := statement.(type) {
		case *ast.IfStmt:
			result = append(result, cliOperands(statement.Cond, selector, op)...)
		case *ast.ReturnStmt:
			for _, expr := range statement.Results {
				result = append(result, cliOperands(expr, selector, op)...)
			}
		}
	}
	return result
}

func cliOperands(expr ast.Expr, selector string, op token.Token) []ast.Expr {
	binary, ok := ast.Unparen(expr).(*ast.BinaryExpr)
	if !ok {
		return nil
	}
	switch {
	case binary.Op == op && cliExpression(binary.X) == selector:
		return []ast.Expr{binary.Y}
	case binary.Op == token.LOR && op == token.NEQ:
		// The arity check is the only non-verb arm of an acceptance guard.
		switch cliExpression(binary.X) {
		case "len(args) == 0", "len(args) < 2":
			return cliOperands(binary.Y, selector, op)
		}
	case binary.Op == token.LAND && op == token.NEQ, binary.Op == token.LOR && op == token.EQL:
		left := cliOperands(binary.X, selector, op)
		right := cliOperands(binary.Y, selector, op)
		if len(left) != 0 && len(right) != 0 {
			return append(left, right...)
		}
	}
	return nil
}

func (s cliSource) operations(view cliView, expressions []ast.Expr) ([]Operation, error) {
	var result []Operation
	seen := make(map[string]Site)
	for _, expr := range expressions {
		site := s.site(expr.Pos())
		literal, ok := expr.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			if view.function == "" {
				return nil, errors.New("dispatch case is not a string literal")
			}
			return nil, fatal("dispatcher shape", "CLI dispatcher %s declares a nonliteral verb at %s:%d", view.function, site.File, site.Line)
		}
		name, err := strconv.Unquote(literal.Value)
		if err != nil {
			return nil, fmt.Errorf("invalid or duplicate dispatch spelling %q", literal.Value)
		}
		if name == "" || strings.ContainsFunc(name, unicode.IsSpace) {
			return nil, fatal("separator in part", "CLI dispatch part %q is empty or contains whitespace at %s:%d\ninvalid or duplicate dispatch spelling %q", name, site.File, site.Line, literal.Value)
		}
		key := name
		if view.prefix != "" {
			key = view.prefix + " " + name
		}
		if first, ok := seen[key]; ok {
			return nil, fatal("ambiguous", "ambiguous CLI %q at %s:%d\ninvalid or duplicate dispatch spelling %q (first declared at %s:%d)", key, site.File, site.Line, literal.Value, first.File, first.Line)
		}
		seen[key] = site
		result = append(result, Operation{Key: key, Sites: []Site{site}})
	}
	return result, nil
}

func (s cliSource) mirrored(view cliView, guard, action []ast.Expr) ([]Operation, error) {
	accepted, err := s.operations(view, guard)
	if err != nil {
		return nil, err
	}
	implemented, err := s.operations(view, action)
	if err != nil {
		return nil, err
	}
	var differences []string
	for _, op := range implemented {
		if !cliHasKey(accepted, op.Key) {
			site := op.Sites[0]
			differences = append(differences, fmt.Sprintf("stale CLI verb %q at %s:%d", op.Key, site.File, site.Line))
		}
	}
	for _, op := range accepted {
		if !cliHasKey(implemented, op.Key) {
			site := op.Sites[0]
			differences = append(differences, fmt.Sprintf("unclassified CLI %q at %s:%d", op.Key, site.File, site.Line))
		}
	}
	if len(differences) != 0 {
		return nil, fatal("dispatcher vocabulary", "CLI dispatcher %s acceptance differs from its actions\n%s", view.function, strings.Join(differences, "\n"))
	}
	return implemented, nil
}

func cliHasKey(operations []Operation, key string) bool {
	for _, operation := range operations {
		if operation.Key == key {
			return true
		}
	}
	return false
}
