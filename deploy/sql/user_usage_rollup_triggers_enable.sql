-- 重新启用汇总触发器，并清空汇总由后台作业全部重建。读取开关保持关闭，
-- 等 status 接口 caught_up=true 且 verify_user_usage_rollup.sql 核对一致后再手工打开。
--   psql -v ON_ERROR_STOP=1 -f user_usage_rollup_triggers_enable.sql
BEGIN;
SET LOCAL lock_timeout = '5s';
INSERT INTO settings (key, value, updated_at) VALUES
	('user_usage_rollup_read_enabled', 'false', NOW()),
	('admin_usage_rollup_read_enabled', 'false', NOW())
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at;
ALTER TABLE usage_logs ENABLE TRIGGER usage_logs_user_rollup_insert;
ALTER TABLE usage_logs ENABLE TRIGGER usage_logs_user_rollup_update;
ALTER TABLE usage_logs ENABLE TRIGGER usage_logs_user_rollup_delete;
UPDATE usage_user_rollup_state
SET published_until = retained_from, building_until = NULL, updated_at = NOW()
WHERE id = 1;
TRUNCATE usage_user_hourly_rollups;
DELETE FROM usage_user_rollup_dirty_hours;
COMMIT;
