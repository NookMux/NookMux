package usedatastore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
	"sync"
	"time"
)

// 写入层聚合粒度配置。由 option.go 的 handleConfigUpdate 在 dashboard_config 更新时同步，
// 避免 model 包反向依赖 setting/dashboard_setting（dashboard_setting 依赖 model 完成迁移）。
// 默认全部启用，保持向后兼容。
var (
	quotaDataTrackTokens  = true
	quotaDataTrackByModel = true
	quotaDataTrackByUser  = true
)

// 数据管道运行期配置。同样由 option.go 的 handleConfigUpdate 从 dashboard_config 同步：
// store 层不得反向 import internal/config/dashboard（其迁移逻辑依赖 optionstore，会成环）。
var (
	quotaRuntimeMu            sync.RWMutex
	quotaWriteEnabled         = true // quota_data / user_analytics / rankings 任一启用即需要写入
	quotaFlushIntervalSeconds = 3600 // 对应 dashboard_config.quota_data_refresh_interval
	userAnalyticsCacheSeconds = 3600 // 对应 dashboard_config.user_analytics_refresh_interval
)

// SyncQuotaDataRuntimeConfig 由 option 同步路径调用，同步数据管道开关与刷新间隔。
func SyncQuotaDataRuntimeConfig(writeEnabled bool, flushIntervalSeconds, analyticsCacheSeconds int) {
	quotaRuntimeMu.Lock()
	quotaWriteEnabled = writeEnabled
	quotaFlushIntervalSeconds = flushIntervalSeconds
	userAnalyticsCacheSeconds = analyticsCacheSeconds
	quotaRuntimeMu.Unlock()
}

// QuotaDataWriteEnabled 返回 quota_data 写入管道是否启用，供日志写入路径判断。
func QuotaDataWriteEnabled() bool {
	quotaRuntimeMu.RLock()
	defer quotaRuntimeMu.RUnlock()
	return quotaWriteEnabled
}

func quotaDataFlushInterval() time.Duration {
	quotaRuntimeMu.RLock()
	sec := quotaFlushIntervalSeconds
	quotaRuntimeMu.RUnlock()
	return time.Duration(max(sec, 60)) * time.Second
}

// QuotaData 柱状图数据
type QuotaData struct {
	Id        int    `json:"id"`
	UserID    int    `json:"user_id" gorm:"index;index:idx_qdt_dim_time,priority:1"`
	Username  string `json:"username" gorm:"index:idx_qdt_model_user_name,priority:2;size:64;default:''"`
	ModelName string `json:"model_name" gorm:"index:idx_qdt_model_user_name,priority:1;size:64;default:'';index:idx_qdt_dim_time,priority:2"`
	// Platform 为客户端平台识别结果，空串表示未识别或识别功能上线前的历史数据。
	// idx_qdt_dim_time 覆盖落盘路径按 (user_id, model_name, platform, created_at)
	// 的等值 upsert 点查（SaveQuotaDataCache / increaseQuotaData）；username 与
	// user_id 在本管道内一一对应，由 WHERE 残余过滤，不进索引。
	Platform  string `json:"platform" gorm:"column:platform;size:32;default:'';index:idx_qdt_dim_time,priority:3"`
	CreatedAt int64  `json:"created_at" gorm:"bigint;index:idx_qdt_created_at,priority:2;index:idx_qdt_dim_time,priority:4"`
	TokenUsed int    `json:"token_used" gorm:"default:0"`
	Count     int    `json:"count" gorm:"default:0"`
	FailCount int    `json:"fail_count" gorm:"default:0"`
	Quota     int    `json:"quota" gorm:"default:0"`

	// flushFailures 是这一行连续落库失败的轮数，只在内存缓存里有意义。字段不导出，
	// 落库与 JSON 序列化都不会带上它。
	flushFailures int
}

