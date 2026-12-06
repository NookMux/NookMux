package userstore

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/log"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/infra/security"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strconv"
	"strings"
)

// User if you add sensitive fields, don't forget to clean them in setupLogin function.
// Otherwise, the sensitive information will be saved on local storage in plain text!
type User struct {
	Id       int    `json:"id"`
	Username string `json:"username" gorm:"unique;index" validate:"max=20"`
	// Password 存 bcrypt hash。查询层已 Omit("password")，序列化用 omitempty
	// 避免输出空 "password" 字段；请求体绑定（注册/创建/改密）依赖该 json 标签，不能改为 "-"。
	Password         string         `json:"password,omitempty" gorm:"not null;" validate:"min=8,max=20"`
	OriginalPassword string         `json:"original_password" gorm:"-:all"` // this field is only for Password change verification, don't save it to database!
	DisplayName      string         `json:"display_name" gorm:"index" validate:"max=20"`
	Role             int            `json:"role" gorm:"type:int;default:1"`   // admin, common
	Status           int            `json:"status" gorm:"type:int;default:1"` // enabled, disabled
	Email            string         `json:"email" gorm:"index" validate:"max=50"`
	GitHubId         string         `json:"github_id" gorm:"column:github_id;index"`
	VerificationCode string         `json:"verification_code" gorm:"-:all"`                         // this field is only for Email verification, don't save it to database!
	AccessToken      *string        `json:"-" gorm:"type:char(32);column:access_token;uniqueIndex"` // this token is for system management
	Quota            int            `json:"quota" gorm:"type:int;default:0"`
	UsedQuota        int            `json:"used_quota" gorm:"type:int;default:0;column:used_quota"` // used quota
	RequestCount     int            `json:"request_count" gorm:"type:int;default:0;"`               // request number
	Group            string         `json:"group" gorm:"type:varchar(64);default:'default'"`
	AffCode          string         `json:"aff_code" gorm:"type:varchar(32);column:aff_code;uniqueIndex"`
	AffCount         int            `json:"aff_count" gorm:"type:int;default:0;column:aff_count"`
	AffQuota         int            `json:"aff_quota" gorm:"type:int;default:0;column:aff_quota"`           // 邀请剩余额度
	AffHistoryQuota  int            `json:"aff_history_quota" gorm:"type:int;default:0;column:aff_history"` // 邀请历史额度
	InviterId        int            `json:"inviter_id" gorm:"type:int;column:inviter_id;index"`
	DeletedAt        gorm.DeletedAt `gorm:"index"`
	LinuxDOId        string         `json:"linux_do_id" gorm:"column:linux_do_id;index"`
	// Setting 存储用户通知配置（WebhookSecret、GotifyToken、BarkUrl 等
	// 通知凭证）。JSON 序列化不输出（json:"-"），admin 用户列表/搜索/详情
	// 不得批量暴露所有用户的通知凭证；用户本人通过 GetSelf（显式重建
	// 响应）和 PUT /api/user/setting 读写。
	Setting             string `json:"-" gorm:"type:text;column:setting"`
	Remark              string `json:"remark,omitempty" gorm:"type:varchar(255)" validate:"max=255"`
	StripeCustomer      string `json:"stripe_customer" gorm:"type:varchar(64);column:stripe_customer;index"`
	ImageConvertedCount int    `json:"image_converted_count" gorm:"type:int;default:0;column:image_converted_count"`
	VideoConvertedCount int    `json:"video_converted_count" gorm:"type:int;default:0;column:video_converted_count"`
	// AuthVersion 凭证版本号：改密、关闭 2FA 等凭证变更时原子自增，会话
	// 侧每请求比对，不一致即失效，等价于分布式强制下线。
	AuthVersion int   `json:"-" gorm:"type:int;not null;default:1;column:auth_version"`
	CreatedAt   int64 `json:"created_at" gorm:"bigint;index"`
	LastLoginAt int64 `json:"last_login_at" gorm:"bigint"`
}

func (user *User) ToBaseUser() *UserBase {
	cache := &UserBase{
		Id:          user.Id,
		Group:       user.Group,
		Quota:       user.Quota,
		Status:      user.Status,
		Role:        user.Role,
		Username:    user.Username,
		Setting:     user.Setting,
		Email:       user.Email,
		AuthVersion: user.AuthVersion,
	}
	return cache
}

func (user *User) GetAccessToken() string {
	if user.AccessToken == nil {
		return ""
	}
	return *user.AccessToken
}

func (user *User) SetAccessToken(token string) {
	user.AccessToken = &token
}

func (user *User) GetSetting() shared.UserSetting {
	setting := shared.UserSetting{}
	if user.Setting != "" {
		err := jsonx.Unmarshal([]byte(user.Setting), &setting)
		if err != nil {
			common.SysError("failed to unmarshal setting: " + err.Error())
		}
	}
	return setting
}

func (user *User) SetSetting(setting shared.UserSetting) {
	settingBytes, err := jsonx.Marshal(setting)
	if err != nil {
		common.SysError("failed to marshal setting: " + err.Error())
		return
	}
	user.Setting = string(settingBytes)
}

// CheckUserExistOrDeleted check if user exist or deleted, if not exist, return false, nil, if deleted or exist, return true, nil
func CheckUserExistOrDeleted(username string, email string) (bool, error) {
	var user User

	// err := DB.Unscoped().First(&user, "username = ? or email = ?", username, email).Error
	// check email if empty
	var err error
	if email == "" {
		err = dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: username}).First(&user).Error
	} else {
		err = dbstore.DB.Unscoped().Where("? = ? OR ? = ?", clause.Column{Name: "username"}, username, clause.Column{Name: "email"}, email).First(&user).Error
	}
	if err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			// not exist, return false, nil
			return false, nil
		}
		// other error, return false, err
		return false, err
	}
	// exist, return true, nil
	return true, nil
}

