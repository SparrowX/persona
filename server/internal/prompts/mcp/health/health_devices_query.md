Read one explicitly selected Health phone's availability, summaries, records, changes or workouts.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "device_id": {
      "type": "string",
      "maxLength": 128
    },
    "kind": {
      "type": "string",
      "enum": [
        "status",
        "summaries",
        "records",
        "changes",
        "workouts"
      ]
    },
    "types": {
      "type": "array",
      "items": {
        "type": "string"
      }
    },
    "start": {
      "type": "string",
      "format": "date-time"
    },
    "end": {
      "type": "string",
      "format": "date-time"
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 200
    },
    "cursor": {
      "type": "string",
      "maxLength": 1024
    }
  }
}
```
