package dbschema

import (
	"fmt"
	"slices"
	"time"
)

// judgeLegacy 按应用表判断一个库是全新库还是存量库：exists 报告一张表在库里存不存在。清单里任何一张表
// 存在就是存量库，一张都不存在就是全新库。
func judgeLegacy(appTables []string, exists func(string) (bool, error)) (bool, error) {
	for _, table := range appTables {
		found, err := exists(table)
		if err != nil {
			return false, fmt.Errorf("确认应用表 %s 是否存在失败: %w", table, err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// hasBaseline 报告一条轨道的版本行里有没有版本 0 的基线行：有基线行的库是存量库。
func hasBaseline(applied []Applied) bool {
	return slices.ContainsFunc(applied, func(row Applied) bool { return row.Version == BaselineVersion })
}

// runningVersions 给出 applied 里状态为 StateRunning 的版本的版本号。
func runningVersions(applied []Applied) map[int]bool {
	running := make(map[int]bool)
	for _, row := range applied {
		if row.State == StateRunning {
			running[row.Version] = true
		}
	}
	return running
}

// MissingVersions 求出一条轨道上程序里有、版本表里没有行的版本，按版本号从小到大。对执行器来说它们是这一次
// 要执行的尚未应用的版本；从节点核对版本时用同一个函数求出「程序里有而库里没有的版本」，等待它们出现。判断
// 依据是版本的集合而不是最大的版本号：存量库打基线之后，编号较大的数据版本可能已经记为已应用，而编号更小的
// 版本还没有执行。状态为 StateRunning 的版本行按尚未应用处理：这个版本开始执行过而没有执行完，要重新执行。
// 版本 0 的基线行不是程序里的版本，不影响结果；库里有而程序里没有的版本不在返回值里，它们由 VerifyApplied 核对。
// 没有缺少的版本时返回 nil。
func MissingVersions(versions []Version, applied []Applied) []Version {
	recorded := make(map[int]bool, len(applied))
	for _, row := range applied {
		if row.State != StateRunning {
			recorded[row.Version] = true
		}
	}
	var pending []Version
	for _, v := range versions {
		if !recorded[v.Number] {
			pending = append(pending, v)
		}
	}
	return pending
}

// unmatchedMarkers 给出 versions 里没有数据版本与之对应的旧标记键，保持 markers 里的先后顺序。
func unmatchedMarkers(versions []Version, markers []string) []string {
	var unmatched []string
	for _, marker := range markers {
		if !slices.ContainsFunc(versions, func(v Version) bool { return v.LegacyMarker == marker }) {
			unmatched = append(unmatched, marker)
		}
	}
	return unmatched
}

// baselineRows 给出存量库打基线时要写的版本行：版本 0 的基线行（名称 baseline，rollback_safe 为 true），
// 版本 1 的行（校验和是这个数据库种类上版本 1 的值），以及旧标记对应的每个数据版本的行。执行器不发出
// 任何建表改表语句，存量库不再执行版本 1；已经存在的标记对应的数据版本记为已应用。
func baselineRows(track Track, versions []Version, markers []string, now time.Time) ([]rowValue, error) {
	if len(versions) == 0 || versions[0].Number != 1 {
		return nil, fmt.Errorf("轨道 %s 上没有版本 1，无法给存量库打基线", track)
	}
	rows := []rowValue{
		{version: BaselineVersion, name: BaselineName, checksum: ChecksumPlaceholder, rollbackSafe: true, appliedAt: now.Unix()},
	}
	init := versions[0]
	rows = append(rows, rowValue{version: init.Number, name: init.Name, checksum: init.Checksum, rollbackSafe: init.RollbackSafe, appliedAt: now.Unix()})
	for _, v := range versions[1:] {
		if v.LegacyMarker != "" && slices.Contains(markers, v.LegacyMarker) {
			rows = append(rows, rowValue{version: v.Number, name: v.Name, checksum: v.Checksum, rollbackSafe: v.RollbackSafe, appliedAt: now.Unix()})
		}
	}
	return rows, nil
}
