-- @rollback_safe true

-- 示例脚本的版本 1，只供测试使用：在空库上建出示例表、日志表与一个旧索引。版本 1 不要求可以重复执行。
-- @statement
CREATE TABLE sample_tokens (
	id INTEGER PRIMARY KEY,
	key VARCHAR(64) NOT NULL,
	name VARCHAR(64),
	reason VARCHAR(32)
)
-- @statement
CREATE INDEX sample_tokens_old_idx ON sample_tokens (name)

-- 日志表：日志库与主库同库时它由主库轨道的版本 1 建出，日志库轨道的版本 1 不执行。
-- @statement
CREATE TABLE sample_logs (
	id INTEGER PRIMARY KEY,
	message TEXT
)
