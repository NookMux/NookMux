package modelcontroller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	audit "github.com/NookMux/NookMux/internal/domain/audit"
	"github.com/NookMux/NookMux/internal/httpapi"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/store/audit"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/missing_models"
	"github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"io"
	"math/rand"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

func normalizeLocale(locale string) (string, bool) {
	l := strings.ToLower(strings.TrimSpace(locale))
	switch l {
	case "en", "zh", "ja":
		return l, true
	default:
		return "", false
	}
}

func getUpstreamBase() string {
	return common.GetEnvOrDefaultString("SYNC_UPSTREAM_BASE", "https://basellm.github.io/llm-metadata")
}

func getUpstreamURLs(locale string) (modelsURL, vendorsURL string) {
	base := strings.TrimRight(getUpstreamBase(), "/")
	if l, ok := normalizeLocale(locale); ok && l != "" {
		return fmt.Sprintf("%s/api/i18n/%s/newapi/models.json", base, l),
			fmt.Sprintf("%s/api/i18n/%s/newapi/vendors.json", base, l)
	}
	return fmt.Sprintf("%s/api/newapi/models.json", base), fmt.Sprintf("%s/api/newapi/vendors.json", base)
}

type upstreamEnvelope[T any] struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    []T    `json:"data"`
}

type upstreamModel struct {
	Description string          `json:"description"`
	Endpoints   json.RawMessage `json:"endpoints"`
	Icon        string          `json:"icon"`
	ModelName   string          `json:"model_name"`
	NameRule    int             `json:"name_rule"`
	Status      int             `json:"status"`
	Tags        string          `json:"tags"`
	VendorName  string          `json:"vendor_name"`
}

type upstreamVendor struct {
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Name        string `json:"name"`
	Status      int    `json:"status"`
}

var (
	etagCache  = make(map[string]string)
	bodyCache  = make(map[string][]byte)
	cacheMutex sync.RWMutex
)

type overwriteField struct {
	ModelName string   `json:"model_name"`
	Fields    []string `json:"fields"`
}

type syncRequest struct {
	Overwrite []overwriteField `json:"overwrite"`
	Locale    string           `json:"locale"`
}

// syncFailedModel 是一个因数据库错误而没能处理的模型及其原因。
type syncFailedModel struct {
	ModelName string `json:"model_name"`
	Reason    string `json:"reason"`
}

func newHTTPClient() *http.Client {
	timeoutSec := common.GetEnvOrDefault("SYNC_HTTP_TIMEOUT_SECONDS", 10)
	maxIdleConns := common.GetEnvOrDefault("SYNC_HTTP_MAX_IDLE_CONNS", 10)
	if maxIdleConns <= 0 {
		maxIdleConns = 10
	}
	idleConnTimeoutSec := common.GetEnvOrDefault("SYNC_HTTP_IDLE_CONN_TIMEOUT", 30)
	if idleConnTimeoutSec <= 0 {
		idleConnTimeoutSec = 30
	}
	dialer := &net.Dialer{Timeout: time.Duration(timeoutSec) * time.Second}
	transport := &http.Transport{
		MaxIdleConns:          maxIdleConns,
		IdleConnTimeout:       time.Duration(idleConnTimeoutSec) * time.Second,
		TLSHandshakeTimeout:   time.Duration(timeoutSec) * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: time.Duration(timeoutSec) * time.Second,
	}
	if common.TLSInsecureSkipVerify {
		transport.TLSClientConfig = common.NewInsecureTLSConfig()
	}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		if strings.HasSuffix(host, "github.io") {
			if conn, err := dialer.DialContext(ctx, "tcp4", addr); err == nil {
				return conn, nil
			}
			return dialer.DialContext(ctx, "tcp6", addr)
		}
		return dialer.DialContext(ctx, network, addr)
	}
	return &http.Client{Transport: transport}
}

var (
	httpClientOnce sync.Once
	httpClient     *http.Client
)

