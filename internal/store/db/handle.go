package dbstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"unicode"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ConnPool 是句柄底层连接池的类型，等同 GORM 的连接池接口：准备语句、执行语句、查询。句柄上的每条语句都经
// 它的连接池执行。要把语句固定在一条连接上执行的包不必导入 GORM：自己声明的类型实现这个接口，再交给句柄的
// 连接池即可；需要句柄上的 Transaction 能用的时候，同一个类型再声明
// BeginTx(context.Context, *sql.TxOptions) (ConnPool, error)，GORM 据它在句柄的 Transaction 里开始事务，并把
// BeginTx 返回的连接池交给事务回调里的句柄。
type ConnPool = gorm.ConnPool

// Handle 是一个数据库句柄：连接与它的方言绑在一起。主库与日志库各有一个。
//
// 句柄上的链式方法与 GORM 的同名方法签名相同，返回的仍是带同一方言的句柄。Select 与 Distinct 的实参都是
// 普通名字时，查询语句里的列名由方言加引号；Group 更严：每个参数是一个列名、一个 clause.Column 或句柄
// TimeBucket 的结果。创建、查询、更新、删除这些执行方法照常在内嵌的 GORM 连接上调用，返回的 *gorm.DB
// 只用来取 Error 与 RowsAffected。
type Handle struct {
	*gorm.DB
	Dialect dialect.Dialect
}

// DB 是主库句柄，LOG_DB 是日志库句柄。LOG_SQL_DSN 为空时二者是同一个指针。
var DB, LOG_DB *Handle

// opengaussDriverName 是 openGauss 官方驱动的名字。openGauss 复用 GORM 的 postgres 方言，
// 由 postgres 方言配置里的驱动名与 PostgreSQL 区分。
const opengaussDriverName = "opengauss"

// NewHandle 给一个已打开的 GORM 连接绑定方言，供测试与工具使用。方言一律显式给出；
// kind 不认识时 panic（编程错误）。
func NewHandle(db *gorm.DB, kind dialect.Kind) *Handle {
	d, err := dialect.For(kind)
	if err != nil {
		panic(fmt.Sprintf("dbstore: 不支持的数据库种类 %q", string(kind)))
	}
	return &Handle{DB: db, Dialect: d}
}

// Kind 返回本句柄连接的数据库种类。
func (h *Handle) Kind() dialect.Kind {
	return h.Dialect.Kind()
}

// bind 返回包着 tx、带本句柄方言的新句柄。
func (h *Handle) bind(tx *gorm.DB) *Handle {
	return &Handle{DB: tx, Dialect: h.Dialect}
}

// gormDB 返回句柄底层的 GORM 句柄；句柄为空时返回 nil，由内部函数按空句柄报错。
func (h *Handle) gormDB() *gorm.DB {
	if h == nil {
		return nil
	}
	return h.DB
}

// kindOf 返回 GORM 连接实际使用的数据库种类；驱动不是六种受支持数据库之一时 ok 为 false。
func kindOf(db *gorm.DB) (dialect.Kind, bool) {
	switch d := db.Dialector.(type) {
	case *postgres.Dialector:
		if d.Config.DriverName == opengaussDriverName {
			return dialect.OpenGauss, true
		}
	case postgres.Dialector:
		if d.Config.DriverName == opengaussDriverName {
			return dialect.OpenGauss, true
		}
	}
	switch db.Dialector.Name() {
	case string(dialect.SQLite):
		return dialect.SQLite, true
	case string(dialect.MySQL):
		return dialect.MySQL, true
	case string(dialect.PostgreSQL):
		return dialect.PostgreSQL, true
	case string(dialect.Kingbase):
		return dialect.Kingbase, true
	case "dm":
		return dialect.Dameng, true
	}
	return "", false
}

// Bind 把本句柄的方言绑到派生的 GORM 连接 tx 上，用于同时存在两个库的连接的地方（跨库拷贝）。
// tx 的驱动与本句柄的方言不一致时 panic：绑错必须立刻暴露。
func (h *Handle) Bind(tx *gorm.DB) *Handle {
	kind, ok := kindOf(tx)
	if !ok {
		panic(fmt.Sprintf("dbstore: 不能把 %s 的方言绑到不受支持的驱动 %q 的连接上", h.Dialect.Kind(), tx.Dialector.Name()))
	}
	if kind != h.Dialect.Kind() {
		panic(fmt.Sprintf("dbstore: 不能把 %s 的方言绑到 %s 驱动的连接上", h.Dialect.Kind(), kind))
	}
	return h.bind(tx)
}

