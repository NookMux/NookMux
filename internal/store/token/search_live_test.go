package tokenstore_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/redis"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm/clause"
)

// bootSearchTestStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootSearchTestStore(t *testing.T) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// seedSearchUser 写入一个启用状态的普通用户，主键由自增分配。
func seedSearchUser(t *testing.T, username string) {
	t.Helper()
	err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username":     username,
		"password":     "placeholder",
		"display_name": username,
		"role":         common.RoleCommonUser,
		"status":       common.UserStatusEnabled,
		"auth_version": 1,
	}).Error
	if err != nil {
		t.Fatalf("写入用户 %s 失败: %v", username, err)
	}
}

// searchTokenRow 是搜索用例里的一枚令牌。
type searchTokenRow struct {
	name   string
	group  string
	status int
}

// seedSearchTokens 以 map 行为某个用户写入令牌，主键按写入顺序自增，因此
// 按 id 倒序的结果是写入顺序的逆序。status、group 带 default 标签，结构体
// Create 会把零值换成默认值，故用 map 行。
func seedSearchTokens(t *testing.T, userId int, rows []searchTokenRow) {
	t.Helper()
	for i, row := range rows {
		err := dbstore.DB.Model(&tokenstore.Token{}).Create(map[string]any{
			"user_id": userId,
			"key":     fmt.Sprintf("sk-search-%03d", 100*userId+i+1),
			"name":    row.name,
			"status":  row.status,
			"group":   row.group,
		}).Error
		if err != nil {
			t.Fatalf("写入令牌 %s 失败: %v", row.name, err)
		}
	}
}

