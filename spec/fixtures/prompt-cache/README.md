# Prompt cache fixtures

An Agent's `Session.prompt_cache` (`schema/wire/prompt-cache.schema.json`, #18249): when its prompt cache most likely
expires, the cache lifetime its record reports, and how many tokens the next message writes to the cache again. The
node sends it for a Claude Code session whose context is at least `proto.PromptCacheMinTokens` (100,000). The iOS and
web Agent chats show one line over the composer once it has expired, with about how much more the next message costs
at the built-in catalog's reference price (`POST /api/v1/launchers/catalog`). These cases pin that estimate, so both
clients say the same (`docs/architecture/server-first-logic.md`, "Bounded exceptions": the price lookup and the cost
of a reply are the clients' already, `web/src/lib/turn-cost.ts` and `apple/Shared/TurnUsage.swift`).

| Rule | Cases |
| --- | --- |
| Expired when `now` is at or after `expires_at`; nothing is shown before. | `a_cache_that_has_not_expired_yet_shows_nothing`, `a_five_minute_cache_writes_at_the_five_minute_price` |
| The extra cost is `rewrite_tokens` written to the cache minus the same tokens read from it: an hour's write at `cache_write_1h` (else `cache_write`), five minutes' at `cache_write`. | `an_hour_cache_with_a_price`, `a_five_minute_cache_writes_at_the_five_minute_price` |
| An unreported lifetime expires after an hour but is priced as the cheaper five-minute write, so the estimate never overstates. | `an_unreported_lifetime_is_priced_as_the_cheaper_five_minute_write` |
| No price, or a price without a cache read or write price: no amount (`null`), only the tokens. | `a_model_the_catalog_has_no_price_for_says_only_tokens`, `a_price_without_cache_prices_says_only_tokens` |

- Structure: `{"version": 1, "cases": [...]}`; `input.prompt_cache` is the wire value, `input.now` the client's clock,
  `input.price` the catalog's price for the session's model (`null`: none). `expected.extra_usd` is in US dollars,
  compared to the cent.
- All data is made up.
- Run: `cd server && go test ./internal/proto/ -run PromptCache` (every sample reads and writes back through the
  generated type and holds to the schema) and `python3 scripts/test/test_wire_schema.py` (checks every sample names
  exactly the schema's fields). The client composer notice was removed across all clients in #41029; these fixtures
  remain to guard the deprecated `Session.prompt_cache` wire contract during rolling upgrades.
