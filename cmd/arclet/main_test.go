package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestSocketPathUsesCleanHome(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "arclet")
	// The skipped component does not exist. Creation and lookup must both
	// use the same lexical path that Arclet uses for the socket.
	t.Setenv("ARCLET_HOME", base+"/unused/../arclet")
	for _, create := range []bool{true, false} {
		got, err := socketPath(create)
		if err != nil || got != filepath.Join(home, "gateway.sock") {
			t.Fatalf("socketPath(%t) = %q, %v", create, got, err)
		}
	}
	if err := os.Chmod(home, 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := socketPath(false); err == nil || got != "" {
		t.Fatal("socketPath accepted a non-private home")
	}
}

// Migrated read handlers don't access the pool directly. Other handlers
// still use it while their own read projections are migrated.
func TestReadHandlersDoNotAccessPool(t *testing.T) {
	for filename, remaining := range map[string]map[string]bool{
		"main.go":   {"readSessions": true, "readTurns": true, "readHistoryPage": true, "readLive": true, "openApproval": true},
		"doctor.go": {"writeStatus": true},
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filename, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !remaining[fn.Name.Name] {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					pkg, _ := sel.X.(*ast.Ident)
					if sel.Sel.Name == "Pool" || (pkg != nil &&
						(pkg.Name == "pgx" || pkg.Name == "engine" && sel.Sel.Name == "Connect")) {
						t.Errorf("%s: %s must not access PostgreSQL from HTTP", fset.Position(sel.Pos()), fn.Name.Name)
					}
				}
				return true
			})
			delete(remaining, fn.Name.Name)
		}
		if len(remaining) != 0 {
			t.Fatalf("read handlers moved in %s; update the ownership check for %v", filename, remaining)
		}
	}
}

func TestSessionDiscoveryHTTP(t *testing.T) {
	dsn := doctorTestDB(t, true)
	pool, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	e := &engine.Engine{Pool: pool}
	check := func(query string, wantStatus int, wantBody string) {
		t.Helper()
		rec := httptest.NewRecorder()
		readSessions(rec, httptest.NewRequest(http.MethodGet, "/sessions"+query, nil), e)
		if rec.Code != wantStatus || rec.Body.String() != wantBody {
			t.Fatalf("GET /sessions%s: got %d %q, want %d %q", query, rec.Code, rec.Body.String(), wantStatus, wantBody)
		}
		if wantStatus == http.StatusOK && rec.Header().Get("Content-Type") != "application/json" {
			t.Fatal("session page is not JSON")
		}
	}
	check("", http.StatusOK, "[]\n")
	pool.Close()
	check("?after=bad%2Fcursor", http.StatusBadRequest, "invalid session cursor\n")
	check("", http.StatusServiceUnavailable, "cannot list sessions\n")
}