// GetMaxUserId 返回主键最大的用户的主键，软删除的用户计入；没有用户时为 0。
func GetMaxUserId() (int, error) {
	var user User
	err := dbstore.DB.Unscoped().Last(&user).Error
	if errors.Is(err, dbstore.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return user.Id, nil
}

// GetAllUsers 分页列出全部用户（含软删除用户），按 id 倒序。总数与当前页各是一条
// 独立的查询，不开事务，读取不占用写锁。
func GetAllUsers(pageInfo *common.PageInfo) ([]*User, int64, error) {
	var users []*User
	var total int64

	if err := dbstore.DB.Unscoped().Model(&User{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	err := dbstore.DB.Unscoped().Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).
		Omit("password", "access_token").Find(&users).Error
	if err != nil {
		return nil, 0, err
	}

	return users, total, nil
}

func SearchUsers(keyword string, group string, status string, startIdx int, num int) ([]*User, int64, error) {
	return SearchUsersAdvanced(keyword, "", "", "", "", status, "", group, startIdx, num)
}

// SearchUsersAdvanced 按用户名、显示名、邮箱、第三方账号做字面子串匹配（关键字里的 % 与 _ 不作通配符），
// 并按状态、角色、分组过滤，结果含软删除用户、按 id 倒序。总数与当前页各是一条独立的查询，不开事务，
// 读取不占用写锁。
func SearchUsersAdvanced(username, displayName, email, linuxDoId, githubId, status, role, group string, startIdx, num int) ([]*User, int64, error) {
	var users []*User
	var total int64

	query := dbstore.DB.Unscoped().Model(&User{})

	if username != "" {
		query = query.Where(dbstore.Contains(clause.Column{Name: "username"}, username))
	}
	if displayName != "" {
		query = query.Where(dbstore.Contains(clause.Column{Name: "display_name"}, displayName))
	}
	if email != "" {
		query = query.Where(dbstore.Contains(clause.Column{Name: "email"}, email))
	}
	if linuxDoId != "" {
		query = query.Where(dbstore.Contains(clause.Column{Name: "linux_do_id"}, linuxDoId))
	}
	if githubId != "" {
		query = query.Where(dbstore.Contains(clause.Column{Name: "github_id"}, githubId))
	}

	switch status {
	case "1":
		query = query.Where("? = ? AND ? IS NULL", clause.Column{Name: "status"}, common.UserStatusEnabled, clause.Column{Name: "deleted_at"})
	case "2":
		query = query.Where("? = ? AND ? IS NULL", clause.Column{Name: "status"}, common.UserStatusDisabled, clause.Column{Name: "deleted_at"})
	case "3":
		query = query.Where("? IS NOT NULL", clause.Column{Name: "deleted_at"})
	}

	if role != "" {
		if roleInt, err := strconv.Atoi(role); err == nil {
			query = query.Where(clause.Eq{Column: clause.Column{Name: "role"}, Value: roleInt})
		}
	}

	if group != "" {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: group})
	}

	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	if err := query.Omit("password", "access_token").Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(num).Offset(startIdx).Find(&users).Error; err != nil {
		return nil, 0, err
	}

	return users, total, nil
}

func GetUserById(id int, selectAll bool) (*User, error) {
	if id == 0 {
		return nil, errors.New("id 为空！")
	}
	user := User{Id: id}
	var err error
	if selectAll {
		err = dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&user).Error
	} else {
		err = dbstore.DB.Omit("password", "access_token").Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&user).Error
	}
	return &user, err
}

// GetUserByIdUnscoped 按主键读出用户整行，已软删除的用户同样读得到。没有这一行时返回 dbstore.ErrNotFound，
// 其余数据库错误原样返回。
func GetUserByIdUnscoped(id int) (User, error) {
	user := User{Id: id}
	err := dbstore.DB.Unscoped().Where(&user).First(&user).Error
	return user, err
}

// GetUserStatusById 按主键读出未软删除用户的状态。用户不存在时返回 dbstore.ErrNotFound，其余数据库错误原样返回。
func GetUserStatusById(id int) (int, error) {
	var user User
	if err := dbstore.DB.Select("id", "status").Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&user).Error; err != nil {
		return 0, err
	}
	return user.Status, nil
}

func GetUserIdByAffCode(affCode string) (int, error) {
	if affCode == "" {
		return 0, errors.New("affCode 为空！")
	}
	var user User
	err := dbstore.DB.Select("id").Where(clause.Eq{Column: clause.Column{Name: "aff_code"}, Value: affCode}).First(&user).Error
	return user.Id, err
}

// HardDeleteUserByIdTx 在事务内硬删除用户行。认证数据（API 令牌、2FA、
// passkey）的同步清除由调用方在同一事务内编排，保证用户行与全部凭据
// 原子消失，消除 SQLite 复用 rowid 部署下孤儿凭据被新用户继承的风险。
func HardDeleteUserByIdTx(tx *dbstore.Handle, id int) error {
	if id == 0 {
		return errors.New("id 为空！")
	}
	return tx.Unscoped().Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Delete(&User{}).Error
}

// inviteUserTx 在 tx 内给邀请人记一次邀请并发放邀请奖励：邀请计数加一，奖励额度记入邀请人的
// 邀请剩余额度与邀请历史额度，由邀请人自行划转为余额。三个列在同一条 UPDATE 里原子
// 累加：读-改-写整行保存会在并发注册下丢失更新，并把陈旧快照的其余列一并写回。
// 邀请人不存在时返回 MsgUserInviterNotFound。
func inviteUserTx(tx *dbstore.Handle, inviterId int, reward int) error {
	updates := map[string]interface{}{
		"aff_count":   dbstore.Expr("? + ?", clause.Column{Name: "aff_count"}, 1),
		"aff_quota":   dbstore.Expr("? + ?", clause.Column{Name: "aff_quota"}, reward),
		"aff_history": dbstore.Expr("aff_history + ?", reward),
	}
	result := tx.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: inviterId}).Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return i18n.NewError(i18n.MsgUserInviterNotFound)
	}
	return nil
}

func (user *User) TransferAffQuotaToQuota(quota int) error {
	// 检查quota是否小于最小额度
	if float64(quota) < common.QuotaPerUnit {
		return i18n.NewError(i18n.MsgUserTransferMinQuota, map[string]any{"Min": log.LogQuota(int(common.QuotaPerUnit))})
	}

	// 加锁读出当前行再写入：行锁保证并发划转不会覆盖彼此的余额，任一步失败整体回滚。
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: user.Id}).First(&user).Error; err != nil {
			return err
		}

		// 在行锁内检查用户的邀请剩余额度是否足够
		if user.AffQuota < quota {
			return i18n.NewError(i18n.MsgUserTransferInsufficientAffQuota)
		}

		user.AffQuota -= quota
		user.Quota += quota
		return tx.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: user.Id}).
			Updates(map[string]interface{}{"aff_quota": user.AffQuota, "quota": user.Quota}).Error
	})
}

// RegistrationRewards 是一次建号发放的注册赠送：新用户注册赠送的额度随用户行写入，邀请码赠送发给
// 使用邀请码注册的新用户，邀请奖励发给邀请人。三项额度在建号时读取一次，发放与日志都以它为准；
// 额度为零的赠送不发放。
type RegistrationRewards struct {
	forNewUser int
	forInvitee int
	forInviter int
}

