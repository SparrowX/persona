package usage

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Host is the manager's device inventory, node connection, settings and HTTP mux.
type Host interface {
	platform.Base
	platform.Routes
}

type component struct {
	enabled func(context.Context) bool
	host    Host
	links   func(context.Context, string, func(machine, session, title string)) (bool, error)
	price   func(string) *proto.ModelPrice
	now     func() time.Time

	mu    sync.Mutex
	cache map[sessionKey]*entry
}

// Register installs one cache per manager. links visits the same active and released agents as the to-do detail.
func Register(h Host, enabled func(context.Context) bool, price func(string) *proto.ModelPrice, links func(context.Context, string, func(machine, session, title string)) (bool, error)) {
	c := &component{host: h, enabled: enabled, links: links, price: price, now: time.Now}
	c.routes()
}

func (c *component) routes() {
	owner := func(pattern string, serve http.HandlerFunc) {
		c.host.Handle(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !requestrole.OwnFullDevice(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
				return
			}
			serve(w, r)
		})
	}
	owner(assistantwire.RouteTaskUsage, routes.WithKernel(c.enabled, c.read))
	owner(assistantwire.RouteTasksUsage, routes.WithKernel(c.enabled, c.read))
	owner(assistantwire.RouteTodoUsage, c.read)
	owner(assistantwire.RouteTodosUsage, c.read)
	owner(assistantwire.RouteUsagePrices, c.prices)
	owner(assistantwire.RoutePutUsagePrices, c.prices)
}

func unavailable(w http.ResponseWriter) {
	apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
}

func badRequest(w http.ResponseWriter) {
	apierr.Write(w, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
}

const priceKey = "todo_usage.prices.v1"

func (c *component) table(ctx context.Context) (assistantwire.TodoUsagePriceTable, error) {
	var out assistantwire.TodoUsagePriceTable
	out.BuiltinDefault = rateOf(c.price("claude-opus-5-5"))
	if store := c.host.Store(); store != nil {
		if _, err := store.Setting(ctx, priceKey, &out.Prices); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (c *component) prices(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		var in *assistantwire.TodoUsagePrices
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || in == nil || !validPrices(*in) {
			badRequest(w)
			return
		}
		if store := c.host.Store(); store == nil || store.PutSetting(r.Context(), priceKey, in) != nil {
			unavailable(w)
			return
		}
	}
	table, err := c.table(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	apierr.WriteJSON(w, table)
}

type sessionKey struct {
	machine wireids.MachineID
	session wireids.SessionID
}

type taskLinks map[sessionKey]string

func (c *component) read(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ids := []string{id}
	if id == "" {
		ids = strings.Split(r.URL.Query().Get("ids"), ",")
		if len(ids) > 200 || slices.ContainsFunc(ids, func(v string) bool { return strings.TrimSpace(v) == "" }) {
			badRequest(w)
			return
		}
	}
	ctx := r.Context()
	tasks := make(map[string]taskLinks)
	all := make(map[sessionKey]bool)
	for _, tid := range ids {
		if tasks[tid] != nil {
			continue
		}
		links := make(taskLinks)
		ok, err := c.links(ctx, tid, func(machine, session, title string) {
			if machine == "" || session == "" {
				return
			}
			k := sessionKey{wireids.MachineID(machine), wireids.SessionID(session)}
			links[k] = title
			all[k] = true
		})
		if err != nil {
			unavailable(w)
			return
		}
		if ok {
			tasks[tid] = links
		}
	}
	if id != "" && tasks[id] == nil {
		if r.Pattern == assistantwire.RouteTaskUsage {
			apierr.WriteCode(w, http.StatusNotFound, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
			return
		}
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		return
	}
	table, err := c.table(ctx)
	if err != nil {
		unavailable(w)
		return
	}
	data := c.snapshots(ctx, all)
	prices := book{table: table, lookup: c.price, known: make(map[tier]price)}
	if id != "" {
		apierr.WriteJSON(w, prices.detail(id, tasks[id], data))
		return
	}
	out := assistantwire.TodoUsageList{Todos: make(map[string]assistantwire.TodoUsageSummary)}
	for tid, links := range tasks {
		out.Todos[tid] = prices.detail(tid, links, data).Summary
	}
	apierr.WriteJSON(w, out)
}
