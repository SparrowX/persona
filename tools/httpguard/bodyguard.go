// bodyguard.go enforces bounded reads of HTTP request/response bodies across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. It is independent of the outbound HTTP client guard in httpguard.go.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// KindUnboundedBodyRead classifies an io.ReadAll call on an HTTP body that has
// no size bound in the expression.
const KindUnboundedBodyRead FindingKind = "unbounded_http_body_readall"

// BodyBaselineFilename is the shrink-only baseline for body read findings.
const BodyBaselineFilename = "unbounded_readall_baseline.json"

const bodyBaselineDescription = "Shrink-only baseline of unbounded io.ReadAll calls on HTTP request/response bodies in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Wrap bodies with ext.ReadBounded, io.LimitReader, or http.MaxBytesReader."

// bodyFieldState tracks how a receiver's Body field was most recently assigned.
type bodyFieldState int

const (
	bodyFieldUnbounded bodyFieldState = iota
	bodyFieldBounded
	bodyFieldReplaced // assigned a non-HTTP-body reader (e.g. bytes.NewReader)
)

type bodyOriginKind int

const (
	bodyOriginOther bodyOriginKind = iota
	bodyOriginBody
	bodyOriginBounded
)

type bodyOrigin struct {
	kind    bodyOriginKind
	bodyKey string
}

// bodyFlow is the per-file source-order analyzer. It tracks direct *.Body
// selectors, local aliases of them, and bounded reassignment of Body fields.
type bodyFlow struct {
	fset    *token.FileSet
	relPath string

	ioAliases     map[string]bool
	ioutilAliases map[string]bool
	httpAliases   map[string]bool
	extAliases    map[string]bool
	dotIO         bool
	dotIoutil     bool
	dotHTTP       bool
	dotExt        bool
	findings      []Finding
	scopes        []map[string]bodyOrigin
	fieldState    map[string]bodyFieldState
}

// ScanBodyFile parses a single Go source buffer and returns every unbounded
// HTTP body ReadAll finding.
func ScanBodyFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanBodyAST(fset, relPath, file), nil
}

// ScanBodyExtensionsDir walks extensionsDir under repoRoot and returns
// findings for all non-test Go files, mirroring ScanExtensionsDir's rules.
func ScanBodyExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []Finding
	checked := 0
	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		checked++
		fileFindings, err := ScanBodyFile(rel, src)
		if err != nil {
			return err
		}
		findings = append(findings, fileFindings...)
		return nil
	})
	if err != nil {
		return nil, checked, err
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Kind < findings[j].Kind
	})
	return findings, checked, nil
}

// EvaluateBodyBaseline compares scanned findings against the baseline. Every
// over-baseline file is a blocking problem; a file that improved below its
// baseline is also blocking until the baseline is tightened so the allowance
// cannot silently become slack.
func EvaluateBodyBaseline(findings []Finding, baseline map[string]int) []string {
	actual := CountByFile(findings)
	byFile := make(map[string][]Finding)
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}

	seen := make(map[string]bool, len(actual)+len(baseline))
	var files []string
	for f := range actual {
		seen[f] = true
		files = append(files, f)
	}
	for f := range baseline {
		if !seen[f] {
			files = append(files, f)
		}
	}
	slices.Sort(files)

	var problems []string
	for _, file := range files {
		got := actual[file]
		limit := baseline[file]
		switch {
		case got > limit:
			var details []string
			for _, f := range byFile[file] {
				details = append(details, f.String())
			}
			problems = append(problems, fmt.Sprintf(
				"%s: found %d unbounded HTTP body ReadAll call(s), baseline allows %d (%s); bound the reader with ext.ReadBounded, io.LimitReader, or http.MaxBytesReader before io.ReadAll",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_BODYGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, BodyBaselineFilename,
			))
		}
	}
	return problems
}

func scanBodyAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	flow := &bodyFlow{
		fset:          fset,
		relPath:       relPath,
		ioAliases:     map[string]bool{},
		ioutilAliases: map[string]bool{},
		httpAliases:   map[string]bool{},
		extAliases:    map[string]bool{},
		fieldState:    map[string]bodyFieldState{},
		scopes:        []map[string]bodyOrigin{map[string]bodyOrigin{}},
	}
	flow.collectImports(file)

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				flow.walk(d.Body)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, value := range vs.Values {
					flow.walk(value)
				}
			}
		}
	}
	return flow.findings
}

func (f *bodyFlow) collectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch importPath {
		case "io":
			f.addAlias(alias, "io", &f.dotIO, f.ioAliases)
		case "io/ioutil":
			f.addAlias(alias, "ioutil", &f.dotIoutil, f.ioutilAliases)
		case "net/http":
			f.addAlias(alias, "http", &f.dotHTTP, f.httpAliases)
		case "github.com/nwverse/persona/sdk/go/ext":
			f.addAlias(alias, "ext", &f.dotExt, f.extAliases)
		}
	}
}

func (f *bodyFlow) addAlias(explicit, def string, dot *bool, aliases map[string]bool) {
	switch explicit {
	case ".":
		*dot = true
	case "_", "":
		if explicit == "" {
			aliases[def] = true
		}
	default:
		aliases[explicit] = true
	}
}

func (f *bodyFlow) pushScope() {
	f.scopes = append(f.scopes, map[string]bodyOrigin{})
}

func (f *bodyFlow) popScope() {
	f.scopes = f.scopes[:len(f.scopes)-1]
}

func (f *bodyFlow) lookup(name string) (bodyOrigin, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if origin, ok := f.scopes[i][name]; ok {
			return origin, true
		}
	}
	return bodyOrigin{}, false
}

func (f *bodyFlow) define(name string, origin bodyOrigin) {
	f.scopes[len(f.scopes)-1][name] = origin
}

func (f *bodyFlow) assign(name string, origin bodyOrigin) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if _, ok := f.scopes[i][name]; ok {
			f.scopes[i][name] = origin
			return
		}
	}
	f.scopes[len(f.scopes)-1][name] = origin
}

// walk traverses a node in source order, keeping block scopes and assignment
// state. It owns BlockStmt, AssignStmt and FuncLit so traversal order stays
// predictable.
func (f *bodyFlow) walk(n ast.Node) {
	ast.Inspect(n, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.BlockStmt:
			f.pushScope()
			for _, stmt := range x.List {
				f.walk(stmt)
			}
			f.popScope()
			return false
		case *ast.AssignStmt:
			f.handleAssign(x)
			return false
		case *ast.CallExpr:
			f.checkReadAll(x)
		case *ast.FuncLit:
			f.scanFuncLit(x)
			return false
		}
		return true
	})
}

func (f *bodyFlow) handleAssign(stmt *ast.AssignStmt) {
	// Calls in RHS are evaluated against the pre-assignment state.
	for _, rhs := range stmt.Rhs {
		f.walk(rhs)
	}
	for _, lhs := range stmt.Lhs {
		f.walk(lhs)
	}

	for i, lhs := range stmt.Lhs {
		var rhs ast.Expr
		if i < len(stmt.Rhs) {
			rhs = stmt.Rhs[i]
		}
		switch left := lhs.(type) {
		case *ast.Ident:
			origin := f.originOf(rhs)
			if stmt.Tok == token.DEFINE {
				f.define(left.Name, origin)
			} else {
				f.assign(left.Name, origin)
			}
		case *ast.SelectorExpr:
			if left.Sel.Name == "Body" {
				f.setBodyField(left, rhs)
			}
		}
	}
}

func (f *bodyFlow) setBodyField(sel *ast.SelectorExpr, rhs ast.Expr) {
	key := selectorKey(sel)
	switch {
	case rhs == nil:
		f.fieldState[key] = bodyFieldReplaced
	case f.isBoundedWrapper(rhs):
		f.fieldState[key] = bodyFieldBounded
	case isBodySelector(rhs):
		f.fieldState[key] = bodyFieldUnbounded
	default:
		// Assigned a different reader (bytes.NewReader, os.Open, ...): no
		// longer the HTTP body, so reads through it are not flagged.
		f.fieldState[key] = bodyFieldReplaced
	}
}

