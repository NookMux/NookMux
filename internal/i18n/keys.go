package i18n

// Message keys for i18n translations
// Use these constants instead of hardcoded strings

// Common error messages
const (
	MsgInvalidParams      = "common.invalid_params"
	MsgDatabaseError      = "common.database_error"
	MsgGenerateFailed     = "common.generate_failed"
	MsgUpdateFailed       = "common.update_failed"
	MsgConfigFetchFailed  = "common.config_fetch_failed"
	MsgJobIDRequired      = "common.job_id_required"
	MsgTaskNotFound       = "common.task_not_found"
	MsgDeprecatedAPI      = "common.deprecated_api"
	MsgInvalidToken       = "common.invalid_token"
	MsgNotLoggedIn        = "common.not_logged_in"
	MsgInvalidRequestBody = "common.invalid_request_body"
)

// Misc/common API messages
const (
	MsgMiscDBConnectionFailed           = "misc.db_connection_failed"
	MsgMiscEmailAliasRejected           = "misc.email_alias_rejected"
	MsgMiscEmailTaken                   = "misc.email_taken"
	MsgMiscEmailSendFailed              = "misc.email_send_failed"
	MsgMiscPasswordResetLinkInvalid     = "misc.password_reset_link_invalid"
	MsgMiscPasswordResetEmailSent       = "misc.password_reset_email_sent"
	MsgMiscPasswordResetSuccess         = "misc.password_reset_success"
	MsgMiscPasswordInvalid              = "misc.password_invalid"
	MsgMiscUsageLogFieldsParseFailed    = "misc.usage_log_fields_parse_failed"
	MsgMiscServerRunning                = "misc.server_running"
	MsgMiscEmailDomainWhitelistRejected = "misc.email_domain_whitelist_rejected"
	MsgMiscMigrated                     = "misc.migrated"
)

// Dashboard related messages
const (
	MsgDashboardQuotaDataDisabled        = "dashboard.quota_data_disabled"
	MsgDashboardUserAnalyticsDisabled    = "dashboard.user_analytics_disabled"
	MsgDashboardMediaConvertDisabled     = "dashboard.media_convert_disabled"
	MsgDashboardTimeRangeTooLong         = "dashboard.time_range_too_long"
	MsgDashboardInvalidTimeRange         = "dashboard.invalid_time_range"
	MsgDashboardRecalculateComplete      = "dashboard.recalculate_complete"
	MsgDashboardMissingAffinityClearArgs = "dashboard.missing_affinity_clear_args"
)

// Dashboard config related messages
const (
	MsgDashboardConfigGetFailed       = "dashboard_config.get_failed"
	MsgDashboardConfigRequestInvalid  = "dashboard_config.request_invalid"
	MsgDashboardConfigNoUpdates       = "dashboard_config.no_updates"
	MsgDashboardConfigUpdateFailed    = "dashboard_config.update_failed"
	MsgDashboardConfigSerializeFailed = "dashboard_config.serialize_failed"
	MsgDashboardConfigResetFailed     = "dashboard_config.reset_failed"
	MsgDashboardConfigUpdated         = "dashboard_config.updated"
	MsgDashboardConfigReset           = "dashboard_config.reset"
)

// Setup related messages
const (
	MsgSetupAlreadyInitialized = "setup.already_initialized"
	MsgSetupRequestInvalid     = "setup.request_invalid"
	MsgSetupUsernameTooLong    = "setup.username_too_long"
	MsgSetupPasswordMismatch   = "setup.password_mismatch"
	MsgSetupPasswordMin        = "setup.password_min"
	MsgSetupSystemError        = "setup.system_error"
	MsgSetupCreateAdminFailed  = "setup.create_admin_failed"
	MsgSetupInitFailed         = "setup.init_failed"
	MsgSetupInitSuccess        = "setup.init_success"
)

// Token related messages
const (
	MsgTokenNameTooLong           = "token.name_too_long"
	MsgTokenQuotaNegative         = "token.quota_negative"
	MsgTokenQuotaExceedMax        = "token.quota_exceed_max"
	MsgTokenGenerateFailed        = "token.generate_failed"
	MsgTokenGetInfoFailed         = "token.get_info_failed"
	MsgTokenExpiredCannotEnable   = "token.expired_cannot_enable"
	MsgTokenExhaustedCannotEnable = "token.exhausted_cannot_enable"
	MsgTokenWindowHoursMin        = "token.window_hours_min"
	MsgTokenWindowQuotaPositive   = "token.window_quota_positive"
	MsgTokenWindowStartRange      = "token.window_start_range"
	MsgTokenCycleDaysMin          = "token.cycle_days_min"
	MsgTokenCycleQuotaPositive    = "token.cycle_quota_positive"
	MsgTokenInvalidQuotaType      = "token.invalid_quota_type"
	MsgTokenNoAuthHeader          = "token.no_auth_header"
	MsgTokenInvalidBearer         = "token.invalid_bearer"
	MsgTokenAuthorized            = "token.authorized"
	MsgTokenMaxLimitReached       = "token.max_limit_reached"
	MsgTokenInvalidModelMapping   = "token.invalid_model_mapping"
)

// Redemption related messages
const (
	MsgRedemptionNameLength        = "redemption.name_length"
	MsgRedemptionCountPositive     = "redemption.count_positive"
	MsgRedemptionCountMax          = "redemption.count_max"
	MsgRedemptionCreateFailed      = "redemption.create_failed"
	MsgRedemptionExpireTimeInvalid = "redemption.expire_time_invalid"
)

// User related messages
const (
	MsgUserPasswordLoginDisabled     = "user.password_login_disabled"
	MsgUserRegisterDisabled          = "user.register_disabled"
	MsgUserPasswordRegisterDisabled  = "user.password_register_disabled"
	MsgUserUsernameOrPasswordError   = "user.username_or_password_error"
	MsgUserLoginUnavailable          = "user.login_unavailable"
	MsgUserExists                    = "user.exists"
	MsgUserNotExists                 = "user.not_exists"
	MsgUserSessionSaveFailed         = "user.session_save_failed"
	MsgUserRequire2FA                = "user.require_2fa"
	MsgUserEmailVerificationRequired = "user.email_verification_required"
	MsgUserVerificationCodeError     = "user.verification_code_error"
	MsgUserInputInvalid              = "user.input_invalid"
	MsgUserNoPermissionSameLevel     = "user.no_permission_same_level"
	MsgUserNoPermissionHigherLevel   = "user.no_permission_higher_level"
	MsgUserCannotCreateHigherLevel   = "user.cannot_create_higher_level"
	MsgUserCannotDeleteRootUser      = "user.cannot_delete_root_user"
	MsgUserCannotDisableRootUser     = "user.cannot_disable_root_user"
	MsgUserCannotDemoteRootUser      = "user.cannot_demote_root_user"
	MsgUserAlreadyAdmin              = "user.already_admin"
	MsgUserAlreadyCommon             = "user.already_common"
	MsgUserAdminCannotPromote        = "user.admin_cannot_promote"
	MsgUserTransferSuccess           = "user.transfer_success"
	MsgUserTransferFailed            = "user.transfer_failed"
	MsgUserTopUpProcessing           = "user.topup_processing"
	MsgUserRegisterFailed            = "user.register_failed"
	MsgUserDefaultTokenFailed        = "user.default_token_failed"
	MsgUserBanned                    = "user.banned"
	MsgUserBanInvalidIdentifier      = "user.ban.invalid_identifier"
	MsgUserBanGitHubUserNotFound     = "user.ban.github_user_not_found"
	MsgUserBanGitHubRateLimited      = "user.ban.github_rate_limited"
	MsgUserBanGitHubLookupFailed     = "user.ban.github_lookup_failed"
	MsgUserBanPlaceholderFailed      = "user.ban.placeholder_failed"
	MsgUserBanRemarkTooLong          = "user.ban.remark_too_long"
)

