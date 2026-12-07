package dbstore_test

import (
	"reflect"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TestEscapeLike EscapeLike 转义 !、%、_ 三个字符，转义字符是 !；先转义 !，其余字符里的 ! 不会被
// 二次转义。
func TestEscapeLike(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", "plain"},
		{"50%_off!", "50!%!_off!!"},
		{"a!b", "a!!b"},
		{"!!", "!!!!"},
		{"%%", "!%!%"},
		{"_", "!_"},
		{"中文-图片", "中文-图片"},
		{"", ""},
	}
	for _, c := range cases {
		if got := dbstore.EscapeLike(c.in); got != c.want {
			t.Errorf("EscapeLike(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestContainsBindsEscapedPattern Contains 绑定的模式是两侧加 % 的转义后的关键字，六种数据库相同。
func TestContainsBindsEscapedPattern(t *testing.T) {
	for _, kind := range handleKinds {
		session := openDryRun(t, kind).Session(&gorm.Session{DryRun: true})
		handle := dbstore.NewHandle(session, kind)
		result := handle.Model(&handleRow{}).
			Where(dbstore.Contains(clause.Column{Name: "name", Table: "dbstore_handle_rows"}, "a!%b_c")).
			Find(&[]handleRow{})
		if result.Error != nil {
			t.Fatalf("%s：生成语句失败: %v", kind, result.Error)
		}
		if len(result.Statement.Vars) != 1 || result.Statement.Vars[0] != "%a!!!%b!_c%" {
			t.Errorf("%s：Contains 绑定的参数 = %#v, want 转义后的模式", kind, result.Statement.Vars)
		}
	}
}

// TestExprUnwrapsHandleInVars Expr 的参数里的句柄换成它的 GORM 连接：作子查询时与 gorm.Expr 传入裸连接
// 生成的语句相同；裸连接上的子查询把列名经 ? 传入，与句柄给普通名字加引号的写法对应。
func TestExprUnwrapsHandleInVars(t *testing.T) {
	for _, kind := range handleKinds {
		session := openDryRun(t, kind).Session(&gorm.Session{DryRun: true})
		handle := dbstore.NewHandle(session, kind)
		bareSub := session.Table("dbstore_handle_rows").Select("?", clause.Column{Name: "id"}).Where("key = ?", "a")
		handleSub := handle.Table("dbstore_handle_rows").Select("id").Where("key = ?", "a")

		wantSQL, wantVars := buildStatement(t, session.Table("dbstore_handle_rows").Where(gorm.Expr("EXISTS (?)", bareSub)))
		gotSQL, gotVars := buildStatement(t, handle.Table("dbstore_handle_rows").Where(dbstore.Expr("EXISTS (?)", handleSub)).DB)
		if gotSQL != wantSQL || !reflect.DeepEqual(gotVars, wantVars) {
			t.Errorf("%s：dbstore.Expr 里的句柄没有换成 GORM 连接：\n got %s %#v\nwant %s %#v", kind, gotSQL, gotVars, wantSQL, wantVars)
		}
	}
}
