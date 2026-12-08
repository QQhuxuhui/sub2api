package repository

// tempUnschedulableExemptSQLGuard 让打开「永不临时下线」开关
// (extra.temp_unschedulable_exempt)的账号跳过临时下线写入。
// 与 service.resolveAccountExtraBool 的真值保持一致：true / "true" / "1" / 1 / "t"。
const tempUnschedulableExemptSQLGuard = `COALESCE(lower(extra ->> 'temp_unschedulable_exempt'), '') NOT IN ('true', 't', '1')`