// Prefill group related messages
const (
	MsgPrefillGroupNameTypeRequired = "prefill_group.name_type_required"
	MsgPrefillGroupNameExists       = "prefill_group.name_exists"
	MsgPrefillGroupMissingID        = "prefill_group.missing_id"
)

// Model metadata related messages
const (
	MsgModelMetaNameRequired = "model_meta.name_required"
	MsgModelMetaNameExists   = "model_meta.name_exists"
	MsgModelMetaMissingID    = "model_meta.missing_id"
)

// Vendor metadata related messages
const (
	MsgVendorMetaNameRequired = "vendor_meta.name_required"
	MsgVendorMetaNameExists   = "vendor_meta.name_exists"
	MsgVendorMetaMissingID    = "vendor_meta.missing_id"
)

// Dynamic ratio related messages
const (
	MsgDynamicRatioRuleIDRequired = "dynamic_ratio.rule_id_required"
	MsgDynamicRatioInvalidRuleID  = "dynamic_ratio.invalid_rule_id"
	MsgDynamicRatioIDListRequired = "dynamic_ratio.id_list_required"
	MsgDynamicRatioGroupForbidden = "dynamic_ratio.group_forbidden"
)

// Ticket related messages
const (
	MsgTicketInvalidID = "ticket.invalid_id"
)

// Channel related messages
const (
	MsgChannelMultiKeyBalanceUnsupported       = "channel.multi_key_balance_unsupported"
	MsgChannelBalanceNotImplemented            = "channel.balance_not_implemented"
	MsgChannelTestAlreadyRunning               = "channel.test_already_running"
	MsgChannelResponseTimeExceeded             = "channel.response_time_exceeded"
	MsgChannelGetTagsFailed                    = "channel.get_tags_failed"
	MsgChannelCountTagsFailed                  = "channel.count_tags_failed"
	MsgChannelGetTagChannelsFailed             = "channel.get_tag_channels_failed"
	MsgChannelCountFailed                      = "channel.count_failed"
	MsgChannelListFailed                       = "channel.list_failed"
	MsgChannelTypeStatsFailed                  = "channel.type_stats_failed"
	MsgChannelGetKeyFailed                     = "channel.get_key_failed"
	MsgChannelParseResponseFailed              = "channel.parse_response_failed"
	MsgChannelIDFormatError                    = "channel.id_format_error"
	MsgChannelGetInfoFailed                    = "channel.get_info_failed"
	MsgChannelNotFound                         = "channel.not_found"
	MsgChannelGetSuccess                       = "channel.get_success"
	MsgChannelSettingsInvalid                  = "channel.settings_invalid"
	MsgChannelModelNameTooLong                 = "channel.model_name_too_long"
	MsgChannelVertexRegionRequired             = "channel.vertex_region_required"
	MsgChannelVertexRegionJSONInvalid          = "channel.vertex_region_json_invalid"
	MsgChannelVertexRegionDefaultMissing       = "channel.vertex_region_default_missing"
	MsgChannelVertexBatchKeysJSONInvalid       = "channel.vertex_batch_keys_json_invalid"
	MsgChannelVertexKeyJSONEncodeFailed        = "channel.vertex_key_json_encode_failed"
	MsgChannelVertexBatchKeysEmpty             = "channel.vertex_batch_keys_empty"
	MsgChannelAddModeUnsupported               = "channel.add_mode_unsupported"
	MsgChannelParamInvalid                     = "channel.param_invalid"
	MsgChannelTagRequired                      = "channel.tag_required"
	MsgChannelParamOverrideJSONInvalid         = "channel.param_override_json_invalid"
	MsgChannelHeaderOverrideJSONInvalid        = "channel.header_override_json_invalid"
	MsgChannelAppendKeysParseFailed            = "channel.append_keys_parse_failed"
	MsgChannelMultiKeyModeInvalid              = "channel.multi_key_mode_invalid"
	MsgChannelCopyInfoFailed                   = "channel.copy_info_failed"
	MsgChannelCopyFailed                       = "channel.copy_failed"
	MsgChannelNotMultiKey                      = "channel.not_multi_key"
	MsgChannelDisableKeyIndexRequired          = "channel.disable_key_index_required"
	MsgChannelEnableKeyIndexRequired           = "channel.enable_key_index_required"
	MsgChannelDeleteKeyIndexRequired           = "channel.delete_key_index_required"
	MsgChannelKeyIndexOutOfRange               = "channel.key_index_out_of_range"
	MsgChannelKeyDisabled                      = "channel.key_disabled"
	MsgChannelKeyEnabled                       = "channel.key_enabled"
	MsgChannelKeysEnabled                      = "channel.keys_enabled"
	MsgChannelNoKeysToDisable                  = "channel.no_keys_to_disable"
	MsgChannelKeysDisabled                     = "channel.keys_disabled"
	MsgChannelLastKeyCannotDelete              = "channel.last_key_cannot_delete"
	MsgChannelKeyDeleted                       = "channel.key_deleted"
	MsgChannelNoAutoDisabledKeysToDelete       = "channel.no_auto_disabled_keys_to_delete"
	MsgChannelAutoDisabledKeysDeleted          = "channel.auto_disabled_keys_deleted"
	MsgChannelOperationUnsupported             = "channel.operation_unsupported"
	MsgChannelNotPlan                          = "channel.not_plan"
	MsgChannelQuotaQueryFailed                 = "channel.quota_query_failed"
	MsgChannelUsageUnsupported                 = "channel.usage_unsupported"
	MsgChannelTimeFormatInvalid                = "channel.time_format_invalid"
	MsgChannelEndBeforeStart                   = "channel.end_before_start"
	MsgChannelTimeRangeTooLong31Days           = "channel.time_range_too_long_31_days"
	MsgChannelUsageQueryFailed                 = "channel.usage_query_failed"
	MsgChannelRiskUnsupported                  = "channel.risk_unsupported"
	MsgChannelRiskCheckFailed                  = "channel.risk_check_failed"
	MsgChannelContactUnsupported               = "channel.contact_unsupported"
	MsgChannelContactQueryFailed               = "channel.contact_query_failed"
	MsgChannelKeyInvalid                       = "channel.key_invalid"
	MsgChannelActivityUnsupported              = "channel.activity_unsupported"
	MsgChannelActivityQueryFailed              = "channel.activity_query_failed"
	MsgChannelResetCardUnsupported             = "channel.reset_card_unsupported"
	MsgChannelResetCardQueryFailed             = "channel.reset_card_query_failed"
	MsgChannelResetCardUseFailed               = "channel.reset_card_use_failed"
	MsgChannelOllamaGetModelsFailed            = "channel.ollama_get_models_failed"
	MsgChannelGeminiGetModelsFailed            = "channel.gemini_get_models_failed"
	MsgChannelOllamaVersionFailed              = "channel.ollama_version_failed"
	MsgChannelInvalidRequest                   = "channel.invalid_request"
	MsgChannelFetchModelsFailed                = "channel.fetch_models_failed"
	MsgChannelFetchProvidersFailed             = "channel.fetch_providers_failed"
	MsgChannelProvidersOpenRouterOnly          = "channel.providers_openrouter_only"
	MsgChannelInvalidID                        = "channel.invalid_id"
	MsgChannelInvalidRequestParameters         = "channel.invalid_request_parameters"
	MsgChannelIdAndModelRequired               = "channel.id_and_model_required"
	MsgChannelOllamaOnly                       = "channel.ollama_only"
	MsgChannelPullModelFailed                  = "channel.pull_model_failed"
	MsgChannelPullModelSuccess                 = "channel.pull_model_success"
	MsgChannelDeleteModelFailed                = "channel.delete_model_failed"
	MsgChannelDeleteModelSuccess               = "channel.delete_model_success"
	MsgChannelEmpty                            = "channel.empty"
	MsgChannelInvalidType                      = "channel.invalid_type"
	MsgChannelUnsupportedType                  = "channel.unsupported_type"
	MsgChannelTestToolNotSupported             = "channel.test_tool_not_supported"
	MsgChannelTestNotSupported                 = "channel.test_not_supported"
	MsgChannelResponsesCompactionOnlyOpenAI    = "channel.responses_compaction_only_openai"
	MsgChannelInvalidApiType                   = "channel.invalid_api_type"
	MsgChannelInvalidEmbeddingRequest          = "channel.invalid_embedding_request"
	MsgChannelInvalidImageRequest              = "channel.invalid_image_request"
	MsgChannelInvalidRerankRequest             = "channel.invalid_rerank_request"
	MsgChannelInvalidResponseRequest           = "channel.invalid_response_request"
	MsgChannelInvalidResponseCompactionRequest = "channel.invalid_response_compaction_request"
	MsgChannelInvalidGeneralRequest            = "channel.invalid_general_request"
	MsgChannelEmptyModelResponse               = "channel.empty_model_response"
	MsgChannelReasoningOnlyResponse            = "channel.reasoning_only_response"
	MsgChannelRuleNameRequired                 = "channel.rule_name_required"
	MsgChannelKeyFpRequired                    = "channel.key_fp_required"
	MsgChannelAutoGroupsNotEnabled             = "channel.auto_groups_not_enabled"
	MsgChannelProxyEmpty                       = "channel.proxy_empty"
	MsgChannelProxyInvalid                     = "channel.proxy_invalid"
	MsgChannelProxyRequestFailed               = "channel.proxy_request_failed"
	MsgChannelProxyUnexpectedStatus            = "channel.proxy_unexpected_status"
	MsgChannelProxyEmptyResponse               = "channel.proxy_empty_response"
	MsgChannelNotifyTestCompletedTitle         = "channel.notify_test_completed_title"
	MsgChannelNotifyTestCompletedBody          = "channel.notify_test_completed_body"
	MsgChannelNotifyDisabledTitle              = "channel.notify_disabled_title"
	MsgChannelNotifyDisabledBody               = "channel.notify_disabled_body"
	MsgChannelNotifyEnabledTitle               = "channel.notify_enabled_title"
	MsgChannelNotifyEnabledBody                = "channel.notify_enabled_body"
	MsgChannelDisableReasonQuotaUsedUp         = "channel.disable_reason_quota_used_up"
)

