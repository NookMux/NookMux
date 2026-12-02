package optionstore_test

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// openSetupCheckStore 用 SQLite 准备本文件断言用到的表。
func openSetupCheckStore(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &optionstore.Setup{})
}

// useFreshSetupFlag 让系统从未初始化开始，测试结束后复原 shared.Setup。
func useFreshSetupFlag(t *testing.T) {
	t.Helper()

	previous := shared.Setup
	shared.Setup = false
	t.Cleanup(func() { shared.Setup = previous })
}

// clearSetupRecords 删除全部 setup 记录。
func clearSetupRecords(t *testing.T) {
	t.Helper()

	if err := dbstore.DB.Where("id > ?", 0).Delete(&optionstore.Setup{}).Error; err != nil {
		t.Fatalf("删除 setup 记录失败: %v", err)
	}
}

// seedSetupRoot 写入一个超级管理员。
func seedSetupRoot(t *testing.T, name string) {
	t.Helper()

	testsupport.SeedUser(t, name, map[string]any{"role": common.RoleRootUser})
}

// seedSetupRecord 按生产写入路径留下一条 setup 记录，相当于另一个实例率先完成了初始化。
func seedSetupRecord(t *testing.T, version string) {
	t.Helper()

	if err := optionstore.InitializeSetup(nil, optionstore.NewSetupRecord(version, 1700000000)); err != nil {
		t.Fatalf("写入 setup 记录失败: %v", err)
	}
}

// storedSetupRecords 返回全部 setup 记录，每条写成「主键:版本」，按主键升序。
func storedSetupRecords(t *testing.T) []string {
	t.Helper()

	var records []optionstore.Setup
	if err := dbstore.DB.Order("id").Find(&records).Error; err != nil {
		t.Fatalf("读取 setup 记录失败: %v", err)
	}
	lines := make([]string, 0, len(records))
	for _, record := range records {
		lines = append(lines, fmt.Sprintf("%d:%s", record.ID, record.Version))
	}
	return lines
}

// assertSetupCheckFailure 断言 CheckSetup 返回了带上下文的注入错误。
func assertSetupCheckFailure(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, testsupport.FaultError) {
		t.Fatalf("CheckSetup 的错误 = %v, want 注入的数据库错误", err)
	}
	if err.Error() == testsupport.FaultError.Error() {
		t.Error("CheckSetup 返回的错误没有带上下文")
	}
}

// assertWrittenSetupRecord 断言补写成功之后库里只有一条 setup 记录，版本是当前程序版本。
func assertWrittenSetupRecord(t *testing.T) {
	t.Helper()

	if got, want := storedSetupRecords(t), []string{"1:" + common.Version}; !slices.Equal(got, want) {
		t.Errorf("setup 记录 = %q, want %q", got, want)
	}
}

// assertCheckSetupSyncsInitializedState 读取与写入都正常时 CheckSetup 同步初始化状态：既无
// setup 记录也无超级管理员时系统未初始化；已有超级管理员时补写 setup 记录并置为已初始化；
// setup 记录已在时直接置为已初始化、不再补写。库须既无 setup 记录也无超级管理员。
func assertCheckSetupSyncsInitializedState(t *testing.T) {
	t.Helper()

	useFreshSetupFlag(t)
	if err := optionstore.CheckSetup(); err != nil {
		t.Fatalf("空库上 CheckSetup: %v", err)
	}
	if shared.Setup {
		t.Error("既无 setup 记录也无超级管理员时系统被标记为已初始化")
	}

	seedSetupRoot(t, "setup-root")
	if err := optionstore.CheckSetup(); err != nil {
		t.Fatalf("已有超级管理员时 CheckSetup: %v", err)
	}
	if !shared.Setup {
		t.Error("已有超级管理员时系统仍是未初始化")
	}
	assertWrittenSetupRecord(t)

	shared.Setup = false
	if err := optionstore.CheckSetup(); err != nil {
		t.Fatalf("setup 记录已在时 CheckSetup: %v", err)
	}
	if !shared.Setup {
		t.Error("setup 记录已在时系统仍是未初始化")
	}
	assertWrittenSetupRecord(t)
}

// assertCheckSetupStopsOnSetupRecordReadFailure 读取 setup 记录出错时 CheckSetup 返回带上下文的
// 错误：已初始化的系统不落回未初始化。
func assertCheckSetupStopsOnSetupRecordReadFailure(t *testing.T) {
	t.Helper()

	useFreshSetupFlag(t)
	clearSetupRecords(t)
	seedSetupRecord(t, common.Version)
	shared.Setup = true

	// 读取 setup 记录是对 setups 表的读取。
	stop := testsupport.FailReads(t, testsupport.TableOf("setups"))
	err := optionstore.CheckSetup()
	stop()
	assertSetupCheckFailure(t, err)
	if !shared.Setup {
		t.Error("读取 setup 记录出错后已初始化的系统被标记为未初始化")
	}
}

