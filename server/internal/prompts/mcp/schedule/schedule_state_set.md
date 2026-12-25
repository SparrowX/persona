Stage this recurring run's replacement state note near its end. `run_key` is the 32-hex value after `call schedule_state_set with run_key` in the scheduled prompt, not the schedule run ID (`schedule_run_id`, `run_...`). `text` is the full state (up to 4096 UTF-8 bytes); keep cursors and reported results. The hub saves the draft after confirming success; otherwise later runs use the last saved note. An empty string clears it when saved.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["run_key", "text"],
  "properties": {
    "run_key": { "type": "string" },
    "text": { "type": "string" }
  }
}
```
