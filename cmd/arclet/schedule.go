package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

type schedulePayload struct {
	Session string `json:"session"`
	Name    string `json:"name"`
	Prompt  string `json:"prompt"`
	Cron    string `json:"cron,omitempty"`
	At      string `json:"at,omitempty"`
	TZ      string `json:"tz"`
}

func scheduleUsage() error {
	return errors.New("usage: arclet schedule add -session S -name N (-cron EXPR | -at RFC3339) [-tz ZONE] PROMPT… | " +
		"schedule list [-session S] | schedule pause ID | schedule resume ID | schedule rm ID")
}

func runSchedule(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return scheduleUsage()
	}
	client, err := gatewayClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	switch args[0] {
	case "add":
		return scheduleAdd(ctx, client, args[1:], out)
	case "list":
		fs := flag.NewFlagSet("list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		session := fs.String("session", "", "only this session")
		if fs.Parse(args[1:]) != nil || fs.NArg() > 0 {
			return scheduleUsage()
		}
		endpoint := "http://arclet/schedules"
		if *session != "" {
			if !validID(*session) {
				return errors.New("invalid session")
			}
			endpoint += "?session=" + url.QueryEscape(*session)
		}
		var list []engine.Schedule
		if err := scheduleExchange(ctx, client, http.MethodGet, endpoint, nil, &list); err != nil {
			return err
		}
		for _, s := range list {
			state, when := "enabled", "@"+s.NextRun.Format(time.RFC3339)
			switch {
			case s.Done:
				state = "done"
			case !s.Enabled:
				state = "paused"
			}
			if s.Cron != "" {
				when = s.Cron
			}
			fmt.Fprintf(out, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Session, s.Name, state, when, s.TZ,
				s.NextRun.In(scheduleZone(s.TZ)).Format("2006-01-02 15:04"), display(s.Prompt))
		}
		return nil
	case "pause", "resume", "rm":
		if len(args) != 2 {
			return scheduleUsage()
		}
		if _, err := strconv.ParseUint(args[1], 10, 63); err != nil {
			return errors.New("schedule ID must be a positive number")
		}
		var done struct {
			ID int64 `json:"id"`
		}
		if err := scheduleExchange(ctx, client, http.MethodPost,
			"http://arclet/schedule/"+args[1]+"/"+args[0], nil, &done); err != nil {
			return err
		}
		word := map[string]string{"pause": "paused", "resume": "enabled", "rm": "removed"}[args[0]]
		fmt.Fprintf(out, "schedule %d %s\n", done.ID, word)
		return nil
	}
	return scheduleUsage()
}

func scheduleAdd(ctx context.Context, client *http.Client, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	session := fs.String("session", "", "target session")
	name := fs.String("name", "", "name, unique per session")
	expr := fs.String("cron", "", "5-field cron in the schedule's timezone")
	at := fs.String("at", "", "one-shot time, RFC3339")
	tz := fs.String("tz", "", "IANA timezone, e.g. Asia/Jakarta (default UTC)")
	if fs.Parse(args) != nil || fs.NArg() == 0 {
		return scheduleUsage()
	}
	prompt := strings.Join(fs.Args(), " ")
	if !validID(*session) || !validID(*name) {
		return errors.New("session and name must be 1-64 letters, digits, underscores or dashes")
	}
	switch {
	case *expr == "" && *at == "":
		return errors.New("set -cron or -at")
	case *expr != "" && *at != "":
		return errors.New("set either -cron or -at, not both")
	}
	var added struct {
		ID int64 `json:"id"`
	}
	in := schedulePayload{Session: *session, Name: *name, Prompt: prompt, Cron: *expr, At: *at, TZ: *tz}
	if err := scheduleExchange(ctx, client, http.MethodPost, "http://arclet/schedule", &in, &added); err != nil {
		return err
	}
	fmt.Fprintf(out, "added schedule %d\n", added.ID)
	return nil
}

func scheduleExchange(ctx context.Context, client *http.Client, method, endpoint string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("gateway unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("gateway returned HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func scheduleZone(name string) *time.Location {
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

// addScheduleRoutes registers the schedule API on the gateway mux.
func addScheduleRoutes(mux *http.ServeMux, e *engine.Engine) {
	mux.HandleFunc("POST /schedule", func(w http.ResponseWriter, r *http.Request) {
		var p schedulePayload
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF ||
			!validID(p.Session) || !validID(p.Name) ||
			strings.TrimSpace(p.Prompt) == "" || len(p.Prompt) > engine.MaxPromptBytes ||
			strings.ContainsRune(p.Prompt, 0) {
			http.Error(w, "invalid schedule", http.StatusBadRequest)
			return
		}
		var at *time.Time
		if p.At != "" {
			t, err := time.Parse(time.RFC3339, p.At)
			if err != nil {
				http.Error(w, "invalid -at time", http.StatusBadRequest)
				return
			}
			at = &t
		}
		id, err := e.AddSchedule(r.Context(), p.Session, p.Name, p.Prompt, p.Cron, p.TZ, at)
		switch {
		case errors.Is(err, engine.ErrDuplicateSchedule):
			http.Error(w, "schedule name already exists", http.StatusConflict)
		case errors.Is(err, engine.ErrInvalidSchedule):
			http.Error(w, "invalid schedule", http.StatusBadRequest)
		case err != nil:
			http.Error(w, "cannot add schedule", http.StatusServiceUnavailable)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]int64{"id": id})
		}
	})
	mux.HandleFunc("GET /schedules", func(w http.ResponseWriter, r *http.Request) {
		query, err := url.ParseQuery(r.URL.RawQuery)
		session := query.Get("session")
		if err != nil || len(query) > 1 || (session != "" && !validID(session)) {
			http.Error(w, "invalid session filter", http.StatusBadRequest)
			return
		}
		list, err := e.Schedules(r.Context(), session)
		if err != nil {
			http.Error(w, "cannot list schedules", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	})
	for _, op := range []struct {
		path    string
		enabled bool
		del     bool
	}{
		{"/schedule/{id}/pause", false, false},
		{"/schedule/{id}/resume", true, false},
		{"/schedule/{id}/rm", false, true},
	} {
		op := op
		mux.HandleFunc("POST "+op.path, func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 63)
			if err != nil || id <= 0 {
				http.Error(w, "invalid schedule ID", http.StatusBadRequest)
				return
			}
			if op.del {
				err = e.DeleteSchedule(r.Context(), id)
			} else {
				err = e.SetSchedule(r.Context(), id, op.enabled)
			}
			switch {
			case errors.Is(err, engine.ErrNoSchedule):
				http.NotFound(w, r)
			case errors.Is(err, engine.ErrScheduleDone):
				http.Error(w, "one-shot schedule already fired", http.StatusConflict)
			case err != nil:
				http.Error(w, "cannot update schedule", http.StatusServiceUnavailable)
			default:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]int64{"id": id})
			}
		})
	}
}
