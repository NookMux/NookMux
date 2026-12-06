package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/loginkey"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// savedNotice 是启动用例写进配置表的公告，配置载入内存之后它出现在配置映射里。
const savedNotice = "启动用例写进配置表的公告"

// optionMapWitness 是用例开始时放进内存配置映射的哨兵。加载配置会丢掉整张旧映射另建一张，
// 哨兵还在就说明加载配置这一步没有执行。
const optionMapWitness = "startup_configuration_witness"

// activeLoginKeySlot 是登录密码加密密钥的活跃槽位。
const activeLoginKeySlot = "active"

// unusableLoginKeyPEM 是解析不出私钥的内容，放在活跃槽位上让加载密钥失败。
const unusableLoginKeyPEM = "不是私钥"

// 出错之后内存里的配置可能停在哪一步。
const (
	configurationUntouched = "加载配置没有执行"
	configurationNotLoaded = "加载配置执行过但没有载入配置"
	configurationLoaded    = "配置已载入"
)

// errStartupOptionRead 是注入到配置表查询上的错误。
var errStartupOptionRead = errors.New("注入的配置读取错误")

// openStartupConfigurationTestDB 在临时文件的 SQLite 库上建出启动路径读写的表：setup 记录、用户
// （探测超级管理员用）、配置与登录密码加密密钥，并写入 setup 记录与一条公告。
func openStartupConfigurationTestDB(t *testing.T) {
	t.Helper()

	openAppTestDB(t, &optionstore.Setup{}, &userstore.User{}, &optionstore.Option{}, &loginkeystore.LoginEncryptionKey{})
	if err := optionstore.InitializeSetup(nil, optionstore.NewSetupRecord("startup-test", 1)); err != nil {
		t.Fatalf("写入 setup 记录失败: %v", err)
	}
	seedStartupNotice(t)
}

// seedStartupNotice 在配置表里写入公告。
func seedStartupNotice(t *testing.T) {
	t.Helper()

	if err := dbstore.DB.Create(&optionstore.Option{Key: "Notice", Value: savedNotice}).Error; err != nil {
		t.Fatalf("写入配置失败: %v", err)
	}
}

// keepStartupGlobals 保存用例会改动的进程级状态，测试结束时复原：内存配置映射、初始化标记与
// 登录密码传输加密开关。用例开始时配置映射里只有哨兵、初始化标记为未初始化、加密开关打开：
// 配置载入之后才会去准备登录密码加密密钥。
func keepStartupGlobals(t *testing.T) {
	t.Helper()

	previousOptions, previousSetup := common.OptionMap, shared.Setup
	previousEncryption := common.PasswordLoginEncryptionEnabled
	common.OptionMapRWMutex.Lock()
	common.OptionMap = map[string]string{optionMapWitness: ""}
	common.OptionMapRWMutex.Unlock()
	shared.Setup = false
	common.PasswordLoginEncryptionEnabled = true

	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
		shared.Setup = previousSetup
		common.PasswordLoginEncryptionEnabled = previousEncryption
	})
}

// configurationState 报告内存里的配置停在哪一步。
func configurationState() string {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()

	if _, witness := common.OptionMap[optionMapWitness]; witness {
		return configurationUntouched
	}
	if common.OptionMap["Notice"] != savedNotice {
		return configurationNotLoaded
	}
	return configurationLoaded
}

// activeLoginKey 返回活跃槽位上的登录密码加密密钥行，没有时返回 nil。
func activeLoginKey(t *testing.T) *loginkeystore.LoginEncryptionKey {
	t.Helper()

	var key loginkeystore.LoginEncryptionKey
	err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "slot"}, Value: activeLoginKeySlot}).First(&key).Error
	if errors.Is(err, dbstore.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("读取登录密码加密密钥失败: %v", err)
	}
	return &key
}

// dropSetupRecords 删掉 setup 记录表，让读取 setup 记录失败；解除时把表建回来。
func dropSetupRecords(t *testing.T) func(t *testing.T) {
	t.Helper()

	if err := dbstore.DB.Migrator().DropTable(&optionstore.Setup{}); err != nil {
		t.Fatalf("删除 setup 记录表失败: %v", err)
	}
	return func(t *testing.T) {
		t.Helper()

		if err := dbstore.DB.AutoMigrate(&optionstore.Setup{}); err != nil {
			t.Fatalf("重建 setup 记录表失败: %v", err)
		}
	}
}

// dropOptions 删掉配置表；解除时把表建回来并写回公告。
func dropOptions(t *testing.T) func(t *testing.T) {
	t.Helper()

	if err := dbstore.DB.Migrator().DropTable(&optionstore.Option{}); err != nil {
		t.Fatalf("删除配置表失败: %v", err)
	}
	return func(t *testing.T) {
		t.Helper()

		if err := dbstore.DB.AutoMigrate(&optionstore.Option{}); err != nil {
			t.Fatalf("重建配置表失败: %v", err)
		}
		seedStartupNotice(t)
	}
}

