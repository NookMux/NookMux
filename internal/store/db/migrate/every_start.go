package dbmigrate

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/store/db/cleanup"
	"github.com/NookMux/NookMux/internal/store/user"
)

// processEveryStart 执行每次启动都做的处理。它们不进版本表，主节点在迁移之后每次启动都执行一遍：这些数据
// 在升级之后可能又回到库里（重新导入旧配置，或者回退到旧版本之后再升级），只在升级时执行一次不够。按下面的
// 顺序执行，每一步出错都返回带上下文的错误，排在它后面的步骤不再执行：
//
//  1. 旧表 minimax_voices 改名为 voices，两表并存时按 voice_id 合并（renameLegacyMinimaxVoicesTable）；
//  2. 清理空的 access_token（userstore.CleanupEmptyAccessTokens）；
//  3. 旧版 stored_images 与 stored_videos 合并进 stored_media（mergeLegacyStoredMediaTables）；
//  4. 删除配置行 token_setting.max_user_tokens（dbcleanup.CleanupRemovedTokenSetting）；
//  5. 旧写法的配置键归一（dbcleanup.NormalizeLegacyOptionKeys）；
//  6. 删除已下线功能的配置行（dbcleanup.CleanupRemovedOptions）。
func processEveryStart() error {
	steps := []struct {
		what string
		run  func() error
	}{
		{what: "处理旧表 minimax_voices", run: renameLegacyMinimaxVoicesTable},
		{what: "清理空的 access_token", run: userstore.CleanupEmptyAccessTokens},
		{what: "合并旧版 stored_images 与 stored_videos", run: mergeLegacyStoredMediaTables},
		{what: "删除配置行 token_setting.max_user_tokens", run: dbcleanup.CleanupRemovedTokenSetting},
		{what: "把配置键的旧写法归到规范键", run: dbcleanup.NormalizeLegacyOptionKeys},
		{what: "删除已下线功能的配置行", run: dbcleanup.CleanupRemovedOptions},
	}
	for _, step := range steps {
		if err := step.run(); err != nil {
			return fmt.Errorf("每次启动的处理：%s失败: %w", step.what, err)
		}
	}
	return nil
}