// currentRegistrationRewards 读取此刻邀请码赠送与邀请奖励的额度。新用户注册赠送的额度以写入用户行的值为准，
// 由 GrantRegistrationRewardsTx 在用户行写入之后记下。
func currentRegistrationRewards() RegistrationRewards {
	return RegistrationRewards{
		forInvitee: common.QuotaForInvitee,
		forInviter: common.QuotaForInviter,
	}
}

// grantInviteeBonusTx 在 tx 内给使用邀请码注册的新用户 userId 发放邀请码赠送。
func (rewards RegistrationRewards) grantInviteeBonusTx(tx *dbstore.Handle, userId int) error {
	if rewards.forInvitee <= 0 {
		return nil
	}
	if err := IncreaseUserQuotaTx(tx, userId, rewards.forInvitee); err != nil {
		return fmt.Errorf("发放邀请码赠送失败（用户 %d）: %w", userId, err)
	}
	return nil
}

// grantInviterRewardTx 在 tx 内给邀请人 inviterId 记一次邀请并发放邀请奖励。
func (rewards RegistrationRewards) grantInviterRewardTx(tx *dbstore.Handle, inviterId int) error {
	if rewards.forInviter <= 0 {
		return nil
	}
	if err := inviteUserTx(tx, inviterId, rewards.forInviter); err != nil {
		return fmt.Errorf("发放邀请奖励失败（邀请人 %d）: %w", inviterId, err)
	}
	return nil
}

// grantTx 在 tx 内发放带邀请码注册的两笔赠送：先邀请码赠送，再邀请奖励；没有邀请人时不发放。
func (rewards RegistrationRewards) grantTx(tx *dbstore.Handle, userId int, inviterId int) error {
	if inviterId == 0 {
		return nil
	}
	if err := rewards.grantInviteeBonusTx(tx, userId); err != nil {
		return err
	}
	return rewards.grantInviterRewardTx(tx, inviterId)
}

// RecordLogs 在建号事务提交之后写下已发放的注册赠送的日志：新用户注册赠送归新用户；带邀请码注册时
// 邀请码赠送归新用户、邀请奖励归邀请人。没有发放的赠送不写日志。
func (rewards RegistrationRewards) RecordLogs(userId int, inviterId int) {
	rewards.recordNewUserLog(userId)
	if inviterId == 0 {
		return
	}
	rewards.recordInviteeBonusLog(userId)
	rewards.recordInviterRewardLog(inviterId)
}

// recordNewUserLog 写下新用户注册赠送的日志。
func (rewards RegistrationRewards) recordNewUserLog(userId int) {
	if rewards.forNewUser > 0 {
		RecordLog(userId, logstore.LogTypeSystem, fmt.Sprintf("新用户注册赠送 %s", log.LogQuota(rewards.forNewUser)))
	}
}

// recordInviteeBonusLog 写下邀请码赠送的日志。
func (rewards RegistrationRewards) recordInviteeBonusLog(userId int) {
	if rewards.forInvitee > 0 {
		RecordLog(userId, logstore.LogTypeSystem, fmt.Sprintf("使用邀请码赠送 %s", log.LogQuota(rewards.forInvitee)))
	}
}

// recordInviterRewardLog 写下邀请奖励的日志。
func (rewards RegistrationRewards) recordInviterRewardLog(inviterId int) {
	if rewards.forInviter <= 0 {
		return
	}
	RecordLog(inviterId, logstore.LogTypeSystem, fmt.Sprintf("邀请用户赠送 %s", log.LogQuota(rewards.forInviter)))
}

// Insert 建号并发放注册赠送。用户行、邀请码赠送与邀请奖励在同一个事务里写入，任一步失败整体回滚，
// 不留下缺少赠送的账号；赠送日志在事务提交之后写入。
func (user *User) Insert(inviterId int) error {
	var rewards RegistrationRewards
	err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := user.InsertWithTx(tx, inviterId); err != nil {
			return err
		}
		granted, err := user.GrantRegistrationRewardsTx(tx, inviterId)
		if err != nil {
			return err
		}
		rewards = granted
		return nil
	})
	if err != nil {
		return err
	}
	rewards.RecordLogs(user.Id, inviterId)
	return nil
}

// InsertWithTx 在 tx 内写入用户行：口令做哈希，余额取新用户注册赠送，写入邀请码、邀请人与默认用户设置。
// 本函数只写用户行：随建号一同生效的其它写入由调用方放进同一个事务，邀请码赠送与邀请奖励经
// GrantRegistrationRewardsTx 发放。新用户的用户缓存在首次读取时按数据库快照建立，建号不触碰缓存。
func (user *User) InsertWithTx(tx *dbstore.Handle, inviterId int) error {
	var err error
	if user.Password != "" {
		user.Password, err = security.Password2Hash(user.Password)
		if err != nil {
			return err
		}
	}
	user.Quota = common.QuotaForNewUser
	user.AffCode = common.GetRandomString(4)
	user.CreatedAt = common.GetTimestamp()
	user.InviterId = inviterId

	// 初始化用户设置
	if user.Setting == "" {
		user.SetSetting(shared.UserSetting{})
	}

	return tx.Create(user).Error
}

// GrantRegistrationRewardsTx 在 tx 内发放带邀请码注册的两笔赠送：邀请码赠送归新用户 user，邀请奖励归邀请人
// inviterId；没有邀请人时不发放。调用方把它与用户行放进同一个事务，任一步失败整体回滚。返回这次建号的
// 注册赠送，事务提交之后经它的 RecordLogs 写下赠送日志。
func (user *User) GrantRegistrationRewardsTx(tx *dbstore.Handle, inviterId int) (RegistrationRewards, error) {
	rewards := currentRegistrationRewards()
	// 新用户注册赠送的额度以写入用户行的值为准。
	rewards.forNewUser = user.Quota
	return rewards, rewards.grantTx(tx, user.Id, inviterId)
}

// InsertWithOAuthBinding 建号、绑定第三方账号并发放注册赠送。用户行、两个第三方绑定列、邀请码赠送与邀请奖励
// 在同一个事务里写入，任一步失败整体回滚。githubID 与 linuxDOID 是两个第三方绑定列的写入值，不绑定的那一个
// 传空串。返回这次建号的注册赠送，事务提交之后经它的 RecordLogs 写下赠送日志。
func (user *User) InsertWithOAuthBinding(githubID, linuxDOID string, inviterId int) (RegistrationRewards, error) {
	var rewards RegistrationRewards
	err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := user.InsertWithTx(tx, inviterId); err != nil {
			return err
		}
		if err := bindOAuthIDsTx(tx, user.Id, githubID, linuxDOID); err != nil {
			return err
		}
		granted, err := user.GrantRegistrationRewardsTx(tx, inviterId)
		if err != nil {
			return err
		}
		rewards = granted
		return nil
	})
	if err != nil {
		return RegistrationRewards{}, err
	}
	return rewards, nil
}

