package dbmigrate

// backfillLogColumns 回填历史日志，按依赖顺序分三步：先把 Other JSON 里的客户端请求头写入专用
// 列，再依据这三个请求头识别客户端平台，最后补写渠道名快照。每一步各自由主库 options 表里的
// 一次性迁移标记控制只完整执行一次。任何一步出错即返回错误，由 InitLogDB 终止启动：出错的
// 这一步与排在它后面的步骤都不留标记，下次启动重跑。
func backfillLogColumns() error {
	if err := backfillLogClientHeaderColumns(); err != nil {
		return err
	}
	if err := backfillLogPlatforms(); err != nil {
		return err
	}
	return backfillLogChannelNames()
}
