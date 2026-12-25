# Sidebar chats

The Persona sidebar's chats, top to bottom: directions, pinned chats, conversation groups, Waiting for you and Recent.
One table for the clients below, so a change to the order or the groups of the same chats in one shows (#25987). All chats, ids
and tags are made up.

Replayed by:

- web: `web/src/views/sidebar-chats.fixture.test.ts` (`personaChatOrder`);
- iPhone and iPad: `apple/PersonaTests/SidebarChatsFixtureTests.swift` (`AssistantSidebarGroups.arrange`).

`cases.json` is `{schema_version: 1, operation: "sidebar_chats", cases: [...]}`. A case has a `name`, a `description` of
the rule it holds, and:

- `input.assistant`: the fields of `GET /api/v1/assistant` the order reads; `input.conversations`: the session rows.
- `input.running` / `input.needs_you`: the chats with work running, or something waiting on the owner, under them in the
  direction tree.
- `input.filed`: the chats each direction lists under it, all on the assistant's computer.
- `input.recent_limit`: the placement limit of Recent; five when absent, `0` lists every chat.
- `expected`: the session ids of `directions`, `pinned`, `waiting` and `recent`, and `groups` as `{tag, color, chats}` in
  the list's order, empty ones included. `directions` is the section of its own; with orthogonal pins there is none.

Not here, because the clients differ on purpose:

- how many waiting, running and unread chats show before a row folds the rest: twelve on the web, five on the iPhone
  (#28606), which does not count a chat that only has work running under it;
- the web's sorting by minute, hour or day, its own order of the pins and its three-column sidebar, each chosen per
  browser or layout;
- a chat moved to Agents that waits on the owner: only the iPhone keeps it in Waiting for you, as its Agents list does
  not draw such chats;
- a filed chat that is open, or has something of its own waiting on the owner: the iPhone keeps its row in Recent; the web
  adds the open chat's row beside this list.

A changed rule changes `expected` and both clients in one pull request. Add a case for a new rule instead of a test in one
client only.