func UpdateQuotaData() {
	lastUpdatedAt := time.Time{}
	for {
		interval := quotaDataFlushInterval()
		if QuotaDataWriteEnabled() && time.Since(lastUpdatedAt) >= interval {
			common.SysLog("正在更新数据看板数据...")
			if err := SaveQuotaDataCache(); err != nil {
				common.SysError(err.Error())
			}
			lastUpdatedAt = time.Now()
		}
		// When the data pipeline is disabled there is nothing to do. Sleep in
		// larger increments (10s) instead of waking every second just to
		// re-check a boolean. The previous 1-second tick forced a goroutine
		// wake-up and cache-line bounce on every core, which is pure overhead
		// for the common deployment where data export is off.
		sleepDuration := time.Second
		if !QuotaDataWriteEnabled() {
			sleepDuration = 10 * time.Second
		} else if interval > 5*time.Minute {
			// When the flush interval is long, check at most every minute so
			// that re-enabling the pipeline at runtime is picked up without
			// waiting the full interval.
			sleepDuration = time.Minute
		}
		time.Sleep(sleepDuration)
	}
}

var CacheQuotaData = make(map[string]*QuotaData)
var CacheQuotaDataLock = sync.Mutex{}

// quotaDataCacheKey 是内存缓存里一行聚合数据的键：同一（用户、用户名、模型、平台、
// 小时桶）的数据在缓存里累加到同一个键上。
func quotaDataCacheKey(userId int, username string, modelName string, platform string, createdAt int64) string {
	return fmt.Sprintf("%d-%s-%s-%s-%d", userId, username, modelName, platform, createdAt)
}

func logQuotaDataCache(userId int, username string, modelName string, platform string, quota int, createdAt int64, tokenUsed int) {
	key := quotaDataCacheKey(userId, username, modelName, platform, createdAt)
	quotaData, ok := CacheQuotaData[key]
	if ok {
		quotaData.Count += 1
		quotaData.Quota += quota
		quotaData.TokenUsed += tokenUsed
	} else {
		quotaData = &QuotaData{
			UserID:    userId,
			Username:  username,
			ModelName: modelName,
			Platform:  platform,
			CreatedAt: createdAt,
			Count:     1,
			Quota:     quota,
			TokenUsed: tokenUsed,
		}
	}
	CacheQuotaData[key] = quotaData
}

// applyTrackingConfig 根据写入层聚合粒度配置调整聚合维度和 token 记录。
// 禁用 by_user 时聚合到匿名桶（userId=0/username=""），禁用 by_model 时聚合到全局模型桶（modelName=""），
// 禁用 tokens 时强制 tokenUsed=0。返回调整后的维度值和 token 数。
func applyTrackingConfig(userId int, username string, modelName string, tokenUsed int) (int, string, string, int) {
	if !quotaDataTrackByUser {
		userId = 0
		username = ""
	}
	if !quotaDataTrackByModel {
		modelName = ""
	}
	if !quotaDataTrackTokens {
		tokenUsed = 0
	}
	return userId, username, modelName, tokenUsed
}

// SyncQuotaDataTrackingConfig 由 option 同步路径调用，把 dashboard_config 的写入层配置同步到 model 包级变量。
func SyncQuotaDataTrackingConfig(trackTokens, byModel, byUser bool) {
	quotaDataTrackTokens = trackTokens
	quotaDataTrackByModel = byModel
	quotaDataTrackByUser = byUser
}

// GetQuotaDataTrackingConfig 返回当前写入层聚合粒度配置，供测试在改写后还原。
func GetQuotaDataTrackingConfig() (trackTokens, byModel, byUser bool) {
	return quotaDataTrackTokens, quotaDataTrackByModel, quotaDataTrackByUser
}

// LogQuotaData 记录成功请求数据到内存缓存
func LogQuotaData(userId int, username string, modelName string, platform string, quota int, createdAt int64, tokenUsed int) {
	createdAt = createdAt - (createdAt % 3600)
	userId, username, modelName, tokenUsed = applyTrackingConfig(userId, username, modelName, tokenUsed)

	CacheQuotaDataLock.Lock()
	defer CacheQuotaDataLock.Unlock()
	logQuotaDataCache(userId, username, modelName, platform, quota, createdAt, tokenUsed)
}

