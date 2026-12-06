package tokenstore

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/samber/lo"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strings"
	"sync"
)

// GenerateFullTokenKey 生成完整令牌密钥：站点配置的密钥前缀（默认 sk-）+ 48 位随机串。
// 完整密钥是 tokens.key 的唯一存储形态，鉴权、展示与复制均直接使用。
func GenerateFullTokenKey() (string, error) {
	randomPart, err := common.GenerateKey()
	if err != nil {
		return "", err
	}
	return operation.GetGeneralSetting().TokenKeyPrefix + randomPart, nil
}

// maxUserTokens 每用户最大令牌数量（硬编码）
const maxUserTokens = 1000

// tokenLoadGroup 合并并发的冷缓存 token 查询，避免启动瞬间把相同 key 打到数据库上。
var tokenLoadGroup singleflight.Group

// tokenResetLocks 令牌密钥重置互斥锁，按 token ID 串行化并发重置请求，
// 防止同一令牌同时出现多个有效 key。
var tokenResetLocks sync.Map

func getTokenResetLock(id int) *sync.Mutex {
	v, _ := tokenResetLocks.LoadOrStore(id, &sync.Mutex{})
	return v.(*sync.Mutex)
}

type Token struct {
	Id     int `json:"id"`
	UserId int `json:"user_id" gorm:"index"`
	// Key 完整令牌密钥（密钥前缀 + 48 位随机串，随机部分字符集不含 '-'），
	// 是鉴权、展示与存储的唯一形态，前端不再拼接前缀。
	Key                string `json:"key" gorm:"type:varchar(64);uniqueIndex"`
	Status             int    `json:"status" gorm:"default:1"`
	Name               string `json:"name" gorm:"index" `
	CreatedTime        int64  `json:"created_time" gorm:"bigint"`
	AccessedTime       int64  `json:"accessed_time" gorm:"bigint"`
	ExpiredTime        int64  `json:"expired_time" gorm:"bigint;default:-1"` // -1 means never expired
	RemainQuota        int    `json:"remain_quota" gorm:"default:0"`
	UnlimitedQuota     bool   `json:"unlimited_quota"`
	ModelLimitsEnabled bool   `json:"model_limits_enabled"`
	// MySQL 禁止 TEXT 列携带字面量 DEFAULT（Error 1101），且写入路径始终显式
	// 携带该列值，数据库层默认值无意义，因此 tag 不声明 default。
	ModelLimits     string  `json:"model_limits" gorm:"type:text"`
	ModelMapping    *string `json:"model_mapping" gorm:"type:text"` // 令牌级模型重定向规则 (JSON 字符串)
	AllowIps        *string `json:"allow_ips" gorm:"default:''"`
	UsedQuota       int     `json:"used_quota" gorm:"default:0"` // used quota
	Group           string  `json:"group" gorm:"default:''"`
	CrossGroupRetry bool    `json:"cross_group_retry"` // 跨分组重试，仅auto分组有效

	// 限额类型：0=无限额度, 1=永久限额, 2=时段限额, 3=时段+周期限额
	QuotaType int `json:"quota_type" gorm:"default:0"`

	// 时段限额相关字段（quota_type=2,3 时生效）
	WindowHours     int `json:"window_hours" gorm:"default:0"`      // 窗口时长（小时）
	WindowQuota     int `json:"window_quota" gorm:"default:0"`      // 每个窗口的额度
	WindowStartHour int `json:"window_start_hour" gorm:"default:0"` // 窗口起始小时（0-23）

	// 周期限额相关字段（quota_type=3 时生效）
	CycleDays  int `json:"cycle_days" gorm:"default:0"`  // 周期天数
	CycleQuota int `json:"cycle_quota" gorm:"default:0"` // 周期总额度

	// 运行时状态字段（自动计算，不由用户设置）
	WindowUsedQuota int   `json:"window_used_quota" gorm:"default:0"` // 当前窗口已用额度
	WindowStartTime int64 `json:"window_start_time" gorm:"default:0"` // 当前窗口开始时间（unix timestamp）
	CycleUsedQuota  int   `json:"cycle_used_quota" gorm:"default:0"`  // 当前周期已用额度
	CycleStartTime  int64 `json:"cycle_start_time" gorm:"default:0"`  // 当前周期开始时间（unix timestamp）

	// 缓存完整性元数据：签名与时效界仅存在于 Redis 哈希，不落库。
	CacheExpiresAt int64  `json:"-" gorm:"-"`
	CacheMAC       string `json:"-" gorm:"-"`

	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (token *Token) Clean() {
	token.Key = ""
}

// MaskTokenKey 将令牌密钥脱敏为等长星号，供列表/详情等接口返回，避免泄露真实密钥。
func MaskTokenKey(key string) string {
	if key == "" {
		return ""
	}
	return strings.Repeat("*", len(key))
}

// GetFullKey 返回数据库中存储的完整密钥（含密钥前缀）。
func (token *Token) GetFullKey() string {
	return token.Key
}

// GetMaskedKey 返回脱敏后的密钥字段值。
func (token *Token) GetMaskedKey() string {
	return MaskTokenKey(token.Key)
}

func (token *Token) GetIpLimits() []string {
	// delete empty spaces
	//split with \n
	ipLimits := make([]string, 0)
	if token.AllowIps == nil {
		return ipLimits
	}
	cleanIps := strings.ReplaceAll(*token.AllowIps, " ", "")
	if cleanIps == "" {
		return ipLimits
	}
	ips := strings.Split(cleanIps, "\n")
	for _, ip := range ips {
		ip = strings.TrimSpace(ip)
		ip = strings.ReplaceAll(ip, ",", "")
		if ip != "" {
			ipLimits = append(ipLimits, ip)
		}
	}
	return ipLimits
}

func GetAllUserTokens(userId int, startIdx int, num int) ([]*Token, error) {
	var tokens []*Token
	err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(num).Offset(startIdx).Find(&tokens).Error
	return tokens, err
}

// SanitizeLikePattern 校验并清洗用户输入的 LIKE 搜索模式。
// 规则：
//  1. 转义 ! 和 _（使用 ! 作为 ESCAPE 字符，兼容 MySQL/PostgreSQL/SQLite）
//  2. 连续的 % 合并为单个 %
//  3. 最多允许 2 个 %
//  4. 含 % 时（模糊搜索），去掉 % 后关键词长度必须 >= 2
//  5. 不含 % 时按精确匹配
func SanitizeLikePattern(input string) (string, error) {
	// 1. 先转义 ESCAPE 字符 ! 自身，再转义 _
	//    使用 ! 而非 \ 作为 ESCAPE 字符，避免 MySQL 中反斜杠的字符串转义问题
	input = strings.ReplaceAll(input, "!", "!!")
	input = strings.ReplaceAll(input, `_`, `!_`)

	// 2. 连续的 % 直接拒绝
	if strings.Contains(input, "%%") {
		return "", errors.New("搜索模式中不允许包含连续的 % 通配符")
	}

	// 3. 统计 % 数量，不得超过 2
	count := strings.Count(input, "%")
	if count > 2 {
		return "", errors.New("搜索模式中最多允许包含 2 个 % 通配符")
	}

	// 4. 含 % 时，去掉 % 后关键词长度必须 >= 2
	if count > 0 {
		stripped := strings.ReplaceAll(input, "%", "")
		if len(stripped) < 2 {
			return "", errors.New("使用模糊搜索时，关键词长度至少为 2 个字符")
		}
		return input, nil
	}

	// 5. 无 % 时，精确全匹配
	return input, nil
}

const searchHardLimit = 100

func SearchUserTokens(userId int, keyword string, token string, group string, status int, all bool, offset int, limit int) (tokens []*Token, total int64, err error) {
	// model 层强制截断
	if limit <= 0 || limit > searchHardLimit {
		limit = searchHardLimit
	}
	if offset < 0 {
		offset = 0
	}

	// 超量用户（令牌数超过上限）只允许精确搜索，禁止模糊搜索
	hasFuzzy := strings.Contains(keyword, "%") || strings.Contains(token, "%")
	if hasFuzzy {
		count, err := CountUserTokens(userId)
		if err != nil {
			common.SysError("failed to count user tokens: " + err.Error())
			return nil, 0, fmt.Errorf("获取令牌数量失败: %w", err)
		}
		if int(count) > maxUserTokens {
			return nil, 0, errors.New("令牌数量超过上限，仅允许精确搜索，请勿使用 % 通配符")
		}
	}

	baseQuery := dbstore.DB.Model(&Token{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId})

	// group 非空才加等值过滤，空字符串保留原有不过滤行为
	if group != "" {
		baseQuery = baseQuery.Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: group})
	}

	// status > 0 时按等值过滤（1=启用 2=禁用 3=过期 4=额度耗尽）；
	// 0 或负值表示不过滤，保留原行为。等值条件三库（SQLite/MySQL/PostgreSQL）均兼容。
	if status > 0 {
		baseQuery = baseQuery.Where(clause.Eq{Column: clause.Column{Name: "status"}, Value: status})
	}

	// 非空才加 LIKE 条件，空则跳过（不过滤该字段）。all=true 时用于新 UI 的单框搜索，名称或密钥匹配其一即可。
	if all && keyword != "" && token != "" {
		keywordPattern, err := SanitizeLikePattern(keyword)
		if err != nil {
			return nil, 0, err
		}
		tokenPattern, err := SanitizeLikePattern(token)
		if err != nil {
			return nil, 0, err
		}
		baseQuery = baseQuery.Where(dbstore.Expr("(? LIKE ? ESCAPE '!' OR ? LIKE ? ESCAPE '!')",
			clause.Column{Name: "name"}, keywordPattern, clause.Column{Name: "key"}, tokenPattern))
	} else {
		if keyword != "" {
			keywordPattern, err := SanitizeLikePattern(keyword)
			if err != nil {
				return nil, 0, err
			}
			baseQuery = baseQuery.Where("? LIKE ? ESCAPE '!'", clause.Column{Name: "name"}, keywordPattern)
		}
		if token != "" {
			tokenPattern, err := SanitizeLikePattern(token)
			if err != nil {
				return nil, 0, err
			}
			baseQuery = baseQuery.Where(dbstore.Expr("? LIKE ? ESCAPE '!'", clause.Column{Name: "key"}, tokenPattern))
		}
	}

	// 先查匹配总数（用于分页，受 maxTokens 上限保护，避免全表 COUNT）
	err = baseQuery.Limit(maxUserTokens).Count(&total).Error
	if err != nil {
		common.SysError("failed to count search tokens: " + err.Error())
		return nil, 0, fmt.Errorf("搜索令牌失败: %w", err)
	}

	// 再分页查数据
	err = baseQuery.Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Offset(offset).Limit(limit).Find(&tokens).Error
	if err != nil {
		common.SysError("failed to search tokens: " + err.Error())
		return nil, 0, fmt.Errorf("搜索令牌失败: %w", err)
	}
	return tokens, total, nil
}