// Relay related messages
const (
	MsgRelayRetryGetChannelFailed = "relay.retry_get_channel_failed"
	MsgRelayRetryChannelNotFound  = "relay.retry_channel_not_found"
)

// Auth middleware messages
const (
	MsgAuthNoPermissionNotLoggedIn = "auth.no_permission_not_logged_in"
	MsgAuthAccessTokenInvalid      = "auth.access_token_invalid"
	MsgAuthUserInfoInvalid         = "auth.user_info_invalid"
	MsgAuthSessionExpired          = "auth.session_expired"
	MsgAuthMissingNewAPIUser       = "auth.missing_new_api_user"
	MsgAuthInvalidNewAPIUser       = "auth.invalid_new_api_user"
	MsgAuthNewAPIUserMismatch      = "auth.new_api_user_mismatch"
	MsgAuthUserBanned              = "auth.user_banned"
	MsgAuthInsufficientPermission  = "auth.insufficient_permission"
	MsgAuthInvalidClientIP         = "auth.invalid_client_ip"
	MsgAuthIPNotAllowed            = "auth.ip_not_allowed"
	MsgAuthGroupAccessDenied       = "auth.group_access_denied"
	MsgAuthGroupDeprecated         = "auth.group_deprecated"
	MsgAuthSpecificChannelDenied   = "auth.specific_channel_denied"
	MsgAuthEmailRateLimitWait      = "auth.email_rate_limit_wait"
	MsgAuthEmailRateLimit          = "auth.email_rate_limit"
	MsgAuthTurnstileTokenEmpty     = "auth.turnstile_token_empty"
	MsgAuthTurnstileVerifyFailed   = "auth.turnstile_verify_failed"
	MsgRateLimitSuccessReached     = "rate_limit.success_reached"
	MsgRateLimitTotalReached       = "rate_limit.total_reached"
)

// Distributor middleware messages
const (
	MsgDistributorInvalidRequest         = "distributor.invalid_request"
	MsgDistributorInvalidChannelID       = "distributor.invalid_channel_id"
	MsgDistributorChannelDisabled        = "distributor.channel_disabled"
	MsgDistributorTokenNoModelAccess     = "distributor.token_no_model_access"
	MsgDistributorTokenModelNotAllowed   = "distributor.token_model_not_allowed"
	MsgDistributorModelRequired          = "distributor.model_required"
	MsgDistributorInvalidPlaygroundReq   = "distributor.invalid_playground_request"
	MsgDistributorGroupAccessDenied      = "distributor.group_access_denied"
	MsgDistributorSelectChannelFailed    = "distributor.select_channel_failed"
	MsgDistributorNoAvailableChannel     = "distributor.no_available_channel"
	MsgDistributorTokenModelMappingCycle = "distributor.token_model_mapping_cycle"
)

// Option related messages
const (
	MsgOptionKeyRequired                     = "option.key_required"
	MsgOptionReadForbidden                   = "option.read_forbidden"
	MsgOptionNotFound                        = "option.not_found"
	MsgOptionJSONMapUnsupported              = "option.json_map_unsupported"
	MsgOptionJSONMapParseFailed              = "option.json_map_parse_failed"
	MsgOptionJSONArrayUnsupported            = "option.json_array_unsupported"
	MsgOptionMigratedToVoiceManagement       = "option.migrated_to_voice_management"
	MsgOptionInvalidParams                   = "option.invalid_params"
	MsgOptionMapKeyRequired                  = "option.map_key_required"
	MsgOptionMapItemNotFound                 = "option.map_item_not_found"
	MsgOptionMiniMaxSettingFailed            = "option.minimax_setting_failed"
	MsgOptionOriginalMapItemNotFound         = "option.original_map_item_not_found"
	MsgOptionMapKeyExists                    = "option.map_key_exists"
	MsgOptionMapValueJSONRequired            = "option.map_value_json_required"
	MsgOptionRemoved                         = "option.removed"
	MsgOptionValueTypeInvalid                = "option.value_type_invalid"
	MsgOptionGitHubOAuthConfigRequired       = "option.github_oauth_config_required"
	MsgOptionLinuxDOOAuthConfigRequired      = "option.linuxdo_oauth_config_required"
	MsgOptionEmailDomainRequired             = "option.email_domain_required"
	MsgOptionTurnstileConfigRequired         = "option.turnstile_config_required"
	MsgOptionAudioRatioFailed                = "option.audio_ratio_failed"
	MsgOptionAudioCompletionRatioFailed      = "option.audio_completion_ratio_failed"
	MsgOptionCreateCacheRatioFailed          = "option.create_cache_ratio_failed"
	MsgOptionContextPricingFailed            = "option.context_pricing_failed"
	MsgOptionTokenKeyPrefixInvalid           = "option.token_key_prefix_invalid"
	MsgOptionRetryTimesRange                 = "option.retry_times_range"
	MsgOptionRetryTimesPositiveWhenEnable    = "option.retry_times_positive_when_enable"
	MsgOptionRetryEnabledMustBool            = "option.retry_enabled_must_bool"
	MsgOptionRetryEnableNeedsPositive        = "option.retry_enable_needs_positive"
	MsgOptionToolBillingRulesParseFailed     = "option.tool_billing_rules_parse_failed"
	MsgOptionToolBillingRulesSetFailed       = "option.tool_billing_rules_set_failed"
	MsgOptionLogCleanupValueInvalid          = "option.log_cleanup_value_invalid"
	MsgOptionLogCleanupUnitInvalid           = "option.log_cleanup_unit_invalid"
	MsgOptionLogCleanupTargetsInvalid        = "option.log_cleanup_targets_invalid"
	MsgOptionPerfMetricsFlushIntervalInvalid = "option.perf_metrics_flush_interval_invalid"
	MsgOptionPerfMetricsBucketTimeInvalid    = "option.perf_metrics_bucket_time_invalid"
	MsgOptionPerfMetricsRetentionInvalid     = "option.perf_metrics_retention_invalid"
)

