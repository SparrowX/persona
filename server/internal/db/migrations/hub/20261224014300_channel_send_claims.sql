-- A manager may reclaim a send only after a definitive refusal of that exact
-- attempt. A null claim or release never authorizes retry of an older row.
ALTER TABLE sent_messages
    ADD COLUMN IF NOT EXISTS once_claim uuid,
    ADD COLUMN IF NOT EXISTS once_release uuid;