// assertCheckSetupStopsOnRootProbeFailure 没有 setup 记录而探测超级管理员出错时 CheckSetup
// 返回带上下文的错误：初始化状态保持原值，不补写 setup 记录；探测恢复后照常补写并置为
// 已初始化。
func assertCheckSetupStopsOnRootProbeFailure(t *testing.T) {
	t.Helper()

	useFreshSetupFlag(t)
	clearSetupRecords(t)
	seedSetupRoot(t, "probe-failure-root")

	// 探测超级管理员是对 users 表的读取。
	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	err := optionstore.CheckSetup()
	stop()
	assertSetupCheckFailure(t, err)
	if shared.Setup {
		t.Error("探测超级管理员出错后系统被标记为已初始化")
	}
	if got := storedSetupRecords(t); len(got) != 0 {
		t.Errorf("探测超级管理员出错后仍写入 setup 记录 %q", got)
	}

	if err := optionstore.CheckSetup(); err != nil {
		t.Fatalf("探测恢复后 CheckSetup: %v", err)
	}
	if !shared.Setup {
		t.Error("探测恢复后系统仍是未初始化")
	}
	assertWrittenSetupRecord(t)
}

// assertCheckSetupStopsOnSetupRecordWriteFailure 补写 setup 记录出错时 CheckSetup 返回带上下文
// 的错误，系统不被标记为已初始化；写入恢复后照常补写。
func assertCheckSetupStopsOnSetupRecordWriteFailure(t *testing.T) {
	t.Helper()

	useFreshSetupFlag(t)
	clearSetupRecords(t)
	seedSetupRoot(t, "write-failure-root")

	stop := testsupport.FailCreates(t, testsupport.TableOf("setups"))
	err := optionstore.CheckSetup()
	stop()
	assertSetupCheckFailure(t, err)
	if shared.Setup {
		t.Error("补写 setup 记录出错后系统被标记为已初始化")
	}
	if got := storedSetupRecords(t); len(got) != 0 {
		t.Errorf("补写出错后库里有 setup 记录 %q", got)
	}

	if err := optionstore.CheckSetup(); err != nil {
		t.Fatalf("写入恢复后 CheckSetup: %v", err)
	}
	if !shared.Setup {
		t.Error("写入恢复后系统仍是未初始化")
	}
	assertWrittenSetupRecord(t)
}

// hideSetupRecordOnce 让接下来对 setup 记录的第一次读取读不到任何行，其后的读取照常。
func hideSetupRecordOnce(t *testing.T) {
	t.Helper()

	var reads atomic.Int64
	const callback = "test:hide_setup_record_once"
	if err := dbstore.DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "setups" || reads.Add(1) != 1 {
			return
		}
		tx.Statement.AddClause(clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "1 = 0"}}})
	}); err != nil {
		t.Fatalf("注册隐藏 setup 记录的回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := dbstore.DB.Callback().Query().Remove(callback); err != nil {
			t.Errorf("移除隐藏 setup 记录的回调失败: %v", err)
		}
	})
}

// assertCheckSetupTakesWrittenRecordAsInitialized CheckSetup 读完发现没有 setup 记录之后、补写
// 之前，另一个实例先写入了记录：补写撞上主键，CheckSetup 按已初始化处理，不返回错误，
// 库里留下的仍是先写入的那条记录。
func assertCheckSetupTakesWrittenRecordAsInitialized(t *testing.T) {
	t.Helper()

	useFreshSetupFlag(t)
	clearSetupRecords(t)
	seedSetupRoot(t, "race-root")
	const otherVersion = "other-instance"
	seedSetupRecord(t, otherVersion)
	hideSetupRecordOnce(t)

	if err := optionstore.CheckSetup(); err != nil {
		t.Fatalf("补写撞上另一实例写入的记录时 CheckSetup: %v", err)
	}
	if !shared.Setup {
		t.Error("补写撞上另一实例写入的记录后系统仍是未初始化")
	}
	if got, want := storedSetupRecords(t), []string{"1:" + otherVersion}; !slices.Equal(got, want) {
		t.Errorf("setup 记录 = %q, want 仍只有 %q", got, want)
	}
}

// checkSetupCases 是 CheckSetup 的全部用例。第一个需要既无 setup 记录也无超级管理员的库，
// 排在最前。
var checkSetupCases = []struct {
	name   string
	assert func(t *testing.T)
}{
	{"SyncsInitializedState", assertCheckSetupSyncsInitializedState},
	{"StopsOnSetupRecordReadFailure", assertCheckSetupStopsOnSetupRecordReadFailure},
	{"StopsOnRootProbeFailure", assertCheckSetupStopsOnRootProbeFailure},
	{"StopsOnSetupRecordWriteFailure", assertCheckSetupStopsOnSetupRecordWriteFailure},
	{"TakesWrittenRecordAsInitialized", assertCheckSetupTakesWrittenRecordAsInitialized},
}

// TestCheckSetup 在 SQLite 上覆盖 CheckSetup 的全部用例，每个用例一个库。
func TestCheckSetup(t *testing.T) {
	for _, tc := range checkSetupCases {
		t.Run(tc.name, func(t *testing.T) {
			openSetupCheckStore(t)
			tc.assert(t)
		})
	}
}
