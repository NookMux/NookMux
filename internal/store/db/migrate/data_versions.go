package dbmigrate

import (
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
)

// dataVersions 返回七个数据版本：主库轨道上的版本 3 到 6 与日志库轨道上的版本 3 到 5。它们都按批提交：每一批经
// 上下文的 Batch 提交，中断之后已经提交的批次保留，函数可以重复执行，下次从头执行时跳过已经处理过的行。
// 它们只回填或清理数据，应用之后只认识更早版本的程序仍能对这个库启动，所以都声明为 rollback_safe。
// LegacyMarker 是旧版本程序写在 options 表里的一次性迁移标记，与版本一一对应：存量库里已经有某个标记时，
// 对应的数据版本记为已应用，不再执行。
func dataVersions() []dbschema.GoVersion {
	return []dbschema.GoVersion{
		{
			Track: dbschema.TrackMain, Number: 3, Name: "normalize_emails",
			Kind: dbschema.KindDataBatch, RollbackSafe: dbschema.RollbackSafeYes,
			LegacyMarker: emailNormalizeBackfillMarker, Run: normalizeEmails,
		},
		{
			Track: dbschema.TrackMain, Number: 4, Name: "token_key_prefix",
			Kind: dbschema.KindDataBatch, RollbackSafe: dbschema.RollbackSafeYes,
			LegacyMarker: tokenKeyPrefixMigrationMarker, Run: prefixTokenKeys,
		},
		{
			Track: dbschema.TrackMain, Number: 5, Name: "remove_chat_playground_data",
			Kind: dbschema.KindDataBatch, RollbackSafe: dbschema.RollbackSafeYes,
			LegacyMarker: markerRemovedChatPlayground, Run: removeChatPlaygroundData,
		},
		{
			Track: dbschema.TrackMain, Number: 6, Name: "remove_multimodal_text_mode",
			Kind: dbschema.KindDataBatch, RollbackSafe: dbschema.RollbackSafeYes,
			LegacyMarker: markerRemovedMultimodalTextMode, Run: removeMultimodalTextMode,
		},
		{
			Track: dbschema.TrackLog, Number: 3, Name: "log_client_headers",
			Kind: dbschema.KindDataBatch, RollbackSafe: dbschema.RollbackSafeYes,
			LegacyMarker: logClientHeaderBackfillMarker, Run: migrateLogClientHeaders,
		},
		{
			Track: dbschema.TrackLog, Number: 4, Name: "log_platforms",
			Kind: dbschema.KindDataBatch, RollbackSafe: dbschema.RollbackSafeYes,
			LegacyMarker: logPlatformBackfillMarker, Run: migrateLogPlatforms,
		},
		{
			Track: dbschema.TrackLog, Number: 5, Name: "log_channel_names",
			Kind: dbschema.KindDataBatch, RollbackSafe: dbschema.RollbackSafeYes,
			LegacyMarker: logChannelNameBackfillMarker, Run: migrateLogChannelNames,
		},
	}
}
