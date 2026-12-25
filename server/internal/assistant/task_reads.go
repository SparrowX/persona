package assistant

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type taskReadProjection struct {
	summary      assistantwire.TaskSummary
	view         assistantwire.TodoSummary
	wait         *assistantwire.TodoWait
	nextChangeAt time.Time
	listed, own  bool // in this list; a concern or a question of the owner's, which a list without owner rows may leave out
}

func (s *Service) taskReadRoutes() {
	routes.Register(s.handle, s.tasksKernelEnabled, s.readTaskList, s.readTaskRevision, s.readTaskDetail, s.readTaskTimeline, s.todoRoundsHandler, s.todoImageHandler(writeTaskNotFound))
}

func (s *Service) tasksKernelEnabled(context.Context) bool { return true }

func (s *Service) taskManagerID() assistantwire.TaskManagerID {
	return assistantwire.TaskManagerID(cmp.Or(s.id, assistantwire.AssistantID))
}

func (s *Service) readTaskListProjection(ctx context.Context, cfg Settings) ([]listedTodo, todoProjection, error) {
	rows, err := s.collectTodoReadRows(ctx, false, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return nil, todoProjection{}, err
	}
	directions := s.todoDirectionLabels(ctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.observeTodoDirectionAliases(ctx, rows)
	s.populateTodoEffectiveDirections(rows, directions)
	now := s.todoViewNow()
	p := s.projectTodoReads(ctx, rows, now, s.todoSupersededFor(rows, now), cfg, false, false)
	if p.err != nil {
		return nil, todoProjection{}, p.err
	}
	applyTodoProjection(rows, p)
	tasks := rows[:0]
	for i, row := range rows {
		if p.tasks[i].listed {
			tasks = append(tasks, row)
		}
	}
	return tasks, p, nil
}

func taskConversationFields(row listedTodo) (string, string, string, string, string, string, string) {
	supervisor := ""
	if row.Supervision != nil {
		supervisor = row.Supervision.Supervisor
	}
	return row.ID, row.Origin, row.ConversationID, supervisor, row.DirectionID, row.EffectiveDirectionID, row.PartOf
}

func (s *Service) readTaskList(w http.ResponseWriter, r *http.Request) {
	page, err := assistantwire.ReadTaskPage(r.URL.Query())
	if err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, assistantwire.TaskPageErrorCode(err), err)
		return
	}
	ctx, role := ownerReadCloseCtx(assistantwire.WithOwnerRows(r.Context(), page.OwnerRows()), r), r.Header.Get(RoleHeader)
	ext := role == roleExtension
	cards := fullRole(r) // also when this page has not asked: the list is kept for the ones that do (TaskPage.CacheKey)
	var partial bool
	moves := s.tview.moves.Load() // before the kept list is checked: a build is given the runs that the check has read
	build := func(ctx context.Context) (routes.ListSnapshot, error) {
		cfg := s.todoListSettings(ctx)
		gen, writes := s.todoViewGen(), s.trevision.writes.Load()
		if !page.HasSearch() {
			ctx = records.WithHeaderOnly(ctx)
		}
		rows, p, err := s.readTaskListProjection(ctx, cfg)
		if err != nil {
			return routes.ListSnapshot{}, err
		}
		var revision string
		if ext {
			if rows, partial, err = s.extensionRows(ctx, rows, p); err != nil || partial {
				return routes.ListSnapshot{}, err
			}
		} else {
			if s.todoViewsSeen(gen, writes, p, nil) {
				s.todoViewDiffers()
			}
			if revision = s.taskListRevision(ctx, cfg, p, writes, moves); revision == "" {
				rejectTodoListCache(ctx)
			} else {
				observeTodoListInput(ctx, revision, func(ctx context.Context) string { return s.currentTaskRevision(ctx, cfg, moves) })
			}
		}
		related := map[string]bool(nil)
		if conversation := page.RelatedConversationID(); conversation != "" {
			related = todolist.RelatedConversationIDs(rows, conversation, taskConversationFields)
		}
		snapshot := routes.NewListSnapshot(len(rows), revision)
		shown := taskview.ShownTo(ext, rows, func(row listedTodo) string { return row.ID })
		for _, row := range rows {
			if related != nil && !related[row.ID] {
				continue
			}
			snapshot.Add(shown(*row.taskSummary), row.Title, row.Notes, taskview.Count)
			if cards && row.taskSummary.WaitsOnOwner() {
				snapshot.AddCard(s.waitingCard(ctx, row))
			}
		}
		return snapshot, nil
	}
	var snapshot routes.ListSnapshot
	if role != "" && role != roleFull {
		snapshot, err = build(ctx)
	} else {
		if _, scoped := ctx.Value(extensionReaderKey{}).(extensionGrant); !scoped {
			ctx = todolist.WithRunDeadline(ctx)
		}
		snapshot, err = s.todoListResponses.tasks.Read(ctx, s.todoListSource(ctx), page.CacheKey(), build)
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	if partial {
		taskRefusal().Refuse(w, false, true, nil)
		return
	}
	routes.ServeListPage(w, r, page, snapshot)
}

// currentTaskRevision is the revision of the task list as last worked out. A change of the runs that waits to be looked at
// (todoViewSettle) leaves it unknown, but not for a list built after that change: moves is tview's count of them before
// anything was read for that list.
func (s *Service) currentTaskRevision(ctx context.Context, cfg Settings, moves uint64) string {
	b := &s.tview
	b.mu.Lock()
	writes := s.trevision.writes.Load()
	views := make([][32]byte, 0, len(b.listed))
	stale := b.listed == nil || (len(b.machines) != 0 || b.rechecking) && moves != b.moves.Load()
	now := b.clock()
	for _, row := range b.listed {
		if row.task == ([32]byte{}) {
			continue
		}
		views = append(views, row.task)
		if !row.taskNextChangeAt.IsZero() && !now.Before(row.taskNextChangeAt) {
			stale = true
		}
	}
	b.mu.Unlock()
	return taskview.Revision(s.trevision.id(), writes, todoRevisionPrefsOf(cfg), stale, s.todoDirectionLabels(ctx, cfg), views)
}

func (s *Service) taskListRevision(ctx context.Context, cfg Settings, p todoProjection, writes, moves uint64) string {
	if p.taskListErr != nil || writes != s.trevision.writes.Load() {
		return ""
	}
	views := make([][32]byte, 0, len(p.tasks))
	for _, task := range p.tasks {
		if task.listed || task.own { // as todoViewsSeen: the lists with and without owner rows have one revision
			views = append(views, taskview.Fingerprint(task.summary))
		}
	}
	tag := taskview.Revision(s.trevision.id(), writes, todoRevisionPrefsOf(cfg), false, s.todoDirectionLabels(ctx, cfg), views)
	if tag == s.currentTaskRevision(ctx, cfg, moves) && writes == s.trevision.writes.Load() {
		return tag
	}
	return ""
}

func (s *Service) readTaskRevision(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskRevisionUnavailable, i18n.Err("assistant-task_reads.revision_unavailable"))
		return
	}
	cfg, _ := s.settingsLastGood(r.Context())
	routes.Revision(w, r, s.currentTaskRevision(r.Context(), cfg, 0)) // 0: the caller's list may be from before any change
}
