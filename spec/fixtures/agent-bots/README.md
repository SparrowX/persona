# agent-bots

What the row of an Orca bot says in Agents → Bots (`GET /api/v1/agents/sessions`, #41188): the `bot` object and the row fields that go with it. The meaning of each field is in `docs/protocol/protocol.md` ("An Orca bot's row"). All names, ids and paths are invented.

`rows.json` is a list of cases:

| Field | Meaning |
| --- | --- |
| `name` | what the case shows |
| `computer` | the computer the bot runs on: `id`, `name` (empty when unknown) and whether it can be reached (`reachable`) |
| `roster` | the bot as the computer's node answers it in `agentbot.roster` (`proto.OrcaBot`) |
| `row` | what the apps get: `title`, `previewText`, `canSend`, `rankTimeMs` and `bot`. A field that is not there is left out of the answer, not sent empty |

The server decides all of it. A client decodes `row` and draws it, and never works out a status or a count from the other fields. There is a case for every `status`; a client reads a value it does not know as `idle`.

## Who reads it

| Consumer | File |
| --- | --- |
| Server (Go) | `server/internal/agents/bot_row_test.go` |
