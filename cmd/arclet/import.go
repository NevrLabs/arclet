package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/importer"
	"github.com/jackc/pgx/v5"
)

func importHermes(ctx context.Context, args []string, out io.Writer) error {
	usage := errors.New("usage: arclet import hermes --from PATH [--apply]")
	if len(args) == 0 || args[0] != "hermes" {
		return usage
	}
	flags := flag.NewFlagSet("import hermes", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("from", "", "standalone SQLite snapshot")
	apply := flags.Bool("apply", false, "write historical sessions to PostgreSQL")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || *path == "" {
		return usage
	}
	snapshot, err := importer.ReadHermes(ctx, *path)
	if err != nil {
		return err
	}
	s := snapshot.Summary
	mode := "dry-run"
	if *apply {
		mode = "snapshot"
	}
	if _, err := fmt.Fprintf(out, "%s: %d sessions, %d messages (%d titles, %d parent links, %d inert tool rows)\nskipped: %d invalid sessions, %d invalid messages, %d rewound messages, %d model-only messages\n",
		mode, s.Sessions, s.Messages, s.Titles, s.Parents, s.Tools, s.SkippedSessions, s.SkippedMessages, s.Rewound, s.ModelOnly); err != nil {
		return err
	}
	if !*apply {
		return nil
	}
	dsn := os.Getenv("ARCLET_DSN")
	if dsn == "" {
		return errors.New("set ARCLET_DSN to a dedicated PostgreSQL database")
	}
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer pool.Close()
	sessions, messages, err := snapshot.Apply(ctx, pool)
	if err != nil {
		return fmt.Errorf("after %d new sessions and %d new messages confirmed: %w", sessions, messages, err)
	}
	_, err = fmt.Fprintf(out, "applied: %d new sessions, %d new messages\n", sessions, messages)
	return err
}

const hermesRequestPrefix = "hermes:"

func hermesMessageID(request string) int64 {
	if raw, ok := strings.CutPrefix(request, hermesRequestPrefix); ok {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 && strconv.FormatInt(id, 10) == raw {
			return id
		}
	}
	return -1
}

func validHistoryRequest(request string) bool {
	return validID(request) || hermesMessageID(request) > 0
}

func historyRows(ctx context.Context, e *engine.Engine, session, request string) (pgx.Rows, error) {
	// ponytail: keep the existing bounded history view. Exact archived row
	// lookups need no cursor; add pagination when general history gets it.
	archivedID := hermesMessageID(request)
	if request == "" {
		archivedID = 0
	}
	return e.Pool.Query(ctx, `WITH native_turns AS (
		SELECT true AS native, t.id, s.request_id, left(coalesce(t.input->>'prompt', t.input #>> '{}'), 16384) AS prompt,
			t.state, coalesce(left(t.result->>'text', 65536), '') AS text, coalesce(t.result->>'error', '') AS error
		FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
		WHERE s.session_id=$1 AND t.kind IN ($2, $3) AND ($4='' OR s.request_id=$4)
		ORDER BY t.id DESC LIMIT 16
	), archive AS (
		SELECT false, source_id, 'hermes:' || source_id, '', 'done', 'Hermes ' || role || ': ' || body, ''
		FROM arclet_core.hermes_message WHERE session_id=$1 AND ($5::bigint=0 OR source_id=$5)
		ORDER BY source_id DESC LIMIT 16
	)
	SELECT request_id, prompt, state, text, error FROM (
		SELECT * FROM native_turns UNION ALL SELECT * FROM archive
	) AS turns ORDER BY native DESC, id DESC LIMIT 16`, session, engine.TurnKind, engine.MemoryKind, request, archivedID)
}

// hermesLine renders an archive row. Admitted prompts cannot be empty;
// archive rows carry their own role label, never a synthetic user prompt.
func hermesLine(t turn) (string, bool) {
	if t.Prompt != "" || t.State != "done" || hermesMessageID(t.Request) <= 0 {
		return "", false
	}
	return "[" + t.Request + "] " + display(t.Text), true
}

func showHermes(out io.Writer, t turn) bool {
	line, ok := hermesLine(t)
	if ok {
		fmt.Fprintln(out, line)
	}
	return ok
}
