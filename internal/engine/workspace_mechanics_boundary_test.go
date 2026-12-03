package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestWorkspaceMechanicsOutsideEngine(t *testing.T) {
	if _, ok := reflect.TypeOf(Tool{}).FieldByName("write"); ok {
		t.Error("engine.Tool still carries workspace write registration")
	}
	entries, err := os.ReadDir(".")
	must(t, err)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		must(t, err)
		check := func(symbol string) {
			switch symbol {
			case "openWriteAt", "OpenWriteAt", "stampedSnapshot", "StampedSnapshot", "gitEntry", "writeStage", "WriteStage":
				t.Errorf("engine/%s still defines %s", name, symbol)
			}
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				check(d.Name.Name)
			case *ast.GenDecl:
				if d.Tok == token.TYPE {
					for _, spec := range d.Specs {
						check(spec.(*ast.TypeSpec).Name.Name)
					}
				}
			}
		}
	}
}
