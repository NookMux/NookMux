package pricingstore

// 本文件把定价缓存的内部操作开放给外部测试包：走生产启动路径的 live 用例位于外部测试包，
// 需要让缓存到期、让重新加载的重试间隔过去。这些变量只在测试构建里存在。

// ResetPricingCache 清空定价相关的全部缓存与重新加载的时间记录，测试结束时再清一次。
var ResetPricingCache = resetPricingCache

// ExpirePricingCache 让定价缓存到期，下一次 GetPricing 会先按数据库重新加载。
var ExpirePricingCache = expirePricingCache

// ElapsePricingReloadRetry 让最近一次重新加载失败的时刻越过重试间隔，此后读到为空或过期缓存的请求
// 会重新按数据库加载。
var ElapsePricingReloadRetry = elapsePricingReloadRetry
