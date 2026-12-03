-- @rollback_safe false

-- 加列：PostgreSQL 与 openGauss 有 ADD COLUMN IF NOT EXISTS 写法。
-- @statement
ALTER TABLE sample_tokens ADD COLUMN IF NOT EXISTS expired_at TIMESTAMP

-- 建索引：语句带 IF NOT EXISTS，不处在守卫之内。
-- @statement
CREATE INDEX IF NOT EXISTS sample_tokens_key_idx ON sample_tokens (key)

-- 删索引：守卫用肯定形式，索引不存在时第二遍不下发。
-- @statement
{{- if hasIndex "sample_tokens" "sample_tokens_old_idx"}}
DROP INDEX sample_tokens_old_idx
{{- end }}

-- 改列的类型：按 columnType 的取值判断，改过之后条件不再成立。
-- @statement
{{- if eq (columnType "sample_tokens" "reason") "character varying(32)"}}
ALTER TABLE sample_tokens ALTER COLUMN reason TYPE VARCHAR(64)
{{- end }}
