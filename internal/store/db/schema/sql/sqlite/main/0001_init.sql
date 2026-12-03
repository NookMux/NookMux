-- @rollback_safe true
-- @statement
CREATE TABLE `channels` (`id` integer PRIMARY KEY AUTOINCREMENT,`type` integer DEFAULT 0,`key` text,`open_ai_organization` text,`test_model` text,`status` integer DEFAULT 1,`name` text,`weight` integer DEFAULT 0,`created_time` integer,`test_time` integer,`response_time` integer,`base_url` text DEFAULT "",`other` text,`balance` real,`balance_updated_time` integer,`models` text,`group` varchar(64) DEFAULT "default",`used_quota` integer DEFAULT 0,`model_mapping` text,`status_code_mapping` varchar(1024) DEFAULT "",`priority` integer DEFAULT 0,`auto_ban` integer DEFAULT 1,`other_info` text,`tag` text,`setting` text,`param_override` text,`header_override` text,`remark` varchar(255),`channel_info` json,`settings` text)
-- @statement
CREATE INDEX `idx_channels_tag` ON `channels`(`tag`)
-- @statement
CREATE INDEX `idx_channels_name` ON `channels`(`name`)
-- @statement
CREATE TABLE `tickets` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer,`title` varchar(255) NOT NULL,`type` integer DEFAULT 1,`status` integer DEFAULT 1,`created_at` integer,`updated_at` integer,`closed_at` integer DEFAULT 0,`deleted_at` datetime)
-- @statement
CREATE INDEX `idx_tickets_deleted_at` ON `tickets`(`deleted_at`)
-- @statement
CREATE INDEX `idx_tickets_created_at` ON `tickets`(`created_at`)
-- @statement
CREATE INDEX `idx_tickets_user_id` ON `tickets`(`user_id`)
-- @statement
CREATE INDEX `idx_ticket_status_updated_id` ON `tickets`(`status`,`updated_at`,`id`)
-- @statement
CREATE INDEX `idx_ticket_user_updated_id` ON `tickets`(`user_id`,`updated_at`,`id`)
-- @statement
CREATE INDEX `idx_ticket_updated_at_id` ON `tickets`(`updated_at`,`id`)
-- @statement
CREATE TABLE `ticket_entries` (`id` integer PRIMARY KEY AUTOINCREMENT,`ticket_id` integer,`entry_type` integer DEFAULT 1,`sender_user_id` integer,`sender_name` varchar(64) NOT NULL,`sender_role` integer DEFAULT 1,`content` text,`from_status` integer DEFAULT 0,`to_status` integer DEFAULT 0,`created_at` integer)
-- @statement
CREATE INDEX `idx_ticket_entries_created_at` ON `ticket_entries`(`created_at`)
-- @statement
CREATE INDEX `idx_ticket_entries_sender_user_id` ON `ticket_entries`(`sender_user_id`)
-- @statement
CREATE INDEX `idx_ticket_entries_ticket_id` ON `ticket_entries`(`ticket_id`)
-- @statement
CREATE INDEX `idx_ticket_entry_ticket_id_id` ON `ticket_entries`(`ticket_id`,`id`)
-- @statement
CREATE TABLE `tokens` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer,`key` varchar(64),`status` integer DEFAULT 1,`name` text,`created_time` integer,`accessed_time` integer,`expired_time` integer DEFAULT -1,`remain_quota` integer DEFAULT 0,`unlimited_quota` numeric,`model_limits_enabled` numeric,`model_limits` text,`model_mapping` text,`allow_ips` text DEFAULT "",`used_quota` integer DEFAULT 0,`group` text DEFAULT "",`cross_group_retry` numeric,`quota_type` integer DEFAULT 0,`window_hours` integer DEFAULT 0,`window_quota` integer DEFAULT 0,`window_start_hour` integer DEFAULT 0,`cycle_days` integer DEFAULT 0,`cycle_quota` integer DEFAULT 0,`window_used_quota` integer DEFAULT 0,`window_start_time` integer DEFAULT 0,`cycle_used_quota` integer DEFAULT 0,`cycle_start_time` integer DEFAULT 0,`deleted_at` datetime)
-- @statement
CREATE INDEX `idx_tokens_deleted_at` ON `tokens`(`deleted_at`)
-- @statement
CREATE INDEX `idx_tokens_name` ON `tokens`(`name`)
-- @statement
CREATE UNIQUE INDEX `idx_tokens_key` ON `tokens`(`key`)
-- @statement
CREATE INDEX `idx_tokens_user_id` ON `tokens`(`user_id`)
-- @statement
CREATE TABLE `users` (`id` integer PRIMARY KEY AUTOINCREMENT,`username` text,`password` text NOT NULL,`display_name` text,`role` integer DEFAULT 1,`status` integer DEFAULT 1,`email` text,`github_id` text,`access_token` char(32),`quota` integer DEFAULT 0,`used_quota` integer DEFAULT 0,`request_count` integer DEFAULT 0,`group` varchar(64) DEFAULT "default",`aff_code` varchar(32),`aff_count` integer DEFAULT 0,`aff_quota` integer DEFAULT 0,`aff_history` integer DEFAULT 0,`inviter_id` integer,`deleted_at` datetime,`linux_do_id` text,`setting` text,`remark` varchar(255),`stripe_customer` varchar(64),`image_converted_count` integer DEFAULT 0,`video_converted_count` integer DEFAULT 0,`auth_version` integer NOT NULL DEFAULT 1,`created_at` integer,`last_login_at` integer,CONSTRAINT `uni_users_username` UNIQUE (`username`))
-- @statement
CREATE INDEX `idx_users_created_at` ON `users`(`created_at`)
-- @statement
CREATE INDEX `idx_users_stripe_customer` ON `users`(`stripe_customer`)
-- @statement
CREATE INDEX `idx_users_linux_do_id` ON `users`(`linux_do_id`)
-- @statement
CREATE INDEX `idx_users_deleted_at` ON `users`(`deleted_at`)
-- @statement
CREATE INDEX `idx_users_inviter_id` ON `users`(`inviter_id`)
-- @statement
CREATE UNIQUE INDEX `idx_users_aff_code` ON `users`(`aff_code`)
-- @statement
CREATE UNIQUE INDEX `idx_users_access_token` ON `users`(`access_token`)
-- @statement
CREATE INDEX `idx_users_git_hub_id` ON `users`(`github_id`)
-- @statement
CREATE INDEX `idx_users_email` ON `users`(`email`)
-- @statement
CREATE INDEX `idx_users_display_name` ON `users`(`display_name`)
-- @statement
CREATE INDEX `idx_users_username` ON `users`(`username`)
-- @statement
CREATE TABLE `passkey_credentials` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer NOT NULL,`credential_id` varchar(512) NOT NULL,`public_key` text NOT NULL,`device_name` varchar(255),`attestation_type` varchar(255),`aa_guid` varchar(512),`sign_count` integer DEFAULT 0,`clone_warning` numeric,`user_present` numeric,`user_verified` numeric,`backup_eligible` numeric,`backup_state` numeric,`transports` text,`attachment` varchar(32),`last_used_at` datetime,`created_at` datetime,`updated_at` datetime,`deleted_at` datetime)
-- @statement
CREATE INDEX `idx_passkey_credentials_deleted_at` ON `passkey_credentials`(`deleted_at`)
-- @statement
CREATE UNIQUE INDEX `idx_passkey_credentials_credential_id` ON `passkey_credentials`(`credential_id`)
-- @statement
CREATE INDEX `idx_passkey_credentials_by_user` ON `passkey_credentials`(`user_id`)
-- @statement
CREATE TABLE `options` (`key` text,`value` text,PRIMARY KEY (`key`))
-- @statement
CREATE TABLE `redemptions` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer,`key` char(32),`status` integer DEFAULT 1,`name` text,`quota` integer DEFAULT 100,`created_time` integer,`redeemed_time` integer,`used_user_id` integer,`deleted_at` datetime,`expired_time` integer)
-- @statement
CREATE INDEX `idx_redemptions_deleted_at` ON `redemptions`(`deleted_at`)
-- @statement
CREATE INDEX `idx_redemptions_name` ON `redemptions`(`name`)
-- @statement
CREATE UNIQUE INDEX `idx_redemptions_key` ON `redemptions`(`key`)
-- @statement
CREATE TABLE `abilities` (`group` varchar(64),`model` varchar(255),`channel_id` integer,`enabled` numeric,`priority` integer DEFAULT 0,`weight` integer DEFAULT 0,`tag` text,PRIMARY KEY (`group`,`model`,`channel_id`))
-- @statement
CREATE INDEX `idx_abilities_tag` ON `abilities`(`tag`)
-- @statement
CREATE INDEX `idx_abilities_weight` ON `abilities`(`weight`)
-- @statement
CREATE INDEX `idx_abilities_priority` ON `abilities`(`priority`)
-- @statement
CREATE INDEX `idx_abilities_channel_id` ON `abilities`(`channel_id`)
-- @statement
CREATE TABLE `logs` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer,`created_at` integer,`type` integer,`content` text,`username` text DEFAULT "",`token_name` text DEFAULT "",`model_name` text DEFAULT "",`quota` integer DEFAULT 0,`prompt_tokens` integer DEFAULT 0,`completion_tokens` integer DEFAULT 0,`use_time` integer DEFAULT 0,`is_stream` numeric,`channel_id` integer,`channel_name` text DEFAULT "",`token_id` integer DEFAULT 0,`group` text,`ip` text DEFAULT "",`ua` text,`x_title` text,`http_referer` text,`platform` varchar(32) DEFAULT "",`request_id` varchar(64) DEFAULT "",`upstream_request_id` varchar(128) DEFAULT "",`other` text)
-- @statement
CREATE INDEX `idx_logs_upstream_request_id` ON `logs`(`upstream_request_id`)
-- @statement
CREATE INDEX `idx_logs_request_id` ON `logs`(`request_id`)
-- @statement
CREATE INDEX `idx_logs_ip` ON `logs`(`ip`)
-- @statement
CREATE INDEX `idx_logs_group` ON `logs`(`group`)
-- @statement
CREATE INDEX `idx_logs_token_id` ON `logs`(`token_id`)
-- @statement
CREATE INDEX `idx_logs_channel_id` ON `logs`(`channel_id`)
-- @statement
CREATE INDEX `idx_logs_model_name` ON `logs`(`model_name`)
-- @statement
CREATE INDEX `idx_logs_token_name` ON `logs`(`token_name`)
-- @statement
CREATE INDEX `index_username_model_name` ON `logs`(`model_name`,`username`)
-- @statement
CREATE INDEX `idx_logs_username` ON `logs`(`username`)
-- @statement
CREATE INDEX `idx_created_at_type` ON `logs`(`created_at`,`type`)
-- @statement
CREATE INDEX `idx_logs_user_id` ON `logs`(`user_id`)
-- @statement
CREATE INDEX `idx_user_id_id` ON `logs`(`user_id`,`id`)
-- @statement
CREATE INDEX `idx_created_at_id` ON `logs`(`id`,`created_at`)
-- @statement
CREATE TABLE `login_encryption_keys` (`id` integer PRIMARY KEY AUTOINCREMENT,`slot` varchar(32) NOT NULL,`private_key_pem` text NOT NULL)
-- @statement
CREATE UNIQUE INDEX `idx_login_encryption_keys_slot` ON `login_encryption_keys`(`slot`)
-- @statement
CREATE TABLE `stored_media` (`id` varchar(64),`user_id` integer,`media_type` varchar(16),`channel_id` integer,`created_at` integer,`mime_type` varchar(255) DEFAULT "",`size_bytes` integer DEFAULT 0,`sha256` char(64),`data` BLOB NOT NULL,PRIMARY KEY (`id`))
-- @statement
CREATE INDEX `idx_stored_media_created_at` ON `stored_media`(`created_at`)
-- @statement
CREATE INDEX `idx_stored_media_user_type_sha` ON `stored_media`(`user_id`,`media_type`,`sha256`)
-- @statement
CREATE TABLE `top_ups` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer,`amount` integer,`money` real,`trade_no` varchar(255),`payment_method` varchar(50),`payment_provider` varchar(50) DEFAULT "",`create_time` integer,`complete_time` integer,`status` text,CONSTRAINT `uni_top_ups_trade_no` UNIQUE (`trade_no`))
-- @statement
CREATE INDEX `idx_top_ups_trade_no` ON `top_ups`(`trade_no`)
-- @statement
CREATE INDEX `idx_top_ups_user_id` ON `top_ups`(`user_id`)
-- @statement
CREATE TABLE `quota_data` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer,`username` text DEFAULT "",`model_name` text DEFAULT "",`platform` text DEFAULT "",`created_at` integer,`token_used` integer DEFAULT 0,`count` integer DEFAULT 0,`fail_count` integer DEFAULT 0,`quota` integer DEFAULT 0)
-- @statement
CREATE INDEX `idx_qdt_created_at` ON `quota_data`(`created_at`)
-- @statement
CREATE INDEX `idx_qdt_model_user_name` ON `quota_data`(`model_name`,`username`)
-- @statement
CREATE INDEX `idx_qdt_dim_time` ON `quota_data`(`user_id`,`model_name`,`platform`,`created_at`)
-- @statement
CREATE INDEX `idx_quota_data_user_id` ON `quota_data`(`user_id`)
-- @statement
CREATE TABLE `perf_metrics` (`id` integer PRIMARY KEY AUTOINCREMENT,`model_name` text,`group` text,`bucket_start` integer,`request_count` integer DEFAULT 0,`success_count` integer DEFAULT 0,`total_latency_ms` integer DEFAULT 0,`total_frt_ms` integer DEFAULT 0,`frt_count` integer DEFAULT 0,`output_tokens` integer DEFAULT 0,`generation_ms` integer DEFAULT 0)
-- @statement
CREATE INDEX `idx_perf_bucket_ts` ON `perf_metrics`(`bucket_start`)
-- @statement
CREATE UNIQUE INDEX `uk_perf_model_group_bucket` ON `perf_metrics`(`model_name`,`group`,`bucket_start`)
-- @statement
CREATE TABLE `models` (`id` integer PRIMARY KEY AUTOINCREMENT,`model_name` text NOT NULL,`description` text,`icon` varchar(128),`tags` varchar(255),`vendor_id` integer,`endpoints` text,`context_length` integer DEFAULT 0,`max_output_tokens` integer DEFAULT 0,`input_modalities` text,`output_modalities` text,`capabilities` text,`knowledge_cutoff` varchar(32),`release_date` varchar(32),`parameter_count` varchar(64),`status` integer DEFAULT 1,`sync_official` integer DEFAULT 1,`created_time` integer,`updated_time` integer,`deleted_at` datetime,`name_rule` integer DEFAULT 0)
-- @statement
CREATE INDEX `idx_models_deleted_at` ON `models`(`deleted_at`)
-- @statement
CREATE INDEX `idx_models_vendor_id` ON `models`(`vendor_id`)
-- @statement
CREATE UNIQUE INDEX `uk_model_name_delete_at` ON `models`(`model_name`,`deleted_at`)
-- @statement
CREATE TABLE `vendors` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`description` text,`icon` varchar(128),`data_retention_days` integer,`training_opt_out` numeric,`status` integer DEFAULT 1,`created_time` integer,`updated_time` integer,`deleted_at` datetime)
-- @statement
CREATE INDEX `idx_vendors_deleted_at` ON `vendors`(`deleted_at`)
-- @statement
CREATE UNIQUE INDEX `uk_vendor_name_delete_at` ON `vendors`(`name`,`deleted_at`)
-- @statement
CREATE TABLE `prefill_groups` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`type` text NOT NULL,`items` json,`description` varchar(255),`created_time` integer,`updated_time` integer,`deleted_at` datetime)
-- @statement
CREATE INDEX `idx_prefill_groups_deleted_at` ON `prefill_groups`(`deleted_at`)
-- @statement
CREATE INDEX `idx_prefill_groups_type` ON `prefill_groups`(`type`)
-- @statement
CREATE UNIQUE INDEX `uk_prefill_name` ON `prefill_groups`(`name`) WHERE deleted_at IS NULL
-- @statement
CREATE TABLE `setups` (`id` integer PRIMARY KEY AUTOINCREMENT,`version` varchar(50) NOT NULL,`initialized_at` bigint NOT NULL)
-- @statement
CREATE TABLE `two_fas` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer NOT NULL,`secret` varchar(255) NOT NULL,`is_enabled` numeric,`failed_attempts` integer DEFAULT 0,`locked_until` datetime,`last_used_at` datetime,`created_at` datetime,`updated_at` datetime,`deleted_at` datetime,CONSTRAINT `uni_two_fas_user_id` UNIQUE (`user_id`))
-- @statement
CREATE INDEX `idx_two_fas_deleted_at` ON `two_fas`(`deleted_at`)
-- @statement
CREATE INDEX `idx_two_fas_user_id` ON `two_fas`(`user_id`)
-- @statement
CREATE TABLE `two_fa_backup_codes` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer NOT NULL,`code_hash` varchar(255) NOT NULL,`is_used` numeric,`used_at` datetime,`created_at` datetime,`deleted_at` datetime)
-- @statement
CREATE INDEX `idx_two_fa_backup_codes_deleted_at` ON `two_fa_backup_codes`(`deleted_at`)
-- @statement
CREATE INDEX `idx_two_fa_backup_codes_user_id` ON `two_fa_backup_codes`(`user_id`)
-- @statement
CREATE TABLE `checkins` (`id` integer PRIMARY KEY AUTOINCREMENT,`user_id` integer NOT NULL,`checkin_date` varchar(10) NOT NULL,`quota_awarded` integer NOT NULL,`created_at` integer)
-- @statement
CREATE UNIQUE INDEX `idx_user_checkin_date` ON `checkins`(`user_id`,`checkin_date`)
-- @statement
CREATE TABLE `dynamic_ratio_rules` (`id` integer PRIMARY KEY AUTOINCREMENT,`enable` numeric DEFAULT true,`group` text NOT NULL,`models` text DEFAULT "",`concurrency` integer,`weekdays` text DEFAULT "",`start_time` text DEFAULT "",`end_time` text DEFAULT "",`ratio` real NOT NULL,`priority` integer DEFAULT 0,`created_at` integer NOT NULL,`updated_at` integer NOT NULL)
-- @statement
CREATE INDEX `idx_dynamic_ratio_rules_priority` ON `dynamic_ratio_rules`(`priority`)
-- @statement
CREATE INDEX `idx_dynamic_ratio_rules_group` ON `dynamic_ratio_rules`(`group`)
-- @statement
CREATE TABLE `audit_logs` (`id` integer PRIMARY KEY AUTOINCREMENT,`created_at` integer,`username` varchar(255),`ip` varchar(64),`module` varchar(32),`action_type` varchar(16),`description` varchar(255),`before_data` text,`after_data` text)
-- @statement
CREATE INDEX `idx_audit_action_type` ON `audit_logs`(`action_type`)
-- @statement
CREATE INDEX `idx_audit_module` ON `audit_logs`(`module`)
-- @statement
CREATE INDEX `idx_audit_ip` ON `audit_logs`(`ip`)
-- @statement
CREATE INDEX `idx_audit_username` ON `audit_logs`(`username`)
-- @statement
CREATE INDEX `idx_audit_created_at` ON `audit_logs`(`created_at`)
-- @statement
CREATE TABLE `voices` (`id` integer PRIMARY KEY AUTOINCREMENT,`created_at` integer,`updated_at` integer,`type` varchar(16) NOT NULL,`operator_id` integer,`operator_kind` varchar(16),`voice_id` varchar(256) NOT NULL,`quota_cost` integer DEFAULT 0,`redirect_id` varchar(256),`allowed` numeric DEFAULT false,`remark` varchar(255))
-- @statement
CREATE UNIQUE INDEX `uk_voices_voice_id` ON `voices`(`voice_id`)
-- @statement
CREATE INDEX `idx_voices_operator_id` ON `voices`(`operator_id`)
-- @statement
CREATE INDEX `idx_voices_type` ON `voices`(`type`)
-- @statement
CREATE INDEX `idx_voices_created_at` ON `voices`(`created_at`)