// TestLiveSearchUserTokens SearchUserTokens 的分组过滤、名称模糊匹配与
// LIKE 转义在各库上返回正确结果；group 为空时不过滤。
func TestLiveSearchUserTokens(t *testing.T) {
	bootSearchTestStore(t)

	// 令牌写入后按写入顺序取得自增主键，下面的期望值都是写入顺序的逆序。
	const (
		owner        = 1
		stranger     = 2
		groupDefault = "default"
		groupChinese = "中文分组"
	)
	seedSearchUser(t, "令牌搜索-属主")
	seedSearchUser(t, "令牌搜索-他人")
	seedSearchTokens(t, owner, []searchTokenRow{
		{"生产环境-默认", groupDefault, common.TokenStatusEnabled},
		{"测试环境-默认", groupDefault, common.TokenStatusDisabled},
		{"生产环境-中文分组", groupChinese, common.TokenStatusEnabled},
		{"a_b", groupChinese, common.TokenStatusEnabled},
		{"axb", groupChinese, common.TokenStatusEnabled},
		{"a_b-c", groupChinese, common.TokenStatusEnabled},
	})
	seedSearchTokens(t, stranger, []searchTokenRow{
		{"生产环境-中文分组", groupChinese, common.TokenStatusEnabled},
	})

	// 属主在中文分组下的四枚令牌，id 倒序。
	chineseGroup := []string{"a_b-c", "axb", "a_b", "生产环境-中文分组"}
	// 属主的全部令牌，id 倒序。
	owned := []string{"a_b-c", "axb", "a_b", "生产环境-中文分组", "测试环境-默认", "生产环境-默认"}
	// stranger 的令牌排在属主的令牌之后写入；属主的 id 倒序即写入顺序的逆序。
	var stored []string
	if err := dbstore.DB.Model(&tokenstore.Token{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: owner}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Pluck("name", &stored).Error; err != nil {
		t.Fatalf("读回属主令牌失败: %v", err)
	}
	if !slices.Equal(stored, owned) {
		t.Fatalf("属主令牌按 id 倒序 = %q, want %q", stored, owned)
	}

	tests := []struct {
		name      string
		keyword   string
		token     string
		group     string
		status    int
		all       bool
		offset    int
		limit     int
		wantNames []string
		wantTotal int64
		wantErr   bool
	}{
		{
			name:      "按中文分组过滤",
			group:     groupChinese,
			limit:     100,
			wantNames: chineseGroup,
			wantTotal: 4,
		},
		{
			name:      "按 default 分组过滤",
			group:     groupDefault,
			limit:     100,
			wantNames: []string{"测试环境-默认", "生产环境-默认"},
			wantTotal: 2,
		},
		{
			name:      "group 为空不过滤",
			limit:     100,
			wantNames: owned,
			wantTotal: 6,
		},
		{
			name:      "分组加启用状态",
			group:     groupChinese,
			status:    common.TokenStatusEnabled,
			limit:     100,
			wantNames: chineseGroup,
			wantTotal: 4,
		},
		{
			name:      "分组加禁用状态",
			group:     groupDefault,
			status:    common.TokenStatusDisabled,
			limit:     100,
			wantNames: []string{"测试环境-默认"},
			wantTotal: 1,
		},
		{
			name:      "分组加中文前缀匹配",
			keyword:   "生产%",
			group:     groupChinese,
			limit:     100,
			wantNames: []string{"生产环境-中文分组"},
			wantTotal: 1,
		},
		{
			name:      "名称里 % 作为通配符仍然生效",
			keyword:   "%境%",
			limit:     100,
			wantNames: []string{"生产环境-中文分组", "测试环境-默认", "生产环境-默认"},
			wantTotal: 3,
		},
		{
			name:      "名称里 % 匹配任意长度的字符",
			keyword:   "%产%组",
			limit:     100,
			wantNames: []string{"生产环境-中文分组"},
			wantTotal: 1,
		},
		{
			name:      "密钥里 % 作为通配符仍然生效",
			token:     "sk-search-10%",
			limit:     100,
			wantNames: owned,
			wantTotal: 6,
		},
		{
			name:      "分组加模糊匹配时下划线按字面比较",
			keyword:   "a_%",
			group:     groupChinese,
			limit:     100,
			wantNames: []string{"a_b-c", "a_b"},
			wantTotal: 2,
		},
		{
			name:      "分组加精确匹配时下划线按字面比较",
			keyword:   "a_b",
			group:     groupChinese,
			limit:     100,
			wantNames: []string{"a_b"},
			wantTotal: 1,
		},
		{
			name:      "分组加单框搜索",
			keyword:   "生产%",
			token:     "sk-search-105",
			group:     groupChinese,
			all:       true,
			limit:     100,
			wantNames: []string{"axb", "生产环境-中文分组"},
			wantTotal: 2,
		},
		{
			name:      "不过滤时翻页",
			offset:    2,
			limit:     2,
			wantNames: []string{"a_b", "生产环境-中文分组"},
			wantTotal: 6,
		},
		{
			name:      "没有令牌的分组",
			group:     "不存在的分组",
			limit:     100,
			wantNames: []string{},
			wantTotal: 0,
		},
		{
			name:    "分组过滤不放宽对通配符的限制",
			keyword: "%%",
			group:   groupChinese,
			limit:   100,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens, total, err := tokenstore.SearchUserTokens(owner, tt.keyword, tt.token, tt.group, tt.status, tt.all, tt.offset, tt.limit)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("SearchUserTokens 没有报错，返回 %d 枚令牌", len(tokens))
				}
				return
			}
			if err != nil {
				t.Fatalf("SearchUserTokens 失败: %v", err)
			}
			if total != tt.wantTotal {
				t.Errorf("total = %d, want %d", total, tt.wantTotal)
			}
			names := make([]string, 0, len(tokens))
			for _, item := range tokens {
				names = append(names, item.Name)
			}
			if !slices.Equal(names, tt.wantNames) {
				t.Errorf("令牌名称（id 倒序）= %q, want %q", names, tt.wantNames)
			}
		})
	}
}

// sortedSearchNames 不带关键字搜索，返回排序后的令牌名称与匹配总数。
func sortedSearchNames(t *testing.T, userId int, group string, status int, offset int, limit int) ([]string, int64) {
	t.Helper()
	tokens, total, err := tokenstore.SearchUserTokens(userId, "", "", group, status, false, offset, limit)
	if err != nil {
		t.Fatalf("SearchUserTokens（分组 %.20q）失败: %v", group, err)
	}
	names := make([]string, 0, len(tokens))
	for _, item := range tokens {
		names = append(names, item.Name)
	}
	slices.Sort(names)
	return names, total
}

