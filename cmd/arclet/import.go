package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/importer"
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
	if errors.Is(err, engine.ErrInsecureTransport) {
		return err
	}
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

func importDefinitions(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("import definitions", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("from", "", "reviewed definitions snapshot")
	apply := flags.Bool("apply", false, "store inactive candidates in PostgreSQL")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *path == "" {
		return errors.New("usage: arclet import definitions --from DIR [--apply]")
	}
	s, err := importer.ReadDefinitions(ctx, *path)
	if err != nil {
		return err
	}
	mode := "dry-run"
	var added, existing int
	if *apply {
		path, err := socketPath(false)
		if err != nil {
			return errors.New("definition apply requires a private Arclet home")
		}
		pool, err := databasePool(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()
		added, existing, err = (&engine.Engine{Pool: pool}).ApplyDefinitions(ctx, filepath.Dir(path), s.Candidates)
		if err != nil {
			return err
		}
		mode = "snapshot"
	}
	counts := make(map[string]int)
	var candidates, refs []string
	for _, c := range s.Candidates {
		kind, id, state, n, omitted := c.Report()
		counts[kind]++
		candidates = append(candidates, fmt.Sprintf("%s %s %s %d\n", kind, id, state, n))
		for _, label := range omitted {
			refs = append(refs, fmt.Sprintf("%s d2:%s:%s\n", label, id, label))
		}
	}
	slices.Sort(candidates)
	slices.Sort(refs)
	var report strings.Builder
	fmt.Fprintf(&report, "%s: skills=%d memory=%d user=%d soul=%d providers_disabled=%d mcp_disabled=%d cron_disabled=%d skipped=%d\n",
		mode, counts["skill"], counts["memory"], counts["user"], counts["soul"], counts["provider"], counts["mcp"], counts["cron"], s.Skipped)
	for _, line := range append(candidates, refs...) {
		report.WriteString(line)
	}
	if *apply {
		fmt.Fprintf(&report, "applied: %d new, %d existing\n", added, existing)
	}
	_, err = io.WriteString(out, report.String())
	return err
}

func validHistoryRequest(request string) bool {
	return validID(request) || engine.HermesMessageID(request) > 0
}

// hermesLine renders an archive row. Admitted prompts cannot be empty;
// archive rows carry their own role label, never a synthetic user prompt.
func hermesLine(t turn) (string, bool) {
	if t.Prompt != "" || t.State != "done" || engine.HermesMessageID(t.Request) <= 0 {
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