// LogQuotaErrorData 记录失败请求数据到内存缓存
func LogQuotaErrorData(userId int, username string, modelName string, platform string, createdAt int64) {
	createdAt = createdAt - (createdAt % 3600)
	userId, username, modelName, _ = applyTrackingConfig(userId, username, modelName, 0)

	CacheQuotaDataLock.Lock()
	defer CacheQuotaDataLock.Unlock()
	key := quotaDataCacheKey(userId, username, modelName, platform, createdAt)
	quotaData, ok := CacheQuotaData[key]
	if ok {
		quotaData.FailCount += 1
	} else {
		quotaData = &QuotaData{
			UserID:    userId,
			Username:  username,
			ModelName: modelName,
			Platform:  platform,
			CreatedAt: createdAt,
			Count:     0,
			Quota:     0,
			TokenUsed: 0,
			FailCount: 1,
		}
	}
	CacheQuotaData[key] = quotaData
}

// quotaDataRowCondition 按聚合维度（用户、用户名、模型、平台、小时桶）定位 quota_data 行。
const quotaDataRowCondition = "user_id = ? and username = ? and model_name = ? and platform = ? and created_at = ?"

// QuotaDataMaxRetries 是一行聚合数据连续落库失败的上限：连续失败这么多轮即丢弃该行。
//
// 依据是按落库间隔折算出来的保留时长。落库间隔取
// dashboard_config.quota_data_refresh_interval，默认 3600 秒、下限 60 秒：一行从第一次
// 失败到被丢弃跨 24 轮落库，默认间隔下约 23 小时，下限间隔下约 23 分钟。数据库的短时
// 故障在这段时间内恢复时，留待重试的行都能落库且计数不丢；持续更久时这些行不再无限期
// 占用内存，丢弃时记一条系统错误日志。
const QuotaDataMaxRetries = 24

// quotaDataFailureKinds 是一轮落库的错误里最多逐条列出的种类数，超出的种类只计数。
const quotaDataFailureKinds = 5