func ValidateUserToken(key string) (token *Token, err error) {
	if key == "" {
		return nil, dbstore.ErrTokenNotProvided
	}
	token, err = GetTokenByKey(key, false)
	if err == nil {
		if token.Status == common.TokenStatusExhausted {
			return token, dbstore.ErrTokenInvalid
		} else if token.Status == common.TokenStatusExpired {
			return token, dbstore.ErrTokenInvalid
		}
		if token.Status != common.TokenStatusEnabled {
			return token, dbstore.ErrTokenInvalid
		}
		if token.ExpiredTime != -1 && token.ExpiredTime < common.GetTimestamp() {
			if !redis.RedisEnabled {
				token.Status = common.TokenStatusExpired
				err := token.SelectUpdate()
				if err != nil {
					common.SysError("failed to update token status: " + err.Error())
				}
			}
			return token, dbstore.ErrTokenInvalid
		}

		// 兼容旧数据：如果没有 QuotaType，从 UnlimitedQuota 派生
		quotaType := token.QuotaType
		if quotaType == 0 && !token.UnlimitedQuota {
			quotaType = 1
		}

		// 时段/周期额度需要精确的实时状态，强制从 DB 重载以避免 Redis 缓存延迟
		if quotaType == 2 || quotaType == 3 {
			if fresh, freshErr := GetTokenByKey(key, true); freshErr == nil && fresh != nil {
				token = fresh
				// 重载后必须重新计算 quotaType，否则配额模式切换时仍会按旧分支执行
				quotaType = token.QuotaType
				if quotaType == 0 && !token.UnlimitedQuota {
					quotaType = 1
				}
			}
		}

		switch quotaType {
		case 0: // 无限额度:
			// 不做额度检查
		case 1: // 永久限额:
			if token.RemainQuota <= 0 {
				if !redis.RedisEnabled {
					token.Status = common.TokenStatusExhausted
					err := token.SelectUpdate()
					if err != nil {
						common.SysError("failed to update token status: " + err.Error())
					}
				}
				return token, dbstore.ErrTokenInvalid
			}
		case 2: // 时段限额:
			if token.ShouldResetWindow() {
				windowStart, _ := token.GetCurrentWindow()
				if err := ResetWindowQuota(token.Id, token.WindowStartTime, windowStart); err != nil {
					// CAS 竞争失败或 DB 错误，尝试重新加载最新 token
					if fresh, loadErr := GetTokenByKey(key, true); loadErr == nil && fresh != nil {
						token = fresh
					} else {
						common.SysError(fmt.Sprintf("failed to reset window quota: %v; reload token: %v", err, loadErr))
						return token, fmt.Errorf("%w: reset window quota: %v", dbstore.ErrDatabase, err)
					}
				} else {
					token.WindowUsedQuota = 0
					token.WindowStartTime = windowStart
					_ = cacheDeleteToken(token.Key)
				}
			}
			if token.WindowUsedQuota >= token.WindowQuota {
				return token, dbstore.ErrTokenInvalid
			}
		case 3: // 时段+周期限额:
			if token.ShouldResetWindow() {
				windowStart, _ := token.GetCurrentWindow()
				if err := ResetWindowQuota(token.Id, token.WindowStartTime, windowStart); err != nil {
					if fresh, loadErr := GetTokenByKey(key, true); loadErr == nil && fresh != nil {
						token = fresh
					} else {
						common.SysError(fmt.Sprintf("failed to reset window quota: %v; reload token: %v", err, loadErr))
						return token, fmt.Errorf("%w: reset window quota: %v", dbstore.ErrDatabase, err)
					}
				} else {
					token.WindowUsedQuota = 0
					token.WindowStartTime = windowStart
					_ = cacheDeleteToken(token.Key)
				}
			}
			if token.ShouldResetCycle() {
				cycleStart, _ := token.GetCurrentCycle()
				if err := ResetCycleQuota(token.Id, token.CycleStartTime, cycleStart); err != nil {
					if fresh, loadErr := GetTokenByKey(key, true); loadErr == nil && fresh != nil {
						token = fresh
					} else {
						common.SysError(fmt.Sprintf("failed to reset cycle quota: %v; reload token: %v", err, loadErr))
						return token, fmt.Errorf("%w: reset cycle quota: %v", dbstore.ErrDatabase, err)
					}
				} else {
					token.CycleUsedQuota = 0
					token.CycleStartTime = cycleStart
					_ = cacheDeleteToken(token.Key)
				}
			}
			if token.WindowUsedQuota >= token.WindowQuota {
				return token, dbstore.ErrTokenInvalid
			}
			if token.CycleUsedQuota >= token.CycleQuota {
				return token, dbstore.ErrTokenInvalid
			}
		}
		return token, nil
	}
	if errors.Is(err, dbstore.ErrNotFound) {
		// 令牌不存在是调用方拿了无效的令牌发起请求，不属于系统故障，只记普通日志。
		common.SysLog("ValidateUserToken: failed to get token: " + err.Error())
		return nil, dbstore.ErrTokenInvalid
	}
	common.SysError("ValidateUserToken: failed to get token: " + err.Error())
	return nil, fmt.Errorf("%w: %v", dbstore.ErrDatabase, err)
}

