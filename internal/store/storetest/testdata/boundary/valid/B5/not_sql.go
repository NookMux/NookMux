// path: internal/httpapi/router/boundary_sample/not_sql.go
package sample

type engine struct{}

type pipeline struct{}

func (e *engine) Group(relativePath string) *engine { return e }

func (p *pipeline) Exec(args ...any) error { return nil }

// alias 是 engine 的类型别名，generic 的类型参数的约束不是句柄或 GORM 连接。
type alias = *engine

func generic[T *engine](router T) *engine { return router }

// 路由分组与缓存管道上的同名方法不是 SQL：接收者不是句柄或 GORM 连接，不受 B5 约束；接收者的类型别名或
// 类型参数指向别的类型时一样。
func routes(router *engine, pipe *pipeline) {
	user := router.Group("/api/user")
	_ = user.Group("/token")
	_ = pipe.Exec("/api/token")
	aliased := alias(router)
	_ = aliased.Group("/api/log")
	_ = generic[alias](aliased).Group("/api/token")
}
