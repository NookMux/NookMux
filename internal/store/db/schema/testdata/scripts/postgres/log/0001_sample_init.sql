-- @rollback_safe true

-- 日志库轨道示例脚本的版本 1，只供测试使用。
-- @statement
CREATE TABLE sample_logs (
	id INTEGER PRIMARY KEY,
	message TEXT
)
