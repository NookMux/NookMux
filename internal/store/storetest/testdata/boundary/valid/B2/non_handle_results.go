package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// Get 与 Name 只对写法上能确认是句柄的接收者检查。沿调用链回溯接收者时只穿过句柄的链式方法，即
// *Handle 上声明的、结果仍是 *Handle 的方法：TimeBucket 与各收尾方法的结果不是句柄，其后的选择器
// 不能确认接收的是句柄。
func nonHandleResults(h *dbstore.Handle, out *[]int) {
	_ = h.TimeBucket(clause.Column{Name: "created_time"}, 86400, 0).Name
	_ = h.Find(out).Name()
}