// BindOAuthIDs 把用户 userId 的两个第三方绑定列写成 githubID 与 linuxDOID：两个值在同一条更新里写入，不带用户快照，
// 并发的封禁、降权与配额变更不可能被旧快照回滚。
func BindOAuthIDs(userId int, githubID, linuxDOID string) error {
	return bindOAuthIDsTx(dbstore.DB, userId, githubID, linuxDOID)
}

// bindOAuthIDsTx 在 h 上把用户 userId 的两个第三方绑定列写成 githubID 与 linuxDOID。
func bindOAuthIDsTx(h *dbstore.Handle, userId int, githubID, linuxDOID string) error {
	return h.Model(&User{Id: userId}).Updates(map[string]interface{}{
		"github_id":   githubID,
		"linux_do_id": linuxDOID,
	}).Error
}

// InsertBannedPlaceholder inserts an admin pre-created, already-banned placeholder user
// (used by /api/user/ban to block OAuth identifiers of users who never logged in).
// Unlike Insert/InsertWithTx it grants no new-user quota and writes no bonus logs.
// The placeholder has no password (empty string is a valid not-null value, same as
// OAuth-registered users) so it can never pass password login.
func (user *User) InsertBannedPlaceholder() error {
	user.Quota = 0
	user.AffCode = common.GetRandomString(4)
	user.CreatedAt = common.GetTimestamp()
	if user.Setting == "" {
		user.SetSetting(shared.UserSetting{})
	}
	return dbstore.DB.Create(user).Error
}

// UpdateUserAccessToken 定向更新访问令牌列。令牌轮换只写令牌列，不携带
// 用户快照，避免并发变动的配额/状态等敏感列被陈旧值覆盖。
func UpdateUserAccessToken(id int, token string) error {
	result := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("access_token", token)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return dbstore.ErrNotFound
	}
	return nil
}

// UpdateUserAffCode 定向更新邀请码列。
func UpdateUserAffCode(id int, affCode string) error {
	result := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("aff_code", affCode)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return dbstore.ErrNotFound
	}
	return nil
}

// UpdateUserBindColumn 按白名单定向更新第三方绑定列。绑定操作只拥有绑定
// 列的写权限，并发落地的封禁/降权/配额变更不可能被旧快照回滚。
func UpdateUserBindColumn(userId int, column string, value string) error {
	allowed := map[string]bool{"github_id": true, "linux_do_id": true}
	if !allowed[column] {
		return errors.New("非法绑定列：" + column)
	}
	result := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).Update(column, value)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return dbstore.ErrNotFound
	}
	return nil
}

// UpdateUserSetting 定向更新用户设置列。设置更新只写设置列，不携带用户快照，避免整对象写回把
// 并发变动的配额等敏感字段覆盖回旧值。只写库、不触碰缓存：单字段写入无法刷新用户缓存整哈希的
// 完整性签名，用户缓存在写入成功之后由调用方失效，由读取路径按数据库快照重建。
func UpdateUserSetting(userId int, setting shared.UserSetting) error {
	settingBytes, err := jsonx.Marshal(setting)
	if err != nil {
		return err
	}
	settingValue := string(settingBytes)
	result := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).Update("setting", settingValue)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return dbstore.ErrNotFound
	}
	return nil
}

// BumpAuthVersionTx 在 tx 内递增用户 userId 的凭证版本号，不触碰缓存。改密、关闭 2FA、管理员
// 重置口令等凭证变更与它放进同一个事务，任一步失败整体回滚。携带旧版本的既有会话在下一请求即被
// 拒绝（authHelper 每请求比对），实现全端强制下线；事务提交之后由调用方失效该用户的缓存。
func BumpAuthVersionTx(tx *dbstore.Handle, userId int) error {
	return tx.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).
		Update("auth_version", dbstore.Expr("? + ?", clause.Column{Name: "auth_version"}, 1)).Error
}

// UpdateTx 在 tx 内写入用户自己的资料，updatePassword 为 true 时先把新口令做 bcrypt 哈希并一同写入，
// 不触碰缓存。调用方把随这次写入一同生效的其它写入（改密时递增凭证版本号）放进同一个事务，用户缓存
// 在事务提交之后由调用方失效。
func (user *User) UpdateTx(tx *dbstore.Handle, updatePassword bool) error {
	var err error
	if updatePassword {
		user.Password, err = security.Password2Hash(user.Password)
		if err != nil {
			return err
		}
	}
	newUser := *user
	// 先读出当前行再写入：行读不出来（不存在或查询出错）就不更新。
	if err = tx.Where(clause.Eq{Column: clause.PrimaryColumn, Value: user.Id}).First(user).Error; err != nil {
		return err
	}
	return tx.Model(user).
		// 主键只作 WHERE 条件、不进 SET：达梦拒绝显式修改自增列。
		// 配额、访问令牌、邀请统计与凭证版本只允许各自的定向/原子更新路
		// 径写入，防止调用方快照携带敏感列整对象覆盖（auth_version 陈旧
		// 回写会撤销并发凭证变更触发的强制下线）。
		Omit("id", "quota", "used_quota", "request_count", "access_token", "aff_count", "aff_quota", "aff_history", "auth_version").
		Updates(newUser).Error
}

// Update 按本对象写入用户行，口令取本对象里的值、不做哈希。先读出当前行、再更新，两条语句各自提交、不开
// 事务；行读不出来（不存在或查询出错）就不更新，用户不存在时返回 dbstore.ErrNotFound。不触碰缓存，用户缓存
// 与令牌缓存在写入成功之后由调用方失效。
func (user *User) Update() error {
	return user.UpdateTx(dbstore.DB, false)
}

// UpdateSelf 修改用户自己的资料，并在 updatePassword 为 true 时让既有会话失效：资料与新口令的写入、凭证版本号的
// 递增在同一个事务里完成，任一步失败整体回滚。不触碰缓存，用户缓存在事务提交之后由调用方失效。
func (user *User) UpdateSelf(updatePassword bool) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := user.UpdateTx(tx, updatePassword); err != nil {
			return fmt.Errorf("update user failed: %w", err)
		}
		if updatePassword {
			if err := BumpAuthVersionTx(tx, user.Id); err != nil {
				return fmt.Errorf("failed to bump auth version after self password change: %w", err)
			}
		}
		return nil
	})
}

