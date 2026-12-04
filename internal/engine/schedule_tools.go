package engine

// G12 model-visible schedules (docs/plans/schedule-tool-design.md).
// Registration only: the handlers land in the next commit.

const (
	ScheduleCreateName = "schedule_create"
	ScheduleListName   = "schedule_list"
	ScheduleCancelName = "schedule_cancel"
)

// RegisterScheduleTools binds the three schedule tools in-process. The
// operator opts in with ARCLET_SCHEDULE_TOOLS=1.
func (e *Engine) RegisterScheduleTools() error { return nil }
