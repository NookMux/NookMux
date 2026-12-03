-- @rollback_safe false

-- 加列：MySQL 没有 ADD COLUMN IF NOT EXISTS，整条语句处在守卫之内。
-- @statement
{{- if not (hasColumn "sample_tokens" "expired_at")}}
ALTER TABLE sample_tokens ADD COLUMN expired_at DATETIME
{{- end }}

-- 建索引：MySQL 没有 CREATE INDEX IF NOT EXISTS，整条语句处在守卫之内。
-- @statement
{{- if not (hasIndex "sample_tokens" "sample_tokens_key_idx")}}
CREATE INDEX sample_tokens_key_idx ON sample_tokens (`key`)
{{- end }}

-- 删索引：守卫用肯定形式，索引不存在时第二遍不下发。
-- @statement
{{- if hasIndex "sample_tokens" "sample_tokens_old_idx"}}
ALTER TABLE sample_tokens DROP INDEX sample_tokens_old_idx
{{- end }}

-- 改列的类型：按 columnType 的取值判断，改过之后条件不再成立。
-- @statement
{{- if eq (columnType "sample_tokens" "reason") "varchar(32)"}}
ALTER TABLE sample_tokens MODIFY COLUMN reason VARCHAR(64)
{{- end }}

-- 建表：MySQL 的 CREATE TABLE 有 IF NOT EXISTS 写法，可以不处在守卫之内。
-- @statement
CREATE TABLE IF NOT EXISTS sample_notes (
	id INT PRIMARY KEY,
	note TEXT
)