// SaveQuotaDataCache 把内存缓存里的数据看板聚合行逐行落库，全部成功返回 nil。
// quota_data 没有唯一键，做不了原子 upsert，每一行都是先查后写：库里已有同一
// （用户、用户名、模型、平台、小时桶）的行就累加，没有就插入。
//
// 各行互不影响，一行出错不耽误其余行。出错的行连同它本轮的计数放回内存缓存，与随后
// 新写入的数据合在一起，等下一次落库重试；同一个键连续失败 QuotaDataMaxRetries 轮即
// 丢弃，并记一条系统错误日志。全部行处理完之后，只要有出错或丢弃就返回错误，错误里
// 带成功、留待重试、丢弃的条数。
func SaveQuotaDataCache() error {
	// 先在锁内换出待落盘快照，数据库 I/O 在锁外执行，避免长时间持锁
	// 阻塞请求路径的 LogQuotaData / LogQuotaErrorData 写缓存。
	CacheQuotaDataLock.Lock()
	pending := CacheQuotaData
	CacheQuotaData = make(map[string]*QuotaData)
	CacheQuotaDataLock.Unlock()

	// 键有序：错误与日志里作为样例的行是确定的。
	keys := make([]string, 0, len(pending))
	for key := range pending {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var (
		saved    int
		retrying []string
		failures quotaDataWriteFailures
		dropped  quotaDataDrop
	)
	for _, key := range keys {
		row := pending[key]
		err := saveQuotaData(row)
		switch {
		case err == nil:
			saved++
		case row.flushFailures+1 >= QuotaDataMaxRetries:
			dropped.add(row)
		default:
			row.flushFailures++
			retrying = append(retrying, key)
		}
		if err != nil {
			failures.add(err, row)
		}
	}
	requeueQuotaData(pending, retrying)

	if failures.empty() {
		common.SysLog(fmt.Sprintf("保存数据看板数据成功，共保存%d条数据", len(keys)))
		return nil
	}
	if dropped.rows > 0 {
		common.SysError(fmt.Sprintf("数据看板数据连续 %d 轮落库失败，丢弃 %s；原因: %s", QuotaDataMaxRetries, dropped.describe(), failures.describe()))
	}
	return fmt.Errorf("保存数据看板数据失败，已保存 %d 条、%d 条留待下次落库、%d 条丢弃: %w", saved, len(retrying), dropped.rows, failures.joined())
}

// requeueQuotaData 把没能落库的聚合行放回内存缓存：缓存里已有同一键的新数据时
// 把两边的计数相加。连续失败的轮数属于这个键，合并后由缓存里的行带着。
func requeueQuotaData(pending map[string]*QuotaData, keys []string) {
	CacheQuotaDataLock.Lock()
	defer CacheQuotaDataLock.Unlock()
	for _, key := range keys {
		row := pending[key]
		cached, ok := CacheQuotaData[key]
		if !ok {
			CacheQuotaData[key] = row
			continue
		}
		cached.Count += row.Count
		cached.Quota += row.Quota
		cached.TokenUsed += row.TokenUsed
		cached.FailCount += row.FailCount
		cached.flushFailures = row.flushFailures
	}
}

// quotaDataWriteFailure 是一轮落库里的同一种出错：这种错涉及的行数，与第一处出错的行。
type quotaDataWriteFailure struct {
	err    error
	rows   int
	sample *QuotaData
}

// quotaDataWriteFailures 是一轮落库里出过的错，按错误文本归并：同一种错只列一次。
// 最多逐条记录 quotaDataFailureKinds 种，超出的种类只计数。
type quotaDataWriteFailures struct {
	kinds  []*quotaDataWriteFailure
	byText map[string]int
	others int
}

// empty 报告这一轮是否有行出错。
func (f *quotaDataWriteFailures) empty() bool {
	return len(f.kinds) == 0
}

// add 记下 row 落库时出的错 err。
func (f *quotaDataWriteFailures) add(err error, row *QuotaData) {
	if index, ok := f.byText[err.Error()]; ok {
		f.kinds[index].rows++
		return
	}
	if len(f.kinds) >= quotaDataFailureKinds {
		f.others++
		return
	}
	if f.byText == nil {
		f.byText = make(map[string]int)
	}
	f.byText[err.Error()] = len(f.kinds)
	f.kinds = append(f.kinds, &quotaDataWriteFailure{err: err, rows: 1, sample: row})
}

// annotated 把每种错写成带涉及行数与样例行的错误，保留原有的错误链。
func (f *quotaDataWriteFailures) annotated() []error {
	errs := make([]error, 0, len(f.kinds))
	for _, kind := range f.kinds {
		errs = append(errs, fmt.Errorf("%w（%d 行，如 %s）", kind.err, kind.rows, describeQuotaDataRow(kind.sample)))
	}
	return errs
}

// joined 把各种错合并成一个错误，供调用方按错误链识别每一种错。
func (f *quotaDataWriteFailures) joined() error {
	return errors.Join(f.annotated()...)
}

// describe 把各种错写成一行文字。
func (f *quotaDataWriteFailures) describe() string {
	annotated := f.annotated()
	parts := make([]string, 0, len(annotated)+1)
	for _, err := range annotated {
		parts = append(parts, err.Error())
	}
	if f.others > 0 {
		parts = append(parts, fmt.Sprintf("另有 %d 种错误", f.others))
	}
	return strings.Join(parts, "；")
}

// quotaDataDrop 汇总一轮里被丢弃的聚合行：行数、合计的计数与其中的一行（样例）。
type quotaDataDrop struct {
	rows      int
	count     int
	quota     int
	tokenUsed int
	failCount int
	sample    *QuotaData
}

// add 计入一行被丢弃的聚合数据。
func (d *quotaDataDrop) add(row *QuotaData) {
	if d.rows == 0 {
		d.sample = row
	}
	d.rows++
	d.count += row.Count
	d.quota += row.Quota
	d.tokenUsed += row.TokenUsed
	d.failCount += row.FailCount
}

// describe 写出被丢弃的行数、合计的计数与样例行。
func (d *quotaDataDrop) describe() string {
	return fmt.Sprintf("%d 行（请求数 %d、额度 %d、token %d、失败数 %d），如 %s", d.rows, d.count, d.quota, d.tokenUsed, d.failCount, describeQuotaDataRow(d.sample))
}

// describeQuotaDataRow 写出一行聚合数据的定位信息：用户、模型、平台与小时桶。
func describeQuotaDataRow(row *QuotaData) string {
	return fmt.Sprintf("用户 %d（%s）的模型 %q、平台 %q、小时桶 %d", row.UserID, row.Username, row.ModelName, row.Platform, row.CreatedAt)
}

// saveQuotaData 落库一行聚合数据（先查后写，见 SaveQuotaDataCache）。
func saveQuotaData(quotaData *QuotaData) error {
	args := []any{quotaData.UserID, quotaData.Username, quotaData.ModelName, quotaData.Platform, quotaData.CreatedAt}
	existing := &QuotaData{}
	err := dbstore.DB.Table("quota_data").Where(quotaDataRowCondition, args...).First(existing).Error
	switch {
	case errors.Is(err, dbstore.ErrNotFound):
		if err := dbstore.DB.Table("quota_data").Create(quotaData).Error; err != nil {
			return fmt.Errorf("插入 quota_data 失败: %w", err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("查询 quota_data 失败: %w", err)
	default:
		return increaseQuotaData(existing.Id, quotaData)
	}
}

// increaseQuotaData 把一行缓存的计数累加到 id 对应的 quota_data 行上。
func increaseQuotaData(id int, quotaData *QuotaData) error {
	err := dbstore.DB.Table("quota_data").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Updates(map[string]any{
		"count":      dbstore.Expr("count + ?", quotaData.Count),
		"quota":      dbstore.Expr("? + ?", clause.Column{Name: "quota"}, quotaData.Quota),
		"token_used": dbstore.Expr("token_used + ?", quotaData.TokenUsed),
		"fail_count": dbstore.Expr("? + ?", clause.Column{Name: "fail_count"}, quotaData.FailCount),
	}).Error
	if err != nil {
		return fmt.Errorf("累加 quota_data 行 %d 失败: %w", id, err)
	}
	return nil
}

const quotaDataAggregateSelect = "model_name, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(fail_count) as fail_count, created_at"

func GetQuotaDataByUsername(username string, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	err = dbstore.DB.Table("quota_data").
		Select(quotaDataAggregateSelect).
		Where("username = ? and created_at >= ? and created_at <= ?", username, startTime, endTime).
		Group("model_name", "created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetQuotaDataByUserId(userId int, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	err = dbstore.DB.Table("quota_data").
		Select(quotaDataAggregateSelect).
		Where("user_id = ? and created_at >= ? and created_at <= ?", userId, startTime, endTime).
		Group("model_name", "created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetQuotaDataGroupByUser(startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	err = dbstore.DB.Table("quota_data").
		Select("username, created_at, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(fail_count) as fail_count").
		Where("created_at >= ? and created_at <= ?", startTime, endTime).
		Group("username", "created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

// 用户分析聚合查询的 TTL 快照缓存。TTL 来自 user_analytics_refresh_interval；
// 键为查询时间窗口，容量上限 32 个窗口，超限整体重置防止无界膨胀。
type userAnalyticsCacheEntry struct {
	data     []*QuotaData
	expireAt time.Time
}

var userAnalyticsCache = struct {
	sync.Mutex
	entries map[string]userAnalyticsCacheEntry
}{entries: make(map[string]userAnalyticsCacheEntry)}

func userAnalyticsCacheTTL() time.Duration {
	quotaRuntimeMu.RLock()
	sec := userAnalyticsCacheSeconds
	quotaRuntimeMu.RUnlock()
	return time.Duration(max(sec, 60)) * time.Second
}

// GetQuotaDataGroupByUserCached 带 TTL 缓存的用户分析查询，供数据看板使用。
func GetQuotaDataGroupByUserCached(startTime int64, endTime int64) ([]*QuotaData, error) {
	key := fmt.Sprintf("%d-%d", startTime, endTime)
	now := time.Now()

	userAnalyticsCache.Lock()
	if entry, ok := userAnalyticsCache.entries[key]; ok && now.Before(entry.expireAt) {
		data := entry.data
		userAnalyticsCache.Unlock()
		return data, nil
	}
	userAnalyticsCache.Unlock()

	dates, err := GetQuotaDataGroupByUser(startTime, endTime)
	if err != nil {
		return nil, err
	}

	userAnalyticsCache.Lock()
	if len(userAnalyticsCache.entries) >= 32 {
		userAnalyticsCache.entries = make(map[string]userAnalyticsCacheEntry)
	}
	userAnalyticsCache.entries[key] = userAnalyticsCacheEntry{data: dates, expireAt: now.Add(userAnalyticsCacheTTL())}
	userAnalyticsCache.Unlock()
	return dates, nil
}

// ClearUserAnalyticsCache 清空用户分析缓存，供配置变更后失效调用。
func ClearUserAnalyticsCache() {
	userAnalyticsCache.Lock()
	userAnalyticsCache.entries = make(map[string]userAnalyticsCacheEntry)
	userAnalyticsCache.Unlock()
}

func GetAllQuotaDates(startTime int64, endTime int64, username string) (quotaData []*QuotaData, err error) {
	if username != "" {
		return GetQuotaDataByUsername(username, startTime, endTime)
	}
	var quotaDatas []*QuotaData
	// 从quota_data表中查询数据
	// only select model_name, sum(count) as count, sum(quota) as quota, model_name, created_at from quota_data group by model_name, created_at;
	//err = DB.Table("quota_data").Where("created_at >= ? and created_at <= ?", startTime, endTime).Find(&quotaDatas).Error
	err = dbstore.DB.Table("quota_data").Select(quotaDataAggregateSelect).Where("created_at >= ? and created_at <= ?", startTime, endTime).Group("model_name", "created_at").Find(&quotaDatas).Error
	return quotaDatas, err
}

// QuotaStat 预聚合的统计数据
type QuotaStat struct {
	Quota        int `json:"quota"`
	Tpm          int `json:"tpm"`
	SuccessCount int `json:"success_count"`
	FailCount    int `json:"fail_count"`
}

// GetQuotaStatByUserId 从 quota_data 表查询指定用户的预聚合成功/失败次数
func GetQuotaStatByUserId(userId int, startTime int64, endTime int64) (QuotaStat, error) {
	var stat QuotaStat
	err := dbstore.DB.Table("quota_data").Select("coalesce(sum(quota), 0) as quota, coalesce(sum(token_used), 0) as tpm, coalesce(sum(count), 0) as success_count, coalesce(sum(fail_count), 0) as fail_count").
		Where("user_id = ? and created_at >= ? and created_at <= ?", userId, startTime, endTime).
		Scan(&stat).Error
	return stat, err
}

// GetQuotaStatByUsername 从 quota_data 表查询指定用户的预聚合成功/失败次数
func GetQuotaStatByUsername(username string, startTime int64, endTime int64) (QuotaStat, error) {
	var stat QuotaStat
	err := dbstore.DB.Table("quota_data").Select("coalesce(sum(quota), 0) as quota, coalesce(sum(token_used), 0) as tpm, coalesce(sum(count), 0) as success_count, coalesce(sum(fail_count), 0) as fail_count").
		Where("username = ? and created_at >= ? and created_at <= ?", username, startTime, endTime).
		Scan(&stat).Error
	return stat, err
}

// GetAllQuotaStat 从 quota_data 表查询所有用户的预聚合成功/失败次数
func GetAllQuotaStat(startTime int64, endTime int64) (QuotaStat, error) {
	var stat QuotaStat
	err := dbstore.DB.Table("quota_data").Select("coalesce(sum(quota), 0) as quota, coalesce(sum(token_used), 0) as tpm, coalesce(sum(count), 0) as success_count, coalesce(sum(fail_count), 0) as fail_count").
		Where("created_at >= ? and created_at <= ?", startTime, endTime).
		Scan(&stat).Error
	return stat, err
}

// DeleteQuotaDataInRange 删除 created_at 在 [startTimestamp, endTimestamp] 区间内的
// quota_data 聚合行，返回删除的行数。startTimestamp 为 0 表示不限下界，endTimestamp 为 0
// 表示不限上界；两者都为 0 时没有删除范围，返回 dbstore.ErrMissingWhereClause。
// limit 是每条语句最多删除的行数（小于等于 0 时取 100）：按主键分批、
// 循环到区间内的聚合行清空为止，各批自行提交；中途出错时返回已删除的行数与错误。
// 全部删除后清空用户分析内存缓存，保证统计口径与库内数据一致。
// 基于 quota_data 的排行榜缓存（domain/rankings）由调用方负责失效。
func DeleteQuotaDataInRange(ctx context.Context, startTimestamp, endTimestamp int64, limit int) (int64, error) {
	if startTimestamp <= 0 && endTimestamp <= 0 {
		return 0, dbstore.ErrMissingWhereClause
	}
	if limit <= 0 {
		limit = 100
	}
	tx := dbstore.DB.WithContext(ctx).Model(&QuotaData{})
	if startTimestamp > 0 {
		tx = tx.Where("created_at >= ?", startTimestamp)
	}
	if endTimestamp > 0 {
		tx = tx.Where("created_at <= ?", endTimestamp)
	}
	deleted, err := tx.DeleteInBatches(limit)
	if err != nil {
		return deleted, err
	}

	ClearUserAnalyticsCache()
	return deleted, nil
}

// RecalculateQuotaData 从 logs 表重新聚合指定时间范围的 quota_data（先删后插）。
// 聚合以 SQL GROUP BY 在日志库内完成，内存占用与聚合结果行数成正比，而非
// 时间范围内的日志原始行数。
//
// 同一时间范围的并发重算不串行化、不保证结果。MySQL 默认的可重复读下，本地事务里取
// 主键的查询看不到并发事务已提交的删除，删除对那些行不生效，分批删除以
// dbstore.ErrDeleteStalled 结束并整体回滚，本次重算不留下任何改动（quota_data 是并发
// 那次提交后的样子），调用方重试即可完成。
func RecalculateQuotaData(startTime int64, endTime int64) error {
	// 对齐到小时桶边界，避免部分小时数据不一致
	startTime = startTime - (startTime % 3600)
	endTime = endTime - (endTime % 3600) + 3599

	// 日志类型常量属 logstore 包，而 logstore 反向依赖本包，此处沿用既有
	// 字面量：2 = 消费（成功），5 = 错误（失败）。
	// 聚合结果行（小时桶对齐后的 created_at 已是桶起点）
	type quotaAggRow struct {
		UserId    int
		Username  string
		ModelName string
		Platform  string
		CreatedAt int64
		Count     int
		Quota     int
		TokenUsed int
	}
	// hourBucket 是日志库上的整点分桶表达式，列名按日志库自己的方言引用。
	hourBucket := dbstore.LOG_DB.TimeBucket(clause.Column{Name: "created_at"}, 3600, 0)

	// 成功请求（type = 2）：按维度与小时桶聚合次数、额度与 token。
	var successRows []quotaAggRow
	err := dbstore.LOG_DB.Table("logs").
		Select("?, ?, ?, ?, ? AS ?, count(*) AS ?, sum(?) AS ?, sum(? + ?) AS ?",
			clause.Column{Name: "user_id"}, clause.Column{Name: "username"}, clause.Column{Name: "model_name"}, clause.Column{Name: "platform"},
			hourBucket, clause.Column{Name: "created_at"},
			clause.Column{Name: "count"}, clause.Column{Name: "quota"}, clause.Column{Name: "quota"},
			clause.Column{Name: "prompt_tokens"}, clause.Column{Name: "completion_tokens"}, clause.Column{Name: "token_used"}).
		Where("? = ? AND ? >= ? AND ? <= ?",
			clause.Column{Name: "type"}, 2, clause.Column{Name: "created_at"}, startTime, clause.Column{Name: "created_at"}, endTime).
		Group("user_id", "username", "model_name", "platform", hourBucket).
		Find(&successRows).Error
	if err != nil {
		return fmt.Errorf("查询成功日志失败: %w", err)
	}

	// 失败请求（type = 5）：仅聚合次数。
	var failRows []quotaAggRow
	err = dbstore.LOG_DB.Table("logs").
		Select("?, ?, ?, ?, ? AS ?, count(*) AS ?",
			clause.Column{Name: "user_id"}, clause.Column{Name: "username"}, clause.Column{Name: "model_name"}, clause.Column{Name: "platform"},
			hourBucket, clause.Column{Name: "created_at"}, clause.Column{Name: "count"}).
		Where("? = ? AND ? >= ? AND ? <= ?",
			clause.Column{Name: "type"}, 5, clause.Column{Name: "created_at"}, startTime, clause.Column{Name: "created_at"}, endTime).
		Group("user_id", "username", "model_name", "platform", hourBucket).
		Find(&failRows).Error
	if err != nil {
		return fmt.Errorf("查询失败日志失败: %w", err)
	}

	// 按 (userId, username, modelName, platform, hourStart) 聚合
	type aggKey struct {
		UserId    int
		Username  string
		ModelName string
		Platform  string
		HourStart int64
	}
	type aggVal struct {
		Count     int
		FailCount int
		Quota     int
		TokenUsed int
	}
	merged := make(map[aggKey]*aggVal)
	ensureVal := func(key aggKey) *aggVal {
		v, ok := merged[key]
		if !ok {
			v = &aggVal{}
			merged[key] = v
		}
		return v
	}

	for _, r := range successRows {
		// 根据写入层聚合粒度配置调整 key 维度和 token 记录
		userId, username, modelName, tokenUsed := applyTrackingConfig(r.UserId, r.Username, r.ModelName, r.TokenUsed)
		v := ensureVal(aggKey{UserId: userId, Username: username, ModelName: modelName, Platform: r.Platform, HourStart: r.CreatedAt})
		v.Count += r.Count
		v.Quota += r.Quota
		v.TokenUsed += tokenUsed
	}
	for _, r := range failRows {
		// 失败日志按同一配置聚合 key 维度（不记录 token）
		userId, username, modelName, _ := applyTrackingConfig(r.UserId, r.Username, r.ModelName, 0)
		ensureVal(aggKey{UserId: userId, Username: username, ModelName: modelName, Platform: r.Platform, HourStart: r.CreatedAt}).FailCount += r.Count
	}

	// 构建批量插入数据
	batch := make([]QuotaData, 0, len(merged))
	for k, v := range merged {
		batch = append(batch, QuotaData{
			UserID:    k.UserId,
			Username:  k.Username,
			ModelName: k.ModelName,
			Platform:  k.Platform,
			CreatedAt: k.HourStart,
			Count:     v.Count,
			FailCount: v.FailCount,
			Quota:     v.Quota,
			TokenUsed: v.TokenUsed,
		})
	}

	// 事务保护：先删后插，删除与插入同一个事务，随它一起提交或回滚；删除按主键
	// 分批，每条语句最多删 DefaultDeleteBatchSize 行，插入按 InsertBatches 的批大小分批。
	err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if _, err := tx.Model(&QuotaData{}).Where("created_at >= ? and created_at <= ?", startTime, endTime).DeleteInBatches(dbstore.DefaultDeleteBatchSize); err != nil {
			return fmt.Errorf("删除旧 quota_data 失败: %w", err)
		}
		if len(batch) > 0 {
			if err := tx.InsertBatches(&batch); err != nil {
				return fmt.Errorf("插入 quota_data 失败: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	common.SysLog(fmt.Sprintf("重新计算数据看板完成，时间范围 %d~%d，共 %d 条记录", startTime, endTime, len(batch)))
	return nil
}
