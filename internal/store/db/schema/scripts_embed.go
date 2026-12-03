package dbschema

import "embed"

// ScriptFS 内嵌正式脚本目录 sql/ 下的全部脚本，脚本按数据库种类与轨道分目录，内容按原始字节参与校验和计算。
//
//go:embed sql/*/*/*.sql
var ScriptFS embed.FS