func (f *bodyFlow) originOf(expr ast.Expr) bodyOrigin {
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		return bodyOrigin{kind: bodyOriginBody, bodyKey: selectorKey(sel)}
	}
	if call, ok := expr.(*ast.CallExpr); ok && f.isBoundedWrapper(call) {
		return bodyOrigin{kind: bodyOriginBounded}
	}
	return bodyOrigin{kind: bodyOriginOther}
}

func (f *bodyFlow) checkReadAll(call *ast.CallExpr) {
	if !f.isReadAll(call.Fun) || len(call.Args) != 1 {
		return
	}
	line := f.fset.Position(call.Pos()).Line
	arg := call.Args[0]

	if sel, ok := arg.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		switch f.fieldState[selectorKey(sel)] {
		case bodyFieldBounded, bodyFieldReplaced:
			return
		}
		f.addFinding(line, "io.ReadAll on "+selectorKey(sel)+" without a size limit")
		return
	}

	if ident, ok := arg.(*ast.Ident); ok {
		origin, found := f.lookup(ident.Name)
		if !found || origin.kind != bodyOriginBody {
			return
		}
		// The alias captures the reader value; field reassignment on the
		// receiver does not retroactively bound that value.
		f.addFinding(line, "io.ReadAll on alias "+ident.Name+" of "+origin.bodyKey+" without a size limit")
	}
}

func (f *bodyFlow) addFinding(line int, detail string) {
	f.findings = append(f.findings, Finding{
		File:   f.relPath,
		Line:   line,
		Kind:   KindUnboundedBodyRead,
		Detail: detail,
	})
}

func (f *bodyFlow) isReadAll(fun ast.Expr) bool {
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(fn, f.ioAliases, "ReadAll") ||
			f.isPkgSelector(fn, f.ioutilAliases, "ReadAll")
	case *ast.Ident:
		return (f.dotIO || f.dotIoutil) && fn.Name == "ReadAll" && fn.Obj == nil
	}
	return false
}

func (f *bodyFlow) isBoundedWrapper(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(fun, f.ioAliases, "LimitReader") ||
			f.isPkgSelector(fun, f.httpAliases, "MaxBytesReader") ||
			f.isPkgSelector(fun, f.extAliases, "ReadBounded")
	case *ast.Ident:
		if fun.Obj != nil {
			return false
		}
		return (f.dotIO && fun.Name == "LimitReader") ||
			(f.dotHTTP && fun.Name == "MaxBytesReader") ||
			(f.dotExt && fun.Name == "ReadBounded")
	}
	return false
}

func (f *bodyFlow) isPkgSelector(sel *ast.SelectorExpr, aliases map[string]bool, name string) bool {
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Obj == nil && aliases[ident.Name] && sel.Sel.Name == name
}

func (f *bodyFlow) scanFuncLit(lit *ast.FuncLit) {
	child := &bodyFlow{
		fset:          f.fset,
		relPath:       f.relPath,
		ioAliases:     f.ioAliases,
		ioutilAliases: f.ioutilAliases,
		httpAliases:   f.httpAliases,
		extAliases:    f.extAliases,
		dotIO:         f.dotIO,
		dotIoutil:     f.dotIoutil,
		dotHTTP:       f.dotHTTP,
		dotExt:        f.dotExt,
		fieldState:    map[string]bodyFieldState{},
		scopes:        []map[string]bodyOrigin{map[string]bodyOrigin{}},
	}
	child.walk(lit.Body)
	f.findings = append(f.findings, child.findings...)
}

func isBodySelector(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Body"
}

// selectorKey renders the receiver and field of a Body selector so equivalent
// expressions (r.Body, req.Body) keep their own guard state.
func selectorKey(sel *ast.SelectorExpr) string {
	return exprKey(sel.X) + ".Body"
}

func exprKey(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprKey(e.X) + "." + e.Sel.Name
	case *ast.ParenExpr:
		return exprKey(e.X)
	default:
		return "body"
	}
}