// SQLDB 返回本句柄的连接池。内嵌字段名 DB 遮蔽了 GORM 的 DB() 方法，取连接池一律经它。
func (h *Handle) SQLDB() (*sql.DB, error) {
	return h.DB.DB()
}

// Close 关闭本句柄的连接池。
func (h *Handle) Close() error {
	return closeDB(h.DB)
}

// Transaction 在一个事务里执行 fc，传入事务句柄，它带有与本句柄相同的方言。
// fc 返回错误或 panic 即回滚；嵌套调用使用保存点。上下文、PrepareStmt 等会话设置照常带过去。
func (h *Handle) Transaction(fc func(tx *Handle) error, opts ...*sql.TxOptions) error {
	return h.DB.Transaction(func(tx *gorm.DB) error {
		return fc(h.Bind(tx))
	}, opts...)
}

// unwrap 把 args 里的句柄换成它们内嵌的 GORM 连接：句柄作子查询传给条件、选列、表名等位置时，
// GORM 只认 *gorm.DB。args 里没有句柄时原样返回。
func unwrap(args []any) []any {
	for i, arg := range args {
		if _, ok := arg.(*Handle); !ok {
			continue
		}
		unwrapped := make([]any, len(args))
		copy(unwrapped, args)
		for j := i; j < len(unwrapped); j++ {
			if handle, ok := unwrapped[j].(*Handle); ok {
				unwrapped[j] = handle.DB
			}
		}
		return unwrapped
	}
	return args
}

// unwrapQuery 是 unwrap 对单个条件的用法：句柄作为子查询条件时取出它的 GORM 连接。
func unwrapQuery(query any) any {
	if handle, ok := query.(*Handle); ok {
		return handle.DB
	}
	return query
}

// Model 指定后续操作所用的模型。
func (h *Handle) Model(value any) *Handle {
	return h.bind(h.DB.Model(value))
}

// Table 指定后续操作所用的表。
func (h *Handle) Table(name string, args ...any) *Handle {
	return h.bind(h.DB.Table(name, unwrap(args)...))
}

// Distinct 查询时去重；带参数时同时指定查询的列，参数的写法与 Select 相同。
func (h *Handle) Distinct(args ...any) *Handle {
	return h.bind(quotePlainColumns(h.DB.Distinct(unwrap(args)...)))
}

// Select 指定查询、创建、更新所用的列。实参是一个普通名字的 string，或由 string 与 []string 组成且每一个都是
// 一个普通名字时（如 Select("id", "name")），查询语句里的这些列名由方言加引号。带 ? 的写法与其它实参
// 照原样交给 GORM：模型字段的 Go 名字（如 Select("Username")）在语句解析到模型时由 GORM 取字段的列名。
func (h *Handle) Select(query any, args ...any) *Handle {
	return h.bind(quotePlainColumns(h.DB.Select(query, unwrap(args)...)))
}

// quotePlainColumns 在 GORM 连接 tx 选出的列全部是普通名字时，给它的语句换上列名由方言加引号的 SELECT 子句。
// 选出的列里有表达式或一个列都没有时原样返回 tx；SELECT 子句已经写成表达式时（带参数的 Select，如
// Select("?, COUNT(*)", column)）同样原样返回，表达式优先于语句的 Selects。创建、更新语句写入的列照常取自
// 语句的 Selects。
func quotePlainColumns(tx *gorm.DB) *gorm.DB {
	columns := make([]clause.Column, 0, len(tx.Statement.Selects))
	for _, name := range tx.Statement.Selects {
		if !isPlainName(name) {
			return tx
		}
		columns = append(columns, clause.Column{Name: name})
	}
	if len(columns) == 0 {
		return tx
	}
	if selectClause, ok := tx.Statement.Clauses["SELECT"]; ok && selectClause.Expression != nil {
		if _, plain := selectClause.Expression.(clause.Select); !plain {
			return tx
		}
	}
	tx.Statement.Clauses["SELECT"] = clause.Clause{
		Name:       "SELECT",
		Expression: clause.Select{Distinct: tx.Statement.Distinct, Columns: columns},
	}
	return tx
}