// failOptionReads 让配置表的查询出错；解除时摘掉回调。
func failOptionReads(t *testing.T) func(t *testing.T) {
	t.Helper()

	const callback = "startup_test:fail_option_reads"
	err := dbstore.DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "options" {
			_ = tx.AddError(errStartupOptionRead)
		}
	})
	if err != nil {
		t.Fatalf("注册查询回调失败: %v", err)
	}
	return func(t *testing.T) {
		t.Helper()

		if err := dbstore.DB.Callback().Query().Remove(callback); err != nil {
			t.Fatalf("摘掉查询回调失败: %v", err)
		}
	}
}

// seedUnusableLoginKey 在活跃槽位上放一把解析不出私钥的密钥；解除时删掉这一行。
func seedUnusableLoginKey(t *testing.T) func(t *testing.T) {
	t.Helper()

	unusable := loginkeystore.LoginEncryptionKey{Slot: activeLoginKeySlot, PrivateKeyPEM: unusableLoginKeyPEM}
	if err := dbstore.DB.Create(&unusable).Error; err != nil {
		t.Fatalf("写入登录密码加密密钥失败: %v", err)
	}
	return func(t *testing.T) {
		t.Helper()

		if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "slot"}, Value: activeLoginKeySlot}).Delete(&loginkeystore.LoginEncryptionKey{}).Error; err != nil {
			t.Fatalf("删除登录密码加密密钥失败: %v", err)
		}
	}
}

// TestLoadConfigurationStopsAtFailingStep 启动时检查初始化状态并加载配置，任一步出错都带着这一步的
// 上下文返回错误，出错之后的步骤不执行：
//   - 读取 setup 记录失败：初始化标记没有置为已初始化，配置没有加载，登录密码加密密钥没有准备；
//   - 读取配置失败（配置表缺失或查询出错）：初始化检查已经通过，登录密码加密密钥没有准备；
//   - 登录密码加密密钥不可用：初始化检查与配置加载都已完成，库里那把密钥原样留着。
//
// 每个用例解除故障后再加载一次，这一次必须成功，配置与登录密码加密密钥都要就位。
func TestLoadConfigurationStopsAtFailingStep(t *testing.T) {
	tests := []struct {
		name          string
		arrange       func(t *testing.T) func(t *testing.T)
		wantError     []string
		wantCause     error
		wantSetup     bool
		wantConfig    string
		wantKeyStored bool
	}{
		{
			name:       "读取 setup 记录失败",
			arrange:    dropSetupRecords,
			wantError:  []string{"failed to check system setup: ", "读取 setup 记录失败"},
			wantConfig: configurationUntouched,
		},
		{
			name:       "配置表缺失",
			arrange:    dropOptions,
			wantError:  []string{"failed to initialize options: ", "读取配置失败"},
			wantSetup:  true,
			wantConfig: configurationNotLoaded,
		},
		{
			name:       "读取配置失败",
			arrange:    failOptionReads,
			wantError:  []string{"failed to initialize options: ", "读取配置失败"},
			wantCause:  errStartupOptionRead,
			wantSetup:  true,
			wantConfig: configurationNotLoaded,
		},
		{
			name:          "已存的登录密码加密密钥不可用",
			arrange:       seedUnusableLoginKey,
			wantError:     []string{"failed to initialize password encryption: ", "load persisted password encryption key"},
			wantSetup:     true,
			wantConfig:    configurationLoaded,
			wantKeyStored: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			openStartupConfigurationTestDB(t)
			keepStartupGlobals(t)
			restore := test.arrange(t)

			err := loadConfiguration()
			if err == nil {
				t.Errorf("loadConfiguration 没有返回错误")
			} else {
				for _, want := range test.wantError {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("loadConfiguration 返回的错误里没有「%s」: %v", want, err)
					}
				}
				if test.wantCause != nil && !errors.Is(err, test.wantCause) {
					t.Errorf("loadConfiguration 返回的错误不能用 errors.Is 认出注入的错误: %v", err)
				}
			}

			if shared.Setup != test.wantSetup {
				t.Errorf("出错之后初始化标记为 %t，应为 %t", shared.Setup, test.wantSetup)
			}
			if got := configurationState(); got != test.wantConfig {
				t.Errorf("出错之后配置的状态是「%s」，应为「%s」", got, test.wantConfig)
			}
			key := activeLoginKey(t)
			switch {
			case !test.wantKeyStored && key != nil:
				t.Errorf("出错之后活跃槽位上多出了一把登录密码加密密钥")
			case test.wantKeyStored && key == nil:
				t.Errorf("出错之后活跃槽位上的登录密码加密密钥不见了")
			case test.wantKeyStored && key.PrivateKeyPEM != unusableLoginKeyPEM:
				t.Errorf("出错之后活跃槽位上的登录密码加密密钥被改写了")
			}

			restore(t)

			if err := loadConfiguration(); err != nil {
				t.Fatalf("解除故障之后 loadConfiguration 仍然出错: %v", err)
			}
			if got := configurationState(); got != configurationLoaded {
				t.Errorf("解除故障之后配置的状态是「%s」，应为「%s」", got, configurationLoaded)
			}
			if activeLoginKey(t) == nil {
				t.Errorf("解除故障之后活跃槽位上没有登录密码加密密钥")
			}
		})
	}
}
