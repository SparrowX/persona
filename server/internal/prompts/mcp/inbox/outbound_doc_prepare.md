Prepare or verify an external document before writing via a document CLI or API (pure read/prepare tool with zero external write side effects). Phase 1 (prepare): pass title, raw_body (or structured intent), purpose, operation (create|update), and optional audience_register, doc_key, base_revision, current_revision, or verbatim; returns an action_id (obe_<32hex>) and final_doc to write with PERSONA_OUTBOUND_ACTION_ID=<action_id> in the command environment (reuse the same action_id across sequential block writes for the same document). Phase 2 (optional readback verify): pass action_id, written_content, non-empty raw_body (the expected written document such as Phase 1 final_doc; required for Phase 2 readback), and readback_format (markdown|xml) for zero-LLM block-level verification.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "title": {"type": "string", "description": "Document title."},
    "raw_body": {"type": "string", "description": "Draft Markdown body for Phase 1 prepare, or the required non-empty expected written document for Phase 2 readback."},
    "purpose": {"type": "string", "enum": ["inform", "ask", "review", "signoff", "handoff", "proposal_review"], "description": "Communication purpose."},
    "operation": {"type": "string", "enum": ["create", "update", "new", "full_draft", "partial_edit", "block_replace", "meeting_notes", "table", "raw_dump"], "description": "Document write operation (create or update)."},
    "audience_register": {"type": "string", "enum": ["engineer", "executive", "cross_team", "general", "external"], "description": "Target reader register."},
    "doc_key": {"type": "string", "description": "Optional document URL or identifier."},
    "chat_title": {"type": "string", "description": "Optional related discussion title."},
    "ask": {"type": "string", "description": "Optional concrete decision or action requested from readers."},
    "base_revision": {"type": "string", "description": "Optional expected remote revision token for optimistic-lock conflict detection."},
    "current_revision": {"type": "string", "description": "Optional current remote revision token to compare against base_revision."},
    "verbatim": {"type": "boolean", "description": "Set true to preserve raw_body verbatim without rewriting while still issuing a valid action_id."},
    "user_edited": {"type": "boolean", "description": "Set true when the body was already manually edited by the user."},
    "intent": {
      "type": "object",
      "additionalProperties": false,
      "description": "Optional structured communication intent for Phase 1 composition when raw_body is omitted.",
      "properties": {
        "purpose": {"type": "string", "enum": ["inform", "ask", "review", "signoff", "handoff"]},
        "requested_action": {"type": "string"},
        "disclosable_facts": {"type": "array", "items": {"type": "string"}},
        "refs": {
          "type": "array",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "id": {"type": "string"},
              "title": {"type": "string"},
              "url": {"type": "string"},
              "missing_url_reason": {"type": "string"}
            }
          }
        },
        "decision_evidence": {"type": "string"},
        "audience_hint": {"type": "string"}
      }
    },
    "action_id": {"type": "string", "description": "Phase 2 readback only: existing action_id returned by Phase 1."},
    "written_content": {"type": "string", "description": "Phase 2 readback only: remote document content read back after writing."},
    "readback_format": {"type": "string", "enum": ["markdown", "xml"], "description": "Phase 2 readback content format (default markdown)."}
  }
}
```