// Omit 指定创建、更新、查询时忽略的列。
func (h *Handle) Omit(columns ...string) *Handle {
	return h.bind(h.DB.Omit(columns...))
}

// Where 追加条件，多个条件之间按 AND 合并。
func (h *Handle) Where(query any, args ...any) *Handle {
	return h.bind(h.DB.Where(unwrapQuery(query), unwrap(args)...))
}

// Not 追加取反的条件。
func (h *Handle) Not(query any, args ...any) *Handle {
	return h.bind(h.DB.Not(unwrapQuery(query), unwrap(args)...))
}

// Or 追加与已有条件按 OR 合并的条件。
func (h *Handle) Or(query any, args ...any) *Handle {
	return h.bind(h.DB.Or(unwrapQuery(query), unwrap(args)...))
}

// Joins 指定连接条件。
func (h *Handle) Joins(query string, args ...any) *Handle {
	return h.bind(h.DB.Joins(query, unwrap(args)...))
}

// Having 追加分组后的筛选条件。
func (h *Handle) Having(query any, args ...any) *Handle {
	return h.bind(h.DB.Having(unwrapQuery(query), unwrap(args)...))
}

// Order 追加排序项：字符串按原文写出，clause.OrderByColumn 按列引用；多个排序项就追加多次。
func (h *Handle) Order(value any) *Handle {
	return h.bind(h.DB.Order(value))
}

// Limit 限制返回的行数；-1 取消限制。
func (h *Handle) Limit(limit int) *Handle {
	return h.bind(h.DB.Limit(limit))
}

// Offset 跳过前面的行数；-1 取消。
func (h *Handle) Offset(offset int) *Handle {
	return h.bind(h.DB.Offset(offset))
}

// Unscoped 让后续操作包含已软删除的行，删除时也不再改成软删除。
func (h *Handle) Unscoped() *Handle {
	return h.bind(h.DB.Unscoped())
}

// Clauses 追加子句。
func (h *Handle) Clauses(conds ...clause.Expression) *Handle {
	return h.bind(h.DB.Clauses(conds...))
}

// WithContext 给后续的语句换上下文。
func (h *Handle) WithContext(ctx context.Context) *Handle {
	return h.bind(h.DB.WithContext(ctx))
}

// Session 按配置派生新的会话。
func (h *Handle) Session(config *gorm.Session) *Handle {
	return h.bind(h.DB.Session(config))
}

// Debug 让后续的语句以 Info 级别记录 SQL。
func (h *Handle) Debug() *Handle {
	return h.bind(h.DB.Debug())
}

// Group 按给定列分组。每个参数是一个列名（字符串）、普通 clause.Column（保留字列用它），
// 或句柄 TimeBucket 的结果（原始列表达式）；其它形态在返回的句柄上报错，不触库。
func (h *Handle) Group(columns ...any) *Handle {
	// 不带参数的 Clauses 只取出下一次链式调用所在的连接实例，与 GORM 各链式方法的第一步相同。
	tx := h.DB.Clauses()
	grouped := make([]clause.Column, 0, len(columns))
	for _, column := range columns {
		switch c := column.(type) {
		case string:
			if !isPlainIdentifier(c) {
				_ = tx.AddError(fmt.Errorf("Group 的列 %q 不是单个普通标识符：每个参数给一个列名，表达式用句柄 TimeBucket 的结果，保留字列用 clause.Column", c))
				return h.bind(tx)
			}
			grouped = append(grouped, clause.Column{Name: c})
		case clause.Column:
			grouped = append(grouped, c)
		default:
			_ = tx.AddError(fmt.Errorf("Group 不接受 %T 类型的参数：每个参数给一个列名、clause.Column 或句柄 TimeBucket 的结果", column))
			return h.bind(tx)
		}
	}
	if len(grouped) == 0 {
		_ = tx.AddError(errors.New("Group 需要至少一个列"))
		return h.bind(tx)
	}
	tx.Statement.AddClause(clause.GroupBy{Columns: grouped})
	return h.bind(tx)
}

// isPlainName 判断 name 是不是单个普通名字：由小写字母、数字与下划线组成，不以数字开头（如 id、user_id）。
// 模型字段的 Go 名字带有大写字母，不是普通名字。
func isPlainName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r == '_':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// isPlainIdentifier 判断 name 是不是单个普通标识符：非空，只由字母、数字、下划线组成。
func isPlainIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' {
			return false
		}
	}
	return true
}
