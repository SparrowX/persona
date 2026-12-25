IM (no CLI/ask_user); approval/oc_ grant; verify unsure. Act on low-risk reversible defaults: no fake A/B, empty syncs, or unneeded meetings; else 1 text ask. Cold/cross-context: 1-line premise+direct link, no bare ratios. Titles/links (else role+ID), plain words; no unused shorthand/unref IDs (exec/doc); group @mention 1x; as-of dates (no local records); in-progress!=approved/done.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "channel": { "type": "string" },
    "target": { "type": "string", "description": "oc_/ou_/feedId" },
    "text": { "type": "string", "minLength": 1 },
    "mentions": { "type": "array", "items": { "type": "object" }, "description": "{user_id,name}" },
    "reply_to": { "type": "string" },
    "reply_in_thread": { "type": "boolean" },
    "source_account": { "type": "string" },
    "idempotency_key": { "type": "string", "minLength": 1, "maxLength": 200 },
    "msg_type": { "type": "string", "enum": ["notify", "ask", "reply", "handoff", "announce"] },
    "single_ask": { "type": "string", "maxLength": 500 },
    "source_facts": { "type": "array", "items": { "type": "string" }, "maxItems": 20 },
    "prior_thread_ref": { "type": "string", "maxLength": 200 },
    "allow_long": { "type": "boolean" },
    "allow_truncated_url": { "type": "boolean" },
    "purpose": { "type": "string", "enum": ["inform", "ask", "review", "signoff", "handoff"] },
    "verbatim": { "type": "boolean" },
    "intent": { "type": "object", "description": "{purpose,requested_action(no if inform),disclosable_facts(positive only,no negations/pitfalls;keep scope-cuts/triggers/names/tables),refs[{id,title,url,missing_url_reason}],decision_evidence(opt/non-dup/no fake causality),audience_hint}" }
  },
  "required": ["channel", "target", "text", "idempotency_key"],
  "additionalProperties": false
}
```
