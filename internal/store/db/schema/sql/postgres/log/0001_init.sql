-- @rollback_safe true
-- @statement
CREATE TABLE "logs" ("id" bigserial,"user_id" bigint,"created_at" bigint,"type" bigint,"content" text,"username" text DEFAULT '',"token_name" text DEFAULT '',"model_name" text DEFAULT '',"quota" bigint DEFAULT 0,"prompt_tokens" bigint DEFAULT 0,"completion_tokens" bigint DEFAULT 0,"use_time" bigint DEFAULT 0,"is_stream" boolean,"channel_id" bigint,"channel_name" text DEFAULT '',"token_id" bigint DEFAULT 0,"group" text,"ip" text DEFAULT '',"ua" text,"x_title" text,"http_referer" text,"platform" varchar(32) DEFAULT '',"request_id" varchar(64) DEFAULT '',"upstream_request_id" varchar(128) DEFAULT '',"other" text,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_upstream_request_id" ON "logs" ("upstream_request_id")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_request_id" ON "logs" ("request_id")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_ip" ON "logs" ("ip")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_group" ON "logs" ("group")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_token_id" ON "logs" ("token_id")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_channel_id" ON "logs" ("channel_id")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_model_name" ON "logs" ("model_name")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_token_name" ON "logs" ("token_name")
-- @statement
CREATE INDEX IF NOT EXISTS "index_username_model_name" ON "logs" ("model_name","username")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_username" ON "logs" ("username")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_created_at_type" ON "logs" ("created_at","type")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_logs_user_id" ON "logs" ("user_id")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_user_id_id" ON "logs" ("user_id","id")
-- @statement
CREATE INDEX IF NOT EXISTS "idx_created_at_id" ON "logs" ("id","created_at")
