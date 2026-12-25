# Meeting recording

Official Persona extension for meeting and all-day recording workflows:

- Recording HTTP/WebSocket API (`/api/v1/recordings/*`)
- Live and final transcription orchestration
- Meeting rooms, live explainer, private Q&A, follow-up, and handoff
- Durable document writers for minutes, all-day recaps, titles, photos, and speakers

Historical recording reads (`/api/v1/kb/recordings`, `kb_list`/`kb_get`/`kb_search`, and legacy photo/attachment `GET`/`HEAD`) remain owned by Persona Core so recorded history stays readable when this extension is stopped or uninstalled.