func GetTokenByIds(id int, userId int) (*Token, error) {
	if id == 0 || userId == 0 {
		return nil, errors.New("id 或 userId 为空！")
	}
	token := Token{Id: id, UserId: userId}
	err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).First(&token).Error
	return &token, err
}

func GetTokenById(id int) (*Token, error) {
	if id == 0 {
		return nil, errors.New("id 为空！")
	}
	token := Token{Id: id}
	err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&token).Error
	if dbstore.ShouldUpdateRedis(true, err) {
		// 读库成功后以数据库快照冷初始化或修复缓存是尽力而为的缓存维护：返回给调用方的令牌
		// 取自数据库，维护失败只意味着下一次读取继续回源，只记普通日志。
		t := token
		runtime.RelayGo(func() {
			if err := initOrRepairTokenCache(t); err != nil {
				common.SysLog("failed to init token cache: " + err.Error())
			}
		})
	}
	return &token, err
}

func GetTokenByKey(key string, fromDB bool) (token *Token, err error) {
	defer func() {
		// 冷缓存初始化与损坏修复：哈希缺失时以 DB 快照建哈希；已存在但签
		// 名校验不过（篡改/旧格式/字段损坏）时保留仍为整数的配额计数并整
		// 组重写元数据，原子增量维护的配额不被快照回滚。这一步是尽力而为的缓存
		// 维护：返回给调用方的令牌取自数据库，维护失败只意味着下一次读取继续回源，
		// 只记普通日志。
		if dbstore.ShouldUpdateRedis(fromDB, err) && token != nil {
			t := *token
			runtime.RelayGo(func() {
				if err := initOrRepairTokenCache(t); err != nil {
					common.SysLog("failed to init token cache: " + err.Error())
				}
			})
		}
	}()
	if !fromDB && redis.RedisEnabled {
		// Try Redis first
		token, err := cacheGetTokenByKey(key)
		if err == nil {
			return token, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	loaded, loadErr, _ := tokenLoadGroup.Do(key, func() (interface{}, error) {
		var dbToken *Token
		err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).First(&dbToken).Error
		return dbToken, err
	})
	if loadErr != nil {
		return nil, loadErr
	}
	loadedToken, ok := loaded.(*Token)
	if !ok {
		return nil, fmt.Errorf("unexpected token cache load type %T", loaded)
	}
	return loadedToken, nil
}

func (token *Token) Insert() error {
	err := dbstore.DB.Create(token).Error
	return err
}

// Update 按本对象更新令牌的可编辑列，零值一并写入。主键、归属、密钥、登记与访问时间、已用额度与软删除标记
// 不在写入范围内，沿用库里的值。
func (token *Token) Update() (err error) {
	defer func() {
		if dbstore.ShouldUpdateRedis(true, err) {
			// 失效而非覆写：DB 更新成功后删除缓存，下次读取从 DB 冷初始化，
			// 消除"写库后用调用方快照覆写缓存"与原子增量的交错窗口；配额
			// 模式切换同样在下一次读取立即生效。
			if cacheErr := cacheDeleteToken(token.Key); cacheErr != nil {
				common.SysError("failed to invalidate token cache: " + cacheErr.Error())
			}
		}
	}()
	err = dbstore.DB.Model(token).
		Select("*").
		Omit("id", "user_id", "key", "created_time", "accessed_time", "used_quota", "deleted_at").
		Updates(token).Error
	return err
}

func (token *Token) SelectUpdate() (err error) {
	defer func() {
		if dbstore.ShouldUpdateRedis(true, err) {
			runtime.RelayGo(func() {
				err := cacheSetToken(*token)
				if err != nil {
					common.SysError("failed to update token cache: " + err.Error())
				}
			})
		}
	}()
	// This can update zero values
	return dbstore.DB.Model(token).Select("accessed_time", "status").Updates(token).Error
}

func (token *Token) Delete() (err error) {
	defer func() {
		if dbstore.ShouldUpdateRedis(true, err) {
			runtime.RelayGo(func() {
				err := cacheDeleteToken(token.Key)
				if err != nil {
					common.SysError("failed to delete token cache: " + err.Error())
				}
			})
		}
	}()
	err = dbstore.DB.Delete(token).Error
	return err
}

// DeleteTokensByUserIdTx 在事务内硬删除用户全部 API 令牌，供用户硬删除
// 流程编排调用。
func DeleteTokensByUserIdTx(tx *dbstore.Handle, userId int) error {
	return tx.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Delete(&Token{}).Error
}

func (token *Token) IsModelLimitsEnabled() bool {
	return token.ModelLimitsEnabled
}

func (token *Token) GetModelLimits() []string {
	if token.ModelLimits == "" {
		return []string{}
	}
	return strings.Split(token.ModelLimits, ",")
}

func (token *Token) GetModelLimitsMap() map[string]bool {
	limits := token.GetModelLimits()
	limitsMap := make(map[string]bool)
	for _, limit := range limits {
		limitsMap[limit] = true
	}
	return limitsMap
}

// GetModelMapping 返回令牌级模型重定向的 JSON 字符串，未配置时返回空字符串。
func (token *Token) GetModelMapping() string {
	if token.ModelMapping == nil {
		return ""
	}
	return *token.ModelMapping
}

// GetModelMappingMap 将令牌级模型重定向规则解析为 map，未配置或格式非法时返回 nil。
func (token *Token) GetModelMappingMap() map[string]string {
	mappingStr := token.GetModelMapping()
	if mappingStr == "" || mappingStr == "{}" {
		return nil
	}
	modelMap := make(map[string]string)
	if err := jsonx.Unmarshal([]byte(mappingStr), &modelMap); err != nil {
		return nil
	}
	if len(modelMap) == 0 {
		return nil
	}
	return modelMap
}

func DisableModelLimits(tokenId int) error {
	token, err := GetTokenById(tokenId)
	if err != nil {
		return err
	}
	token.ModelLimitsEnabled = false
	token.ModelLimits = ""
	return token.Update()
}

func DeleteTokenById(id int, userId int) (err error) {
	// Why we need userId here? In case user want to delete other's token.
	if id == 0 || userId == 0 {
		return errors.New("id 或 userId 为空！")
	}
	token := Token{Id: id, UserId: userId}
	err = dbstore.DB.Where(token).First(&token).Error
	if err != nil {
		return err
	}
	return token.Delete()
}

// ErrTokenQuotaNotEnough 令牌剩余额度不足以完成本次扣减（含令牌不存在场景）。
// 扣减走条件 UPDATE，数据库层面杜绝令牌额度被扣成负数。
var ErrTokenQuotaNotEnough = errors.New("token quota is not enough")

// IncreaseTokenQuota 返还令牌额度，同步落库；Redis 开启时在落库成功后
// 异步调整配额缓存。
func IncreaseTokenQuota(id int, key string, quota int) (err error) {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	if err := increaseTokenQuota(id, quota); err != nil {
		return err
	}
	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			if cacheErr := cacheIncrTokenQuota(key, int64(quota)); cacheErr != nil {
				common.SysError("failed to increase token quota: " + cacheErr.Error())
			}
			if cacheErr := cacheIncrTokenUsedQuota(key, -int64(quota)); cacheErr != nil {
				common.SysError("failed to decrease token used quota: " + cacheErr.Error())
			}
		})
	}
	return nil
}