// Model sync and audit messages
const (
	MsgModelSyncGetModelsFailed         = "model_sync.get_models_failed"
	MsgModelSyncFetchUpstreamFailed     = "model_sync.fetch_upstream_failed"
	MsgModelSyncPartialFailure          = "model_sync.partial_failure"
	MsgAuditFetchFailed                 = "audit.fetch_failed"
	MsgPlaygroundAccessTokenUnsupported = "playground.access_token_unsupported"
	MsgTopupStripeInvalidAPIKey         = "topup.stripe_invalid_api_key"
	MsgUserOriginalPasswordError        = "user.original_password_error"
	MsgUserPasswordUnset                = "user.password_unset"
)

// Check-in related messages
const (
	MsgCheckinDisabled = "checkin.disabled"
	MsgCheckinSuccess  = "checkin.success"
)

// Custom voice related messages
const (
	MsgCustomVoiceNotLoggedIn         = "custom_voice.not_logged_in"
	MsgCustomVoiceUploadAudioRequired = "custom_voice.upload_audio_required"
)

// Pricing related messages
const (
	MsgPricingResetModelRatioSuccess       = "pricing.reset_model_ratio_success"
	MsgPricingResetToolBillingRulesSuccess = "pricing.reset_tool_billing_rules_success"
	MsgPricingModelNameRequired            = "pricing.model_name_required"
)

// Quota related messages
const (
	MsgQuotaThresholdGtZero      = "quota.threshold_gt_zero"
	MsgQuotaUserNotEnough        = "quota.user_not_enough"
	MsgQuotaTokenNotEnough       = "quota.token_not_enough"
	MsgQuotaNegative             = "quota.negative"
	MsgQuotaTokenWindowNotEnough = "quota.token_window_not_enough"
	MsgQuotaTokenCycleNotEnough  = "quota.token_cycle_not_enough"
	MsgQuotaRelayInfoNil         = "quota.relay_info_nil"
	MsgQuotaEmptyUsage           = "quota.empty_usage"
)

// Setting related messages
const (
	MsgSettingInvalidType      = "setting.invalid_type"
	MsgSettingWebhookEmpty     = "setting.webhook_empty"
	MsgSettingWebhookInvalid   = "setting.webhook_invalid"
	MsgSettingEmailInvalid     = "setting.email_invalid"
	MsgSettingBarkUrlEmpty     = "setting.bark_url_empty"
	MsgSettingBarkUrlInvalid   = "setting.bark_url_invalid"
	MsgSettingGotifyUrlEmpty   = "setting.gotify_url_empty"
	MsgSettingGotifyTokenEmpty = "setting.gotify_token_empty"
	MsgSettingGotifyUrlInvalid = "setting.gotify_url_invalid"
	MsgSettingUrlMustHttp      = "setting.url_must_http"
	MsgSettingSaved            = "setting.saved"
)

// OAuth related messages
const (
	MsgOAuthInvalidCode     = "oauth.invalid_code"
	MsgOAuthGetUserErr      = "oauth.get_user_error"
	MsgOAuthUnknownProvider = "oauth.unknown_provider"
	MsgOAuthStateInvalid    = "oauth.state_invalid"
	MsgOAuthNotEnabled      = "oauth.not_enabled"
	MsgOAuthUserDeleted     = "oauth.user_deleted"
	MsgOAuthUserBanned      = "oauth.user_banned"
	MsgOAuthBindSuccess     = "oauth.bind_success"
	MsgOAuthAlreadyBound    = "oauth.already_bound"
	MsgOAuthConnectFailed   = "oauth.connect_failed"
	MsgOAuthTokenFailed     = "oauth.token_failed"
	MsgOAuthUserInfoEmpty   = "oauth.user_info_empty"
	MsgOAuthTrustLevelLow   = "oauth.trust_level_low"
)

// Model layer error messages (for translation in controller)
const (
	MsgRedeemFailed             = "redeem.failed"
	MsgUuidDuplicate            = "common.uuid_duplicate"
	MsgInvalidInput             = "common.invalid_input"
	MsgCommonGetUserGroupFailed = "common.get_user_group_failed"
)

// Voice management related messages
const (
	MsgVoiceNotAuthorized       = "voice.not_authorized"
	MsgVoiceNotAuthorizedWithID = "voice.not_authorized_with_id"
	MsgVoiceIDRequired          = "voice.voice_id_required"
	MsgVoiceInvalidType         = "voice.voice_invalid_type"
	MsgVoiceInvalidID           = "voice.voice_invalid_id"
	MsgVoiceNotFound            = "voice.voice_not_found"
)

// Passkey related messages
const (
	MsgPasskeyLoginDisabled      = "passkey.login_disabled"
	MsgPasskeyNotBound           = "passkey.not_bound"
	MsgPasskeyLimitReached       = "passkey.limit_reached"
	MsgPasskeyCreateFailed       = "passkey.create_failed"
	MsgPasskeyRegisterOK         = "passkey.register_success"
	MsgPasskeyInvalidID          = "passkey.invalid_id"
	MsgPasskeyDeleteDenied       = "passkey.delete_denied"
	MsgPasskeyUnbound            = "passkey.unbound"
	MsgPasskeyStateInvalid       = "passkey.state_invalid"
	MsgPasskeyUpdateFailed       = "passkey.update_failed"
	MsgPasskeyUserDisabled       = "passkey.user_disabled"
	MsgPasskeyInvalidUserID      = "passkey.invalid_user_id"
	MsgPasskeyResetOK            = "passkey.reset_success"
	MsgPasskeyVerifyOK           = "passkey.verify_success"
	MsgPasskeyUpdateDenied       = "passkey.update_denied"
	MsgPasskeyRequestInvalid     = "passkey.request_invalid"
	MsgPasskeyUpdated            = "passkey.updated"
	MsgPasskeySecureRequired     = "passkey.secure_required"
	MsgPasskeyInvalidSession     = "passkey.invalid_session"
	MsgPasskeyCredentialNotFound = "passkey.credential_not_found"
	MsgPasskeyUserInfoFailed     = "passkey.user_info_failed"
	MsgPasskeyUserHandleMismatch = "passkey.user_handle_mismatch"
	MsgPasskeySaveVerifyFailed   = "passkey.save_verify_failed"
	MsgPasskeyVerifyFailed       = "passkey.verify_failed"
	MsgPasskeyConfigInvalid      = "passkey.config_invalid"
)

