Submit an aggregate workout report with deterministic idempotent receipt handling.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": [
    "id",
    "start",
    "end"
  ],
  "properties": {
    "id": {
      "type": "string",
      "minLength": 1,
      "maxLength": 128
    },
    "title": {
      "type": "string",
      "maxLength": 200
    },
    "activity": {
      "type": "string",
      "maxLength": 80
    },
    "source": {
      "type": "string",
      "maxLength": 256
    },
    "start": {
      "type": "string",
      "format": "date-time"
    },
    "end": {
      "type": "string",
      "format": "date-time"
    },
    "enabled_at": {
      "type": "string",
      "format": "date-time"
    },
    "duration": {
      "type": "number",
      "minimum": 0
    },
    "distance": {
      "type": "number",
      "minimum": 0
    },
    "energy": {
      "type": "number",
      "minimum": 0
    },
    "elevation_gain": {
      "type": "number",
      "minimum": 0
    },
    "heart_rate_avg": {
      "type": "number",
      "minimum": 0,
      "maximum": 300
    },
    "heart_rate_max": {
      "type": "number",
      "minimum": 0,
      "maximum": 300
    },
    "heart_rate": {
      "type": "array",
      "maxItems": 10080,
      "items": {
        "type": "object",
        "required": ["minute", "bpm"],
        "properties": {
          "minute": {
            "type": "integer",
            "minimum": 0
          },
          "bpm": {
            "type": "number",
            "minimum": 0,
            "maximum": 300
          }
        },
        "additionalProperties": false
      }
    },
    "splits": {
      "type": "array",
      "maxItems": 1000,
      "items": {
        "type": "object",
        "required": ["km", "seconds"],
        "properties": {
          "km": {
            "type": "integer",
            "minimum": 1
          },
          "seconds": {
            "type": "number",
            "minimum": 0
          }
        },
        "additionalProperties": false
      }
    },
    "timezone": {
      "type": "string",
      "maxLength": 64
    }
  }
}
```
