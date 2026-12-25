Answer the WhatsApp /agent request this conversation was started for: `text` is posted as the user's quoted reply to the request in WhatsApp, followed by the configured AI reply footer (by default "🤖 AI 代答，仅供参考"); do not write the footer yourself. `request` is the request's id given in the first message. `final` (boolean, default `true`) controls whether this reply finishes the request. Usually call it once with `final: true` (or omitted), giving a concise, self-contained answer for the readers in that WhatsApp chat. For long work (async `task_plan` jobs, delegated agents, long-running background commands or monitors, waiting on CI) reply once with `final: false` to say what you started — this keeps the request open while work continues — then call `whatsapp_agent_reply` again with `final: true` (or omitted) once a meaningful update or the final result arrives. Never post every intermediate step. If this conversation handles multiple requests, make every reply self-contained and never refer readers to an earlier reply in another message.

```json
{
  "type": "object",
  "required": ["text", "request"],
  "additionalProperties": false,
  "properties": {
    "text": {
      "type": "string",
      "description": "Reply body to post to WhatsApp (do not include the AI footer; it is appended automatically)."
    },
    "request": {
      "type": "string",
      "description": "The request id given in the opening instructions."
    },
    "final": {
      "type": "boolean",
      "default": true,
      "description": "Whether this reply completes the request (default true). Pass false for an interim progress update while background work continues."
    }
  }
}
```
