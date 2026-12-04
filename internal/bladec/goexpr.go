package bladec

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	gotoken "go/token"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// exprScope is what an expression needs from the view around it.
type exprScope interface {
	// ident returns the operand of a name: a variable the view set, a field
	// of the view's data, or a value that Blade gives every view.
	ident(name string) (string, error)
	// root returns the operand of the view's data.
	root() string
	// local reports whether the view set a variable named name here.
	local(name string) bool
	// exposed reports whether name is exposed with blade.Expose, and
	// whether it has the member.
	exposed(name, member string) (exists, hasMember bool)
	// hasFunc reports whether views may call a function named name.
	hasFunc(name string) bool
}

// parseExpr parses a Go expression.
func parseExpr(src string) (ast.Expr, error) {
	n, err := parser.ParseExpr(src)
	if err != nil {
		return nil, syntaxError(err)
	}

	return n, nil
}

// parseArgs parses comma-separated Go expressions, such as a directive's
// arguments.
func parseArgs(src string) ([]ast.Expr, error) {
	if strings.TrimSpace(src) == "" {
		return nil, nil
	}
	n, err := parser.ParseExpr("_(" + src + ")")
	if err != nil {
		return nil, syntaxError(err)
	}
	c, ok := n.(*ast.CallExpr)
	if !ok || c.Ellipsis.IsValid() {
		return nil, fmt.Errorf("syntax error: expected values separated by commas")
	}

	return c.Args, nil
}

// parseStatements parses Go statements, as @go and @for have them, and
// returns the line of src that each statement starts on.
func parseStatements(src string) ([]ast.Stmt, []int, error) {
	fset := gotoken.NewFileSet()
	f, err := parser.ParseFile(fset, "", "package p\nfunc _() {\n"+src+"\n}", 0)
	if err != nil {
		var list scanner.ErrorList
		if errors.As(err, &list) && len(list) > 0 {
			return nil, nil, &stmtError{line: list[0].Pos.Line - 2, message: "syntax error: " + list[0].Msg}
		}

		return nil, nil, err
	}
	statements := f.Decls[0].(*ast.FuncDecl).Body.List
	lines := make([]int, len(statements))
	for i, statement := range statements {
		lines[i] = fset.Position(statement.Pos()).Line - 2
	}

	return statements, lines, nil
}

// A stmtError is a syntax error on a line of a block of statements.
type stmtError struct {
	line    int
	message string
}

func (e *stmtError) Error() string { return e.message }

func syntaxError(err error) error {
	var list scanner.ErrorList
	if errors.As(err, &list) && len(list) > 0 {
		return fmt.Errorf("syntax error: %s", list[0].Msg)
	}

	return err
}

// compileExpr compiles a Go expression into a template operand.
func compileExpr(src string, scope exprScope) (string, error) {
	n, err := parseExpr(src)
	if err != nil {
		return "", err
	}

	return (&emitter{scope: scope}).emit(n)
}

// emitter turns Go expressions into template operands.
type emitter struct {
	scope exprScope
}

func (e *emitter) emitAll(nodes []ast.Expr) ([]string, error) {
	operands := make([]string, len(nodes))
	for i, n := range nodes {
		operand, err := e.emit(n)
		if err != nil {
			return nil, err
		}
		operands[i] = operand
	}

	return operands, nil
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}

	return word + "s"
}

func call(fn string, operands ...string) string {
	if len(operands) == 0 {
		return "(" + fn + ")"
	}

	return "(" + fn + " " + strings.Join(operands, " ") + ")"
}

// booleans are the functions whose result is already a bool.
var booleans = []string{"not", "and", "or", "bladeTruthy", "bladeEq", "bladeLt", "bladeLe", "bladeGt", "bladeGe", "bladeIf"}

// truth returns operand as a condition: false for a zero value, an empty
// list or map, and an empty slot or attributes.
func truth(operand string) string {
	if operand == "true" || operand == "false" {
		return operand
	}
	for _, fn := range booleans {
		if strings.HasPrefix(operand, "("+fn+" ") {
			return operand
		}
	}

	return call("bladeTruthy", operand)
}

func quote(s string) string {
	return strconv.Quote(s)
}

