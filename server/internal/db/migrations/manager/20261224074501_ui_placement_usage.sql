-- Collection state survives clearing the aggregates, so late batches cannot restore deleted history.
CREATE TABLE ui_placement_usage_control (
    hub_scope text NOT NULL,
    manager_id text NOT NULL,
    owner_kind text NOT NULL CHECK (owner_kind IN ('hub_public', 'assistant_private')),
    enabled boolean NOT NULL DEFAULT true,
    generation bigint NOT NULL DEFAULT 1 CHECK (generation > 0),
    PRIMARY KEY (hub_scope, manager_id, owner_kind)
);

CREATE TABLE ui_placement_usage_daily (
    hub_scope text NOT NULL,
    manager_id text NOT NULL,
    -- Values are assistantwire.UIPlacementOwnerKindHubPublic / ...AssistantPrivate.
    owner_kind text NOT NULL CHECK (owner_kind IN ('hub_public', 'assistant_private')),
    day date NOT NULL,
    scope text NOT NULL,
    region_id text NOT NULL,
    entry_id text NOT NULL,
    uses_direct bigint NOT NULL CHECK (uses_direct >= 0),
    uses_overflow bigint NOT NULL CHECK (uses_overflow >= 0),
    PRIMARY KEY (hub_scope, manager_id, owner_kind, day, scope, region_id, entry_id),
    FOREIGN KEY (hub_scope, manager_id, owner_kind)
        REFERENCES ui_placement_usage_control (hub_scope, manager_id, owner_kind)
);
CREATE INDEX ui_placement_usage_expiry ON ui_placement_usage_daily (manager_id, day);
