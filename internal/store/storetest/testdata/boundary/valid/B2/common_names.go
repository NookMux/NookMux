package sample

// Get 与 Name 在非数据库类型上也很常见：这两个禁用名字只对写法上能确认是句柄的接收者检查。
type vendor struct {
	Name string
}

type configManager struct{}

func (configManager) Get(key string) string { return "" }

var manager struct{ GlobalConfig configManager }

func unrelatedToDatabase(v vendor, parts []string) string {
	_ = v.Name
	return manager.GlobalConfig.Get(parts[0])
}