func (e *emitter) emit(n ast.Expr) (string, error) {
	switch n := n.(type) {
	case *ast.BasicLit:
		return literal(n)
	case *ast.Ident:
		switch n.Name {
		case "true", "false", "nil":
			if !e.scope.local(n.Name) {
				return n.Name, nil
			}
		}

		return e.scope.ident(n.Name)
	case *ast.ParenExpr:
		return e.emit(n.X)
	case *ast.SelectorExpr:
		return e.selector(n)
	case *ast.CallExpr:
		return e.call(n)
	case *ast.IndexExpr:
		x, err := e.emit(n.X)
		if err != nil {
			return "", err
		}
		key, err := e.emit(n.Index)
		if err != nil {
			return "", err
		}

		return call("bladeIndex", x, key), nil
	case *ast.SliceExpr:
		return e.slice(n)
	case *ast.CompositeLit:
		return e.composite(n)
	case *ast.UnaryExpr:
		return e.unary(n)
	case *ast.BinaryExpr:
		return e.binary(n)
	case *ast.StarExpr:
		return "", fmt.Errorf("views read through pointers: write order.Customer, not (*order).Customer")
	case *ast.FuncLit:
		return "", fmt.Errorf("views can't declare functions: add the function to ViewFuncs")
	}

	return "", fmt.Errorf("%T isn't supported in Blade views", n)
}

func literal(n *ast.BasicLit) (string, error) {
	switch n.Kind {
	case gotoken.STRING:
		value, err := strconv.Unquote(n.Value)
		if err != nil {
			return "", err
		}

		return quote(value), nil
	case gotoken.INT, gotoken.FLOAT:
		return strings.ReplaceAll(n.Value, "_", ""), nil
	case gotoken.CHAR:
		return n.Value, nil
	}

	return "", fmt.Errorf("%s isn't supported in Blade views", n.Value)
}

// member returns the exposed name that x names, when it isn't a variable.
func (e *emitter) member(x ast.Expr, member string) (name string, ok bool, err error) {
	id, isIdent := x.(*ast.Ident)
	if !isIdent || e.scope.local(id.Name) {
		return "", false, nil
	}
	exists, has := e.scope.exposed(id.Name, member)
	if !exists {
		return "", false, nil
	}
	if !has {
		return "", false, fmt.Errorf("%s has no member %s", id.Name, member)
	}

	return id.Name, true, nil
}

func (e *emitter) selector(n *ast.SelectorExpr) (string, error) {
	name, ok, err := e.member(n.X, n.Sel.Name)
	if err != nil || ok {
		return call("bladeStatic", quote(name), quote(n.Sel.Name)), err
	}
	x, err := e.emit(n.X)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(x, "$") && !strings.HasPrefix(x, "(") {
		return "", fmt.Errorf("%s has no field %s", x, n.Sel.Name)
	}

	return x + "." + n.Sel.Name, nil
}

func (e *emitter) call(n *ast.CallExpr) (string, error) {
	if n.Ellipsis.IsValid() {
		return "", fmt.Errorf("views can't spread a list into arguments")
	}
	args, err := e.emitAll(n.Args)
	if err != nil {
		return "", err
	}
	switch fn := n.Fun.(type) {
	case *ast.Ident:
		return e.callName(fn.Name, args)
	case *ast.SelectorExpr:
		name, ok, err := e.member(fn.X, fn.Sel.Name)
		if err != nil {
			return "", err
		}
		if ok {
			return call("bladeStaticCall", append([]string{quote(name), quote(fn.Sel.Name)}, args...)...), nil
		}
		x, err := e.emit(fn.X)
		if err != nil {
			return "", err
		}

		return call("bladeCall", append([]string{x, quote(fn.Sel.Name)}, args...)...), nil
	}
	f, err := e.emit(n.Fun)
	if err != nil {
		return "", err
	}

	return call("call", append([]string{f}, args...)...), nil
}

// conversions are the conversions that views may write, as in int(x).
var conversions = map[string]bool{"string": true, "int": true, "int64": true, "float64": true}

// callName compiles a call of a function by name: a variable holding a
// function, a predeclared function, a view function, or a method of the
// view's data.
func (e *emitter) callName(name string, args []string) (string, error) {
	if e.scope.local(name) {
		return call("call", append([]string{"$" + name}, args...)...), nil
	}
	want := func(n int) error {
		if len(args) != n {
			return fmt.Errorf("%s takes %d %s, not %d", name, n, plural(n, "argument"), len(args))
		}

		return nil
	}
	switch {
	case name == "len":
		return call("bladeLen", args...), want(1)
	case name == "cond":
		return call("bladeCond", args...), want(3)
	case name == "or":
		if len(args) == 0 {
			return "", fmt.Errorf("or takes at least one argument")
		}

		return call("bladeOr", args...), nil
	case name == "print" || name == "printf":
		return call(name, args...), nil
	case conversions[name]:
		return call("bladeConvert", quote(name), firstOf(args)), want(1)
	case !strings.HasPrefix(name, "blade") && e.scope.hasFunc(name):
		return call(name, args...), nil
	case isExported(name):
		return call("bladeCall", append([]string{e.scope.root(), quote(name)}, args...)...), nil
	}

	return "", fmt.Errorf("undefined: %s: add the function to ViewFuncs, or expose it with blade.Expose", name)
}

