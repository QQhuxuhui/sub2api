-- Intent routing: allow prefixes. A request whose latest user message starts
-- with an enabled entry is not intent-routed at all (before keywords, judged
-- templates and Jev) and goes to the group's ordinary scheduling. Entries are
-- global, entered by an admin, and compared after lowercasing and collapsing
-- whitespace only (see intent_route_allow_prefix.go). hit_count is added to
-- in batches by each instance.
CREATE TABLE IF NOT EXISTS intent_route_allow_prefixes (
    id                BIGSERIAL PRIMARY KEY,
    prefix            TEXT NOT NULL,
    normalized_prefix TEXT NOT NULL,
    enabled           BOOLEAN NOT NULL DEFAULT TRUE,
    hit_count         BIGINT NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT intent_route_allow_prefixes_normalized_key UNIQUE (normalized_prefix)
);
