// path: internal/httpapi/router/boundary_sample/not_sql.go
package sample

type engine struct{}

type pipeline struct{}

func (e *engine) Group(relativePath string) *engine { return e }

func (p *pipeline) Exec(args ...any) error { return nil }

// 路由分组与缓存管道上的同名方法不是 SQL：接收者不是句柄或 GORM 连接，不受 B5 约束。
func routes(router *engine, pipe *pipeline) {
	user := router.Group("/api/user")
	_ = user.Group("/token")
	_ = pipe.Exec("/api/token")
}
