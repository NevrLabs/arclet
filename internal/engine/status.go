package engine

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Status contains the runtime counts from one database statement.
type Status struct {
	Sessions         int
	Tasks            map[string]int
	OldestReadySecs  float64 // -1 when nothing is ready
	RunningAttempts  int
	EnabledSchedules int
	NextSchedule     *time.Time // nil when no schedule is enabled
}

// StatusTaskStates returns the reportable states in display order.
func StatusTaskStates() [6]string {
	return [6]string{"ready", "running", "sleeping", "waiting", "done", "faulted"}
}

var statusSQL = func() string {
	taskStates := StatusTaskStates()
	filters := make([]string, len(taskStates))
	for i, state := range taskStates {
		filters[i] = fmt.Sprintf("count(*) FILTER (WHERE state = '%s')", state)
	}
	return `SELECT
  (SELECT count(*) FROM arclet_core.session),
  (SELECT count(*) FROM arclet_core.attempt WHERE state = 'running'),
  (SELECT coalesce(extract(epoch FROM clock_timestamp() - min(created_at)), -1)
     FROM arclet_core.task WHERE state = 'ready'),
  (SELECT count(*) FROM arclet_core.schedule WHERE enabled),
  (SELECT min(next_run_at) FROM arclet_core.schedule WHERE enabled),
  ` + strings.Join(filters, ", ") + `
  FROM arclet_core.task`
}()

// ReadStatus reads the operator projection without changing runtime state.
func (e *Engine) ReadStatus(ctx context.Context) (Status, error) {
	var status Status
	var next sql.NullTime
	taskStates := StatusTaskStates()
	var counts [len(taskStates)]int
	dest := []any{&status.Sessions, &status.RunningAttempts, &status.OldestReadySecs, &status.EnabledSchedules, &next}
	for i := range counts {
		dest = append(dest, &counts[i])
	}
	if err := e.Pool.QueryRow(ctx, statusSQL).Scan(dest...); err != nil {
		return Status{}, err
	}
	status.Tasks = make(map[string]int)
	for i, state := range taskStates {
		if counts[i] > 0 {
			status.Tasks[state] = counts[i]
		}
	}
	if next.Valid {
		status.NextSchedule = &next.Time
	}
	return status, nil
}
