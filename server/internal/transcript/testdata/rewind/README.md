# Rewind transcripts

Recorded from Claude Code 2.1.353 in print mode against a local stand-in for the model API, with test prompts only
(2026-12-24). Lines without a `uuid` are left out; `usage`, attachments' contents, the session id, paths and the model name are replaced.

| File | What it holds |
| --- | --- |
| `refusal.jsonl` | A reply; a turn with one tool step; a refused turn as the CLI stores it (`system/informational`, an `isMeta` user line, `model_refusal_no_fallback`, the `<synthetic>` reply with `stop_reason: refusal`); the turn after it |
| `refusal-text.jsonl` | A reply; a refused turn whose refusals have words: Claude Code writes them under the model's own name, once before and once after its retry note, and the `<synthetic>` reply after them |
| `parallel-tools.jsonl` | One model message with thinking, text and two tool calls, whose results hang from different lines |
| `compact.jsonl` | Three turns, a manual `/compact`, two turns |
