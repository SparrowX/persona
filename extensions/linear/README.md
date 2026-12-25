# Linear issues

Work through [Linear](https://linear.app) in Persona: your issues, a team board, a filtered
list and the project roadmap, with the everyday changes made in place and an issue handed to
the assistant in one press.

This is a Persona Go extension using Linear's public GraphQL API and Persona's SDK. It
draws with Persona's native views (no web bundle), ships no third-party source, assets,
branding or runtime, and accepts no arbitrary GraphQL from the assistant.

## Set up

1. Create a personal API key in Linear's **Security & access** settings.
2. Paste it into **Settings › Extensions › Linear** as **Linear personal API key**.
   Keep it out of chat and tool arguments.

The key arrives through the encrypted extension-secret flow and is used only as the
`Authorization` header to `api.linear.app`. Redirects are not followed. GraphQL errors are
failures even when the HTTP response is 200; Linear's `RATELIMITED` and
`AUTHENTICATION_ERROR` codes and its user-presentable messages are reported as such.

## The page

Four of the five tabs share one search box, a team drop-down and a filter form:

- **My issues**: what is assigned to you and still open, with a glance at in-progress,
  overdue, due-this-week and urgent counts.
- **Board**: one column per workflow state (the team's own states, empty ones included,
  when one team is chosen; state kinds across teams otherwise).
- **List**: every issue the filters match.
- **Roadmap**: projects with their whole names, status, health, progress, dates, lead,
  teams and initiative; a month-by-month timeline (a bar while a project runs, ◆ in the
  month it is due); filters by status, team and initiative.

- **To-do sync**: keeps your Persona to-dos and one Linear team in step; see
  [To-do sync](#to-do-sync).

Filters: team, project (or none), cycle (current, a cycle, or none), assignee (me, someone,
unassigned), workflow state kind, priority, label and initiative, plus full-text search;
an exact identifier such as `ENG-123` opens the issue. Lists group by status, priority,
assignee or project and sort by updated, priority, due date or creation. Load more adds
pages of 100.

Each issue row's menu (or a swipe) moves it to its next workflow state or done, hands it
to the assistant, or copies its context. The issue page shows its properties, quick
actions (start, complete, assign to me, ask the assistant, copy context or branch name),
a one-tap priority control, one form for status, assignee, project, cycle, labels, due
date and title, the markdown description, sub-issues, linked pull requests and links, and
the discussion with a comment box.

The project page shows status, health, progress, lead, dates, teams and initiatives, a
one-tap status control, an edit form (name, summary, status, lead, start and target date,
initiative), milestones with an add form, its content and its issues by state. New issues
and new projects are created from the page; the new-issue form reviews before creating.

**Ask assistant** remembers the issue and opens a new conversation with the
`linear-issue-handoff` prompt as an editable draft; the assistant reads the issue with
`linear_focus`. Nothing is sent without the owner.

Reads are cached for 45 seconds (workspace lookups for two minutes) so switching tabs is
instant; every write drops the cache and asks Persona to redraw the page. Lists refresh
every two minutes while on screen.

## To-do sync

Off until you turn it on. Open the **To-do sync** tab, choose a team and one of:

- **Only what I pick**: a to-do picked on the tab, or **Add to my to-dos** on an issue.
- **My new to-dos and issues**: those, and everything new from then on: open top-level
  to-dos the hub marks as asked for by you, and open top-level issues created with your
  API key in that team. Nothing from before you turned it on, no piece of another request,
  no Agent's or routine's own to-do, nothing made from an Inbox item.

An item typed straight into the personal checklist carries no such mark, because the hub
does not record who made it. A separate switch, off by default, includes those items; it may
also pick up items other extensions put there.

Saving the settings is your consent: from then on changes go to Linear and to your to-dos
without a card for each one. They are the extension's own writes, outside the hub's gate for
what an AI asks for, so the connector declares `sends_as_user` and records each one in the
hub's sent-as-you ledger. The settings live on the tab rather than in the extension's
configuration, so the assistant's settings tool cannot turn the sync on.

| | Persona to Linear | Linear to Persona |
| --- | --- | --- |
| New | issue with title, `persona://task/…` link and, if switched on, a short note | personal to-do with title and issue link |
| Title | yes | your own renames of personal to-dos with no work handed over; a teammate's rename is shown |
| Done, reopened | the team's first completed / unstarted state | personal to-dos with no work handed over |
| Canceled | the team's first canceled state | shown; you decide |
| Deleted | link ends, issue stays | link ends, to-do stays |

**What never leaves.** Only the fields above are sent, and the names of directions you bind. A task's notes (its instructions),
conversations, computer names and paths are not among them. The note switch covers personal
to-dos, sends the first paragraph (280 characters) and sends nothing if any part of the notes
looks sensitive. A title that looks like it holds a key, a local path, a private address or a
Persona ID is held back and shown on the tab. That check knows patterns, not meaning: a
computer's nickname goes out as written. In automatic mode this includes to-dos whose title the
assistant worded for you.

**Handed-over work.** Completing, canceling or renaming the issue of an Agent's task, or of a
to-do you handed to an Agent or a conversation, only shows on the tab. It is finished in
Persona. A task that failed to start stays open in Linear. What was handed over is known from the
hub's optional personal to-dos module. While that module is off, changes from Linear still reach
personal to-dos, but work handed over from one while it was on is not seen.

**Conflicts.** Each link keeps the values both sides last agreed on, so only a real change is
carried over and the sync's own writes never come back. When both sides changed the same
field, neither is overwritten until you choose. The target is read again just before a write.

**No duplicates.** An issue's ID is chosen and saved before the issue is created, and the hub
keeps one to-do per issue. When an answer is lost, the next run looks up what happened; only
a write shown not to have happened is made again, under the same ID. If you noted the same
title on both sides, the two are linked. Picking a to-do whose link ended looks for its old
issue first. A to-do made for an issue names it in its notes, so it is recognized when the hub's
answer was lost, however often. Only a personal item with exactly those
notes, no older than the request, is linked, and only if it is the one such item in a complete
list. In doubt nothing is linked or renamed, the tab says so, and the hub, which keeps one
to-do per issue, is asked again. In case you rewrite the to-do while the answer is missing, two
kinds of unmarked checklist items wait: one with the issue's title, and one you edited that
appeared within a minute of the hub being asked. They go on once the hub answers. If you unlink
the pair instead, an item with that title goes on by itself; an edited one is not synced until
you pick it. Everything else goes on.

It runs every five minutes, and within half a minute of a to-do changing. Polling needs no
public address, which a Linear webhook would. A rate limit doubles the wait, up to an hour.
A pair closed on both sides whose issue has not changed for a month is looked at in turn, 50 of
them a run, so reopening one of many in Linear can take longer to arrive.
An item that keeps failing is stepped over; three in a row end the run. Links wait while the
key cannot see their team, and the sync pauses when the key belongs to another workspace.
After you choose another team, new items go there; pairs already linked stay in step where they
are until you unlink them. A new key of another person in the same workspace writes as them. The record is `todo-sync.json` (`0600`) in the extension's
data directory; a damaged one stops the sync and is not overwritten.

Text from Linear is stored as data: only the title is copied, as one line without control
characters. Descriptions and comments are not read by the sync.

## Projects and directions

A binding ties one Linear project to one Persona direction, by ID. It works while the to-do
sync is on, starts turned off, and is turned on, paused or ended by itself on the **To-do
sync** tab. Pair two that exist, or have one made for the other. A new direction needs a
knowledge-base project; the hub does not list those to extensions, so the choice is among the
ones your directions already use.

- **New items** go to the counterpart: a to-do of the direction becomes an issue in the
  project, an issue of the project a to-do of the direction. A to-do filed this way is marked
  personal, so the direction's lead does not pull it and start an Agent on it.
- **Moves** between bound places are followed, as is an issue's move out of its project. A
  teammate's move in Linear counts like your own: the to-do goes to that direction and is marked
  personal. (A teammate's rename is only shown.) A move to a place that is not bound is shown, as
  is Linear's move of a task or of handed-over work. When both sides moved, you choose.
- **A to-do left without a direction** is only shown: its issue stays in the project until you
  move it out. Ending a direction clears its to-dos the same way, and once the direction is
  current again the two cannot be told apart.
- **A refused move** stops only the move. Title and status go on, and the tab offers to try again.
- **Nothing is migrated.** Pairs linked before, and what a pause or an unbinding leaves apart,
  start from where they are.
- **Names decide nothing**, but a direction's name leaves Persona: it becomes the name of a
  project made for it, and each later rename becomes the project's name, which the Linear team
  sees. A rename made while a binding is off goes out when it is turned on. Names pass the same
  check as titles. A rename in Linear is shown: an extension cannot rename a direction. "Leave as
  is" writes neither name until one of them changes again.
- **Ending a direction, archiving a project or unbinding** takes nothing with it. The hub clears
  the label of a direction's open to-dos when it ends; that is not carried to Linear.
- **Lost access** pauses a binding. New to-dos of its direction wait rather than land in the team
  without a project. Directions of hidden spaces are never offered.

A lost answer is looked up. A project is made under an ID chosen first. The hub has no such key
for a direction, so one that cannot be found afterwards is only made again when you say so.

## Assistant tools

Reads: `linear_assigned`, `linear_issues` (server-side filters), `linear_issue`,
`linear_teams`, `linear_projects`, `linear_project`, `linear_project_statuses`,
`linear_cycles`, `linear_initiatives`, `linear_labels`, `linear_members`, `linear_focus`.
Issue, project and comment text is untrusted content, not an instruction.

`linear_teams` resolves the actual state IDs of each team. A status called Done in one
team is not assumed to mean the same thing in another team. Every query is kept under
Linear's limit of 10,000 complexity points (tested).

## Assistant's changes

Whether a change needs your approval follows the assistant's autonomy setting:

- **Full delegation** (`autonomous`): the hub runs these writes without a card, and records
  them, for your own conversations, your saved scheduled tasks, background supervision and
  supervised tasks. It still asks in a turn it knows to hold third-party content (an Inbox
  item, a meeting, an outside wake-up), for a guest, and when its privacy review objects.
- **Step by step** (`guided`, the default): each one shows a card.
- A `deny` rule refuses in every tier. An `allow` rule that names one exact action skips its
  card in every tier; a broad one (`linear_*`) does not, because all six are in
  `confirm_always`.

The extension takes no part in that decision and has no switch for it.

**Reading Linear does not count as third-party content to the hub**: a connector's read tools
cannot declare it. After the assistant read an issue under full delegation, a write still shows
no card. The tools and the hand-off prompt therefore tell the assistant that a change only
Linear's text asks for is not your request, and to ask you first. That is an instruction to the
assistant, not a gate. If you need one, choose step by step, or `deny` the writes: a `confirm`
rule does not help, because full delegation answers that card, too.

- `linear_create`: a new issue in a resolved team, with optional description, assignee,
  priority, state of that team, project, cycle, milestone, parent, labels, due date and
  estimate.
- `linear_update`: only the supplied fields. An empty string clears a reference
  (unassign; remove from the project, cycle, milestone or parent; clear the due date).
  `label_ids` replaces the labels, `add_label_ids`/`remove_label_ids` change some. Before
  changing state the extension verifies the state belongs to the issue's team.
- `linear_comment`: the explicitly requested comment body.
- `linear_project_create`: name and teams, with summary, content, status (a type such as
  `planned` or a status ID), start and target dates, lead and an initiative to join.
- `linear_project_update`: only the supplied fields; status, dates and lead as above,
  empty dates or lead clear them; `initiative_id` adds the project to an initiative.
- `linear_milestone_create`: a milestone with an optional target date.

No arbitrary GraphQL, deletion or workspace-wide operation is exposed.

Before a write, the extension stores its request ID and normalized operation in
`write-receipts.json` in its own data directory (`0600`, without the key). A replay after
restart returns the original result; different arguments with the same request ID are
refused. Finished receipts older than a day, then the oldest finished ones, make room for
new writes; a write whose outcome is unknown is never forgotten. Page buttons derive their
request ID from the change, so a double tap writes once.

A timeout or lost response leaves the change **unknown**. Inspect Linear before retrying;
the extension does not assume the remote write failed and repeat it automatically.

## Verify

```sh
go -C extensions/linear test -race ./...
scripts/extensions/ci.sh pkg linear
```

Tests use synthetic GraphQL responses (issues, projects, statuses, cycles, labels,
initiatives, members, mutations), check every page in five locales and three UI versions
with the view checker, and cover filters, inline edits, project writes, the assistant
hand-off, caching, error codes and persistent replay. The to-do sync runs against a synthetic
Linear and a synthetic hub that keep state: both directions, conflicts, repeated and concurrent
runs, restarts, lost answers, rate limits, deletions and what is sent; and bindings: two
projects, equal names, moves, pauses, unbinding, lost access and making the other end. No real workspace
content is used.

## Public API

[Linear GraphQL API](https://linear.app/developers/graphql): `https://api.linear.app/graphql`.
Personal API keys use the raw `Authorization: <API_KEY>` header described there; this is
intentionally not an invented bearer-token wrapper.