// EditTx 在 tx 内按管理员提交的资料更新用户：写入用户名、显示名、分组、额度与备注，
// updatePassword 为 true 时先把新口令做 bcrypt 哈希并一同写入。不触碰缓存；调用方把随这次写入
// 一同生效的其它写入（重置口令时递增凭证版本号）放进同一个事务，用户缓存在事务提交之后由
// 调用方失效。
func (user *User) EditTx(tx *dbstore.Handle, updatePassword bool) error {
	var err error
	if updatePassword {
		user.Password, err = security.Password2Hash(user.Password)
		if err != nil {
			return err
		}
	}

	newUser := *user
	updates := map[string]interface{}{
		"username":     newUser.Username,
		"display_name": newUser.DisplayName,
		"group":        newUser.Group,
		"quota":        newUser.Quota,
		"remark":       newUser.Remark,
	}
	if updatePassword {
		updates["password"] = newUser.Password
	}

	// 先读出当前行再写入：行读不出来（不存在或查询出错）就不更新。
	if err = tx.Where(clause.Eq{Column: clause.PrimaryColumn, Value: user.Id}).First(user).Error; err != nil {
		return err
	}
	return tx.Model(user).Updates(updates).Error
}

// Edit 按管理员提交的资料更新用户，并在 updatePassword 为 true 时让该用户的既有会话失效：资料与新口令的写入、
// 凭证版本号的递增在同一个事务里完成，任一步失败整体回滚。不触碰缓存，用户缓存与令牌缓存在事务提交之后由
// 调用方失效。用户不存在时返回包裹 dbstore.ErrNotFound 的错误。
func (user *User) Edit(updatePassword bool) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := user.EditTx(tx, updatePassword); err != nil {
			return fmt.Errorf("edit user failed: %w", err)
		}
		if updatePassword {
			if err := BumpAuthVersionTx(tx, user.Id); err != nil {
				return fmt.Errorf("failed to bump auth version after admin password reset: %w", err)
			}
		}
		return nil
	})
}

// SoftDeleteUserByIdTx 在 tx 内软删除用户行，不触碰缓存。调用方把随这次删除一同生效的其它写入放进
// 同一个事务，缓存与令牌缓存在事务提交之后由调用方失效。
func SoftDeleteUserByIdTx(tx *dbstore.Handle, id int) error {
	if id == 0 {
		return errors.New("id 为空！")
	}
	return tx.Delete(&User{Id: id}).Error
}

// SoftDeleteUserById 软删除用户行，不开事务、不触碰缓存：缓存与令牌缓存在写入成功之后由调用方失效。
func SoftDeleteUserById(id int) error {
	return SoftDeleteUserByIdTx(dbstore.DB, id)
}

// SoftDeleteUserByIdAndBumpAuthVersion 删除用户并让该用户的既有会话失效：凭证版本号的递增与软删除在同一个
// 事务里完成，任一步失败整体回滚。凭证版本号先于软删除写入：用户行被软删除之后，带软删除条件的更新不再
// 命中它。不触碰缓存，缓存与令牌缓存在事务提交之后由调用方失效。
func SoftDeleteUserByIdAndBumpAuthVersion(id int) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := BumpAuthVersionTx(tx, id); err != nil {
			return fmt.Errorf("failed to bump auth version for user deletion: %w", err)
		}
		if err := SoftDeleteUserByIdTx(tx, id); err != nil {
			return fmt.Errorf("delete user failed: %w", err)
		}
		return nil
	})
}

// dummyLoginPassword 是哑哈希的固定占位口令，仅用于生成 dummyPasswordHash，
// 不参与任何真实认证。
const dummyLoginPassword = "NookMux-login-timing-equalizer-placeholder"

// dummyPasswordHash 是登录失败路径的哑 bcrypt 哈希，与 Password2Hash 一致使用
// bcrypt.DefaultCost 生成。账号不存在分支在返回凭据错误前用它执行一次等 KDF
// 开销的口令比对，使"用户名未注册"与"密码错误"两条失败路径的耗时一致，
// 消除以响应时间探测账号是否存在的侧信道。初始化失败时立即 panic 暴露问题。
var dummyPasswordHash = func() string {
	hash, err := security.Password2Hash(dummyLoginPassword)
	if err != nil {
		panic(fmt.Sprintf("generate login dummy password hash: %v", err))
	}
	return hash
}()

// ValidateAndFill check password & user status
func (user *User) ValidateAndFill() (err error) {
	// When querying with struct, GORM will only query with non-zero fields,
	// that means if your field's value is 0, '', false or other zero values,
	// it won't be used to build query conditions
	password := user.Password
	username := strings.TrimSpace(user.Username)
	if username == "" || password == "" {
		return dbstore.ErrUserEmptyCredentials
	}
	// find buy username or email
	err = dbstore.DB.Where("? = ? OR ? = ?", clause.Column{Name: "username"}, username, clause.Column{Name: "email"}, username).First(user).Error
	if err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			// 账号不存在分支执行一次与命中分支等 KDF 开销的口令比对，仅用于
			// 时序均衡；错误语义不变，比对结果不参与判定。
			_ = security.ValidatePasswordAndHash(password, dummyPasswordHash)
			return dbstore.ErrInvalidCredentials
		}
		return fmt.Errorf("%w: %v", dbstore.ErrDatabase, err)
	}
	okay := security.ValidatePasswordAndHash(password, user.Password)
	if !okay || user.Status != common.UserStatusEnabled {
		return dbstore.ErrInvalidCredentials
	}
	return nil
}

// FillUserById 按主键把未软删除的用户读入 user。用户不存在时返回未找到错误，
// 其余数据库错误原样返回。
func (user *User) FillUserById() error {
	if user.Id == 0 {
		return errors.New("id 为空！")
	}
	return dbstore.DB.Where(User{Id: user.Id}).First(user).Error
}

// FillUserByEmail 按邮箱把未软删除的用户读入 user。用户不存在时返回未找到错误，
// 其余数据库错误原样返回。
func (user *User) FillUserByEmail() error {
	if user.Email == "" {
		return errors.New("email 为空！")
	}
	return dbstore.DB.Where(User{Email: user.Email}).First(user).Error
}

// FillUserByGitHubId 按 GitHub 账号把未软删除的用户读入 user。用户不存在时返回
// 未找到错误，其余数据库错误原样返回。
func (user *User) FillUserByGitHubId() error {
	if user.GitHubId == "" {
		return errors.New("GitHub id 为空！")
	}
	return dbstore.DB.Where(User{GitHubId: user.GitHubId}).First(user).Error
}

