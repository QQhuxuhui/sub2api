-- 通用用户类型：normal（默认）/ enterprise。取值由应用层校验，不加约束与索引。
ALTER TABLE users ADD COLUMN IF NOT EXISTS user_type VARCHAR(20) NOT NULL DEFAULT 'normal';
