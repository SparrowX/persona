Close a Persona to-do when the user says it's done or asks. Personal items close at once; tasks or items with Agents need phone confirmation (idle Agents stop; denial changes nothing). Concerns: use concern_report. Close your own question (todo_ask_…) when answered in chat or superseded by later work. Say why in your reply.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string",
      "description": "the to-do's id (todo_…), as todo_list gives it"
    }
  }
}
```
