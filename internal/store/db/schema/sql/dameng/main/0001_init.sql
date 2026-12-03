-- @rollback_safe true
-- @statement
CREATE TABLE "channels" ("id" BIGINT IDENTITY(1,1),"type" BIGINT DEFAULT 0,"key" text,"open_ai_organization" VARCHAR(8188 CHAR),"test_model" VARCHAR(8188 CHAR),"status" BIGINT DEFAULT 1,"name" VARCHAR(255 CHAR),"weight" BIGINT DEFAULT 0,"created_time" BIGINT,"test_time" BIGINT,"response_time" BIGINT,"base_url" VARCHAR(255 CHAR) DEFAULT '',"other" text,"balance" DOUBLE,"balance_updated_time" BIGINT,"models" text,"group" varchar(64) DEFAULT 'default',"used_quota" BIGINT DEFAULT 0,"model_mapping" text,"status_code_mapping" varchar(1024) DEFAULT '',"priority" BIGINT DEFAULT 0,"auto_ban" BIGINT DEFAULT 1,"other_info" text,"tag" VARCHAR(255 CHAR),"setting" text,"param_override" text,"header_override" text,"remark" varchar(255),"channel_info" json,"settings" text,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_channels_tag" ON "channels"("tag")
-- @statement
CREATE INDEX "idx_channels_name" ON "channels"("name")
-- @statement
CREATE TABLE "tickets" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT,"title" varchar(255) NOT NULL,"type" BIGINT DEFAULT 1,"status" BIGINT DEFAULT 1,"created_at" BIGINT,"updated_at" BIGINT,"closed_at" BIGINT DEFAULT 0,"deleted_at" TIMESTAMP WITH TIME ZONE,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_tickets_deleted_at" ON "tickets"("deleted_at")
-- @statement
CREATE INDEX "idx_tickets_created_at" ON "tickets"("created_at")
-- @statement
CREATE INDEX "idx_tickets_user_id" ON "tickets"("user_id")
-- @statement
CREATE INDEX "idx_ticket_status_updated_id" ON "tickets"("status","updated_at","id")
-- @statement
CREATE INDEX "idx_ticket_user_updated_id" ON "tickets"("user_id","updated_at","id")
-- @statement
CREATE INDEX "idx_ticket_updated_at_id" ON "tickets"("updated_at","id")
-- @statement
CREATE TABLE "ticket_entries" ("id" BIGINT IDENTITY(1,1),"ticket_id" BIGINT,"entry_type" BIGINT DEFAULT 1,"sender_user_id" BIGINT,"sender_name" varchar(64) NOT NULL,"sender_role" BIGINT DEFAULT 1,"content" text,"from_status" BIGINT DEFAULT 0,"to_status" BIGINT DEFAULT 0,"created_at" BIGINT,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_ticket_entries_created_at" ON "ticket_entries"("created_at")
-- @statement
CREATE INDEX "idx_ticket_entries_sender_user_id" ON "ticket_entries"("sender_user_id")
-- @statement
CREATE INDEX "idx_ticket_entries_ticket_id" ON "ticket_entries"("ticket_id")
-- @statement
CREATE INDEX "idx_ticket_entry_ticket_id_id" ON "ticket_entries"("ticket_id","id")
-- @statement
CREATE TABLE "tokens" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT,"key" varchar(64),"status" BIGINT DEFAULT 1,"name" VARCHAR(255 CHAR),"created_time" BIGINT,"accessed_time" BIGINT,"expired_time" BIGINT DEFAULT -1,"remain_quota" BIGINT DEFAULT 0,"unlimited_quota" BIT,"model_limits_enabled" BIT,"model_limits" text,"model_mapping" text,"allow_ips" VARCHAR(255 CHAR) DEFAULT '',"used_quota" BIGINT DEFAULT 0,"group" VARCHAR(255 CHAR) DEFAULT '',"cross_group_retry" BIT,"quota_type" BIGINT DEFAULT 0,"window_hours" BIGINT DEFAULT 0,"window_quota" BIGINT DEFAULT 0,"window_start_hour" BIGINT DEFAULT 0,"cycle_days" BIGINT DEFAULT 0,"cycle_quota" BIGINT DEFAULT 0,"window_used_quota" BIGINT DEFAULT 0,"window_start_time" BIGINT DEFAULT 0,"cycle_used_quota" BIGINT DEFAULT 0,"cycle_start_time" BIGINT DEFAULT 0,"deleted_at" TIMESTAMP WITH TIME ZONE,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_tokens_deleted_at" ON "tokens"("deleted_at")
-- @statement
CREATE INDEX "idx_tokens_name" ON "tokens"("name")
-- @statement
CREATE UNIQUE INDEX "idx_tokens_key" ON "tokens"("key")
-- @statement
CREATE INDEX "idx_tokens_user_id" ON "tokens"("user_id")
-- @statement
CREATE TABLE "users" ("id" BIGINT IDENTITY(1,1),"username" VARCHAR(255 CHAR),"password" VARCHAR(8188 CHAR) NOT NULL,"display_name" VARCHAR(255 CHAR),"role" BIGINT DEFAULT 1,"status" BIGINT DEFAULT 1,"email" VARCHAR(255 CHAR),"github_id" VARCHAR(255 CHAR),"access_token" char(32),"quota" BIGINT DEFAULT 0,"used_quota" BIGINT DEFAULT 0,"request_count" BIGINT DEFAULT 0,"group" varchar(64) DEFAULT 'default',"aff_code" varchar(32),"aff_count" BIGINT DEFAULT 0,"aff_quota" BIGINT DEFAULT 0,"aff_history" BIGINT DEFAULT 0,"inviter_id" BIGINT,"deleted_at" TIMESTAMP WITH TIME ZONE,"linux_do_id" VARCHAR(255 CHAR),"setting" text,"remark" varchar(255),"stripe_customer" varchar(64),"image_converted_count" BIGINT DEFAULT 0,"video_converted_count" BIGINT DEFAULT 0,"auth_version" BIGINT NOT NULL DEFAULT 1,"created_at" BIGINT,"last_login_at" BIGINT,PRIMARY KEY ("id"),CONSTRAINT "uni_users_username" UNIQUE ("username"))
-- @statement
CREATE INDEX "idx_users_created_at" ON "users"("created_at")
-- @statement
CREATE INDEX "idx_users_stripe_customer" ON "users"("stripe_customer")
-- @statement
CREATE INDEX "idx_users_linux_do_id" ON "users"("linux_do_id")
-- @statement
CREATE INDEX "idx_users_deleted_at" ON "users"("deleted_at")
-- @statement
CREATE INDEX "idx_users_inviter_id" ON "users"("inviter_id")
-- @statement
CREATE UNIQUE INDEX "idx_users_aff_code" ON "users"("aff_code")
-- @statement
CREATE UNIQUE INDEX "idx_users_access_token" ON "users"("access_token")
-- @statement
CREATE INDEX "idx_users_git_hub_id" ON "users"("github_id")
-- @statement
CREATE INDEX "idx_users_email" ON "users"("email")
-- @statement
CREATE INDEX "idx_users_display_name" ON "users"("display_name")
-- @statement
CREATE INDEX "idx_users_username" ON "users"("username")
-- @statement
CREATE TABLE "passkey_credentials" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT NOT NULL,"credential_id" varchar(512) NOT NULL,"public_key" text NOT NULL,"device_name" varchar(255),"attestation_type" varchar(255),"aa_guid" varchar(512),"sign_count" INT DEFAULT 0,"clone_warning" BIT,"user_present" BIT,"user_verified" BIT,"backup_eligible" BIT,"backup_state" BIT,"transports" text,"attachment" varchar(32),"last_used_at" TIMESTAMP WITH TIME ZONE,"created_at" TIMESTAMP WITH TIME ZONE,"updated_at" TIMESTAMP WITH TIME ZONE,"deleted_at" TIMESTAMP WITH TIME ZONE,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_passkey_credentials_deleted_at" ON "passkey_credentials"("deleted_at")
-- @statement
CREATE UNIQUE INDEX "idx_passkey_credentials_credential_id" ON "passkey_credentials"("credential_id")
-- @statement
CREATE INDEX "idx_passkey_credentials_by_user" ON "passkey_credentials"("user_id")
-- @statement
CREATE TABLE "options" ("key" VARCHAR(255 CHAR),"value" text,PRIMARY KEY ("key"))
-- @statement
CREATE TABLE "redemptions" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT,"key" char(32),"status" BIGINT DEFAULT 1,"name" VARCHAR(255 CHAR),"quota" BIGINT DEFAULT 100,"created_time" BIGINT,"redeemed_time" BIGINT,"used_user_id" BIGINT,"deleted_at" TIMESTAMP WITH TIME ZONE,"expired_time" BIGINT,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_redemptions_deleted_at" ON "redemptions"("deleted_at")
-- @statement
CREATE INDEX "idx_redemptions_name" ON "redemptions"("name")
-- @statement
CREATE UNIQUE INDEX "idx_redemptions_key" ON "redemptions"("key")
-- @statement
CREATE TABLE "abilities" ("group" varchar(64),"model" varchar(255),"channel_id" BIGINT,"enabled" BIT,"priority" BIGINT DEFAULT 0,"weight" BIGINT DEFAULT 0,"tag" VARCHAR(255 CHAR),PRIMARY KEY ("group","model","channel_id"))
-- @statement
CREATE INDEX "idx_abilities_tag" ON "abilities"("tag")
-- @statement
CREATE INDEX "idx_abilities_weight" ON "abilities"("weight")
-- @statement
CREATE INDEX "idx_abilities_priority" ON "abilities"("priority")
-- @statement
CREATE INDEX "idx_abilities_channel_id" ON "abilities"("channel_id")
-- @statement
CREATE TABLE "logs" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT,"created_at" BIGINT,"type" BIGINT,"content" text,"username" VARCHAR(255 CHAR) DEFAULT '',"token_name" VARCHAR(255 CHAR) DEFAULT '',"model_name" VARCHAR(255 CHAR) DEFAULT '',"quota" BIGINT DEFAULT 0,"prompt_tokens" BIGINT DEFAULT 0,"completion_tokens" BIGINT DEFAULT 0,"use_time" BIGINT DEFAULT 0,"is_stream" BIT,"channel_id" BIGINT,"channel_name" VARCHAR(255 CHAR) DEFAULT '',"token_id" BIGINT DEFAULT 0,"group" VARCHAR(255 CHAR),"ip" VARCHAR(255 CHAR) DEFAULT '',"ua" text,"x_title" text,"http_referer" text,"platform" varchar(32) DEFAULT '',"request_id" varchar(64) DEFAULT '',"upstream_request_id" varchar(128) DEFAULT '',"other" text,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_logs_upstream_request_id" ON "logs"("upstream_request_id")
-- @statement
CREATE INDEX "idx_logs_request_id" ON "logs"("request_id")
-- @statement
CREATE INDEX "idx_logs_ip" ON "logs"("ip")
-- @statement
CREATE INDEX "idx_logs_group" ON "logs"("group")
-- @statement
CREATE INDEX "idx_logs_token_id" ON "logs"("token_id")
-- @statement
CREATE INDEX "idx_logs_channel_id" ON "logs"("channel_id")
-- @statement
CREATE INDEX "idx_logs_model_name" ON "logs"("model_name")
-- @statement
CREATE INDEX "idx_logs_token_name" ON "logs"("token_name")
-- @statement
CREATE INDEX "index_username_model_name" ON "logs"("model_name","username")
-- @statement
CREATE INDEX "idx_logs_username" ON "logs"("username")
-- @statement
CREATE INDEX "idx_created_at_type" ON "logs"("created_at","type")
-- @statement
CREATE INDEX "idx_logs_user_id" ON "logs"("user_id")
-- @statement
CREATE INDEX "idx_user_id_id" ON "logs"("user_id","id")
-- @statement
CREATE INDEX "idx_created_at_id" ON "logs"("id","created_at")
-- @statement
CREATE TABLE "login_encryption_keys" ("id" BIGINT IDENTITY(1,1),"slot" varchar(32) NOT NULL,"private_key_pem" text NOT NULL,PRIMARY KEY ("id"))
-- @statement
CREATE UNIQUE INDEX "idx_login_encryption_keys_slot" ON "login_encryption_keys"("slot")
-- @statement
CREATE TABLE "stored_media" ("id" varchar(64),"user_id" BIGINT,"media_type" varchar(16),"channel_id" BIGINT,"created_at" BIGINT,"mime_type" varchar(255) DEFAULT '',"size_bytes" BIGINT DEFAULT 0,"sha256" char(64),"data" BLOB NOT NULL,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_stored_media_created_at" ON "stored_media"("created_at")
-- @statement
CREATE INDEX "idx_stored_media_user_type_sha" ON "stored_media"("user_id","media_type","sha256")
-- @statement
CREATE TABLE "top_ups" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT,"amount" BIGINT,"money" DOUBLE,"trade_no" varchar(255),"payment_method" varchar(50),"payment_provider" varchar(50) DEFAULT '',"create_time" BIGINT,"complete_time" BIGINT,"status" VARCHAR(8188 CHAR),PRIMARY KEY ("id"),CONSTRAINT "uni_top_ups_trade_no" UNIQUE ("trade_no"))
-- @statement
CREATE INDEX "idx_top_ups_trade_no" ON "top_ups"("trade_no")
-- @statement
CREATE INDEX "idx_top_ups_user_id" ON "top_ups"("user_id")
-- @statement
CREATE TABLE "quota_data" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT,"username" VARCHAR(64 CHAR) DEFAULT '',"model_name" VARCHAR(64 CHAR) DEFAULT '',"platform" VARCHAR(32 CHAR) DEFAULT '',"created_at" BIGINT,"token_used" BIGINT DEFAULT 0,"count" BIGINT DEFAULT 0,"fail_count" BIGINT DEFAULT 0,"quota" BIGINT DEFAULT 0,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_qdt_created_at" ON "quota_data"("created_at")
-- @statement
CREATE INDEX "idx_qdt_model_user_name" ON "quota_data"("model_name","username")
-- @statement
CREATE INDEX "idx_qdt_dim_time" ON "quota_data"("user_id","model_name","platform","created_at")
-- @statement
CREATE INDEX "idx_quota_data_user_id" ON "quota_data"("user_id")
-- @statement
CREATE TABLE "perf_metrics" ("id" BIGINT IDENTITY(1,1),"model_name" VARCHAR(128 CHAR),"group" VARCHAR(64 CHAR),"bucket_start" BIGINT,"request_count" BIGINT DEFAULT 0,"success_count" BIGINT DEFAULT 0,"total_latency_ms" BIGINT DEFAULT 0,"total_frt_ms" BIGINT DEFAULT 0,"frt_count" BIGINT DEFAULT 0,"output_tokens" BIGINT DEFAULT 0,"generation_ms" BIGINT DEFAULT 0,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_perf_bucket_ts" ON "perf_metrics"("bucket_start")
-- @statement
CREATE UNIQUE INDEX "uk_perf_model_group_bucket" ON "perf_metrics"("model_name","group","bucket_start")
-- @statement
CREATE TABLE "models" ("id" BIGINT IDENTITY(1,1),"model_name" VARCHAR(128 CHAR) NOT NULL,"description" text,"icon" varchar(128),"tags" varchar(255),"vendor_id" BIGINT,"endpoints" text,"context_length" BIGINT DEFAULT 0,"max_output_tokens" BIGINT DEFAULT 0,"input_modalities" text,"output_modalities" text,"capabilities" text,"knowledge_cutoff" varchar(32),"release_date" varchar(32),"parameter_count" varchar(64),"status" BIGINT DEFAULT 1,"sync_official" BIGINT DEFAULT 1,"created_time" BIGINT,"updated_time" BIGINT,"deleted_at" TIMESTAMP WITH TIME ZONE,"name_rule" BIGINT DEFAULT 0,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_models_deleted_at" ON "models"("deleted_at")
-- @statement
CREATE INDEX "idx_models_vendor_id" ON "models"("vendor_id")
-- @statement
CREATE UNIQUE INDEX "uk_model_name_delete_at" ON "models"("model_name","deleted_at")
-- @statement
CREATE TABLE "vendors" ("id" BIGINT IDENTITY(1,1),"name" VARCHAR(128 CHAR) NOT NULL,"description" text,"icon" varchar(128),"data_retention_days" BIGINT,"training_opt_out" BIT,"status" BIGINT DEFAULT 1,"created_time" BIGINT,"updated_time" BIGINT,"deleted_at" TIMESTAMP WITH TIME ZONE,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_vendors_deleted_at" ON "vendors"("deleted_at")
-- @statement
CREATE UNIQUE INDEX "uk_vendor_name_delete_at" ON "vendors"("name","deleted_at")
-- @statement
CREATE TABLE "prefill_groups" ("id" BIGINT IDENTITY(1,1),"name" VARCHAR(64 CHAR) NOT NULL,"type" VARCHAR(32 CHAR) NOT NULL,"items" json,"description" varchar(255),"created_time" BIGINT,"updated_time" BIGINT,"deleted_at" TIMESTAMP WITH TIME ZONE,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_prefill_groups_deleted_at" ON "prefill_groups"("deleted_at")
-- @statement
CREATE INDEX "idx_prefill_groups_type" ON "prefill_groups"("type")
-- @statement
CREATE UNIQUE INDEX "uk_prefill_name" ON "prefill_groups"("name")
-- @statement
CREATE TABLE "setups" ("id" BIGINT IDENTITY(1,1),"version" varchar(50) NOT NULL,"initialized_at" bigint NOT NULL,PRIMARY KEY ("id"))
-- @statement
CREATE TABLE "two_fas" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT NOT NULL,"secret" varchar(255) NOT NULL,"is_enabled" BIT,"failed_attempts" BIGINT DEFAULT 0,"locked_until" TIMESTAMP WITH TIME ZONE,"last_used_at" TIMESTAMP WITH TIME ZONE,"created_at" TIMESTAMP WITH TIME ZONE,"updated_at" TIMESTAMP WITH TIME ZONE,"deleted_at" TIMESTAMP WITH TIME ZONE,PRIMARY KEY ("id"),CONSTRAINT "uni_two_fas_user_id" UNIQUE ("user_id"))
-- @statement
CREATE INDEX "idx_two_fas_deleted_at" ON "two_fas"("deleted_at")
-- @statement
CREATE INDEX "idx_two_fas_user_id" ON "two_fas"("user_id")
-- @statement
CREATE TABLE "two_fa_backup_codes" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT NOT NULL,"code_hash" varchar(255) NOT NULL,"is_used" BIT,"used_at" TIMESTAMP WITH TIME ZONE,"created_at" TIMESTAMP WITH TIME ZONE,"deleted_at" TIMESTAMP WITH TIME ZONE,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_two_fa_backup_codes_deleted_at" ON "two_fa_backup_codes"("deleted_at")
-- @statement
CREATE INDEX "idx_two_fa_backup_codes_user_id" ON "two_fa_backup_codes"("user_id")
-- @statement
CREATE TABLE "checkins" ("id" BIGINT IDENTITY(1,1),"user_id" BIGINT NOT NULL,"checkin_date" varchar(10) NOT NULL,"quota_awarded" BIGINT NOT NULL,"created_at" BIGINT,PRIMARY KEY ("id"))
-- @statement
CREATE UNIQUE INDEX "idx_user_checkin_date" ON "checkins"("user_id","checkin_date")
-- @statement
CREATE TABLE "dynamic_ratio_rules" ("id" BIGINT IDENTITY(1,1),"enable" BIT DEFAULT 1,"group" VARCHAR(255 CHAR) NOT NULL,"models" VARCHAR(255 CHAR) DEFAULT '',"concurrency" BIGINT,"weekdays" VARCHAR(255 CHAR) DEFAULT '',"start_time" VARCHAR(255 CHAR) DEFAULT '',"end_time" VARCHAR(255 CHAR) DEFAULT '',"ratio" DOUBLE NOT NULL,"priority" BIGINT DEFAULT 0,"created_at" BIGINT NOT NULL,"updated_at" BIGINT NOT NULL,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_dynamic_ratio_rules_priority" ON "dynamic_ratio_rules"("priority")
-- @statement
CREATE INDEX "idx_dynamic_ratio_rules_group" ON "dynamic_ratio_rules"("group")
-- @statement
CREATE TABLE "audit_logs" ("id" BIGINT IDENTITY(1,1),"created_at" BIGINT,"username" varchar(255),"ip" varchar(64),"module" varchar(32),"action_type" varchar(16),"description" varchar(255),"before_data" text,"after_data" text,PRIMARY KEY ("id"))
-- @statement
CREATE INDEX "idx_audit_action_type" ON "audit_logs"("action_type")
-- @statement
CREATE INDEX "idx_audit_module" ON "audit_logs"("module")
-- @statement
CREATE INDEX "idx_audit_ip" ON "audit_logs"("ip")
-- @statement
CREATE INDEX "idx_audit_username" ON "audit_logs"("username")
-- @statement
CREATE INDEX "idx_audit_created_at" ON "audit_logs"("created_at")
-- @statement
CREATE TABLE "voices" ("id" BIGINT IDENTITY(1,1),"created_at" BIGINT,"updated_at" BIGINT,"type" varchar(16) NOT NULL,"operator_id" BIGINT,"operator_kind" varchar(16),"voice_id" varchar(256) NOT NULL,"quota_cost" BIGINT DEFAULT 0,"redirect_id" varchar(256),"allowed" BIT DEFAULT 0,"remark" varchar(255),PRIMARY KEY ("id"))
-- @statement
CREATE UNIQUE INDEX "uk_voices_voice_id" ON "voices"("voice_id")
-- @statement
CREATE INDEX "idx_voices_operator_id" ON "voices"("operator_id")
-- @statement
CREATE INDEX "idx_voices_type" ON "voices"("type")
-- @statement
CREATE INDEX "idx_voices_created_at" ON "voices"("created_at")
