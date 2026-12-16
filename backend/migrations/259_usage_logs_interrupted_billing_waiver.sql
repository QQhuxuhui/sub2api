-- usage_logs：Gemini 请求被上游报错中断且没给用量时的免收记录。
--
-- interrupted_billing_waived 标记本条因此免收，interrupted_waived_cost 是本来要收的金额，
-- 与用量同行写入，供对账使用。与 empty_response_* 分开，避免混淆两种免收原因。
--
-- 带常量默认值的 ADD COLUMN 在 PostgreSQL 11+ 只改目录元数据，不重写分区数据；
-- 但仍需要在 usage_logs 及其分区上短暂获取 ACCESS EXCLUSIVE 锁，长事务会让它排队。
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS interrupted_billing_waived BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS interrupted_waived_cost NUMERIC(20,10) NOT NULL DEFAULT 0;