// Secure verification related messages
const (
	MsgSecureVerifyNoMethod            = "secure_verification.no_method"
	MsgSecureVerifyTwoFANotEnabled     = "secure_verification.twofa_not_enabled"
	MsgSecureVerifyPasskeyNotEnabled   = "secure_verification.passkey_not_enabled"
	MsgSecureVerifyCodeRequired        = "secure_verification.code_required"
	MsgSecureVerifyPasskeyRequired     = "secure_verification.passkey_required"
	MsgSecureVerifyUnsupportedMethod   = "secure_verification.unsupported_method"
	MsgSecureVerifyFailed              = "secure_verification.failed"
	MsgSecureVerifySuccess             = "secure_verification.success"
	MsgSecureVerifyInvalidPasskeyState = "secure_verification.invalid_passkey_state"
	MsgSecureVerifyRequired            = "secure_verification.required"
	MsgSecureVerifyInvalid             = "secure_verification.invalid"
	MsgSecureVerifyExpired             = "secure_verification.expired"
	MsgSecureVerifyPasswordNotSet      = "secure_verification.password_not_set"
)

// Two-factor authentication related messages
const (
	MsgTwoFAAlreadyEnabledReset  = "twofa.already_enabled_reset"
	MsgTwoFASecretGenerateFailed = "twofa.secret_generate_failed"
	MsgTwoFABackupGenerateFailed = "twofa.backup_generate_failed"
	MsgTwoFABackupSaveFailed     = "twofa.backup_save_failed"
	MsgTwoFASetupInitSuccess     = "twofa.setup_init_success"
	MsgTwoFASetupRequired        = "twofa.setup_required"
	MsgTwoFAAlreadyEnabled       = "twofa.already_enabled"
	MsgTwoFACodeInvalid          = "twofa.code_invalid"
	MsgTwoFALocked               = "twofa.locked"
	MsgTwoFAEnableSuccess        = "twofa.enable_success"
	MsgTwoFANotEnabled           = "twofa.not_enabled"
	MsgTwoFADisableSuccess       = "twofa.disable_success"
	MsgTwoFABackupRegenerateOK   = "twofa.backup_regenerate_success"
	MsgTwoFASessionExpired       = "twofa.session_expired"
	MsgTwoFASessionInvalid       = "twofa.session_invalid"
	MsgTwoFAAdminForbidden       = "twofa.admin_forbidden"
	MsgTwoFAAdminDisabled        = "twofa.admin_disabled"
)

// Stored media related messages
const (
	MsgStoredMediaIDRequired       = "stored_media.id_required"
	MsgStoredMediaMediaTypeInvalid = "stored_media.media_type_invalid"
	MsgStoredMediaNotFound         = "stored_media.not_found"
	MsgStoredMediaForbidden        = "stored_media.forbidden"
	MsgStoredMediaNoValidIDs       = "stored_media.no_valid_ids"
)

// Perf metrics related messages
const (
	MsgPerfMetricsModelRequired = "perf_metrics.model_required"
	MsgPerfMetricsHoursInvalid  = "perf_metrics.hours_invalid"
)

// Performance related messages
const (
	MsgPerformanceDiskCacheCleared = "performance.disk_cache_cleared"
	MsgPerformanceStatsReset       = "performance.stats_reset"
	MsgPerformanceGCExecuted       = "performance.gc_executed"
)

// Rankings related messages
const (
	MsgRankingsDisabled = "rankings.disabled"
)

// Top-up related messages
const (
	MsgTopupAmountExceedMax          = "topup.amount_exceed_max"
	MsgTopupQuotaInvalid             = "topup.quota_invalid"
	MsgTopupSuccessUrlUntrusted      = "topup.success_url_untrusted"
	MsgTopupCancelUrlUntrusted       = "topup.cancel_url_untrusted"
	MsgTopupUnsupportedChannel       = "topup.unsupported_channel"
	MsgTopupAmountBelowMin           = "topup.amount_below_min"
	MsgTopupGetGroupFailed           = "topup.get_group_failed"
	MsgTopupGetUserFailed            = "topup.get_user_failed"
	MsgTopupPayAmountTooLow          = "topup.pay_amount_too_low"
	MsgTopupPaymentMethodNotFound    = "topup.payment_method_not_found"
	MsgTopupPaymentConfigMissing     = "topup.payment_config_missing"
	MsgTopupPaymentInitFailed        = "topup.payment_init_failed"
	MsgTopupOrderCreateFailed        = "topup.order_create_failed"
	MsgTopupInvalidParams            = "topup.invalid_params"
	MsgTopupSuccess                  = "topup.success"
	MsgTopupFailed                   = "topup.failed"
	MsgTopupOrderNotFound            = "topup.order_not_found"
	MsgTopupCheckProviderUnsupported = "topup.check_provider_unsupported"
	MsgTopupCheckStatusNotPending    = "topup.check_status_not_pending"
	MsgTopupCheckGatewayFailed       = "topup.check_gateway_failed"
	MsgTopupCheckOrderMismatch       = "topup.check_order_mismatch"
)

// Channel affinity related messages
const (
	MsgChannelAffinityRuleNameRequired        = "channel_affinity.rule_name_required"
	MsgChannelAffinitySettingNotInitialized   = "channel_affinity.setting_not_initialized"
	MsgChannelAffinityUnknownRuleName         = "channel_affinity.unknown_rule_name"
	MsgChannelAffinityIncludeRuleNameDisabled = "channel_affinity.include_rule_name_disabled"
)

// Billing related messages
const (
	MsgBillingRelayInfoNil       = "billing.relay_info_nil"
	MsgBillingUserQuotaNotEnough = "billing.user_quota_not_enough"
	MsgBillingPrepaidFailed      = "billing.prepaid_failed"
)