// IsEmailAlreadyTaken 报告邮箱是否已被占用，软删除的用户计入。查询出错时返回错误。
func IsEmailAlreadyTaken(email string) (bool, error) {
	return userExistsUnscoped(clause.Eq{Column: clause.Column{Name: "email"}, Value: email})
}

// NormalizeEmail 统一邮箱规范形式（去首尾空白 + 小写）：六库默认大小写
// 敏感，未规范化的 "User@x.com" 与 "user@x.com" 会破坏一邮箱一账号不变量。
// 全部读写入口（注册、验证码、绑定、找回、OAuth 合并/建号）统一经此归一。
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

var (
	// ErrEmailNotFound 规范化邮箱未匹配到任何账户。
	ErrEmailNotFound = errors.New("邮箱未注册")
	// ErrEmailAmbiguous 规范化邮箱匹配到多个账户，存在歧义。
	ErrEmailAmbiguous = errors.New("邮箱对应多个账户")
)

// GetUniqueUserByEmail 按规范化邮箱解析唯一账户：0 行返回 ErrEmailNotFound，
// ≥2 行返回 ErrEmailAmbiguous。密码重置等凭据操作必须以唯一匹配为前提，
// 歧义或不存在一律拒绝，防止一次重置波及多个账户。
func GetUniqueUserByEmail(email string) (*User, error) {
	normalized := NormalizeEmail(email)
	if normalized == "" {
		return nil, ErrEmailNotFound
	}
	var users []User
	if err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "email"}, Value: normalized}).Limit(2).Find(&users).Error; err != nil {
		return nil, err
	}
	switch len(users) {
	case 0:
		return nil, ErrEmailNotFound
	case 1:
		return &users[0], nil
	default:
		return nil, ErrEmailAmbiguous
	}
}

// UpdateUserEmailColumn 定向更新邮箱列，绑定操作不携带用户快照。
func UpdateUserEmailColumn(userId int, email string) error {
	result := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).Update("email", email)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return dbstore.ErrNotFound
	}
	return nil
}

// ResetUserPasswordByEmail 按邮箱给唯一匹配的账户重置口令，返回该账户的主键。写入新口令与递增凭证版本号在同一个
// 事务里完成，任一步失败整体回滚；该账户的既有会话在下一请求被拒绝。本函数只写库：用户缓存与令牌缓存在事务
// 提交之后由调用方失效。
func ResetUserPasswordByEmail(email string, password string) (int, error) {
	if email == "" || password == "" {
		return 0, errors.New("邮箱地址或密码为空！")
	}
	// 仅解析到唯一匹配账户才允许重置：歧义或不存在一律拒绝，
	// 防止同邮箱多行（历史脏数据）被一次重置批量接管。
	user, err := GetUniqueUserByEmail(email)
	if err != nil {
		return 0, err
	}
	hashedPassword, err := security.Password2Hash(password)
	if err != nil {
		return 0, err
	}
	// 写入新口令与递增凭证版本号在同一个事务里完成，任一步失败整体回滚；该账户的既有会话在
	// 下一请求被拒绝。
	err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: user.Id}).Update("password", hashedPassword).Error; err != nil {
			return err
		}
		return BumpAuthVersionTx(tx, user.Id)
	})
	if err != nil {
		return 0, err
	}
	return user.Id, nil
}

// IsGitHubIdAlreadyTaken 报告 GitHub 账号是否已被占用，软删除的用户计入。查询出错时
// 返回错误。
func IsGitHubIdAlreadyTaken(githubId string) (bool, error) {
	return userExistsUnscoped(clause.Eq{Column: clause.Column{Name: "github_id"}, Value: githubId})
}

func normalizeAccessToken(authorization string) string {
	authorization = strings.TrimSpace(authorization)
	if authorization == "" {
		return ""
	}
	parts := strings.Fields(authorization)
	if len(parts) > 0 && strings.EqualFold(parts[0], "Bearer") {
		if len(parts) != 2 {
			return ""
		}
		return strings.TrimSpace(parts[1])
	}
	return authorization
}

// IsAccessTokenTaken 报告访问令牌 token 是否已被某个未软删除的用户占用。查询出错时返回错误。
func IsAccessTokenTaken(token string) (bool, error) {
	var user User
	return dbstore.RecordExist(dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "access_token"}, Value: token}).First(&user).Error)
}

func ValidateAccessToken(authorization string) (user *User, err error) {
	token := normalizeAccessToken(authorization)
	if token == "" {
		return nil, dbstore.ErrTokenInvalid
	}
	user = &User{}
	result := dbstore.DB.Where("? = ? AND ? <> ''", clause.Column{Name: "access_token"}, token, clause.Column{Name: "access_token"}, "").Limit(1).Find(user)
	if result.Error != nil {
		return nil, fmt.Errorf("%w: %v", dbstore.ErrDatabase, result.Error)
	}
	if result.RowsAffected == 0 {
		return nil, dbstore.ErrTokenInvalid
	}
	user.AccessToken = nil
	return user, nil
}

