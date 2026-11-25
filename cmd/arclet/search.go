package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

const searchUsage = "search QUERY [--session ID] [--limit N]"

func runSearch(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || !engine.ValidSearchQuery(args[0]) {
		return errors.New("search requires a nonblank UTF-8 query of at most 256 bytes without NUL")
	}
	flags := flag.NewFlagSet("search", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // flag diagnostics can include untrusted input.
	session := flags.String("session", "", "exact session ID")
	limit := flags.Int("limit", engine.SearchDefaultLimit, "maximum hits")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return errors.New("usage: arclet " + searchUsage)
	}
	sessionSet := false
	flags.Visit(func(f *flag.Flag) { sessionSet = sessionSet || f.Name == "session" })
	if sessionSet && !validID(*session) {
		return errors.New("invalid session ID")
	}
	if *limit < 1 || *limit > engine.SearchMaxLimit {
		return errors.New("search limit must be 1–20")
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	socket, err := socketPath(false)
	if err != nil {
		return errors.New("search requires a private Arclet home owned by this user (mode 0700)")
	}
	pool, err := databasePool(ctx)
	if err != nil {
		return searchCommandError(ctx, err)
	}
	defer pool.Close()
	hits, err := engine.SearchHistory(ctx, pool, filepath.Dir(socket), args[0], *session, *limit)
	if err != nil || ctx.Err() != nil {
		return searchCommandError(ctx, err)
	}

	var output strings.Builder
	for _, hit := range hits {
		fmt.Fprintf(&output, "%s\t%s\t%s\n", searchField(hit.Session, false), searchField(hit.Request, false), searchField(hit.Excerpt, true))
	}
	if output.Len() == 0 {
		return nil
	}
	if _, err := io.WriteString(out, output.String()); err != nil {
		return errors.New("cannot write search results")
	}
	return nil
}

func searchCommandError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return engine.ErrSearchTimeout
	}
	if err == nil {
		return errors.New("search cancelled")
	}
	return err
}

// One physical line per hit, exactly three tab-separated fields. Quote
// escapes the excerpt's delimiters; identifiers have no quoting syntax.
func searchField(s string, excerpt bool) string {
	s = display(s)
	if excerpt {
		return strconv.Quote(s)
	}
	return strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\r', '\u2028', '\u2029':
			return -1
		}
		return r
	}, s)
}
