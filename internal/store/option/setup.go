package optionstore

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"time"
)

// ErrSetupAlreadyInitialized 表示 setup 记录已被其他调用方（并发请求或多实例）
// 率先写入，当前调用应按"系统已初始化"处理。
var ErrSetupAlreadyInitialized = errors.New("setup already initialized")

// Setup 的 ID 固定为 setupRecordID：全库只允许一条初始化记录，
// 主键唯一约束（SQLite/MySQL/PostgreSQL 一致支持）作为跨实例初始化的原子占位。
const setupRecordID = 1

type Setup struct {
	ID            uint   `json:"id" gorm:"primaryKey"`
	Version       string `json:"version" gorm:"type:varchar(50);not null"`
	InitializedAt int64  `json:"initialized_at" gorm:"type:bigint;not null"`
}

// GetSetup 返回 setup 记录；没有记录时返回 nil, nil，其余数据库错误原样返回。
func GetSetup() (*Setup, error) {
	var setup Setup
	err := dbstore.DB.First(&setup).Error
	if errors.Is(err, dbstore.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &setup, nil
}

// NewSetupRecord 构造带固定主键的初始化记录。占用固定主键使并发插入
// 在数据库层面串行化：只有一个调用方能成功，其余按已初始化处理。
func NewSetupRecord(version string, initializedAt int64) Setup {
	return Setup{
		ID:            setupRecordID,
		Version:       version,
		InitializedAt: initializedAt,
	}
}

// InitializeSetup 在单个数据库事务内写入 setup 记录并按需创建 root 用户。
//
// 多实例部署下，进程内锁无法阻止不同进程同时通过 shared.Setup /
// RootUserExists 检查后交错写入（重复 root 用户、重复 setup 记录）。
// 事务内先插入固定主键的 setup 记录占位：
//   - 并发实例的占位插入因主键冲突失败，事务回滚后按已初始化返回；
//   - root 用户创建失败时整个事务回滚，不会出现"已初始化但无 root"的中间态。
func InitializeSetup(rootUser *userstore.User, setup Setup) error {
	err := dbstore.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&setup).Error; err != nil {
			return err
		}
		if rootUser != nil {
			if err := tx.Create(rootUser).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		return nil
	}
	// 区分"占位冲突（已被其他实例初始化）"与真实数据库故障：
	// 冲突意味着 setup 记录已可查到（或 root 已存在的历史状态），
	// 此时按已初始化返回；否则向上暴露原始错误。
	stored, getErr := GetSetup()
	if getErr != nil {
		// setup 记录读不出来时无从确认占位冲突，按原来的写入错误返回。
		common.SysError("failed to read setup record after setup write failed: " + getErr.Error())
	} else if stored != nil {
		return ErrSetupAlreadyInitialized
	}
	rootExists, rootErr := userstore.RootUserExists()
	if rootErr != nil {
		// 根用户探测不到时无从确认占位冲突，按原来的写入错误返回。
		common.SysError("failed to check root user after setup write failed: " + rootErr.Error())
	} else if rootUser != nil && rootExists {
		return ErrSetupAlreadyInitialized
	}
	return err
}

// CheckSetup 检查系统初始化状态并同步 shared.Setup：
//   - setup 记录存在：系统已初始化；
//   - 没有 setup 记录但已有超级管理员：补写 setup 记录，系统已初始化；
//   - 两者都没有：系统未初始化。
//
// 读取 setup 记录、探测超级管理员、补写 setup 记录任一出错都返回带上下文的错误，
// shared.Setup 保持调用前的取值，由启动装配层终止启动。补写时记录已被其他实例抢先
// 写入不按出错处理：记录已在库里，系统同样已初始化。
func CheckSetup() error {
	setup, err := GetSetup()
	if err != nil {
		return fmt.Errorf("读取 setup 记录失败: %w", err)
	}
	if setup != nil {
		common.SysLog("system is already initialized at: " + time.Unix(setup.InitializedAt, 0).String())
		shared.Setup = true
		return nil
	}

	rootExists, err := userstore.RootUserExists()
	if err != nil {
		return fmt.Errorf("探测超级管理员失败: %w", err)
	}
	if !rootExists {
		common.SysLog("system is not initialized and no root user exists")
		shared.Setup = false
		return nil
	}

	common.SysLog("system is not initialized, but root user exists")
	// 补写经 InitializeSetup 落库：setup 记录以固定主键占位，记录已被其他实例抢先写入时
	// 同样是已初始化。
	newSetup := NewSetupRecord(common.Version, time.Now().Unix())
	if err := InitializeSetup(nil, newSetup); err != nil && !errors.Is(err, ErrSetupAlreadyInitialized) {
		return fmt.Errorf("补写 setup 记录失败: %w", err)
	}
	shared.Setup = true
	return nil
}
