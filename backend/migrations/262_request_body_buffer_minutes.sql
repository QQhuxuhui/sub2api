-- 请求体缓冲观测：每个 UTC 自然分钟一行。instances 的一级键是进程启动时生成的
-- 实例 UUID，值是该实例该分钟的完整快照（internal/pkg/bodyobs.Snapshot）。
-- 以后新增指标只改快照结构，不改表。过期行由本功能自带的任务清理。
CREATE TABLE IF NOT EXISTS request_body_buffer_minutes (
    bucket_start TIMESTAMPTZ PRIMARY KEY,
    instances    JSONB NOT NULL
);
