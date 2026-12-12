{{if .Sota}}Find Agents, session IDs, and pending cards. Give ultracode Agents time to work.{{else}}Coding agents running on the user's computers (herdr) with state: needs_you (awaiting answer/approval), working, unread (finished, unseen), idle; done = finished in last 24h; muted = muted snapshot agents (both include work conclusion when known). Each line gives machine, session_id, project, title, last update and last message, plus launcher=, usage_limit (with resets_at when known; agent_switch moves it), and ultracode=on/off (omitted = unknown; on = multi-agent workflow, wait without nudging). Faster and more accurate than ssh + herdr. Output stays head+tail bounded (default 9000 bytes) with launcher health lines preserved at the end; paginate with offset/limit.

Indented lines show pending interactions: questions include interaction_id (interaction_answer); approvals are given in the app.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "properties": {
    "state": {
      "type": "string",
      "enum": ["active", "needs_you", "working", "unread", "idle", "done", "muted", "archived", "all"],
      "description": "{{if .Sota}}active: needs_you+working+unread (default); done: last 24h.{{else}}default active = needs_you+working+unread; done = 24h finished; muted = muted snapshot; archived = archived only; all = include archived{{end}}"
    },
    "machine": {
      "type": "string"
    },
    "query": {
      "type": "string",
      "description": "{{if .Sota}}Title, project, or directory.{{else}}filter by title / project / directory{{end}}"
    },
    "limit": {
      "type": "integer"
    },
    "offset": {
      "type": "integer"
    },
    "max_bytes": {
      "type": "integer",
      "default": 9000
    }
  }
}
```