func getHTTPClient() *http.Client {
	httpClientOnce.Do(func() {
		httpClient = newHTTPClient()
	})
	return httpClient
}

func fetchJSON[T any](ctx context.Context, url string, out *upstreamEnvelope[T]) error {
	var lastErr error
	attempts := common.GetEnvOrDefault("SYNC_HTTP_RETRY", 3)
	if attempts < 1 {
		attempts = 1
	}
	baseDelay := 200 * time.Millisecond
	maxMB := common.GetEnvOrDefault("SYNC_HTTP_MAX_MB", 10)
	maxBytes := int64(maxMB) << 20
	for attempt := 0; attempt < attempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		// ETag conditional request
		cacheMutex.RLock()
		if et := etagCache[url]; et != "" {
			req.Header.Set("If-None-Match", et)
		}
		cacheMutex.RUnlock()

		resp, err := getHTTPClient().Do(req)
		if err != nil {
			lastErr = err
			// backoff with jitter
			sleep := baseDelay * time.Duration(1<<attempt)
			jitter := time.Duration(rand.Intn(150)) * time.Millisecond
			time.Sleep(sleep + jitter)
			continue
		}
		func() {
			defer resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusOK:
				// read body into buffer for caching and flexible decode
				limited := io.LimitReader(resp.Body, maxBytes)
				buf, err := io.ReadAll(limited)
				if err != nil {
					lastErr = err
					return
				}
				// cache body and ETag
				cacheMutex.Lock()
				if et := resp.Header.Get("ETag"); et != "" {
					etagCache[url] = et
				}
				bodyCache[url] = buf
				cacheMutex.Unlock()

				// Try decode as envelope first
				if err := jsonx.Unmarshal(buf, out); err != nil {
					// Try decode as pure array
					var arr []T
					if err2 := jsonx.Unmarshal(buf, &arr); err2 != nil {
						lastErr = err
						return
					}
					out.Success = true
					out.Data = arr
					out.Message = ""
				} else {
					if !out.Success && len(out.Data) == 0 && out.Message == "" {
						out.Success = true
					}
				}
				lastErr = nil
			case http.StatusNotModified:
				// use cache
				cacheMutex.RLock()
				buf := bodyCache[url]
				cacheMutex.RUnlock()
				if len(buf) == 0 {
					lastErr = errors.New("cache miss for 304 response")
					return
				}
				if err := jsonx.Unmarshal(buf, out); err != nil {
					var arr []T
					if err2 := jsonx.Unmarshal(buf, &arr); err2 != nil {
						lastErr = err
						return
					}
					out.Success = true
					out.Data = arr
					out.Message = ""
				} else {
					if !out.Success && len(out.Data) == 0 && out.Message == "" {
						out.Success = true
					}
				}
				lastErr = nil
			default:
				lastErr = errors.New(resp.Status)
			}
		}()
		if lastErr == nil {
			return nil
		}
		sleep := baseDelay * time.Duration(1<<attempt)
		jitter := time.Duration(rand.Intn(150)) * time.Millisecond
		time.Sleep(sleep + jitter)
	}
	return lastErr
}

// fetchUpstreamCatalog 并发拉取上游的模型与供应商清单。任一清单拉取失败，或清单信封里 success
// 为 false，即返回该错误；错误里点名失败的清单及其地址。
func fetchUpstreamCatalog(ctx context.Context, locale string) ([]upstreamModel, []upstreamVendor, error) {
	modelsURL, vendorsURL := getUpstreamURLs(locale)
	var modelsEnv upstreamEnvelope[upstreamModel]
	var vendorsEnv upstreamEnvelope[upstreamVendor]
	var modelsErr, vendorsErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		modelsErr = fetchJSON(ctx, modelsURL, &modelsEnv)
	}()
	go func() {
		defer wg.Done()
		vendorsErr = fetchJSON(ctx, vendorsURL, &vendorsEnv)
	}()
	wg.Wait()
	if modelsErr != nil {
		return nil, nil, fmt.Errorf("models (%s): %w", modelsURL, modelsErr)
	}
	if vendorsErr != nil {
		return nil, nil, fmt.Errorf("vendors (%s): %w", vendorsURL, vendorsErr)
	}
	if err := envelopeFailure("models", modelsURL, modelsEnv); err != nil {
		return nil, nil, err
	}
	if err := envelopeFailure("vendors", vendorsURL, vendorsEnv); err != nil {
		return nil, nil, err
	}
	return modelsEnv.Data, vendorsEnv.Data, nil
}

