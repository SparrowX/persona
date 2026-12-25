Receive the owner's Health sentence into the inbox; delivery still follows the normal conversation approval path.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": [
    "client_id",
    "text"
  ],
  "properties": {
    "client_id": {
      "type": "string",
      "minLength": 8,
      "maxLength": 128,
      "pattern": "^[A-Za-z0-9._:-]{8,128}$"
    },
    "text": {
      "type": "string",
      "minLength": 1,
      "maxLength": 8192
    }
  }
}
```
