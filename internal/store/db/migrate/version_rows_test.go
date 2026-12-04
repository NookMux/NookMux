package dbmigrate

import dbschema "github.com/NookMux/NookMux/internal/store/db/schema"

// appliedVersionRows 给出 track 轨道上全部 Go 迁移的版本行，按登记的顺序排列。
func appliedVersionRows(track dbschema.Track) []wantApplied {
	var rows []wantApplied
	for _, version := range GoVersions() {
		if version.Track == track {
			rows = append(rows, wantApplied{version: version.Number, name: version.Name})
		}
	}
	return rows
}

// freshRows 给出 track 轨道在全新安装之后的版本行：版本 1 的脚本与全部 Go 迁移都已应用，没有基线行。
func freshRows(track dbschema.Track) []wantApplied {
	return append([]wantApplied{initVersionRow}, appliedVersionRows(track)...)
}

// legacyRows 给出 track 轨道在存量库升级之后的版本行：基线行、版本 1 的脚本与全部 Go 迁移——对账迁移执行一次，
// 没有旧标记的数据版本各执行一次。
func legacyRows(track dbschema.Track) []wantApplied {
	return append([]wantApplied{baselineVersionRow, initVersionRow}, appliedVersionRows(track)...)
}