// envelopeFailure 在清单信封的 success 为 false 时返回点名该清单的错误，并带上上游给出的说明。
func envelopeFailure[T any](list, url string, env upstreamEnvelope[T]) error {
	if env.Success {
		return nil
	}
	detail := env.Message
	if detail == "" {
		detail = "upstream metadata source reported failure"
	}
	return fmt.Errorf("%s (%s): %s", list, url, detail)
}

// upstreamFetchFailure 按拉取上游失败的样式回应：success 为 false，message 是提示与原因。
func upstreamFetchFailure(c *gin.Context, err error, locale, modelsURL, vendorsURL string) {
	c.JSON(http.StatusOK, gin.H{
		"success":     false,
		"message":     i18n.T(c, i18n.MsgModelSyncFetchUpstreamFailed) + ": " + err.Error(),
		"locale":      locale,
		"source_urls": gin.H{"models_url": modelsURL, "vendors_url": vendorsURL},
	})
}

// ensureVendorID 返回名为 vendorName 的供应商的主键：本地已有则复用，否则按上游信息创建。
// 查询与创建失败时返回错误，由调用方把该模型计入失败列表。
func ensureVendorID(vendorName string, vendorByName map[string]upstreamVendor, vendorIDCache map[string]int, createdVendors *int) (int, error) {
	if vendorName == "" {
		return 0, nil
	}
	if id, ok := vendorIDCache[vendorName]; ok {
		return id, nil
	}
	var existing vendormetastore.Vendor
	err := dbstore.DB.Where("name = ?", vendorName).First(&existing).Error
	switch {
	case err == nil:
		vendorIDCache[vendorName] = existing.Id
		return existing.Id, nil
	case !errors.Is(err, dbstore.ErrNotFound):
		return 0, err
	}
	uv := vendorByName[vendorName]
	v := &vendormetastore.Vendor{
		Name:        vendorName,
		Description: uv.Description,
		Icon:        coalesce(uv.Icon, ""),
		Status:      chooseStatus(uv.Status, 1),
	}
	if err := v.Insert(); err != nil {
		return 0, err
	}
	*createdVendors++
	vendorIDCache[vendorName] = v.Id
	return v.Id, nil
}

