package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func extensionGlueNames(t *testing.T, pkg string, files map[string][]byte) []string {
	t.Helper()
	var names []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkg, name), files[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if pkg == "builtinext" {
			names = append(names, builtinextExports(file)...)
			continue
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, spec := range group.Specs {
				typ := spec.(*ast.TypeSpec)
				if typ.Name.Name == "Host" {
					names = append(names, modapiHostMethods(t, typ)...)
				}
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func builtinextExports(file *ast.File) []string {
	var exports []string
	record := func(kind string, name *ast.Ident) {
		if !name.IsExported() {
			return
		}
		entry := kind + " " + name.Name
		switch entry {
		case "type Program", "func AddProgram", "func ProgramOff", "func LookupProgram", "func ProgramUsage",
			"func RegisterStandard", "func StandardExtensions":
			return
		}
		exports = append(exports, entry)
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil {
				record("func", decl.Name)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if _, ok := spec.Type.(*ast.StructType); ok {
						if spec.Name.Name == "StandardExtension" {
							continue
						}
						record("struct", spec.Name)
					} else {
						record("type", spec.Name)
					}
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						record(decl.Tok.String(), name)
					}
				}
			}
		}
	}
	return exports
}

func modapiHostMethods(t *testing.T, decl *ast.TypeSpec) []string {
	t.Helper()
	host, ok := decl.Type.(*ast.InterfaceType)
	if !ok {
		t.Fatal("modapi.Host must declare its methods directly")
	}
	var methods []string
	for _, field := range host.Methods.List {
		if len(field.Names) == 0 {
			methods = append(methods, "embedded "+hostWidthTypeName(field.Type))
		} else {
			methods = append(methods, field.Names[0].Name)
		}
	}
	return methods
}

func TestExtensionGlueOnlyShrinks(t *testing.T) {
	mergeBase := domainMergeBase(t)
	for _, guard := range []struct{ pkg, baseline string }{
		{"modapi", "modapi_host.txt"},
		{"builtinext", "builtinext_providers.txt"},
	} {
		t.Run(guard.pkg, func(t *testing.T) {
			files := readRootGoFiles(t, filepath.Join(serverDir, "internal", guard.pkg))
			got := extensionGlueNames(t, guard.pkg, files)
			allowed := readList(t, guard.baseline)
			for _, name := range missing(got, allowed) {
				t.Errorf("internal/%s adds %s: use public sdk/go/* and generic standard built-in extension registration instead", guard.pkg, name)
			}
			for _, name := range missing(allowed, got) {
				t.Errorf("remove %s from testdata/%s so it cannot return", name, guard.baseline)
			}
			if base, ok := testdataAtBase(t, mergeBase, guard.baseline); ok {
				if added := missing(allowed, listLines(base)); len(added) > 0 {
					t.Errorf("testdata/%s adds %q: legacy extension glue may only shrink", guard.baseline, added)
				}
			}
		})
	}
}

func TestPlantedExtensionGlue(t *testing.T) {
	t.Run("Host", func(t *testing.T) {
		got := extensionGlueNames(t, "modapi", map[string][]byte{
			"host.go": []byte(`package modapi
type Host interface { Tasks() TaskPort; Weather() WeatherPort; ExtraPorts }
type Other interface { Unrelated() }`),
		})
		if added := missing(got, []string{"Tasks"}); !slices.Equal(added, []string{"Weather", "embedded ExtraPorts"}) {
			t.Fatalf("new Host ports: %q", added)
		}
	})
	t.Run("program APIs", func(t *testing.T) {
		got := extensionGlueNames(t, "builtinext", map[string][]byte{
			"program.go": []byte(`package builtinext
type Program func()
func AddProgram() {}
func ProgramOff() {}
func LookupProgram() {}
func ProgramUsage() {}`),
		})
		if len(got) != 0 {
			t.Fatalf("generic APIs counted as glue: %q", got)
		}
	})
	t.Run("providers", func(t *testing.T) {
		got := extensionGlueNames(t, "builtinext", map[string][]byte{
			"standard.go": []byte(`package builtinext
import "github.com/nwverse/persona/server/internal/moduleswitch"
type StandardExtension struct{}
func RegisterStandard(desc StandardExtension) {}
func StandardExtensions(switches moduleswitch.Set) []StandardExtension { return nil }`),
			"voice.go": []byte(`package builtinext; func ProvideVoice() {}`),
			"extra_windows.go": []byte(`package builtinext
type (Weather struct{}; WeatherView func(); WeatherAlias = Weather; private struct{})
type AddProgram struct{}
const WeatherID = "weather"
var privateValue, WeatherSource = 0, 1
func ProvideWeather() {}
func WeatherExtension() {}`),
			"fake_test.go": []byte(`package builtinext; func ProvideFake() {}`),
		})
		want := []string{"const WeatherID", "func ProvideWeather", "func WeatherExtension", "struct AddProgram",
			"struct Weather", "type WeatherAlias", "type WeatherView", "var WeatherSource"}
		if added := missing(got, []string{"func ProvideVoice"}); !slices.Equal(added, want) {
			t.Fatalf("new builtinext exports: got %q, want %q", added, want)
		}
	})
}
