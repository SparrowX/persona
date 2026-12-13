package assistantwire

// CapabilityTodoUsage is advertised by managers that serve separate, owner-only usage and price reads.
const CapabilityTodoUsage = "todo_usage_v1"

const (
	// The Core Task client reads the same projection without fetching the legacy to-do list.
	RouteTaskUsage      = "GET /api/v1/tasks/{id}/usage"
	RouteTasksUsage     = "GET /api/v1/tasks/usage"
	RouteTodoUsage      = "GET /api/v1/todos/{id}/usage"
	RouteTodosUsage     = "GET /api/v1/todos/usage"
	RouteUsagePrices    = "GET /api/v1/usage/prices"
	RoutePutUsagePrices = "PUT /api/v1/usage/prices"
)

func init() {
	Routes = append(Routes, RouteTaskUsage, RouteTasksUsage, RouteTodoUsage, RouteTodosUsage, RouteUsagePrices, RoutePutUsagePrices)
}