// Console settings validation messages (admin config)
const (
	MsgConsoleTypeApiInfo        = "console.type_api_info"
	MsgConsoleTypeAnnouncement   = "console.type_announcement"
	MsgConsoleTypeFaq            = "console.type_faq"
	MsgConsoleTypeUptimeKuma     = "console.type_uptime_kuma_group"
	MsgConsoleTypeGroup          = "console.type_group"
	MsgConsoleParseFailed        = "console.parse_failed"
	MsgConsoleURLFormatInvalid   = "console.url_format_invalid"
	MsgConsoleURLParseFailed     = "console.url_parse_failed"
	MsgConsoleDangerousContent   = "console.dangerous_content"
	MsgConsoleUnknownSettingType = "console.unknown_setting_type"

	MsgConsoleUsageLogFieldsParseFailed  = "console.usage_log_fields_parse_failed"
	MsgConsoleUsageLogFieldUnknown       = "console.usage_log_field_unknown"
	MsgConsoleUsageLogFieldParseFailed   = "console.usage_log_field_parse_failed"
	MsgConsoleUsageLogFieldMissingAdmin  = "console.usage_log_field_missing_admin"
	MsgConsoleUsageLogFieldMissingUser   = "console.usage_log_field_missing_user"
	MsgConsoleUsageLogFieldAdminNotBool  = "console.usage_log_field_admin_not_bool"
	MsgConsoleUsageLogFieldUserNotBool   = "console.usage_log_field_user_not_bool"
	MsgConsoleApiInfoLimitExceeded       = "console.api_info_limit_exceeded"
	MsgConsoleApiInfoMissingURL          = "console.api_info_missing_url"
	MsgConsoleApiInfoMissingRoute        = "console.api_info_missing_route"
	MsgConsoleApiInfoMissingDescription  = "console.api_info_missing_description"
	MsgConsoleApiInfoMissingColor        = "console.api_info_missing_color"
	MsgConsoleApiInfoURLTooLong          = "console.api_info_url_too_long"
	MsgConsoleApiInfoRouteTooLong        = "console.api_info_route_too_long"
	MsgConsoleApiInfoDescriptionTooLong  = "console.api_info_description_too_long"
	MsgConsoleApiInfoColorInvalid        = "console.api_info_color_invalid"
	MsgConsoleAnnouncementLimitExceeded  = "console.announcement_limit_exceeded"
	MsgConsoleAnnouncementMissingContent = "console.announcement_missing_content"
	MsgConsoleAnnouncementMissingDate    = "console.announcement_missing_publish_date"
	MsgConsoleAnnouncementDateEmpty      = "console.announcement_publish_date_empty"
	MsgConsoleAnnouncementDateInvalid    = "console.announcement_publish_date_invalid"
	MsgConsoleAnnouncementTypeInvalid    = "console.announcement_type_invalid"
	MsgConsoleAnnouncementContentTooLong = "console.announcement_content_too_long"
	MsgConsoleAnnouncementExtraTooLong   = "console.announcement_extra_too_long"
	MsgConsoleFaqLimitExceeded           = "console.faq_limit_exceeded"
	MsgConsoleFaqMissingQuestion         = "console.faq_missing_question"
	MsgConsoleFaqMissingAnswer           = "console.faq_missing_answer"
	MsgConsoleFaqQuestionTooLong         = "console.faq_question_too_long"
	MsgConsoleFaqAnswerTooLong           = "console.faq_answer_too_long"
	MsgConsoleUptimeKumaLimitExceeded    = "console.uptime_kuma_limit_exceeded"
	MsgConsoleGroupMissingCategoryName   = "console.group_missing_category_name"
	MsgConsoleGroupCategoryNameDuplicate = "console.group_category_name_duplicate"
	MsgConsoleGroupMissingURL            = "console.group_missing_url"
	MsgConsoleGroupMissingSlug           = "console.group_missing_slug"
	MsgConsoleGroupCategoryNameTooLong   = "console.group_category_name_too_long"
	MsgConsoleGroupURLTooLong            = "console.group_url_too_long"
	MsgConsoleGroupSlugTooLong           = "console.group_slug_too_long"
	MsgConsoleGroupDescriptionTooLong    = "console.group_description_too_long"
	MsgConsoleGroupSlugInvalid           = "console.group_slug_invalid"
)

// Dashboard config validation messages (admin config)
const (
	MsgDashboardQuotaRefreshIntervalRange   = "dashboard.quota_refresh_interval_range"
	MsgDashboardAnalyticsRefreshIntervalRng = "dashboard.user_analytics_refresh_interval_range"
	MsgDashboardRankingsRefreshIntervalRng  = "dashboard.rankings_refresh_interval_range"
	MsgDashboardUptimeKumaRefreshInterval   = "dashboard.uptime_kuma_refresh_interval_range"
	MsgDashboardMaxTimeRangeRange           = "dashboard.max_time_range_range"
	MsgDashboardDefaultTimeRangeRange       = "dashboard.default_time_range_range"
	MsgDashboardRankingsModelLimitRange     = "dashboard.rankings_model_limit_range"
	MsgDashboardRankingsVendorLimitRange    = "dashboard.rankings_vendor_limit_range"
	MsgDashboardRankingsPlatformLimitRange  = "dashboard.rankings_platform_limit_range"
	MsgDashboardUserAnalyticsTopNRange      = "dashboard.user_analytics_top_n_range"
	MsgDashboardDefaultTimeRangeExceedsMax  = "dashboard.default_time_range_exceeds_max"
)

// Ollama channel operation messages
const (
	MsgOllamaProxyClientCreateFailed = "ollama.proxy_client_create_failed"
	MsgOllamaClientCreateFailed      = "ollama.client_create_failed"
	MsgOllamaRequestCreateFailed     = "ollama.request_create_failed"
	MsgOllamaRequestSerializeFailed  = "ollama.request_serialize_failed"
	MsgOllamaRequestFailed           = "ollama.request_failed"
	MsgOllamaUnexpectedStatus        = "ollama.unexpected_status"
	MsgOllamaResponseReadFailed      = "ollama.response_read_failed"
	MsgOllamaResponseParseFailed     = "ollama.response_parse_failed"
	MsgOllamaPullModelStatusFailed   = "ollama.pull_model_status_failed"
	MsgOllamaPullModelFailed         = "ollama.pull_model_failed"
	MsgOllamaPullStreamReadFailed    = "ollama.pull_stream_read_failed"
	MsgOllamaPullNotCompleted        = "ollama.pull_not_completed"
	MsgOllamaDeleteModelFailed       = "ollama.delete_model_failed"
	MsgOllamaBaseURLEmpty            = "ollama.base_url_empty"
	MsgOllamaVersionQueryFailed      = "ollama.version_query_failed"
	MsgOllamaVersionNotReturned      = "ollama.version_not_returned"
)

// Custom voice messages
const (
	MsgCustomVoiceVoiceIdInvalid            = "custom_voice.voice_id_invalid"
	MsgCustomVoiceAudioFileEmpty            = "custom_voice.audio_file_empty"
	MsgCustomVoiceAudioFileTooLarge         = "custom_voice.audio_file_too_large"
	MsgCustomVoiceAudioFormatUnsupported    = "custom_voice.audio_format_unsupported"
	MsgCustomVoiceChannelNotFound           = "custom_voice.channel_not_found"
	MsgCustomVoiceChannelCredentialMissing  = "custom_voice.channel_credential_missing"
	MsgCustomVoiceUpstreamUnavailable       = "custom_voice.upstream_unavailable"
	MsgCustomVoiceUpstreamResponseReadFail  = "custom_voice.upstream_response_read_failed"
	MsgCustomVoiceProcessFailed             = "custom_voice.process_failed"
	MsgCustomVoiceProcessFailedWithDetail   = "custom_voice.process_failed_with_detail"
	MsgCustomVoiceUpstreamBusy              = "custom_voice.upstream_busy"
	MsgCustomVoiceCredentialInvalid         = "custom_voice.credential_invalid"
	MsgCustomVoiceTooManyRequests           = "custom_voice.too_many_requests"
	MsgCustomVoiceBillingModelMissing       = "custom_voice.billing_model_missing"
	MsgCustomVoiceBillingModelUnavailable   = "custom_voice.billing_model_unavailable"
	MsgCustomVoiceBillingPriceInvalid       = "custom_voice.billing_price_invalid"
	MsgCustomVoiceQuotaQueryFailed          = "custom_voice.quota_query_failed"
	MsgCustomVoiceQuotaInsufficient         = "custom_voice.quota_insufficient"
	MsgCustomVoiceChargeFailed              = "custom_voice.charge_failed"
	MsgCustomVoicePreviewModelMissing       = "custom_voice.preview_model_missing"
	MsgCustomVoicePreviewBillingUnavailable = "custom_voice.preview_billing_model_unavailable"
	MsgCustomVoicePreviewBillingPriceBad    = "custom_voice.preview_billing_price_invalid"
	MsgCustomVoicePreviewTextTooLong        = "custom_voice.preview_text_too_long"
	MsgCustomVoiceFeatureDisabled           = "custom_voice.feature_disabled"
	MsgCustomVoiceVoiceCheckFailed          = "custom_voice.voice_check_failed"
	MsgCustomVoiceSaveFailed                = "custom_voice.save_failed"
	MsgCustomVoiceAudioFileReadFailed       = "custom_voice.audio_file_read_failed"
	MsgCustomVoiceUploadPrepareFailed       = "custom_voice.audio_upload_prepare_failed"
	MsgCustomVoiceUpstreamParseFailed       = "custom_voice.upstream_parse_failed"
	MsgCustomVoiceRequestBuildFailed        = "custom_voice.request_build_failed"
	MsgCustomVoiceVoiceIdEmpty              = "custom_voice.voice_id_empty"
	MsgCustomVoiceAlreadyProcessed          = "custom_voice.already_processed"
	MsgCustomVoiceNoPermission              = "custom_voice.no_permission"
	MsgCustomVoiceActivateFailedRefunded    = "custom_voice.activate_failed_refunded"
)