func increaseTokenQuota(id int, quota int) (err error) {
	return dbstore.DB.Model(&Token{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(
		map[string]interface{}{
			"remain_quota":  dbstore.Expr("? + ?", clause.Column{Name: "remain_quota"}, quota),
			"used_quota":    dbstore.Expr("? - ?", clause.Column{Name: "used_quota"}, quota),
			"accessed_time": common.GetTimestamp(),
		},
	).Error
}

// DecreaseTokenQuota 扣减令牌剩余额度。条件 UPDATE 同步扣减：额度不足时
// 不落库并返回 ErrTokenQuotaNotEnough，防止并发窗口内透支；扣减成功后才
// 异步调整配额缓存。
func DecreaseTokenQuota(id int, key string, quota int) (err error) {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	if err := decreaseTokenQuota(id, quota); err != nil {
		return err
	}
	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			if cacheErr := cacheDecrTokenQuota(key, int64(quota)); cacheErr != nil {
				common.SysError("failed to decrease token quota: " + cacheErr.Error())
			}
			if cacheErr := cacheIncrTokenUsedQuota(key, int64(quota)); cacheErr != nil {
				common.SysError("failed to increase token used quota: " + cacheErr.Error())
			}
		})
	}
	return nil
}

func decreaseTokenQuota(id int, quota int) (err error) {
	result := dbstore.DB.Model(&Token{}).
		Where("? = ? AND ? >= ?", clause.Column{Name: "id"}, id, clause.Column{Name: "remain_quota"}, quota).
		Updates(
			map[string]interface{}{
				"remain_quota":  dbstore.Expr("? - ?", clause.Column{Name: "remain_quota"}, quota),
				"used_quota":    dbstore.Expr("? + ?", clause.Column{Name: "used_quota"}, quota),
				"accessed_time": common.GetTimestamp(),
			},
		)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrTokenQuotaNotEnough
	}
	return nil
}