func firstOf(args []string) string {
	if len(args) == 0 {
		return "nil"
	}

	return args[0]
}

func isExported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)

	return unicode.IsUpper(r)
}

func (e *emitter) slice(n *ast.SliceExpr) (string, error) {
	x, err := e.emit(n.X)
	if err != nil {
		return "", err
	}
	operands := []string{x}
	for i, bound := range []ast.Expr{n.Low, n.High, n.Max} {
		if bound == nil {
			if i == 0 && n.High != nil {
				operands = append(operands, "0")
			}
			continue
		}
		operand, err := e.emit(bound)
		if err != nil {
			return "", err
		}
		operands = append(operands, operand)
	}

	return call("slice", operands...), nil
}

// composite compiles M{...} and map literals into Blade arrays, which keep
// their keys in order, and slice literals into lists.
func (e *emitter) composite(n *ast.CompositeLit) (string, error) {
	var elem ast.Expr
	isMap := false
	switch t := n.Type.(type) {
	case *ast.Ident:
		isMap, elem = t.Name == "M", t
	case *ast.MapType:
		isMap, elem = true, t.Value
	case *ast.ArrayType:
		if t.Len != nil {
			return "", fmt.Errorf("views have slices, not arrays: write []T{…}")
		}
		elem = t.Elt
		values := make([]string, len(n.Elts))
		for i, elt := range n.Elts {
			if _, ok := elt.(*ast.KeyValueExpr); ok {
				return "", fmt.Errorf("a slice literal's items can't have indexes")
			}
			value, err := e.emit(typed(elt, elem))
			if err != nil {
				return "", err
			}
			values[i] = value
		}

		return call("bladeList", values...), nil
	}
	if !isMap {
		return "", fmt.Errorf("views have M{…}, map, and slice literals, not struct literals: build the value in Go")
	}
	pairs := make([]string, 0, 2*len(n.Elts))
	for _, elt := range n.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return "", fmt.Errorf("a map literal's items need keys, as in M{\"name\": value}")
		}
		key, err := e.emit(kv.Key)
		if err != nil {
			return "", err
		}
		value, err := e.emit(typed(kv.Value, elem))
		if err != nil {
			return "", err
		}
		pairs = append(pairs, key, value)
	}

	return call("bladeArray", pairs...), nil
}

// typed gives an item written {...} the type of its composite literal's
// items, as Go does.
func typed(item, elem ast.Expr) ast.Expr {
	if lit, ok := item.(*ast.CompositeLit); ok && lit.Type == nil {
		return &ast.CompositeLit{Type: elem, Elts: lit.Elts}
	}

	return item
}

func (e *emitter) unary(n *ast.UnaryExpr) (string, error) {
	if lit, ok := n.X.(*ast.BasicLit); ok && n.Op == gotoken.SUB && (lit.Kind == gotoken.INT || lit.Kind == gotoken.FLOAT) {
		value, err := literal(lit)

		return "-" + value, err
	}
	x, err := e.emit(n.X)
	if err != nil {
		return "", err
	}
	switch n.Op {
	case gotoken.NOT:
		return call("not", truth(x)), nil
	case gotoken.SUB:
		return call("bladeNeg", x), nil
	case gotoken.ADD:
		return x, nil
	}

	return "", fmt.Errorf("the %s operator isn't supported in Blade views", n.Op)
}

// binaries are the functions of the binary operators other than && and ||.
var binaries = map[gotoken.Token]string{
	gotoken.EQL: "bladeEq", gotoken.LSS: "bladeLt", gotoken.LEQ: "bladeLe", gotoken.GTR: "bladeGt", gotoken.GEQ: "bladeGe",
	gotoken.ADD: "bladeAdd", gotoken.SUB: "bladeSub", gotoken.MUL: "bladeMul", gotoken.QUO: "bladeDiv", gotoken.REM: "bladeMod",
}

func (e *emitter) binary(n *ast.BinaryExpr) (string, error) {
	l, err := e.emit(n.X)
	if err != nil {
		return "", err
	}
	r, err := e.emit(n.Y)
	if err != nil {
		return "", err
	}
	switch n.Op {
	case gotoken.LAND:
		return call("and", truth(l), truth(r)), nil
	case gotoken.LOR:
		return call("or", truth(l), truth(r)), nil
	case gotoken.NEQ:
		return call("not", call("bladeEq", l, r)), nil
	}
	fn, ok := binaries[n.Op]
	if !ok {
		return "", fmt.Errorf("the %s operator isn't supported in Blade views", n.Op)
	}

	return call(fn, l, r), nil
}

// stringLiteral returns the value of a Go string literal.
func stringLiteral(n ast.Expr) (string, bool) {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != gotoken.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)

	return value, err == nil
}