// Ticket messages
const (
	MsgTicketNoPermission       = "ticket.no_permission"
	MsgTicketTitleEmpty         = "ticket.title_empty"
	MsgTicketTitleTooLong       = "ticket.title_too_long"
	MsgTicketContentEmpty       = "ticket.content_empty"
	MsgTicketContentTooLong     = "ticket.content_too_long"
	MsgTicketReplyContentEmpty  = "ticket.reply_content_empty"
	MsgTicketReplyTooLong       = "ticket.reply_content_too_long"
	MsgTicketCreateFailed       = "ticket.create_failed"
	MsgTicketReplyFailed        = "ticket.reply_failed"
	MsgTicketStatusUpdateFailed = "ticket.status_update_failed"
	MsgTicketStatusConflict     = "ticket.status_conflict"
	MsgTicketAccessDenied       = "ticket.access_denied"
	MsgTicketNotFound           = "ticket.not_found"
	MsgTicketInvalidType        = "ticket.invalid_type"
	MsgTicketInvalidStatus      = "ticket.invalid_status"
	MsgTicketInvalidUser        = "ticket.invalid_user"
)

// Common, middleware, group, log, and user transfer messages
const (
	MsgHeaderNavModuleDisabled                 = "common.module_disabled"
	MsgInternalPanicError                      = "common.panic_error"
	MsgRateLimitCheckFailed                    = "rate_limit.check_failed"
	MsgAuthTurnstileRequestFailed              = "auth.turnstile_request_failed"
	MsgDistributorChannelEmpty                 = "distributor.channel_empty"
	MsgDistributorChannelInvalidType           = "distributor.channel_invalid_type"
	MsgDistributorChannelUnsupportedType       = "distributor.channel_unsupported_type"
	MsgCheckinAlreadyChecked                   = "checkin.already_checked"
	MsgCheckinFailed                           = "checkin.failed"
	MsgCheckinUpdateQuotaFailed                = "checkin.update_quota_failed"
	MsgGroupRatioAuto                          = "group.ratio_auto"
	MsgGroupDescDefault                        = "group.desc_default"
	MsgGroupDescVIP                            = "group.desc_vip"
	MsgLogDetailsFilterDisabled                = "log.details_filter_disabled"
	MsgLogFilterFieldForbidden                 = "log.filter_field_forbidden"
	MsgUserInviterNotFound                     = "user.inviter_not_found"
	MsgUserTransferMinQuota                    = "user.transfer_min_quota"
	MsgUserTransferInsufficientAffQuota        = "user.transfer_insufficient_aff_quota"
	MsgRelayUpstreamRequestFailed              = "relay.upstream_request_failed"
	MsgRelayModelPriceNotSet                   = "relay.model_price_not_set"
	MsgOptionGroupRatioInvalidJSON             = "option.group_ratio_invalid_json"
	MsgOptionGroupRatioNegative                = "option.group_ratio_negative"
	MsgOptionRateLimitInvalidCount             = "option.rate_limit_invalid_count"
	MsgOptionRateLimitInvalidDuration          = "option.rate_limit_invalid_duration"
	MsgOptionRateLimitNegativeValues           = "option.rate_limit_negative_values"
	MsgOptionRateLimitExceedsMax               = "option.rate_limit_exceeds_max"
	MsgOptionStatusCodeRulesInvalid            = "option.status_code_rules_invalid"
	MsgOptionLogCleanupTargetsParse            = "option.log_cleanup_targets_parse"
	MsgOptionLogCleanupTargetInvalid           = "option.log_cleanup_target_invalid"
	MsgOptionLogCleanupTargetDuplicate         = "option.log_cleanup_target_duplicate"
	MsgChannelSettingFieldRemoved              = "channel.setting_field_removed"
	MsgChannelSettingOpenRouterOnly            = "channel.setting_openrouter_only"
	MsgChannelSettingInvalidField              = "channel.setting_invalid_field"
	MsgChannelSettingInvalidImageMode          = "channel.setting_invalid_image_mode"
	MsgChannelSettingFieldMustBeString         = "channel.setting_field_must_be_string"
	MsgChannelSettingImageModeThirdPartyRemove = "channel.setting_image_mode_third_party_removed"
	MsgChannelSettingMustBeJSON                = "channel.setting_must_be_json"
	MsgChannelSettingMustBeJSONObject          = "channel.setting_must_be_json_object"
	MsgChannelCacheConsistencyError            = "channel.cache_consistency_error"
	MsgChannelCacheNotFound                    = "channel.cache_not_found"
	MsgChannelProxyClientCreateFailed          = "channel.proxy_client_create_failed"
	MsgChannelRequestCreateFailed              = "channel.request_create_failed"
	MsgChannelUpstreamRequestFailed            = "channel.upstream_request_failed"
	MsgChannelUpstreamStatusError              = "channel.upstream_status_error"
	MsgChannelResponseReadFailed               = "channel.response_read_failed"
)

// Audit module labels
const (
	MsgAuditModuleOption          = "audit.module_option"
	MsgAuditModuleChannel         = "audit.module_channel"
	MsgAuditModuleUser            = "audit.module_user"
	MsgAuditModuleToken           = "audit.module_token"
	MsgAuditModuleRedemption      = "audit.module_redemption"
	MsgAuditModuleModel           = "audit.module_model"
	MsgAuditModuleVendor          = "audit.module_vendor"
	MsgAuditModuleDynamicRatio    = "audit.module_dynamic_ratio"
	MsgAuditModulePrefillGroup    = "audit.module_prefill_group"
	MsgAuditModuleDB              = "audit.module_db"
	MsgAuditModulePerformance     = "audit.module_performance"
	MsgAuditModuleLog             = "audit.module_log"
	MsgAuditModuleSetup           = "audit.module_setup"
	MsgAuditModuleDashboardConfig = "audit.module_dashboard_config"
	MsgAuditModuleVoice           = "audit.module_voice"
)