func UpdateTokenUsedQuota(id int, key string, delta int) error {
	if delta == 0 {
		return nil
	}
	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			if cacheErr := cacheIncrTokenUsedQuota(key, int64(delta)); cacheErr != nil {
				common.SysError("failed to update token used quota: " + cacheErr.Error())
			}
		})
	}
	if common.BatchUpdateEnabled {
		dbstore.AddNewRecord(dbstore.BatchUpdateTypeTokenUsedQuota, id, delta)
		return nil
	}
	return updateTokenUsedQuota(id, delta)
}

func updateTokenUsedQuota(id int, delta int) error {
	return dbstore.DB.Model(&Token{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(
		map[string]interface{}{
			"used_quota":    dbstore.Expr("? + ?", clause.Column{Name: "used_quota"}, delta),
			"accessed_time": common.GetTimestamp(),
		},
	).Error
}

// IncreaseWindowQuota 增加窗口已用额度（退还额度时使用）
func IncreaseWindowQuota(id int, key string, quota int) (err error) {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	err = increaseWindowQuota(id, -quota)
	if err != nil {
		return err
	}
	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			err := cacheIncrWindowUsedQuota(key, -int64(quota))
			if err != nil {
				common.SysError("failed to increase window quota: " + err.Error())
			}
		})
	}
	return nil
}

