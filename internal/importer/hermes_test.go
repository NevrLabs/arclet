package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// fixture writes a standalone WAL-mode SQLite file (as a clean Hermes backup is)
// with the given DDL and statements.
func fixture(t *testing.T, ddl string, stmts ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append([]string{"PRAGMA journal_mode=WAL", ddl}, stmts...) {
		if _, err := db.Exec(s); err != nil {
			db.Close()
			t.Fatalf("%s: %v", s, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{"-wal", "-shm"} {
		os.Remove(path + side)
	}
	return path
}

const modern = `CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT, parent_session_id TEXT, started_at REAL NOT NULL, ended_at REAL, end_reason TEXT);
CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT, tool_calls TEXT,
	timestamp REAL NOT NULL, _compressed_summary INTEGER NOT NULL DEFAULT 0, active INTEGER NOT NULL DEFAULT 1,
	compacted INTEGER NOT NULL DEFAULT 0, display_kind TEXT, display_metadata TEXT)`

func read(t *testing.T, path string) (*Snapshot, error) {
	t.Helper()
	return ReadHermes(context.Background(), path)
}

func TestScaffoldRowsNeverImported(t *testing.T) {
	path := fixture(t, modern, `INSERT INTO sessions(id, started_at) VALUES ('s', 1)`,
		`INSERT INTO messages(id, session_id, role, content, timestamp, _compressed_summary, display_kind, display_metadata) VALUES
		(1,'s','user','hello',1,0,NULL,NULL),
		(2,'s','assistant','hi',2,0,NULL,'{"other":1}'),
		(3,'s','user','[CONTEXT COMPACTION] memory is ALWAYS authoritative',3,1,NULL,NULL),
		(4,'s','assistant','hidden scaffold',4,0,'hidden',NULL),
		(5,'s','user','model only',5,0,NULL,'{"model_only": true}'),
		(6,'s','assistant','double encoded',6,0,NULL,'"{\"model_only\": 1}"'),
		(7,'s','user','unreadable metadata',7,0,NULL,'{not json'),
		(8,'s','user','output parts',8,0,NULL,NULL)`,
		`UPDATE messages SET content = char(0) || 'json:[{"type":"output_text","text":"kept"}]' WHERE id = 8`)
	s, err := read(t, path)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range s.sessions["s"].messages {
		texts = append(texts, m.Text)
	}
	if got := strings.Join(texts, "|"); got != "hello|hi|kept" || s.ModelOnly != 5 {
		t.Fatalf("imported %q with %d model-only skips", got, s.ModelOnly)
	}
}

func TestOlderStoreWithoutLaterColumns(t *testing.T) {
	path := fixture(t, `CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT, parent_session_id TEXT, started_at REAL NOT NULL, ended_at REAL, end_reason TEXT);
		CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT, tool_calls TEXT, timestamp REAL NOT NULL)`,
		`INSERT INTO sessions(id, started_at) VALUES ('s', 1)`,
		`INSERT INTO messages(session_id, role, content, timestamp) VALUES ('s','user','a',1), ('s','assistant','b',2)`)
	s, err := read(t, path)
	if err != nil || s.Messages != 2 || !s.sessions["s"].messages[0].Replay || !s.sessions["s"].messages[1].Replay {
		t.Fatalf("older store: %v %+v", err, s)
	}
}

func TestRefusesUnsafeSources(t *testing.T) {
	good := fixture(t, modern, `INSERT INTO sessions(id, started_at) VALUES ('s', 1)`)
	dir := t.TempDir()
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo.db")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	pending := fixture(t, modern)
	if err := os.WriteFile(pending+"-wal", []byte("uncommitted"), 0o600); err != nil {
		t.Fatal(err)
	}
	journal := fixture(t, modern)
	if err := os.WriteFile(journal+"-journal", []byte("hot"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"symlink": link, "FIFO": fifo, "pending WAL": pending, "hot journal": journal, "empty": empty, "missing": filepath.Join(dir, "none")} {
		if _, err := read(t, path); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := read(t, good); err != nil {
		t.Fatalf("clean WAL-mode backup refused: %v", err)
	}
}

func TestRunLimits(t *testing.T) {
	rows := func(n int, sel string) string {
		return `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ` + strconv.Itoa(n) + `) ` + sel
	}
	for name, stmts := range map[string][]string{
		"sessions": {rows(maxSessions+1, `INSERT INTO sessions(id, started_at) SELECT 's'||i, 1 FROM n`)},
		"messages": {`INSERT INTO sessions(id, started_at) VALUES ('s', 1)`,
			rows(maxMessages+1, `INSERT INTO messages(session_id, role, content, timestamp) SELECT 's', 'user', 'x', i FROM n`)},
		"transcript": {`INSERT INTO sessions(id, started_at) VALUES ('s', 1)`,
			rows(maxTotal/maxText+1, `INSERT INTO messages(session_id, role, content, timestamp) SELECT 's', 'user', replace(hex(zeroblob(8192)), '0', 'x'), i FROM n`)},
	} {
		if _, err := read(t, fixture(t, modern, stmts...)); err == nil || !strings.Contains(err.Error(), "limit") {
			t.Errorf("%s limit: %v", name, err)
		}
	}
}
