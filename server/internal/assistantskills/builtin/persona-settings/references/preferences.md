# Preferences

| Setting | Where to look |
| --- | --- |
| General | Language, translation, start page, and chat flow. Search for the requested preference by name and use General in Settings for controls absent from the catalog. |
| Appearance | Use `appearance.ui_placements` for layout entries. For theme, text size, and colors, open Appearance on the requested device. |
| Notifications | Alerts, quiet hours, and message sources. The `notifications` catalog includes `notifications.low_distraction`. Use the device's Settings for its own alert controls. |
| Shortcuts | Keyboard bindings. Use Shortcuts in Settings on the device that will use the binding. |

For example, list with `{"action":"list","category":"notifications","query":"low_distraction"}` and read with `{"action":"get","key":"notifications.low_distraction"}`. After reading, use `set` with the key and its documented `value` for a requested change. Report the value after the tool confirms it. If the owner catalog is unavailable, say what you could read and leave unverified values alone.

## Control counts

`appearance.ui_placements_usage` is a read-only aggregate key, the same kind of bounded usage read as
`assistant.capability_usage`. Call it when the owner asks which controls they use or wants counts to discuss a
layout change:
`{"action":"get","key":"appearance.ui_placements_usage","value":{"owner":"hub_public","scope":"web:regular","window":"30d"}}`.
Use `web:compact` for compact Web controls and `7d` for the past seven UTC dates including today (the default is
`30d`). Use `assistant_private` for this assistant's saved-prompt counts. Keep the owner and scope the request
names; do not substitute another owner or scope.

Each row is only the raw aggregate columns `id`, `direct`, `overflow` and `total` (the sum). Only controls with
observations appear; collection can be incomplete, so an absent entry does not mean zero. Narrow with
`region_id`, and page with the opaque `cursor` returned on the previous page. The envelope reports the scope,
window and UTC date range. Report the counts as facts and discuss any layout change first. Reading counts never
authorizes an edit: use `appearance.ui_placements` and its existing Interface Layout approval flow for a
separately requested change.

## Layout entries

First call `persona_settings` with `{"action":"list","query":"ui_placements"}`, then `{"action":"get","key":"appearance.ui_placements"}`. Find the requested layout in `locations` and the matching surface in `surfaces`. Copy its `scope` and `region_id` and the entry's exact `id`. Compare the effective and recommended states and use only the listed choices.

Use `action=set` on the same key with up to 64 operations. They all succeed or fail together. This `value` puts New segment in the web conversation header's More menu.

```json
{"operations":[{"op":"set_visibility","target":{"scope":"web:regular","region_id":"core/conversation.header","id":"core/conversation.new-segment"},"visibility":"more"}]}
```

Use the same target format for `set_slot` with `slot`, `set_entry_variant` with `variant`, or `move_before` with `before_id` set to another entry's ID on the same surface.

Use `action=reset` with `value` `{"scope":"...","region_id":"...","id":"..."}` to clear one entry's overrides. Omit `id` for the whole surface. Use `{"all":true}` only when asked to reset all placements.

Explain the change and wait for phone approval unless the tool auto-approves it under `assistant.auto_approve_reversible_settings`. Report success only after the tool confirms it. On conflict, run `get` again and check the current state and choices before retrying.
