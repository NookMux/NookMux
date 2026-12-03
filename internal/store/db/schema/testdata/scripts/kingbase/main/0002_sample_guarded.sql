-- @rollback_safe false

-- 加列：金仓有 ADD COLUMN IF NOT EXISTS 写法。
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

-- 改列的类型：金仓的 format_type 在长度后面多写 char，所以这个脚本放在金仓自己的目录里。
-- @statement
{{- if eq (columnType "sample_tokens" "reason") "character varying(32 char)"}}
ALTER TABLE sample_tokens ALTER COLUMN reason TYPE VARCHAR(64)
{{- end }}
