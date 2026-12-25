-- IQ showcase becomes the group side of the intelligence monitor: an item is
-- probed with logic questions as well as a drawing, both through the real
-- gateway (intent routing included). Additive only, so the previous image can
-- still run on this schema; see iq_showcase_seed.go for what is repaired when
-- a newer image starts again after a rollback.

-- revision goes up with every change that affects answers or scoring.
ALTER TABLE iq_probe_question_sets ADD COLUMN IF NOT EXISTS revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE iq_probe_question_sets ADD COLUMN IF NOT EXISTS builtin BOOLEAN NOT NULL DEFAULT FALSE;
CREATE UNIQUE INDEX IF NOT EXISTS uq_iq_probe_question_sets_builtin ON iq_probe_question_sets (builtin) WHERE builtin;

-- The site-wide drawing prompt; the highest rev is the current one.
CREATE TABLE IF NOT EXISTS iq_showcase_prompts (
    rev SERIAL PRIMARY KEY,
    prompt TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- One running probe per group, whichever item or check it belongs to. No
-- foreign keys: deleting an item must not free the group before its worker
-- has noticed and stopped.
CREATE TABLE IF NOT EXISTS iq_showcase_group_leases (
    group_id BIGINT PRIMARY KEY,
    item_id BIGINT NOT NULL,
    check_kind VARCHAR(8) NOT NULL,
    token VARCHAR(64) NOT NULL,
    lease_until TIMESTAMPTZ NOT NULL
);

-- prompt always holds the full text to send; prompt_rev NULL marks it custom.
-- logic_set_id NULL means the built-in set.
ALTER TABLE iq_showcase_items
    ADD COLUMN IF NOT EXISTS public BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS svg_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS prompt_rev INTEGER,
    ADD COLUMN IF NOT EXISTS logic_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS logic_set_id BIGINT REFERENCES iq_probe_question_sets(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS logic_interval_minutes INTEGER NOT NULL DEFAULT 10,
    ADD COLUMN IF NOT EXISTS logic_next_run_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ADD COLUMN IF NOT EXISTS logic_rev INTEGER NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS logic_state_ver VARCHAR(40) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS alert_low_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS alert_invalid_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS alert_threshold DOUBLE PRECISION NOT NULL DEFAULT 0.7,
    ADD COLUMN IF NOT EXISTS alert_low_rounds INTEGER NOT NULL DEFAULT 2,
    ADD COLUMN IF NOT EXISTS alert_invalid_rounds INTEGER NOT NULL DEFAULT 3,
    ADD COLUMN IF NOT EXISTS alert_state VARCHAR(20) NOT NULL DEFAULT 'ok',
    ADD COLUMN IF NOT EXISTS alert_rev INTEGER NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS consecutive_low INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS consecutive_invalid INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS alert_pending_kind VARCHAR(20) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS alert_pending_body TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS alert_pending_attempts INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS alert_pending_next_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS alert_pending_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS alert_pending_to TEXT[], -- who still has to get it; NULL means everyone
    ADD COLUMN IF NOT EXISTS alert_told BOOLEAN NOT NULL DEFAULT FALSE, -- a problem mail may have arrived since the last recovery mail
    ADD COLUMN IF NOT EXISTS alert_send_token VARCHAR(40) NOT NULL DEFAULT '', -- the send in progress
    ADD COLUMN IF NOT EXISTS alert_send_until TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_iq_showcase_items_logic_due ON iq_showcase_items (logic_next_run_at) WHERE enabled AND logic_enabled;

-- Existing items start answering too; spread their first rounds.
UPDATE iq_showcase_items SET logic_next_run_at = NOW() + make_interval(mins => (id % 10)::int);

-- status: scored | invalid | skipped. Only finished rounds are stored. routes
-- is NULL until every answer's route is settled.
CREATE TABLE IF NOT EXISTS iq_showcase_runs (
    id BIGSERIAL PRIMARY KEY,
    item_id BIGINT NOT NULL REFERENCES iq_showcase_items(id) ON DELETE CASCADE,
    group_id BIGINT NOT NULL,
    api_key_id BIGINT,
    protocol VARCHAR(32) NOT NULL,
    model VARCHAR(200) NOT NULL,
    reasoning_effort VARCHAR(20) NOT NULL DEFAULT '',
    max_output_tokens INTEGER NOT NULL DEFAULT 0,
    set_id BIGINT NOT NULL DEFAULT 0,
    set_name VARCHAR(100) NOT NULL DEFAULT '',
    set_revision INTEGER NOT NULL DEFAULT 0,
    logic_rev INTEGER NOT NULL,
    trigger VARCHAR(20) NOT NULL DEFAULT 'schedule',
    status VARCHAR(20) NOT NULL,
    score DOUBLE PRECISION,
    total_count INTEGER NOT NULL DEFAULT 0,
    correct_count INTEGER NOT NULL DEFAULT 0,
    wrong_count INTEGER NOT NULL DEFAULT 0,
    format_error_count INTEGER NOT NULL DEFAULT 0,
    error_count INTEGER NOT NULL DEFAULT 0,
    earned_weight DOUBLE PRECISION NOT NULL DEFAULT 0,
    total_weight DOUBLE PRECISION NOT NULL DEFAULT 0,
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    message TEXT NOT NULL DEFAULT '',
    routes JSONB,
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_iq_showcase_runs_item ON iq_showcase_runs (item_id, started_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_iq_showcase_runs_started ON iq_showcase_runs (started_at);
CREATE INDEX IF NOT EXISTS idx_iq_showcase_runs_unrouted ON iq_showcase_runs (id) WHERE routes IS NULL;

-- route_state: '' not applicable | pending | resolved | unknown. account and
-- rule are admin-only.
CREATE TABLE IF NOT EXISTS iq_showcase_answers (
    id BIGSERIAL PRIMARY KEY,
    run_id BIGINT NOT NULL REFERENCES iq_showcase_runs(id) ON DELETE CASCADE,
    question_id BIGINT NOT NULL,
    question_title VARCHAR(200) NOT NULL DEFAULT '',
    expected_answer TEXT NOT NULL DEFAULT '',
    judge_type VARCHAR(20) NOT NULL DEFAULT 'exact',
    weight DOUBLE PRECISION NOT NULL DEFAULT 1,
    verdict VARCHAR(20) NOT NULL,
    extracted_answer TEXT NOT NULL DEFAULT '',
    response_text TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    http_status INTEGER NOT NULL DEFAULT 0,
    response_model VARCHAR(200) NOT NULL DEFAULT '',
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    reasoning_tokens BIGINT NOT NULL DEFAULT 0,
    latency_ms BIGINT NOT NULL DEFAULT 0,
    first_token_ms BIGINT NOT NULL DEFAULT 0,
    requested_at TIMESTAMPTZ,
    request_id VARCHAR(160) NOT NULL DEFAULT '',
    account_id BIGINT,
    account_name VARCHAR(200) NOT NULL DEFAULT '',
    intent_rule VARCHAR(64) NOT NULL DEFAULT '',
    route_state VARCHAR(10) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_iq_showcase_answers_run ON iq_showcase_answers (run_id, id);
CREATE INDEX IF NOT EXISTS idx_iq_showcase_answers_created ON iq_showcase_answers (created_at);
CREATE INDEX IF NOT EXISTS idx_iq_showcase_answers_pending ON iq_showcase_answers (created_at) WHERE route_state = 'pending';

ALTER TABLE iq_showcase_results
    ADD COLUMN IF NOT EXISTS prompt_rev INTEGER,
    ADD COLUMN IF NOT EXISTS api_key_id BIGINT,
    ADD COLUMN IF NOT EXISTS requested_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS request_id VARCHAR(160) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS account_id BIGINT,
    ADD COLUMN IF NOT EXISTS account_name VARCHAR(200) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS intent_rule VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS route_state VARCHAR(10) NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_iq_showcase_results_pending ON iq_showcase_results (created_at) WHERE route_state = 'pending';