// SSRF protection messages
const (
	MsgSSRFInvalidURL               = "security.ssrf_invalid_url"
	MsgSSRFUnsupportedProtocol      = "security.ssrf_unsupported_protocol"
	MsgSSRFInvalidPort              = "security.ssrf_invalid_port"
	MsgSSRFPortNotAllowed           = "security.ssrf_port_not_allowed"
	MsgSSRFPrivateIPNotAllowed      = "security.ssrf_private_ip_not_allowed"
	MsgSSRFIPNotInWhitelist         = "security.ssrf_ip_not_in_whitelist"
	MsgSSRFIPInBlacklist            = "security.ssrf_ip_in_blacklist"
	MsgSSRFDomainNotInWhitelist     = "security.ssrf_domain_not_in_whitelist"
	MsgSSRFDomainInBlacklist        = "security.ssrf_domain_in_blacklist"
	MsgSSRFDNSResolutionFailed      = "security.ssrf_dns_resolution_failed"
	MsgSSRFResolvedPrivateIP        = "security.ssrf_resolved_private_ip"
	MsgSSRFResolvedIPNotInWhitelist = "security.ssrf_resolved_ip_not_in_whitelist"
	MsgSSRFResolvedIPInBlacklist    = "security.ssrf_resolved_ip_in_blacklist"
	MsgSSRFInvalidPortConfig        = "security.ssrf_invalid_port_config"
)

// Plan quota messages
const (
	MsgPlanQuotaAPIBaseUnknown          = "plan_quota.api_base_unknown"
	MsgPlanQuotaUpstreamCodeError       = "plan_quota.upstream_code_error"
	MsgPlanQuotaUpstreamNonSuccess      = "plan_quota.upstream_non_success"
	MsgPlanQuotaEmptyReport             = "plan_quota.empty_report"
	MsgPlanQuotaNoReportData            = "plan_quota.no_report_data"
	MsgPlanQuotaNoBalanceData           = "plan_quota.no_balance_data"
	MsgPlanQuotaNoContactData           = "plan_quota.no_contact_data"
	MsgPlanQuotaUnsupportedDataType     = "plan_quota.unsupported_data_type"
	MsgPlanQuotaInvalidRecordID         = "plan_quota.invalid_record_id"
	MsgPlanQuotaUnsupportedResetType    = "plan_quota.unsupported_reset_type"
	MsgPlanQuotaFetchSubscriptionFailed = "plan_quota.fetch_subscription_failed"
	MsgPlanQuotaParseSubscriptionFailed = "plan_quota.parse_subscription_failed"
	MsgPlanQuotaFetchLimitFailed        = "plan_quota.fetch_limit_failed"
	MsgPlanQuotaParseLimitFailed        = "plan_quota.parse_limit_failed"
	MsgPlanQuotaInvalidTimeField        = "plan_quota.invalid_time_field"
)

// Database migration job messages
const (
	MsgDBMigrateStepInit               = "db_migrate.step_init"
	MsgDBMigrateStepDone               = "db_migrate.step_done"
	MsgDBMigrateStepValidateTargetConn = "db_migrate.step_validate_target_conn"
	MsgDBMigrateStepMigratingTable     = "db_migrate.step_migrating_table"
	MsgDBMigrateStepFixPGSequences     = "db_migrate.step_fix_pg_sequences"
	MsgDBMigrateTargetDSNRequired      = "db_migrate.target_dsn_required"
	MsgDBMigratePreRunning             = "db_migrate.pre_running"
	MsgDBMigrateSameTypeRunning        = "db_migrate.same_type_running"
	MsgDBMigrateTypeEmpty              = "db_migrate.type_empty"
	MsgDBMigrateTypesEqual             = "db_migrate.types_equal"
	MsgDBMigratePreUnsupportedSrc      = "db_migrate.pre_unsupported_src"
	MsgDBMigratePreOnlySupported       = "db_migrate.pre_only_supported"
	MsgDBMigrateSameTypeMismatch       = "db_migrate.same_type_mismatch"
	MsgDBMigrateSameTypeUnsupported    = "db_migrate.same_type_unsupported"
	MsgDBMigrateMainLabel              = "db_migrate.label_main"
	MsgDBMigrateLogLabel               = "db_migrate.label_log"
	MsgDBMigrateConnectTargetMainFail  = "db_migrate.connect_target_main_failed"
	MsgDBMigrateSchemaTargetMainFail   = "db_migrate.schema_target_main_failed"
	MsgDBMigrateCheckEmptyMainFail     = "db_migrate.check_empty_main_failed"
	MsgDBMigrateTargetMainNotEmpty     = "db_migrate.target_main_not_empty"
	MsgDBMigrateTargetLogTypeMismatch  = "db_migrate.target_log_type_mismatch"
	MsgDBMigrateConnectTargetLogFail   = "db_migrate.connect_target_log_failed"
	MsgDBMigrateSchemaTargetLogFail    = "db_migrate.schema_target_log_failed"
	MsgDBMigrateCheckEmptyLogFail      = "db_migrate.check_empty_log_failed"
	MsgDBMigrateTargetLogNotEmpty      = "db_migrate.target_log_not_empty"
	MsgDBMigrateSameDB                 = "db_migrate.same_db"
	MsgDBMigrateVerifySameDBFail       = "db_migrate.verify_same_db_failed"
	MsgDBMigrateRecheckSrcIDFail       = "db_migrate.recheck_src_id_failed"
	MsgDBMigrateSrcIDChanged           = "db_migrate.src_id_changed"
	MsgDBMigrateFixPGSeqMainFail       = "db_migrate.fix_pg_seq_main_failed"
	MsgDBMigrateFixPGSeqLogFail        = "db_migrate.fix_pg_seq_log_failed"
	MsgDBMigrateSourceLogDBEmpty       = "db_migrate.source_log_db_empty"
	MsgDBMigrateTargetLogDBEmpty       = "db_migrate.target_log_db_empty"
	MsgDBMigrateDetectMainTypeFail     = "db_migrate.detect_main_type_failed"
	MsgDBMigrateDetectLogTypeFail      = "db_migrate.detect_log_type_failed"
	MsgDBMigrateLogPreStart            = "db_migrate.log_pre_start"
	MsgDBMigrateLogPreDone             = "db_migrate.log_pre_done"
	MsgDBMigrateLogSameStart           = "db_migrate.log_same_start"
	MsgDBMigrateLogSameDone            = "db_migrate.log_same_done"
	MsgDBMigrateLogOptions             = "db_migrate.log_options"
	MsgDBMigrateLogNotSameDB           = "db_migrate.log_not_same_db"
	MsgDBMigrateLogConnMain            = "db_migrate.log_conn_main"
	MsgDBMigrateLogSchemaMain          = "db_migrate.log_schema_main"
	MsgDBMigrateLogMainReady           = "db_migrate.log_main_ready"
	MsgDBMigrateLogSeparateLog         = "db_migrate.log_separate_log"
	MsgDBMigrateLogConnLog             = "db_migrate.log_conn_log"
	MsgDBMigrateLogLogReady            = "db_migrate.log_log_ready"
	MsgDBMigrateLogTableStart          = "db_migrate.log_table_start"
	MsgDBMigrateLogTableDone           = "db_migrate.log_table_done"
	MsgDBMigrateLogTableDoneCount      = "db_migrate.log_table_done_count"
	MsgDBMigrateLogTableFailed         = "db_migrate.log_table_failed"
	MsgDBMigrateLogPGSeqMainDone       = "db_migrate.log_pg_seq_main_done"
	MsgDBMigrateLogPGSeqLogDone        = "db_migrate.log_pg_seq_log_done"
	MsgDBMigrateUnsupportedDBType      = "db_migrate.unsupported_db_type"
	MsgDBMigrateGetMaxValueFail        = "db_migrate.get_max_value_failed"
	MsgDBMigrateRowCountMismatch       = "db_migrate.row_count_mismatch"
)