// GetUserQuota gets quota from Redis first, falls back to DB if needed
func GetUserQuota(id int, fromDB bool) (quota int, err error) {
	defer func() {
		// 读库成功后把余额回写进缓存是尽力而为的缓存维护：返回给调用方的余额取自数据库，
		// 回写失败只意味着下一次读取继续回源，只记普通日志。
		if dbstore.ShouldUpdateRedis(fromDB, err) {
			runtime.RelayGo(func() {
				if err := updateUserQuotaCache(id, quota); err != nil {
					common.SysLog("failed to update user quota cache: " + err.Error())
				}
			})
		}
	}()
	if !fromDB && redis.RedisEnabled {
		quota, err := getUserQuotaCache(id)
		if err == nil {
			return quota, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	err = dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Select("quota").Find(&quota).Error
	if err != nil {
		return 0, err
	}

	return quota, nil
}

func GetUserUsedQuota(id int) (quota int, err error) {
	err = dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Select("used_quota").Find(&quota).Error
	return quota, err
}

func GetUserEmail(id int) (email string, err error) {
	err = dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Select("email").Find(&email).Error
	return email, err
}

// GetUserGroup gets group from Redis first, falls back to DB if needed
func GetUserGroup(id int, fromDB bool) (group string, err error) {
	defer func() {
		// 读库成功后让缓存失效是尽力而为的缓存维护：返回给调用方的数据取自数据库，缓存条目
		// 带有有效期；失效失败只记普通日志。
		if dbstore.ShouldUpdateRedis(fromDB, err) {
			runtime.RelayGo(func() {
				if err := invalidateUserCache(id); err != nil {
					common.SysLog("failed to invalidate user cache: " + err.Error())
				}
			})
		}
	}()
	if !fromDB && redis.RedisEnabled {
		group, err := getUserGroupCache(id)
		if err == nil {
			return group, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	err = dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).
		Clauses(clause.Select{Columns: []clause.Column{{Name: "group"}}}).Find(&group).Error
	if err != nil {
		return "", err
	}

	return group, nil
}

// GetUserSetting gets setting from Redis first, falls back to DB if needed
func GetUserSetting(id int, fromDB bool) (settingMap shared.UserSetting, err error) {
	var setting string
	defer func() {
		// 读库成功后让缓存失效是尽力而为的缓存维护：返回给调用方的数据取自数据库，缓存条目
		// 带有有效期；失效失败只记普通日志。
		if dbstore.ShouldUpdateRedis(fromDB, err) {
			runtime.RelayGo(func() {
				if err := invalidateUserCache(id); err != nil {
					common.SysLog("failed to invalidate user cache: " + err.Error())
				}
			})
		}
	}()
	if !fromDB && redis.RedisEnabled {
		setting, err := getUserSettingCache(id)
		if err == nil {
			return setting, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	err = dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Select("setting").Find(&setting).Error
	if err != nil {
		return settingMap, err
	}
	userBase := &UserBase{
		Setting: setting,
	}
	return userBase.GetSetting(), nil
}

// ErrUserQuotaNotEnough 用户余额不足以完成本次扣减（含用户不存在场景）。
// 扣减走条件 UPDATE，数据库层面杜绝余额被扣成负数。
var ErrUserQuotaNotEnough = errors.New("user quota is not enough")

// IncreaseUserQuota 增加用户余额（充值、退款等），同步落库；
// Redis 开启时在落库成功后异步累加配额缓存，失败路径不污染缓存。
func IncreaseUserQuota(id int, quota int) (err error) {
	if err := IncreaseUserQuotaTx(dbstore.DB, id, quota); err != nil {
		return err
	}
	runtime.RelayGo(func() {
		if err := CacheIncrUserQuota(id, int64(quota)); err != nil {
			common.SysError("failed to increase user quota: " + err.Error())
		}
	})
	return nil
}

// IncreaseUserQuotaTx 在 tx 内把 quota 加到用户 id 的余额上，不触碰缓存：随这一次写入一同生效的其它写入
// 由调用方放进同一个事务，配额缓存在事务提交之后由调用方维护。
func IncreaseUserQuotaTx(tx *dbstore.Handle, id int, quota int) error {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	return tx.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("quota", dbstore.Expr("? + ?", clause.Column{Name: "quota"}, quota)).Error
}

// DecreaseUserQuotaTx 在 tx 内从用户 id 的余额扣减 quota，不触碰缓存。扣减是一条带余额条件的更新：余额不足时
// 不落库并返回 ErrUserQuotaNotEnough，防止并发窗口内透支。随这一次写入一同生效的其它写入由调用方放进同一个
// 事务，配额缓存在写入成功之后由调用方维护。
func DecreaseUserQuotaTx(tx *dbstore.Handle, id int, quota int) error {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	result := tx.Model(&User{}).
		Where("? = ? AND ? >= ?", clause.Column{Name: "id"}, id, clause.Column{Name: "quota"}, quota).
		Update("quota", dbstore.Expr("? - ?", clause.Column{Name: "quota"}, quota))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrUserQuotaNotEnough
	}
	return nil
}

// DecreaseUserQuota 扣减用户余额（预扣费、结算补扣），同步落库；
// 扣减成功后才异步递减配额缓存，失败路径不污染缓存。
func DecreaseUserQuota(id int, quota int) (err error) {
	if err := DecreaseUserQuotaTx(dbstore.DB, id, quota); err != nil {
		return err
	}
	runtime.RelayGo(func() {
		if err := cacheDecrUserQuota(id, int64(quota)); err != nil {
			common.SysError("failed to decrease user quota: " + err.Error())
		}
	})
	return nil
}

// AddUserQuota 把 value 加到用户 id 的余额上，只写库、不开事务、不触碰缓存：用户缓存与令牌缓存由调用方在
// 操作日志与审计日志之后失效一次。
func AddUserQuota(id int, value int) error {
	return IncreaseUserQuotaTx(dbstore.DB, id, value)
}

// SubtractUserQuota 从用户 id 的余额扣减 value，只写库、不开事务、不触碰缓存：用户缓存与令牌缓存由调用方在
// 操作日志与审计日志之后失效一次。余额不足时不落库并返回 ErrUserQuotaNotEnough。
func SubtractUserQuota(id int, value int) error {
	return DecreaseUserQuotaTx(dbstore.DB, id, value)
}

// OverrideUserQuota 把用户 id 的余额写成 quota，只写库、不开事务、不触碰缓存：用户缓存与令牌缓存由调用方在
// 操作日志与审计日志之后失效一次。
func OverrideUserQuota(id int, quota int) error {
	return dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("quota", quota).Error
}

func DeltaUpdateUserQuota(id int, delta int) (err error) {
	if delta == 0 {
		return nil
	}
	if delta > 0 {
		return IncreaseUserQuota(id, delta)
	} else {
		return DecreaseUserQuota(id, -delta)
	}
}

//func GetRootUserEmail() (email string) {
//	DB.Model(&User{}).Where("role = ?", common.RoleRootUser).Select("email").Find(&email)
//	return email
//}

// FindRootUser 返回主键最小的未软删除的超级管理员；没有时返回 dbstore.ErrNotFound，其余数据库错误原样返回。
func FindRootUser() (*User, error) {
	var user *User
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "role"}, Value: common.RoleRootUser}).First(&user).Error; err != nil {
		return nil, err
	}
	return user, nil
}

// GetRootUser 返回主键最小的未软删除的超级管理员；没有时返回未找到错误，其余数据库
// 错误原样返回。
func GetRootUser() (*User, error) {
	return FindRootUser()
}

func UpdateUserUsedQuotaAndRequestCount(id int, quota int) {
	if common.BatchUpdateEnabled {
		dbstore.AddNewRecord(dbstore.BatchUpdateTypeUsedQuota, id, quota)
		dbstore.AddNewRecord(dbstore.BatchUpdateTypeRequestCount, id, 1)
		return
	}
	updateUserUsedQuotaAndRequestCount(id, quota, 1)
}

func updateUserUsedQuotaAndRequestCount(id int, quota int, count int) {
	err := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(
		map[string]interface{}{
			"used_quota":    dbstore.Expr("? + ?", clause.Column{Name: "used_quota"}, quota),
			"request_count": dbstore.Expr("? + ?", clause.Column{Name: "request_count"}, count),
		},
	).Error
	if err != nil {
		common.SysError("failed to update user used quota and request count: " + err.Error())
		return
	}

	//// 更新缓存
	//if err := invalidateUserCache(id); err != nil {
	//	common.SysError("failed to invalidate user cache: " + err.Error())
	//}
}

func updateUserQuotaUsedQuotaAndRequestCount(id int, quota int, usedQuota int, requestCount int) {
	if quota == 0 && usedQuota == 0 && requestCount == 0 {
		return
	}

	err := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(
		map[string]interface{}{
			"quota":         dbstore.Expr("? + ?", clause.Column{Name: "quota"}, quota),
			"used_quota":    dbstore.Expr("? + ?", clause.Column{Name: "used_quota"}, usedQuota),
			"request_count": dbstore.Expr("? + ?", clause.Column{Name: "request_count"}, requestCount),
		},
	).Error
	if err != nil {
		common.SysError("failed to batch update user quota, used quota and request count: " + err.Error())
	}
}

// IncrementMediaConvertedCount 增加用户的多模态适配转换计数（图片/视频转URL）
func IncrementMediaConvertedCount(id int, imageCount int, videoCount int) {
	if imageCount == 0 && videoCount == 0 {
		return
	}
	updates := map[string]interface{}{}
	if imageCount > 0 {
		updates["image_converted_count"] = dbstore.Expr("? + ?", clause.Column{Name: "image_converted_count"}, imageCount)
	}
	if videoCount > 0 {
		updates["video_converted_count"] = dbstore.Expr("? + ?", clause.Column{Name: "video_converted_count"}, videoCount)
	}
	err := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(updates).Error
	if err != nil {
		common.SysError("failed to update user media converted count: " + err.Error())
	}
}

// GetUsernameById gets username from Redis first, falls back to DB if needed
func GetUsernameById(id int, fromDB bool) (username string, err error) {
	defer func() {
		// 读库成功后让缓存失效是尽力而为的缓存维护：返回给调用方的数据取自数据库，缓存条目
		// 带有有效期；失效失败只记普通日志。
		if dbstore.ShouldUpdateRedis(fromDB, err) {
			runtime.RelayGo(func() {
				if err := invalidateUserCache(id); err != nil {
					common.SysLog("failed to invalidate user cache: " + err.Error())
				}
			})
		}
	}()
	if !fromDB && redis.RedisEnabled {
		username, err := getUserNameCache(id)
		if err == nil {
			return username, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	err = dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Select("username").Find(&username).Error
	if err != nil {
		return "", err
	}

	return username, nil
}

// IsLinuxDOIdAlreadyTaken 报告 Linux.do 账号是否已被占用，软删除的用户计入。查询出错时
// 返回错误。
func IsLinuxDOIdAlreadyTaken(linuxDOId string) (bool, error) {
	return userExistsUnscoped(clause.Eq{Column: clause.Column{Name: "linux_do_id"}, Value: linuxDOId})
}

// FillUserByLinuxDOId 按 Linux.do 账号把未软删除的用户读入 user。用户不存在时返回
// 未找到错误，其余数据库错误原样返回。
func (user *User) FillUserByLinuxDOId() error {
	if user.LinuxDOId == "" {
		return errors.New("linux do id is empty")
	}
	return dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "linux_do_id"}, Value: user.LinuxDOId}).First(user).Error
}