// SyncUpstreamModels 同步上游模型与供应商：
// - 默认仅创建「未配置模型」
// - 可通过 overwrite 选择性覆盖更新本地已有模型的字段（前提：sync_official <> 0）
//
// 正常跳过的模型计入 skipped_models；因数据库错误没能处理的模型计入 failed，此时以失败回应，
// message 为 MsgModelSyncPartialFailure，data 照常给出处理结果。
func SyncUpstreamModels(c *gin.Context) {
	var req syncRequest
	// 空请求体等同于没有参数，其余解析错误按参数错误回应
	if err := jsonx.DecodeJson(c.Request.Body, &req); err != nil && !errors.Is(err, io.EOF) {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	// 1) 获取未配置模型列表
	missing, err := missingmodelstore.GetMissingModels()
	if err != nil {
		common.SysError("failed to get missing models: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgModelSyncGetModelsFailed)
		return
	}

	// 若既无缺失模型需要创建，也未指定覆盖更新字段，则无需请求上游数据，直接返回
	if len(missing) == 0 && len(req.Overwrite) == 0 {
		modelsURL, vendorsURL := getUpstreamURLs(req.Locale)
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"data": gin.H{
				"created_models":  0,
				"created_vendors": 0,
				"updated_models":  0,
				"skipped_models":  []string{},
				"created_list":    []string{},
				"updated_list":    []string{},
				"failed":          []syncFailedModel{},
				"source": gin.H{
					"locale":      req.Locale,
					"models_url":  modelsURL,
					"vendors_url": vendorsURL,
				},
			},
		})
		return
	}

	// 2) 拉取上游 vendors 与 models
	timeoutSec := common.GetEnvOrDefault("SYNC_HTTP_TIMEOUT_SECONDS", 15)
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Duration(timeoutSec)*time.Second)
	defer cancel()

	modelsURL, vendorsURL := getUpstreamURLs(req.Locale)
	upstreamModels, upstreamVendors, err := fetchUpstreamCatalog(ctx, req.Locale)
	if err != nil {
		upstreamFetchFailure(c, err, req.Locale, modelsURL, vendorsURL)
		return
	}

	// 建立映射
	vendorByName := make(map[string]upstreamVendor)
	for _, v := range upstreamVendors {
		if v.Name != "" {
			vendorByName[v.Name] = v
		}
	}
	modelByName := make(map[string]upstreamModel)
	for _, m := range upstreamModels {
		if m.ModelName != "" {
			modelByName[m.ModelName] = m
		}
	}

	// 3) 执行同步：仅创建缺失模型；若上游缺失该模型则跳过
	createdModels := 0
	createdVendors := 0
	updatedModels := 0
	skipped := make([]string, 0)
	createdList := make([]string, 0)
	updatedList := make([]string, 0)
	failed := make([]syncFailedModel, 0)

	// 本地缓存：vendorName -> id
	vendorIDCache := make(map[string]int)

	// failModel 把因数据库错误而没能处理的模型计入失败列表，并留下错误详情。
	failModel := func(name string, err error) {
		common.SysError(fmt.Sprintf("sync upstream models: failed %s: %v", name, err))
		failed = append(failed, syncFailedModel{ModelName: name, Reason: err.Error()})
	}

	for _, name := range missing {
		up, ok := modelByName[name]
		if !ok {
			skipped = append(skipped, name)
			continue
		}

		// 若本地已存在且设置为不同步，则跳过（极端情况：缺失列表与本地状态不同步时）
		var existing vendormetastore.Model
		err := dbstore.DB.Where("model_name = ?", name).First(&existing).Error
		switch {
		case err == nil && existing.SyncOfficial == 0:
			skipped = append(skipped, name)
			continue
		case err != nil && !errors.Is(err, dbstore.ErrNotFound):
			failModel(name, err)
			continue
		}

		// 确保 vendor 存在
		vendorID, err := ensureVendorID(up.VendorName, vendorByName, vendorIDCache, &createdVendors)
		if err != nil {
			failModel(name, err)
			continue
		}

		// 创建模型
		mi := &vendormetastore.Model{
			ModelName:   name,
			Description: up.Description,
			Icon:        up.Icon,
			Tags:        up.Tags,
			VendorID:    vendorID,
			Status:      chooseStatus(up.Status, 1),
			NameRule:    up.NameRule,
		}
		if err := mi.Insert(); err != nil {
			failModel(name, err)
			continue
		}
		createdModels++
		createdList = append(createdList, name)
	}

	// 4) 处理可选覆盖（更新本地已有模型的差异字段）
	if len(req.Overwrite) > 0 {
		// vendorIDCache 已用于创建阶段，可复用
		for _, ow := range req.Overwrite {
			up, ok := modelByName[ow.ModelName]
			if !ok {
				continue
			}
			var local vendormetastore.Model
			err := dbstore.DB.Where("model_name = ?", ow.ModelName).First(&local).Error
			switch {
			case errors.Is(err, dbstore.ErrNotFound):
				// 上游有、本地没有的模型不在覆盖范围内。
				continue
			case err != nil:
				failModel(ow.ModelName, err)
				continue
			}

			// 跳过被禁用官方同步的模型
			if local.SyncOfficial == 0 {
				continue
			}

			// 映射 vendor
			newVendorID, err := ensureVendorID(up.VendorName, vendorByName, vendorIDCache, &createdVendors)
			if err != nil {
				failModel(ow.ModelName, err)
				continue
			}

			// 应用字段覆盖（事务）
			err = dbstore.DB.Transaction(func(tx *gorm.DB) error {
				needUpdate := false
				if containsField(ow.Fields, "icon") {
					local.Icon = up.Icon
					needUpdate = true
				}
				if containsField(ow.Fields, "tags") {
					local.Tags = up.Tags
					needUpdate = true
				}
				if containsField(ow.Fields, "vendor") {
					local.VendorID = newVendorID
					needUpdate = true
				}
				if containsField(ow.Fields, "name_rule") {
					local.NameRule = up.NameRule
					needUpdate = true
				}
				if containsField(ow.Fields, "status") {
					local.Status = chooseStatus(up.Status, local.Status)
					needUpdate = true
				}
				if !needUpdate {
					return nil
				}
				if err := tx.Save(&local).Error; err != nil {
					return err
				}
				return nil
			})
			if err != nil {
				failModel(ow.ModelName, err)
				continue
			}
			updatedModels++
			updatedList = append(updatedList, ow.ModelName)
		}
	}

	audit.RecordAudit(c, auditstore.AuditModuleModel, auditstore.AuditActionUpdate, "同步上游模型", nil, map[string]interface{}{"created": createdModels, "updated": updatedModels, "failed": failed})
	message := ""
	if len(failed) > 0 {
		message = i18n.T(c, i18n.MsgModelSyncPartialFailure)
	}
	c.JSON(http.StatusOK, gin.H{
		"success": len(failed) == 0,
		"message": message,
		"data": gin.H{
			"created_models":  createdModels,
			"created_vendors": createdVendors,
			"updated_models":  updatedModels,
			"skipped_models":  skipped,
			"created_list":    createdList,
			"updated_list":    updatedList,
			"failed":          failed,
			"source": gin.H{
				"locale":      req.Locale,
				"models_url":  modelsURL,
				"vendors_url": vendorsURL,
			},
		},
	})
}

