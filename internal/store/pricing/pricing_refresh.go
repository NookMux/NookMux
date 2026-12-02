package pricingstore

// RefreshPricing 立即按数据库重新加载与定价相关的全部缓存：启动时用它加载定价缓存，模型元数据
// 的新增、修改、删除落库之后也用它换上最新的数据，不受 GetPricing 到期刷新与重试间隔的限制。
// 重新加载失败时保留现有缓存并返回带着原因的错误，由调用方决定如何处置。
func RefreshPricing() error {
	updatePricingLock.Lock()
	defer updatePricingLock.Unlock()

	return updatePricing()
}
