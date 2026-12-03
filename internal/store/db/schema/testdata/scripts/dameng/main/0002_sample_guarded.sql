-- @rollback_safe false

-- 加列：达梦有 ADD COLUMN IF NOT EXISTS 写法。
-- @statement
ALTER TABLE sample_tokens ADD COLUMN IF NOT EXISTS expired_at TIMESTAMP

-- 建索引：达梦有 CREATE INDEX IF NOT EXISTS 写法。
-- @statement
CREATE INDEX IF NOT EXISTS sample_tokens_key_idx ON sample_tokens ("key")

-- 删索引：达梦上删除索引用 DROP INDEX，守卫用肯定形式。
-- @statement
{{- if hasIndex "sample_tokens" "sample_tokens_old_idx"}}
DROP INDEX sample_tokens_old_idx
{{- end }}

-- 改列的类型：按 columnType 的取值判断，改过之后条件不再成立。
-- @statement
{{- if eq (columnType "sample_tokens" "reason") "varchar(32)"}}
ALTER TABLE sample_tokens MODIFY reason VARCHAR(64)
{{- end }}
