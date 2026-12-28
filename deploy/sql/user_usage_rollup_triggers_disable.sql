-- 应急：usage_logs 写入因汇总触发器变慢或报错时执行。停用三个触发器并关闭两个读取开关。
-- 停用后汇总不再跟踪变化，重新启用必须用 user_usage_rollup_triggers_enable.sql（会全部重建）。
--   psql -v ON_ERROR_STOP=1 -f user_usage_rollup_triggers_disable.sql
BEGIN;
SET LOCAL lock_timeout = '5s';
INSERT INTO settings (key, value, updated_at) VALUES
	('user_usage_rollup_read_enabled', 'false', NOW()),
	('admin_usage_rollup_read_enabled', 'false', NOW())
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at;
ALTER TABLE usage_logs DISABLE TRIGGER usage_logs_user_rollup_insert;
ALTER TABLE usage_logs DISABLE TRIGGER usage_logs_user_rollup_update;
ALTER TABLE usage_logs DISABLE TRIGGER usage_logs_user_rollup_delete;
COMMIT;
