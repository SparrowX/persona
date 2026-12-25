# Plan: Orca support

Status: built, apart from what is below (2026-11-28, #17058); re-checked against Orca 1.4.284 on 2026-11-30
(#19325, "Orca 1.4.284 re-check (2026-11-30)" below) and against Orca 1.4.322 on 2026-12-25 (#41200, "Orca 1.4.322
re-check (2026-12-25)" below). Orca is an engine of its own beside herdr, Herdr App, Tern, Rex
and the runtime engines, in any host set (`docs/integrations/engines.md`, "Host sets"): its terminals (list, state, send,
keys, close, starts and resumes, split, close tab, rename, worktrees) and its own chats (list, send, cards, modes, model,
rename, rewind, read, starts) all work, tracked to the end in #17060. The finished design moved to the maintained docs:
the host layer to [engines.md](../integrations/engines.md) ("The host layer"), Orca to [orca.md](../integrations/orca.md),
herdr-core to [herdr-core.md](../integrations/herdr-core.md). What stays here: the live terminal, which waits on a
streaming transport Orca does not offer over its local socket, the deferred fixes and the open decisions.

## Streaming transport (#17048)

Investigated on Orca 1.4.277 (its runtime bundle, `orcad-server.js`, and an isolated headless runtime with its own HOME
and profile): can Persona use the transport that `terminal.subscribe` and `agentSession.subscribeStatus` need, without
weakening security and without pairing the user has to repeat? **No-go for now**; the node keeps polling, and the plain
view reads faster instead (`docs/integrations/terminal.md`, "31. Orca terminals: scrolling up, and a quicker plain view (#17048)").

- **The local socket refuses streaming methods**: the dispatcher answers `method_not_supported` "Method terminal.subscribe
  requires a streaming transport" (measured), whatever the token. So does `agentSession.subscribeAvailability` and
  `managedRuntime.subscribe` (measured for #17684): whether Orca can open a provider's chat on the computer reaches a socket
  client only as `agent.launch`'s refusal (`docs/integrations/orca.md`, "Structured sessions").
- **The WebSocket transport** (`ws://127.0.0.1:<port>`, listed in `orca-runtime.json` next to the socket) starts with
  `e2ee_hello`: v1 sends the client's X25519 key and both sides seal with a NaCl box (the server's key is
  `publicKeyB64` in `orca-e2ee-keypair.json`, 0600), v2 adds a transcript hash; within 10 s the client sends a sealed
  `e2ee_auth` with a **paired device's** token (or, v2, a device-key proof). `handleAuth` resolves the token in Orca's
  device registry (`orca-devices.json`) only. Measured: the handshake completes with the key Persona can read, and
  `e2ee_auth` with the local socket's own token answers `e2ee_error {code: "unauthorized"}` and closes 4001.
- **Getting a device token** without a person: `pairing.createOffer` is callable on the local socket (permission
  `pairing-admin`) and returns a pairing URL carrying a device token, but for both scopes it first calls
  `ensureNetworkExposure()`, rebinding the WebSocket listener to every interface. Measured on the isolated runtime
  (`--refuse-public`): `{available: false, reason: "network_exposure_failed"}`. On a desktop Orca it would expose a
  full-control endpoint to the network, and a device seen with `pairingReach: "network"` makes Orca bind all interfaces
  again at every start unless `--bind` pins it (`resolveInitialWebSocketBindHost`). It also lists a paired device in
  Orca. That weakens security: not used. A loopback-only offer (`reach: "this-computer"`) exists inside Orca but no RPC
  parameter reaches it.
- **With a person**: `orca serve` prints a pairing offer at start (none with `--no-pairing`: `disabled_by_operator`), and
  the desktop app pairs phones by QR code. Persona would have to ask for that pairing on every computer, keep a device
  credential per Orca, and pair again whenever the user revokes or resets it: the churn this was to avoid.
- **Writing a device into `orca-devices.json`** (Orca adopts external edits) would grant access behind Orca's back: not
  considered.

What Orca would need to add, any one of which Persona would adopt behind a capability probe (`status.get`
capabilities, or falling back on `method_not_supported`), with a `host.Watcher` and a `host.Streamer`:

1. **A streaming subscription on the local socket** (preferred): `terminal.subscribe` and `agentSession.subscribeStatus`
   (or one `events.subscribe`) accepted on the authenticated local socket, as notifications on the same connection, as
   herdr-core's `events.subscribe` does. The socket already grants full control to its token's holder, so this adds no
   new trust.
2. **A colored screen read**: `terminal.read {screen: true, format: "ansi"}` with SGR rows, the cursor and the grid size,
   plus a long-poll for change (`terminal.wait {for: "output", afterSequence}`), so the plain view gets colors, a cursor
   and push refresh without a stream.
3. **Loopback pairing for a local client**: `pairing.createOffer {scope: "runtime", reach: "this-computer"}` over the
   local socket without network exposure, so a same-account client can pair itself once, silently and revocably.

For the chat launchers alone (#17684), a unary read of each structured agent's availability (`agentSession.agents` carrying
the `chatProgram` state `agentSession.subscribeAvailability` streams) would let the bridge offer only the chats Orca can open
before anyone tries one, instead of after Orca's first refusal.

Re-checked on Orca 1.4.284 and 1.4.322: still a no-go for a desktop Orca, and pairing with Orca was declined for now on
2026-12-25 ("Orca 1.4.322 re-check (2026-12-25)" below).

## Orca 1.4.322 re-check (2026-12-25)

Checked on Orca 1.4.322's runtime bundle (its method table, and the parameters of the methods Persona calls compared with
1.4.284's) and on isolated headless runtimes (own HOME and profile, loopback) (#41200). In which version a change came
was read from the installed bundles from 1.4.272 to 1.4.322.

- **Terminals on 1.4.322: no regression.** The non-Claude `orcaiso` tests pass (7 pass; the 2 Claude Code tests were not
  run). Every method Persona calls still exists and takes the same parameters; all that was added is optional. 1.4.322
  declares 1,249 methods against 1,122 on 1.4.284 (492 capabilities) and drops twelve, none of which Persona calls
  (`files.list`, `files.read` and their like, `pairedServerAsks.allow` and its like). `agentSession.agents` rows now
  carry `capabilities` and `managedRuntime`.
- **Chats and bots: Persona was behind.** What Orca writes into a chat's journal, a bot's chats and items, and a chat's
  waiting messages were read as an older Orca wrote them, or not at all. The tests did not notice, because the fake
  runtime wrote what the reader expected. #41201 lists the repairs; [orca.md](../integrations/orca.md) has how each works
  now.
- **New limit since 1.4.321: a person's decisions.** `agentSession.respondToApproval`, `agentSession.respondToQuestion`
  and `agentSession.setOption` with `permissionMode` are refused to every caller of the local socket (`invalid_argument`,
  "Only a person using Orca desktop or mobile can …"). Everything else Persona sends to a chat is still taken: messages,
  stop, the queue, rewind, model and effort. Showing such a request read-only with where to answer it is tracked in
  #41220.
- **Persona is not paired with Orca for now** (decided 2026-12-25). As a paired device it could answer those requests and
  get pushed changes. That takes a pairing on every computer, a credential to keep for each, and another way of using
  Persona: too large a change for what it gives. Posing as one of Orca's own apps is no way around it. To be looked at
  again when Orca offers a local client a pairing without exposing its port, or takes answers on the local socket.
- **a. Streaming and pushed changes: still blocked.** The local socket still answers `method_not_supported` for
  `terminal.subscribe`, `terminal.multiplex`, `agentSession.subscribeStatus`, `agentSession.subscribeAvailability`,
  `session.tabs.subscribeAll`, `layout.subscribe` and `runtime.clientEvents.subscribe` (measured); `terminal.wait` still
  waits only for `exit` or `tui-idle`, and `worktree.ps` has no long-poll. The new `agent.wait` (`{requestId, timeoutMs}`)
  waits for the receipt of one `agent.send` only. `reach` is still no parameter of `pairing.createOffer`
  (`Unrecognized key`); with `--bind 127.0.0.1` it answers an offer as on 1.4.284.
- **b. Colored screen reads: still blocked.** `terminal.read` (`{screen, format: "ansi"}`) ignores `format` and answers
  plain rows with no colours or cursor (measured). `terminal.resizeForClient` (`mobile-fit` and `restore`) still works.
- **c. Restoring a Persona-started terminal Agent after an Orca restart: still blocked.** `launchConfig`, `launchToken`
  and `launchAgent` of `terminal.create` (and `ORCA_AGENT_LAUNCH_TOKEN`) are echoed back and the launch command is written
  nowhere in the profile (measured again).
- **d. Code rewind for Orca chats: built** (#41193, #41573), for Orca 1.4.292 and later (`agent-session.rewind-files.v1`,
  `rewind` with `restoreFiles`, `agentSession.rewindCheckpoint`).
- **e. MCP servers for one start: still blocked.** The host's MCP server registry (`mcp-servers.v1`, `mcpServers.list`) is
  on by default since 1.4.285 (`ORCA_MCP_SERVERS=1` is gone), but it stays a setting of the computer and its workspaces,
  and `agent.launch` takes none for one start.

## Orca 1.4.284 re-check (2026-11-30)

Checked on Orca 1.4.284's runtime bundle (its method table and the schemas of the methods Persona calls compared with
1.4.277's) and on isolated headless runtimes of both versions (own HOME and profile, loopback, pairing off), with the same
requests to each (#19325).

- **Persona on 1.4.284: no regression.** The `orcaiso` tests (`server/internal/node/hostorca_iso_test.go`) and the
  read-only `orcalive` checks pass. Every method Persona calls takes the same parameters as on 1.4.277 (nested parts
  compared too), apart from two new optional fields Persona does not send (`worktree.set` `deliveredDiffCommentSnapshots`,
  `preflight.installedAgents` `configuredWindowsRuntime`); none was renamed or removed, the answers keep the fields Persona
  reads, and every `status.get` capability Persona probes is still declared, so the fake runtime's checks
  (`server/internal/orcart/orcarttest`) still hold. 1.4.284 adds methods (`mcpServers.*`, `pairing.getDirectEndpoints`,
  `pairing.delegatedMobileDevice.createOffer`, `agentSession.liveTextShown` and others) and removes none.
- **a. Streaming and pushed changes: still blocked.** The local socket still answers `method_not_supported` for
  `terminal.subscribe`, `terminal.multiplex`, `agentSession.subscribe`, `.subscribeStatus`, `.subscribeAvailability`,
  `session.tabs.subscribeAll`, `layout.subscribe` and `runtime.clientEvents.subscribe`: only the paired WebSocket dispatches
  streaming methods, as on 1.4.277. `terminal.wait` waits only for `exit` or `tui-idle`, and `worktree.ps` has no long-poll.
  Pairing changed: Orca no longer refuses to pair when its bind address is pinned, it leaves the listener as bound, so a
  runtime started with `--bind 127.0.0.1` now answers `pairing.createOffer {scope: "runtime", address: "127.0.0.1"}` with an
  offer (1.4.277: `network_exposure_failed`). A desktop Orca has no pinned bind, so the same call would still widen its
  WebSocket listener to every interface and list a paired device; `reach` is still no parameter (`Unrecognized key`), and
  the new `pairing.delegatedMobileDevice.createOffer` (`connectionMode: "local-only"`) serves only paired phones
  (`delegated_phone_required`). The node keeps polling.
- **b. Colored screen reads: still blocked; the phone's size is feasible.** `terminal.read` takes and answers the same
  fields as on 1.4.277 (an unknown `format` is ignored; no colours, cells or cursor). Sizing is reachable on the local
  socket, 1.4.277 included: `terminal.resizeForClient {terminal, mode: "mobile-fit", cols, rows, clientId}` refits the
  terminal to a phone and `{mode: "restore", clientId}` gives the computer's size back. Built in #19324
  (`docs/integrations/terminal.md`, "32. Orca terminals at the phone's size").
- **c. Restoring a Persona-started terminal Agent after an Orca restart: still blocked.** `terminal.create`'s schema and
  handler are 1.4.277's. A create with `launchAgent`, `launchToken`, `launchConfig` and `ORCA_AGENT_LAUNCH_TOKEN` in `env` is
  echoed back, and its launch command is written nowhere in the profile (measured on both versions), so Orca's restore still
  runs its own resume (`docs/integrations/orca.md`, Mapping, "After a reboot").
- **d. Code rewind for Orca chats: built in #41193.** On 1.4.284 `agentSession.rewind` took only `{envelope, itemId,
  expectedEpoch}` and refused anything else (`restoreFiles`: `Unrecognized key`). Orca 1.4.292 announces
  `agent-session.rewind-files.v1`: `rewind` takes `restoreFiles`, and `agentSession.rewindCheckpoint` says whether there is
  a checkpoint to go back to (`docs/integrations/orca.md`, "Structured sessions"). An older Orca still rewinds the
  conversation only.
- **e. MCP servers, hooks or environment for an Orca chat Persona starts: still blocked.** `agent.launch` is unchanged: a
  chat ignores per-launch `agentArgs` (Orca says it used the saved arguments), `accountEnv` takes only account variables,
  and `chatOptions` are option values. New in 1.4.284, a host MCP server registry (`mcpServers.add {config, workspaces:
  {later, on, off}}`, a server being `{name, command, args, env}` or `{name, url, transport, headers}`;
  `mcpServers.setAgentEnabled`) gives its servers to the agents Orca launches. It answers `mcp_servers_off` unless Orca runs
  with its experimental `ORCA_MCP_SERVERS=1`, it is the owner's Orca setting for every chat of a workspace rather than one
  start's, and a server's environment is fixed, so the per-Agent `PERSONA_SESSION_ID` Paseo's Agents get
  (`docs/integrations/paseo.md`, "Agent MCP tools") has no place. Worth another look once the registry is on by default
  (checked again on 1.4.322 above: on by default since 1.4.285, still host/workspace-scoped with no per-start option).
- **f. Pinned worktrees: feasible, 1.4.277 included.** `worktree.ps` and `worktree.list` rows carry `isPinned`, which
  Orca's pin sets (`worktree.set {isPinned}`); there is no pin time (#19323).
- **g. Other changes.** `terminal.send` with text or Enter now wakes a terminal Agent Orca put to sleep; Persona's
  foreground check refuses before sending, so a slept Agent reads as not in front; letting a message wake it would mean a
  message resumes a stopped Agent, which Persona does not do (#4754) and is an open decision. `requireAgentStatus: "sendable"` is no longer refused outright with
  text and Enter in one call; Persona does not send it, so its send path is unaffected. New
  `session-tabs.continue-terminal-in-chat.v1` continues a terminal Agent's conversation as an Orca chat. A unary read of a
  chat provider's availability (#17684) is still missing: `agentSession.agents` answers as on 1.4.277.

## Orca 1.4.321 / 1.4.322 re-check (2026-12-25)

Checked on isolated headless runtimes of Orca 1.4.319 and 1.4.322 (#41220):

- **Chat prompt answers and `permissionMode` restricted to Orca's own apps.** Since 1.4.321,
  `agentSession.respondToApproval`, `agentSession.respondToQuestion`, and `agentSession.setOption` with
  `permissionMode` refuse local-socket callers (`invalid_argument`, "Only a person using Orca…") before looking up the
  session; 1.4.319 and older have no such check. Sending, stopping (`agentSession.cancel`), `model`, `effort`,
  `interactionMode` (`plan`), queue controls, rewind, close, and reveal stay open.
- **Decision: no device pairing for now.** Pairing Persona with Orca as a device would require per-computer pairing and
  stored credentials, which is disproportionate for now. Persona therefore shows pending chat requests on 1.4.321+ as
  read-only cards with one line saying to answer in Orca (computer or phone app), narrows permission modes to the
  current mode plus `plan`, keeps Stop and sending available, and clears the card as soon as Orca does
  ([orca.md](../integrations/orca.md), "Requests only Orca takes the answer to").

## Fixes deferred from the host refactor

Issues found while adding the tests that pinned the refactor's behavior (2026-11-01), left for later so the baseline stayed
the same; each needs its test updated with it:

- Switching to `bypassPermissions`, `tuiSetMode` gives up after 6 shift+tab presses, leaving Claude in a different mode (not the original). Restore the original on failure, or verify the target exists in the cycle first (`node/modes.go`).
- Four existing `catchup_test.go` tests fail with `CLAUDE_CONFIG_DIR` set: they assume Claude config under HOME. Clear this variable in tests (new `herdrNode` already does).
- `TestTerminalControlEndsWhenTakenOrForgotten` in `terminal_test.go` changes global `termLease` while a still-running `controlLoop` reads it: occasional `-race` failures (seen once by the engine-selection worker with `-count=10`; not reproduced in 30 runs each on branch and master). Wait for `controlLoop` before test completion, or make the lease an instance field.
- Other suspicious behavior (not necessarily needing fixes): fallback from failed herdr snapshot to `agent.list` retains old space / slot names; `editQueue` clears lines based on transcript queue, not what the TUI actually restores.

## Open decisions

- Report capabilities per session or per host on each machine (leaning toward the latter, with sessions carrying only host kind).
  Today it is both: the terminal browser's actions per host (`panes.list`'s `abilities`, #17053) and a runtime row's per
  session (`capabilities`).
- Live terminal and colored screen reads on Orca: wait for one of the methods "Streaming transport" lists above (pairing
  Persona with Orca was declined for now on 2026-12-25; see "Orca 1.4.322 re-check (2026-12-25)" above).
- ~~Displaying one session in two hosts simultaneously~~: settled in #2576. It is listed once, owned by one host, and its row carries `also_open_in` (`docs/integrations/engines.md` "Host sets").
- Sessions outside any host but with a live process (ordinary terminal): mark "Running elsewhere" and disable sending? `sessions/<pid>.json` alone can detect this, independent of host abstraction, so it can be done first.