// userExistsUnscoped 报告含软删除用户在内是否有行满足 condition，查询出错时原样返回错误。
func userExistsUnscoped(condition clause.Expression) (bool, error) {
	result := dbstore.DB.Unscoped().Where(condition).Limit(1).Find(&User{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// 以下查询服务于管理员「按一键登录标识拉黑」（/api/user/ban）。
// 与 Is*AlreadyTaken 的布尔语义不同，这里返回完整行集合（含软删用户），
// 供调用方区分 0 / 1 / N 命中并决定预创建、封禁还是返回候选清单。
func GetUsersByEmailUnscoped(email string) ([]User, error) {
	var users []User
	err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "email"}, Value: email}).Find(&users).Error
	return users, err
}

// CountUsersByEmailUnscoped 统计占用邮箱 email 的用户数，软删除的用户计入。查询出错时原样返回错误。
func CountUsersByEmailUnscoped(email string) (int64, error) {
	var count int64
	err := dbstore.DB.Unscoped().Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "email"}, Value: email}).Count(&count).Error
	return count, err
}

func GetUsersByGitHubIdUnscoped(githubId string) ([]User, error) {
	var users []User
	err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "github_id"}, Value: githubId}).Find(&users).Error
	return users, err
}

func GetUsersByLinuxDOIdUnscoped(linuxDOId string) ([]User, error) {
	var users []User
	err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "linux_do_id"}, Value: linuxDOId}).Find(&users).Error
	return users, err
}

// IsUsernameTakenUnscoped 报告用户名是否已被占用，软删除的用户计入。查询出错时返回
// 错误。
func IsUsernameTakenUnscoped(username string) (bool, error) {
	return userExistsUnscoped(clause.Eq{Column: clause.Column{Name: "username"}, Value: username})
}

// UpdateLastLoginAt updates the user's last login timestamp
func UpdateLastLoginAt(id int) error {
	return dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("last_login_at", common.GetTimestamp()).Error
}

// RootUserExists 报告是否存在未软删除的超级管理员。查询出错时返回错误。
func RootUserExists() (bool, error) {
	var user User
	err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "role"}, Value: common.RoleRootUser}).First(&user).Error
	if errors.Is(err, dbstore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// CleanupEmptyAccessTokens 清理历史上写入的空字符串 access_token（应为 NULL）。
// 由 dbmigrate 在主库迁移完成后调用；空字符串会让"未设置"与"已设置为空"混淆。
func CleanupEmptyAccessTokens() error {
	if err := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "access_token"}, Value: ""}).Update("access_token", nil).Error; err != nil {
		return fmt.Errorf("clean up empty access tokens: %w", err)
	}
	return nil
}

// init 把用户配额/已用额度/请求数的合并落库函数注册到 dbstore 的批量更新器。
// 这三类批量条目只会由本包写入。
func init() {
	dbstore.RegisterBatchFlushers(dbstore.BatchFlushers{
		User: updateUserQuotaUsedQuotaAndRequestCount,
	})
}
