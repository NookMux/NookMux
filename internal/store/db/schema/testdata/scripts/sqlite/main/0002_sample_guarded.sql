-- @rollback_safe false

-- 加列：SQLite 没有 ADD COLUMN IF NOT EXISTS 写法，守卫用否定形式。
-- @statement
{{- if not (hasColumn "sample_tokens" "expired_at")}}
ALTER TABLE sample_tokens ADD COLUMN expired_at DATETIME
{{- end }}

-- 建索引：SQLite 有 CREATE INDEX IF NOT EXISTS 写法。
-- @statement
CREATE INDEX IF NOT EXISTS sample_tokens_key_idx ON sample_tokens (key)

-- 删索引：SQLite 有 DROP INDEX IF EXISTS 写法，守卫用肯定形式。
-- @statement
{{- if hasIndex "sample_tokens" "sample_tokens_old_idx"}}
DROP INDEX sample_tokens_old_idx
{{- end }}

-- 改列的类型：SQLite 不能修改已有列的类型。按 columnType 的取值判断旧列的类型，类型还是旧写法时
-- 加一个与新类型配套的列。
-- @statement
{{- if eq (columnType "sample_tokens" "reason") "varchar(32)"}}
{{- if not (hasColumn "sample_tokens" "reason_wide")}}
ALTER TABLE sample_tokens ADD COLUMN reason_wide VARCHAR(64)
{{- end }}
{{- end }}
