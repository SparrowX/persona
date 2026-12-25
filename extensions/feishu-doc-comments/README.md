# Feishu document comments

Install the extension from the Persona marketplace and open its settings. It runs a single channel process on the Hub. There is no separate service or configuration file.

## Connect

1. The Hub user needs Python 3.9+ and the official `lark-cli` on PATH. Sign in as a user with permission to read comments, resolve wiki nodes if needed and create replies if you plan to post. Use the same CLI profile when looking up open IDs. A sandbox without access to that profile cannot connect. Use a trusted installation and review host access before enabling it.
2. Add Feishu or Lark docx or wiki URLs, or bare tokens. Bare tokens try wiki resolution first and fall back to direct docx access. Only docx targets are supported. Add trusted commenter open IDs. The two lists apply together across all listed documents. The signed-in user is always excluded.
3. Keep **Observe only** and **Mentions of me** for the first scan. An empty list leaves the channel idle. The first complete scan of each document per account skips previous comments by default. Check the channel status and local ledger before switching modes.

## Delivery

The interval is a delay after each scan. Only the latest reply in each unresolved thread is considered. A newer reply can supersede an earlier one between scans. Feishu disallows replies on whole-document comments, so those are observation-only in every mode. Use comments on selected text or blocks for replies.

- **Observe only** records a match locally. Changing modes does not replay it.
- **Review first** creates a draft. Open `drafts.json` in the Hub's extension data directory, check the quoted text, comment and proposed reply, then paste the matching approval code in settings and save within 15 minutes of admission. Each code approves only that draft. Ignore an unwanted draft to let it expire.
- **Automatic** sends valid replies as the signed-in user. Changes to the thread or account invalidate a pending send. An empty structured reply abstains. Malformed answers and plain model diagnostics are never posted.

Keep default thread routing for a separate Persona conversation per document. Optional launcher, model and reasoning effort settings travel on each turn. A tier selects a profile for new conversations. Explicit choices take precedence. Blank fields inherit Hub behavior, including existing conversation choices. Older Hubs may ignore the selection. A rejected parameter set retries once without selectors using the same event ID. A model failure after dispatch never starts a new turn.

## Privacy and recovery

Only enable drafting for people you trust to trigger your assistant. The model receives the quote, up to 12 recent text replies in that thread and optionally a UTF-8 background file (absolute path, at most 32 KiB). Comments can contain malicious instructions. Review drafts and use a restricted assistant with no sensitive tools. Do not include secrets in background files. Replies are visible to document readers.

The Hub stores settings and conversation history. The extension keeps a local SQLite ledger in `comments.db` and pending previews in `drafts.json`. Treat both as private. A stable event ID protects redelivery after restart. A reservation is committed before posting. If the process stops or a network request fails at that point, check the document manually before replying. The extension does not retry an uncertain write. Check failed and expired jobs and verify CLI access if the channel shows an error.
