// ctxguard.go enforces context propagation on outbound HTTP requests across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. It is independent of httpguard.go and bodyguard.go.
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

// KindNoContextRequest classifies a net/http.NewRequest call that omits
// context.Context propagation.
const KindNoContextRequest FindingKind = "http_new_request_without_context"

// CtxBaselineFilename is the shrink-only baseline for no-context request findings.
const CtxBaselineFilename = "noctx_request_baseline.json"

const ctxBaselineDescription = "Shrink-only baseline of net/http.NewRequest calls without context propagation in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Use http.NewRequestWithContext(ctx, ...) instead."

// ScanCtxFile parses a single Go source buffer and returns every
// net/http.NewRequest call that omits context propagation.
func ScanCtxFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanCtxAST(fset, relPath, file), nil
}

// ScanCtxExtensionsDir walks extensions/ under repoRoot and returns findings
// for all non-test Go files, mirroring ScanExtensionsDir's traversal rules.
func ScanCtxExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanCtxFile(rel, src)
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

// EvaluateCtxBaseline compares scanned findings against the baseline. Every
// over-baseline file is a blocking problem; a file that improved below its
// baseline is also blocking until the baseline is tightened so the allowance
// cannot silently become slack.
func EvaluateCtxBaseline(findings []Finding, baseline map[string]int) []string {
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
				"%s: found %d http.NewRequest call(s) without context, baseline allows %d (%s); use http.NewRequestWithContext(ctx, ...) instead",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_CTXGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, CtxBaselineFilename,
			))
		}
	}
	return problems
}

func scanCtxAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	aliases := map[string]bool{}
	dotImport := false
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != "net/http" {
			continue
		}
		if spec.Name == nil {
			aliases["http"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			dotImport = true
		default:
			aliases[spec.Name.Name] = true
		}
	}
	if len(aliases) == 0 && !dotImport {
		return nil
	}

	isHTTPPkg := func(expr ast.Expr) bool {
		ident, ok := expr.(*ast.Ident)
		return ok && ident.Obj == nil && aliases[ident.Name]
	}

	var findings []Finding
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if isHTTPPkg(fun.X) && fun.Sel.Name == "NewRequest" {
				findings = append(findings, Finding{
					File:   relPath,
					Line:   fset.Position(call.Pos()).Line,
					Kind:   KindNoContextRequest,
					Detail: "http.NewRequest omits context.Context; use http.NewRequestWithContext",
				})
			}
		case *ast.Ident:
			if dotImport && fun.Obj == nil && fun.Name == "NewRequest" {
				findings = append(findings, Finding{
					File:   relPath,
					Line:   fset.Position(call.Pos()).Line,
					Kind:   KindNoContextRequest,
					Detail: "http.NewRequest omits context.Context; use http.NewRequestWithContext",
				})
			}
		}
		return true
	})
	return findings
}
