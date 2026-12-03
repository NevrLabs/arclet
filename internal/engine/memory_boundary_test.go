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

func TestMemoryOutsideEngine(t *testing.T) {
	if _, found := reflect.TypeOf(Tool{}).FieldByName("memory"); found {
		t.Error("engine.Tool still owns standing-memory registration")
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
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				switch fn.Name.Name {
				case "validMemoryEntries", "decodeMemoryArgs", "changedMemory", "memoryImageOf":
					t.Errorf("engine/%s still defines %s", name, fn.Name.Name)
				}
			}
		}
	}
}
