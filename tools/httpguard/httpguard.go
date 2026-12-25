// Package httpguard enforces outbound HTTP safety invariants across top-level extensions/
// using Go's AST parser and a shrink-only baseline ratchet.
package httpguard

import (
	"encoding/json"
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

// FindingKind classifies an unprotected outbound HTTP usage found by the AST scanner.
type FindingKind string

const (
	KindMissingCheckRedirect FindingKind = "client_missing_check_redirect"
	KindDefaultClient        FindingKind = "http_default_client"
	KindDefaultHelper        FindingKind = "http_default_helper"
)

// Finding describes a single unprotected outbound HTTP call or client literal.
type Finding struct {
	File   string
	Line   int
	Kind   FindingKind
	Detail string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: %s (%s)", f.File, f.Line, f.Kind, f.Detail)
}

// Baseline is the on-disk shrink-only baseline JSON format.
type Baseline struct {
	Description string         `json:"description"`
	Files       map[string]int `json:"files"`
}

var skipDirs = map[string]bool{
	".git":         true,
	".venv":        true,
	"build":        true,
	"dist":         true,
	"node_modules": true,
	"testdata":     true,
	"vendor":       true,
	"venv":         true,
}

var defaultHelpers = map[string]bool{
	"Get":      true,
	"Head":     true,
	"Post":     true,
	"PostForm": true,
}

// ScanFile parses a single Go source buffer and returns every unprotected outbound HTTP finding.
func ScanFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanAST(fset, relPath, file), nil
}

// ScanExtensionsDir walks extensionsDir under repoRoot and returns findings for all non-test Go files.
func ScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanFile(rel, src)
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

// CountByFile aggregates findings per repository-relative file path.
func CountByFile(findings []Finding) map[string]int {
	counts := make(map[string]int)
	for _, f := range findings {
		counts[f.File]++
	}
	return counts
}

// EvaluateBaseline checks scanned findings against baseline counts. Any file exceeding its
// baseline limit (unlisted files allow 0) produces a blocking problem; files that improved
// below their baseline are returned as non-blocking notices so contributors can tighten the
// baseline without causing merge conflicts on unrelated cleanup PRs.
func EvaluateBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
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
				"%s: found %d unprotected outbound HTTP usage(s), baseline allows %d (%s); use ext.NewSafeHTTPClient, ext.CloneNoRedirectClient, or set CheckRedirect: ext.NoRedirectCheck",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten tools/httpguard/outbound_http_baseline.json with UPDATE_HTTPGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got,
			))
		}
	}
	return problems, notices
}

// EvaluateBaselineDelta enforces the shrink-only ratchet on the baseline file itself:
// compared to a prior baseline, counts may stay equal or decrease and entries may be removed,
// but no existing count may rise and no new file may be added.
func EvaluateBaselineDelta(prev, next map[string]int) []string {
	var files []string
	for f := range next {
		files = append(files, f)
	}
	slices.Sort(files)

	var problems []string
	for _, file := range files {
		if next[file] > prev[file] {
			problems = append(problems, fmt.Sprintf(
				"%s: shrink-only baseline may not rise from %d to %d",
				file, prev[file], next[file],
			))
		}
	}
	return problems
}

// LoadBaseline parses a baseline JSON file.
func LoadBaseline(path string) (Baseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Baseline{}, err
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return Baseline{}, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	for file, n := range b.Files {
		if n <= 0 {
			return Baseline{}, fmt.Errorf("baseline %s: non-positive count %d for %s (delete clean entries instead)", path, n, file)
		}
	}
	return b, nil
}

func scanAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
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

	isHTTPClientType := func(expr ast.Expr) bool {
		switch t := expr.(type) {
		case *ast.SelectorExpr:
			return isHTTPPkg(t.X) && t.Sel.Name == "Client"
		case *ast.Ident:
			return dotImport && t.Obj == nil && t.Name == "Client"
		default:
			return false
		}
	}

	var findings []Finding
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			if isHTTPClientType(node.Type) && !hasNonNilCheckRedirect(node) {
				findings = append(findings, Finding{
					File:   relPath,
					Line:   fset.Position(node.Pos()).Line,
					Kind:   KindMissingCheckRedirect,
					Detail: "http.Client literal without non-nil CheckRedirect",
				})
			}
		case *ast.CallExpr:
			if ident, ok := node.Fun.(*ast.Ident); ok && ident.Obj == nil && ident.Name == "new" && len(node.Args) == 1 && isHTTPClientType(node.Args[0]) {
				findings = append(findings, Finding{
					File:   relPath,
					Line:   fset.Position(node.Pos()).Line,
					Kind:   KindMissingCheckRedirect,
					Detail: "new(http.Client) without CheckRedirect",
				})
				return true
			}
			switch fun := node.Fun.(type) {
			case *ast.SelectorExpr:
				if isHTTPPkg(fun.X) && defaultHelpers[fun.Sel.Name] {
					findings = append(findings, Finding{
						File:   relPath,
						Line:   fset.Position(node.Pos()).Line,
						Kind:   KindDefaultHelper,
						Detail: "http." + fun.Sel.Name + " uses http.DefaultClient",
					})
				}
			case *ast.Ident:
				if dotImport && fun.Obj == nil && defaultHelpers[fun.Name] {
					findings = append(findings, Finding{
						File:   relPath,
						Line:   fset.Position(node.Pos()).Line,
						Kind:   KindDefaultHelper,
						Detail: "http." + fun.Name + " uses http.DefaultClient",
					})
				}
			}
		case *ast.SelectorExpr:
			if isHTTPPkg(node.X) && node.Sel.Name == "DefaultClient" {
				findings = append(findings, Finding{
					File:   relPath,
					Line:   fset.Position(node.Pos()).Line,
					Kind:   KindDefaultClient,
					Detail: "http.DefaultClient has no timeout or redirect guard",
				})
			}
		case *ast.Ident:
			if dotImport && node.Obj == nil && node.Name == "DefaultClient" {
				findings = append(findings, Finding{
					File:   relPath,
					Line:   fset.Position(node.Pos()).Line,
					Kind:   KindDefaultClient,
					Detail: "http.DefaultClient has no timeout or redirect guard",
				})
			}
		}
		return true
	})
	return findings
}

func hasNonNilCheckRedirect(lit *ast.CompositeLit) bool {
	if len(lit.Elts) == 0 {
		return false
	}
	keyed := false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyed = true
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "CheckRedirect" {
			continue
		}
		return !isNilIdent(kv.Value)
	}
	if keyed {
		return false
	}
	// Positional struct literal: net/http.Client fields are Transport, CheckRedirect, Jar, Timeout.
	return len(lit.Elts) >= 2 && !isNilIdent(lit.Elts[1])
}

func isNilIdent(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == "nil"
}
