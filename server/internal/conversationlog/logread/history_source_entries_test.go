package logread

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoryPageStatementsArePrefixedBeforeQuery(t *testing.T) {
	path := filepath.Join("..", "..", "db", "conversation_history.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "readConversationPage" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "HistoryPageSQL" {
				found = true
			}
			return true
		})
	}
	if !found {
		t.Fatal("readConversationPage does not put the fixed source prefix on the final query")
	}
}

func TestHistoryPageEntryPointsCarryClosedSourceTags(t *testing.T) {
	assistant := filepath.Join("..", "..", "assistant")
	cases := []struct {
		file, function, source string
	}{
		{"durablehistory/conversation_history.go", "historyPage", "HistoryPageSourcePage"},
		{"durablehistory/conversation_history.go", "historyUserInputs", "HistoryPageSourceUserInputs"},
		{"durablehistory/conversation_history.go", "Handoff", "HistoryPageSourceHandoff"},
		{"durablehistory/quiet.go", "Stored", "HistoryPageSourceQuietStored"},
		{"logicalhistory/conversation_read.go", "storedPage", "HistoryPageSourceConversationRead"},
		{"autofresh/auto_fresh_segment.go", "ProbeMetrics", "HistoryPageSourceAutofresh"},
		{"logical_calls.go", "readPhysicalTailItems", "HistoryPageSourceTailItems"},
	}
	parsed := map[string]*ast.File{}
	for _, tc := range cases {
		path := filepath.Join(assistant, tc.file)
		file := parsed[path]
		if file == nil {
			var err error
			file, err = parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", tc.file, err)
			}
			parsed[path] = file
		}
		var body *ast.BlockStmt
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name.Name == tc.function {
				if body != nil {
					t.Fatalf("%s: %s declared more than once", tc.file, tc.function)
				}
				body = fn.Body
			}
		}
		if body == nil {
			t.Fatalf("%s: %s not found", tc.file, tc.function)
		}
		var wanted, other bool
		ast.Inspect(body, func(node ast.Node) bool {
			sel, ok := node.(*ast.SelectorExpr)
			if !ok || !strings.HasPrefix(sel.Sel.Name, "HistoryPageSource") {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "logread" {
				return true
			}
			if sel.Sel.Name == tc.source {
				wanted = true
			} else {
				other = true
			}
			return true
		})
		if !wanted || other {
			t.Errorf("%s: %s source tags wanted %s only (wanted=%v other=%v)", tc.file, tc.function, tc.source, wanted, other)
		}
	}
}