// TestLiveSearchUserTokensGroupBoundaries 分组等值过滤的边界：分组名里的通配符、
// 转义符、引号、反斜杠与 emoji 按字面比较，超长的分组名查不到而不报错；软删的
// 令牌不计入结果与总数；分组为空串或 NULL 的令牌在不按分组过滤时一并返回。
func TestLiveSearchUserTokensGroupBoundaries(t *testing.T) {
	bootSearchTestStore(t)

	const owner = 1
	seedSearchUser(t, "分组边界-属主")
	groupWildcard := "100%_!组"
	groupUnderscore := "a_b"
	groupQuotes := "引号\"与'单引号"
	groupEmoji := "🚀分组🚀"
	groupBackslash := `反斜杠\a\\b`
	seedSearchTokens(t, owner, []searchTokenRow{
		{"含通配符", groupWildcard, common.TokenStatusEnabled},
		{"字面下划线", groupUnderscore, common.TokenStatusEnabled},
		{"含引号", groupQuotes, common.TokenStatusEnabled},
		{"emoji", groupEmoji, common.TokenStatusEnabled},
		{"反斜杠", groupBackslash, common.TokenStatusEnabled},
		{"空分组", "", common.TokenStatusEnabled},
	})
	// 分组为 NULL 的令牌，以及一枚已软删的令牌。
	for _, values := range []map[string]any{
		{"user_id": owner, "key": "sk-search-boundary-null", "name": "NULL 分组", "status": common.TokenStatusEnabled, "group": nil},
		{"user_id": owner, "key": "sk-search-boundary-deleted", "name": "已软删", "status": common.TokenStatusEnabled, "group": groupUnderscore, "deleted_at": time.Now()},
	} {
		if err := dbstore.DB.Model(&tokenstore.Token{}).Create(values).Error; err != nil {
			t.Fatalf("写入令牌 %s 失败: %v", values["name"], err)
		}
	}

	// 属主全部未删除的令牌；比较前排序，不依赖返回顺序。
	all := []string{"含通配符", "字面下划线", "含引号", "emoji", "反斜杠", "空分组", "NULL 分组"}
	slices.Sort(all)
	tests := []struct {
		name      string
		group     string
		wantNames []string
	}{
		{"分组名含 % 与 _ 按字面比较", groupWildcard, []string{"含通配符"}},
		{"下划线按字面比较且不含软删行", groupUnderscore, []string{"字面下划线"}},
		{"分组名含双引号与单引号", groupQuotes, []string{"含引号"}},
		{"分组名含 emoji", groupEmoji, []string{"emoji"}},
		{"分组名含反斜杠", groupBackslash, []string{"反斜杠"}},
		{"超长分组名", strings.Repeat("长", 9000), []string{}},
		{"不按分组过滤", "", all},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			names, total := sortedSearchNames(t, owner, tt.group, 0, 0, 100)
			if total != int64(len(tt.wantNames)) {
				t.Errorf("total = %d, want %d", total, len(tt.wantNames))
			}
			if !slices.Equal(names, tt.wantNames) {
				t.Errorf("令牌名称 = %q, want %q", names, tt.wantNames)
			}
		})
	}

	// limit 为 0 取上限，offset 与 status 为负分别按 0 与不过滤处理。
	if names, total := sortedSearchNames(t, owner, "", -1, -5, 0); !slices.Equal(names, all) || total != int64(len(all)) {
		t.Fatalf("令牌名称 = %q, total = %d, want %q", names, total, all)
	}
}

// TestLiveTokenWritesReservedColumns Token.Update 的更新列表含 group 列、
// ResetTokenKey 只更新 key 列：两处的列名由 GORM 按模型字段引用，在各库上正确
// 执行，令牌的其余字段保持原值。
func TestLiveTokenWritesReservedColumns(t *testing.T) {
	bootSearchTestStore(t)
	// 两个入口更新成功后都会失效令牌缓存；这里不接缓存，按未启用 Redis 处理。
	previousRedisEnabled := redis.RedisEnabled
	redis.RedisEnabled = false
	t.Cleanup(func() { redis.RedisEnabled = previousRedisEnabled })

	const owner = 1
	seedSearchUser(t, "保留字写入-属主")
	seedSearchTokens(t, owner, []searchTokenRow{{"待更新", "default", common.TokenStatusEnabled}})

	var stored []tokenstore.Token
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: owner}).Find(&stored).Error; err != nil {
		t.Fatalf("读回令牌失败: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("令牌数 = %d, want 1", len(stored))
	}
	item := stored[0]
	item.Group = "更新后的分组"
	item.Name = "已改名"
	if err := item.Update(); err != nil {
		t.Fatalf("Token.Update 失败: %v", err)
	}
	newKey, err := tokenstore.ResetTokenKey(item.Id, owner)
	if err != nil {
		t.Fatalf("ResetTokenKey 失败: %v", err)
	}

	var after []tokenstore.Token
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: owner}).Find(&after).Error; err != nil {
		t.Fatalf("读回令牌失败: %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("更新后的令牌数 = %d, want 1", len(after))
	}
	if got := after[0]; got.Key != newKey || newKey == item.Key || got.Group != "更新后的分组" || got.Name != "已改名" || got.Status != common.TokenStatusEnabled {
		t.Fatalf("更新后的令牌：密钥已更换 %v、分组 %q、名称 %q、状态 %d", got.Key != item.Key, got.Group, got.Name, got.Status)
	}
}
