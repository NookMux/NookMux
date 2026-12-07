package dbmigrate

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/voice"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const legacyMinimaxVoicesTable = "minimax_voices"

// 与 stored_media 合并批次一致的单批读取行数。
const mergeVoiceBatchSize = 100

// voicesTable 是音色表 voices 的表名。
const voicesTable = "voices"

// legacyMinimaxVoiceIndexes 是旧表 minimax_voices 上的旧命名索引。
// RenameTable 不会重命名索引，需要删除后由 AutoMigrate 按新模型重建。
var legacyMinimaxVoiceIndexes = []string{
	"idx_minimax_voice_created_at",
	"idx_minimax_voice_type",
	"idx_minimax_voice_operator_id",
	"uk_minimax_voice_id",
}

// renameLegacyMinimaxVoicesTable 把旧表 minimax_voices 的数据迁移到 voices 并删除旧表。
// 定制音色不绑定 MiniMax 单一供应商，表名同步去供应商化；列结构不变，仅表与索引改名。
// 由主节点在每次启动的处理里、迁移之后执行，幂等可重复运行：
//   - 仅旧表存在：整表重命名，数据原样保留；
//   - 新旧表并存（升级后回滚旧版本，旧版本重新建表写入）：以 voice_id 为合并键
//     把旧表数据并入 voices，主键重新分配，完成后删除旧表；
//   - 并存的旧表为空：直接删除。
func renameLegacyMinimaxVoicesTable() error {
	m := dbstore.DB.Migrator()
	if m.HasTable(legacyMinimaxVoicesTable) && m.HasTable(voicesTable) {
		if err := mergeLegacyMinimaxVoicesIntoVoices(m); err != nil {
			return err
		}
	}
	return renameLegacyVoiceTable(dbstore.DB, &voicestore.Voice{})
}

// renameLegacyVoiceTable 是音色表改名的结构部分：库里只有旧表 minimax_voices 而没有 voices 时，把旧表整表改名为
// voices，数据原样保留；随后删除 voices 上旧名字的索引，由 AutoMigrate 按新模型重建。voice 是 voices 表的模型，
// 旧索引是否存在的查询按它定位表。它在两处被调用：存量库的对账迁移在 AutoMigrate(&voicestore.Voice{}) 之前
// 对冻结的音色模型调用它，每次启动的处理里 renameLegacyMinimaxVoicesTable 在迁移之后对当前的音色模型调用它。
//
// 新旧表并存时的数据合并不在这里处理：它由 renameLegacyMinimaxVoicesTable 在调用它之后完成。
//
// 旧名索引的清理不依赖旧表存在：RenameTable 成功后若删索引中途失败，下次执行时旧表已不存在，
// 凭 voices 表上的残留旧名索引继续完成清理。voices 表尚未创建（全新安装）时无从清理索引，
// 交给 AutoMigrate 建表建索引。
func renameLegacyVoiceTable(h *dbstore.Handle, voice any) error {
	m := h.Migrator()
	if m.HasTable(legacyMinimaxVoicesTable) && !m.HasTable(voicesTable) {
		if err := m.RenameTable(legacyMinimaxVoicesTable, voicesTable); err != nil {
			return fmt.Errorf("重命名表 %s 为 voices 失败: %w", legacyMinimaxVoicesTable, err)
		}
		common.SysLog("renamed table minimax_voices to voices")
	}
	if !m.HasTable(voicesTable) {
		return nil
	}
	for _, idx := range legacyMinimaxVoiceIndexes {
		if !m.HasIndex(voice, idx) {
			continue
		}
		if err := dropVoiceIndexIfExists(h, idx); err != nil {
			return fmt.Errorf("删除表 voices 上的旧索引 %s 失败: %w", idx, err)
		}
	}
	return nil
}

// dropVoiceIndexIfExists 删除 voices 表上名为 name 的索引。MySQL 没有 DROP INDEX IF EXISTS 的写法，用
// ALTER TABLE … DROP INDEX，调用方先确认索引存在；其余数据库用 DROP INDEX IF EXISTS。不用迁移器的
// DropIndex：它在金仓上生成的语句有语法错误。
func dropVoiceIndexIfExists(h *dbstore.Handle, name string) error {
	if h.Kind() == dialect.MySQL {
		return h.Exec("ALTER TABLE ? DROP INDEX ?", clause.Table{Name: voicesTable}, clause.Column{Name: name}).Error
	}
	return h.Exec("DROP INDEX IF EXISTS ?", clause.Column{Name: name}).Error
}