// DecreaseWindowQuota 减少窗口已用额度（扣费时使用）
func DecreaseWindowQuota(id int, key string, quota int) (err error) {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	err = decreaseWindowQuota(id, quota)
	if err != nil {
		return err
	}
	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			if cacheErr := cacheIncrWindowUsedQuota(key, int64(quota)); cacheErr != nil {
				common.SysError("failed to increase window used quota: " + cacheErr.Error())
			}
		})
	}
	return nil
}

func decreaseWindowQuota(id int, quota int) (err error) {
	result := dbstore.DB.Model(&Token{}).Where("? = ? AND ? + ? <= ?", clause.Column{Name: "id"}, id, clause.Column{Name: "window_used_quota"}, quota, clause.Column{Name: "window_quota"}).Updates(
		map[string]interface{}{
			"window_used_quota": dbstore.Expr("? + ?", clause.Column{Name: "window_used_quota"}, quota),
			"accessed_time":     common.GetTimestamp(),
		},
	)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("token window quota is not enough")
	}
	return nil
}

func increaseWindowQuota(id int, quota int) (err error) {
	updates := map[string]interface{}{
		"window_used_quota": dbstore.Expr("? + ?", clause.Column{Name: "window_used_quota"}, quota),
		"accessed_time":     common.GetTimestamp(),
	}
	err = dbstore.DB.Model(&Token{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(updates).Error
	return err
}

// IncreaseCycleQuota 增加周期已用额度（退还额度时使用，传入负值）
func IncreaseCycleQuota(id int, key string, quota int) (err error) {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	err = increaseCycleQuota(id, -quota)
	if err != nil {
		return err
	}
	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			err := cacheIncrCycleUsedQuota(key, -int64(quota))
			if err != nil {
				common.SysError("failed to increase cycle quota: " + err.Error())
			}
		})
	}
	return nil
}