func containsField(fields []string, key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	for _, f := range fields {
		if strings.ToLower(strings.TrimSpace(f)) == key {
			return true
		}
	}
	return false
}

func coalesce(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func chooseStatus(primary, fallback int) int {
	if primary == 0 && fallback != 0 {
		return fallback
	}
	if primary != 0 {
		return primary
	}
	return 1
}

// SyncUpstreamPreview 预览上游与本地的差异（仅用于弹窗选择）
func SyncUpstreamPreview(c *gin.Context) {
	// 1) 拉取上游数据
	timeoutSec := common.GetEnvOrDefault("SYNC_HTTP_TIMEOUT_SECONDS", 15)
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Duration(timeoutSec)*time.Second)
	defer cancel()

	locale := c.Query("locale")
	modelsURL, vendorsURL := getUpstreamURLs(locale)

	upstreamModels, _, err := fetchUpstreamCatalog(ctx, locale)
	if err != nil {
		upstreamFetchFailure(c, err, locale, modelsURL, vendorsURL)
		return
	}

	modelByName := make(map[string]upstreamModel)
	upstreamNames := make([]string, 0, len(upstreamModels))
	for _, m := range upstreamModels {
		if m.ModelName != "" {
			modelByName[m.ModelName] = m
			upstreamNames = append(upstreamNames, m.ModelName)
		}
	}

	// 2) 本地已有模型
	var locals []vendormetastore.Model
	if len(upstreamNames) > 0 {
		if err := dbstore.DB.Where("model_name IN ? AND sync_official <> 0", upstreamNames).Find(&locals).Error; err != nil {
			common.SysError("failed to get local models for upstream preview: " + err.Error())
			previewFailure(c, locale, modelsURL, vendorsURL)
			return
		}
	}

	// 本地 vendor 名称映射
	vendorIdSet := make(map[int]struct{})
	for _, m := range locals {
		if m.VendorID != 0 {
			vendorIdSet[m.VendorID] = struct{}{}
		}
	}
	vendorIDs := make([]int, 0, len(vendorIdSet))
	for id := range vendorIdSet {
		vendorIDs = append(vendorIDs, id)
	}
	idToVendorName := make(map[int]string)
	if len(vendorIDs) > 0 {
		var dbVendors []vendormetastore.Vendor
		if err := dbstore.DB.Where("id IN ?", vendorIDs).Find(&dbVendors).Error; err != nil {
			common.SysError("failed to get vendor names for upstream preview: " + err.Error())
			previewFailure(c, locale, modelsURL, vendorsURL)
			return
		}
		for _, v := range dbVendors {
			idToVendorName[v.Id] = v.Name
		}
	}

	// 3) 缺失且上游存在的模型
	missingList, err := missingmodelstore.GetMissingModels()
	if err != nil {
		common.SysError("failed to get missing models for upstream preview: " + err.Error())
		previewFailure(c, locale, modelsURL, vendorsURL)
		return
	}
	var missing []string
	for _, name := range missingList {
		if _, ok := modelByName[name]; ok {
			missing = append(missing, name)
		}
	}

	// 4) 计算冲突字段
	type conflictField struct {
		Field    string      `json:"field"`
		Local    interface{} `json:"local"`
		Upstream interface{} `json:"upstream"`
	}
	type conflictItem struct {
		ModelName string          `json:"model_name"`
		Fields    []conflictField `json:"fields"`
	}

	var conflicts []conflictItem
	for _, local := range locals {
		up, ok := modelByName[local.ModelName]
		if !ok {
			continue
		}
		fields := make([]conflictField, 0, 6)
		if strings.TrimSpace(local.Icon) != strings.TrimSpace(up.Icon) {
			fields = append(fields, conflictField{Field: "icon", Local: local.Icon, Upstream: up.Icon})
		}
		if strings.TrimSpace(local.Tags) != strings.TrimSpace(up.Tags) {
			fields = append(fields, conflictField{Field: "tags", Local: local.Tags, Upstream: up.Tags})
		}
		// vendor 对比使用名称
		localVendor := idToVendorName[local.VendorID]
		if strings.TrimSpace(localVendor) != strings.TrimSpace(up.VendorName) {
			fields = append(fields, conflictField{Field: "vendor", Local: localVendor, Upstream: up.VendorName})
		}
		if local.NameRule != up.NameRule {
			fields = append(fields, conflictField{Field: "name_rule", Local: local.NameRule, Upstream: up.NameRule})
		}
		if local.Status != chooseStatus(up.Status, local.Status) {
			fields = append(fields, conflictField{Field: "status", Local: local.Status, Upstream: up.Status})
		}
		if len(fields) > 0 {
			conflicts = append(conflicts, conflictItem{ModelName: local.ModelName, Fields: fields})
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"missing":   missing,
			"conflicts": conflicts,
			"source": gin.H{
				"locale":      locale,
				"models_url":  modelsURL,
				"vendors_url": vendorsURL,
			},
		},
	})
}

// previewFailure 按预览接口的失败样式返回：success 为 false，message 是读取本地数据失败的提示。
func previewFailure(c *gin.Context, locale, modelsURL, vendorsURL string) {
	c.JSON(http.StatusOK, gin.H{
		"success":     false,
		"message":     i18n.T(c, i18n.MsgModelSyncGetModelsFailed),
		"locale":      locale,
		"source_urls": gin.H{"models_url": modelsURL, "vendors_url": vendorsURL},
	})
}