// mergeLegacyMinimaxVoicesIntoVoices 把旧表数据按 voice_id 去重并入 voices 后删除旧表。
// 合并键取业务唯一键 voice_id 而非主键：两表的自增 id 序列互不相关，直接搬运会
// 主键冲突；voice_id 相同即同一条音色记录，跳过即可。拷贝按 id 分批，进程中断
// 后重启可安全续跑。
func mergeLegacyMinimaxVoicesIntoVoices(m gorm.Migrator) error {
	var total int64
	if err := dbstore.DB.Table(legacyMinimaxVoicesTable).Count(&total).Error; err != nil {
		return fmt.Errorf("检查旧表 %s 行数失败: %w", legacyMinimaxVoicesTable, err)
	}
	if total == 0 {
		if err := m.DropTable(legacyMinimaxVoicesTable); err != nil {
			return fmt.Errorf("清理空的旧表 %s 失败: %w", legacyMinimaxVoicesTable, err)
		}
		return nil
	}

	var copied int64
	var cursor int64
	for {
		var rows []voicestore.Voice
		if err := dbstore.DB.Table(legacyMinimaxVoicesTable).
			Select("id", "created_at", "updated_at", "type", "operator_id", "operator_kind",
				"voice_id", "quota_cost", "redirect_id", "allowed", "remark").
			Where("? > ?", clause.Column{Name: "id"}, cursor).
			Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).
			Limit(mergeVoiceBatchSize).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("读取旧表 %s 失败: %w", legacyMinimaxVoicesTable, err)
		}
		if len(rows) == 0 {
			break
		}

		voiceIds := make([]string, 0, len(rows))
		for i := range rows {
			voiceIds = append(voiceIds, rows[i].VoiceId)
		}
		existing, err := findExistingVoiceIds(voiceIds)
		if err != nil {
			return fmt.Errorf("查询 voices 已有音色失败（来自 %s）: %w", legacyMinimaxVoicesTable, err)
		}

		pending := make([]voicestore.Voice, 0, len(rows))
		for i := range rows {
			if _, ok := existing[rows[i].VoiceId]; ok {
				continue
			}
			// 主键由 voices 重新分配，避免旧表自增 id 与既有行冲突。
			row := rows[i]
			row.Id = 0
			pending = append(pending, row)
		}
		if len(pending) > 0 {
			if err := dbstore.DB.CreateInBatches(&pending, len(pending)).Error; err != nil {
				return fmt.Errorf("写入 voices 失败（来自 %s）: %w", legacyMinimaxVoicesTable, err)
			}
			copied += int64(len(pending))
		}
		cursor = rows[len(rows)-1].Id
	}

	// 终态校验：旧表所有行的 voice_id 都已存在于 voices，再删除旧表。
	var missing int64
	if err := dbstore.DB.Raw(
		"SELECT COUNT(1) FROM ? AS ? WHERE NOT EXISTS (SELECT 1 FROM ? AS ? WHERE ? = ?)",
		clause.Table{Name: legacyMinimaxVoicesTable}, clause.Table{Name: "l"},
		clause.Table{Name: voicesTable}, clause.Table{Name: "t"},
		clause.Column{Table: "t", Name: "voice_id"}, clause.Column{Table: "l", Name: "voice_id"},
	).Scan(&missing).Error; err != nil {
		return fmt.Errorf("校验旧表 %s 合并结果失败: %w", legacyMinimaxVoicesTable, err)
	}
	if missing > 0 {
		return fmt.Errorf("表 %s 仍有 %d 行未合并到 voices，已中止删除旧表", legacyMinimaxVoicesTable, missing)
	}

	if err := m.DropTable(legacyMinimaxVoicesTable); err != nil {
		return fmt.Errorf("删除旧表 %s 失败: %w", legacyMinimaxVoicesTable, err)
	}
	common.SysLog(fmt.Sprintf("merged legacy table %s into voices (%d rows migrated, %d rows already present)",
		legacyMinimaxVoicesTable, copied, total-copied))
	return nil
}

func findExistingVoiceIds(voiceIds []string) (map[string]struct{}, error) {
	var existing []string
	if err := dbstore.DB.Model(&voicestore.Voice{}).
		Where("? IN ?", clause.Column{Name: "voice_id"}, voiceIds).
		Pluck("voice_id", &existing).Error; err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(existing))
	for _, id := range existing {
		set[id] = struct{}{}
	}
	return set, nil
}