// DecreaseCycleQuota 减少周期已用额度（扣费时使用）
func DecreaseCycleQuota(id int, key string, quota int) (err error) {
	if quota < 0 {
		return errors.New("quota 不能为负数！")
	}
	err = decreaseCycleQuota(id, quota)
	if err != nil {
		return err
	}
	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			if cacheErr := cacheIncrCycleUsedQuota(key, int64(quota)); cacheErr != nil {
				common.SysError("failed to increase cycle used quota: " + cacheErr.Error())
			}
		})
	}
	return nil
}

func decreaseCycleQuota(id int, quota int) (err error) {
	result := dbstore.DB.Model(&Token{}).Where("? = ? AND ? + ? <= ?", clause.Column{Name: "id"}, id, clause.Column{Name: "cycle_used_quota"}, quota, clause.Column{Name: "cycle_quota"}).Updates(
		map[string]interface{}{
			"cycle_used_quota": dbstore.Expr("? + ?", clause.Column{Name: "cycle_used_quota"}, quota),
			"accessed_time":    common.GetTimestamp(),
		},
	)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("token cycle quota is not enough")
	}
	return nil
}

func increaseCycleQuota(id int, quota int) (err error) {
	err = dbstore.DB.Model(&Token{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(
		map[string]interface{}{
			"cycle_used_quota": dbstore.Expr("? + ?", clause.Column{Name: "cycle_used_quota"}, quota),
			"accessed_time":    common.GetTimestamp(),
		},
	).Error
	return err
}

// ResetWindowQuota 重置窗口额度到新窗口，仅在旧的 window_start_time 匹配时才执行，防止并发边界覆盖其他请求已扣减的额度。
func ResetWindowQuota(id int, oldStart int64, newStart int64) (err error) {
	result := dbstore.DB.Model(&Token{}).Where("id = ? AND window_start_time = ?", id, oldStart).Updates(
		map[string]interface{}{
			"window_used_quota": 0,
			"window_start_time": newStart,
		},
	)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("window already reset by another request")
	}
	return nil
}

// ResetCycleQuota 重置周期额度到新周期，仅在旧的 cycle_start_time 匹配时才执行，防止并发边界覆盖其他请求已扣减的额度。
func ResetCycleQuota(id int, oldStart int64, newStart int64) (err error) {
	result := dbstore.DB.Model(&Token{}).Where("id = ? AND cycle_start_time = ?", id, oldStart).Updates(
		map[string]interface{}{
			"cycle_used_quota": 0,
			"cycle_start_time": newStart,
		},
	)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("cycle already reset by another request")
	}
	return nil
}

// CountUserTokens returns total number of tokens for the given user, used for pagination
func CountUserTokens(userId int) (int64, error) {
	var total int64
	err := dbstore.DB.Model(&Token{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Count(&total).Error
	return total, err
}

// ResetTokenKey 重置令牌密钥，仅更新 key 字段，其他字段不变
// 需要 userId 参数以验证令牌归属，防止越权操作
func ResetTokenKey(id int, userId int) (newKey string, err error) {
	if id == 0 || userId == 0 {
		return "", errors.New("id 或 userId 为空！")
	}

	// 按 token ID 加锁，串行化同一令牌的并发重置请求
	mu := getTokenResetLock(id)
	mu.Lock()
	defer mu.Unlock()

	// 先通过 id+userId 查询，验证令牌归属
	token := Token{Id: id, UserId: userId}
	err = dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).First(&token).Error
	if err != nil {
		return "", err
	}
	// 生成新 key
	newKey, err = GenerateFullTokenKey()
	if err != nil {
		return "", err
	}
	oldKey := token.Key
	// 更新数据库中的 key
	err = dbstore.DB.Model(&token).Update("key", newKey).Error
	if err != nil {
		return "", err
	}
	token.Key = newKey

	// 在锁内同步完成旧缓存删除 + 新缓存写入，确保任意时刻只有一个有效 key
	if redis.RedisEnabled {
		if delErr := cacheDeleteToken(oldKey); delErr != nil {
			common.SysError("failed to delete old token cache after reset key: " + delErr.Error())
		}
		if setErr := cacheSetToken(token); setErr != nil {
			common.SysError("failed to update token cache after reset key: " + setErr.Error())
		}
	}
	return newKey, nil
}

// BatchDeleteTokens 删除指定用户的一组令牌，返回删除的数量。读出待删除的令牌与删除在同一个事务里完成，任一步
// 失败整体回滚；主键列表按 dbstore.MaxInListItems 分段，每一段各读一次、删除一次。
func BatchDeleteTokens(ids []int, userId int) (int, error) {
	if len(ids) == 0 {
		return 0, errors.New("ids 不能为空！")
	}

	var tokens []Token
	err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
			var found []Token
			if err := tx.Where("? = ? AND ? IN (?)", clause.Column{Name: "user_id"}, userId, clause.Column{Name: "id"}, chunk).Find(&found).Error; err != nil {
				return err
			}
			if err := tx.Where("? = ? AND ? IN (?)", clause.Column{Name: "user_id"}, userId, clause.Column{Name: "id"}, chunk).Delete(&Token{}).Error; err != nil {
				return err
			}
			tokens = append(tokens, found...)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	if redis.RedisEnabled {
		runtime.RelayGo(func() {
			for _, t := range tokens {
				_ = cacheDeleteToken(t.Key)
			}
		})
	}

	return len(tokens), nil
}

func InvalidateUserTokensCache(userId int) error {
	if userId == 0 || !redis.RedisEnabled {
		return nil
	}

	var tokens []Token
	if err := dbstore.DB.Clauses(clause.Select{Columns: []clause.Column{{Name: "key"}}}).
		Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Find(&tokens).Error; err != nil {
		return err
	}
	for _, token := range tokens {
		if token.Key == "" {
			continue
		}
		if err := cacheDeleteToken(token.Key); err != nil {
			return err
		}
	}
	return nil
}

// init 把 token 域的批量落库函数注册到 dbstore 的批量更新器。
// 批量更新仅承载统计型字段（已用额度）；令牌剩余额度等准入型扣减始终走
// 同步条件 UPDATE，不进入批量队列，因此这里只注册 TokenUsedQuota。
func init() {
	dbstore.RegisterBatchFlushers(dbstore.BatchFlushers{
		TokenUsedQuota: updateTokenUsedQuota,
	})
}
