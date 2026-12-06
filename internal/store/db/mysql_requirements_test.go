package dbstore

import "testing"

// TestCheckMySQLServerInfo 按服务器的版本串与 version_comment 判定它是不是 NookMux 支持的 MySQL：版本取开头的三个
// 数字与 8.0.17 比较，带后缀的版本串同样取开头的三个数字；MariaDB 的版本号能通过比较，单独按版本串或 version_comment
// 里的 MariaDB 判定；读不出三个数字的版本串按不满足要求处理。错误信息写出要求与当前的实际取值。
func TestCheckMySQLServerInfo(t *testing.T) {
	cases := []struct {
		name    string
		version string
		comment string
		want    string
	}{
		{"下限版本", "8.0.17", "MySQL Community Server - GPL", ""},
		{"修订号低于下限", "8.0.16", "MySQL Community Server - GPL", "MySQL 版本不满足要求：需要 8.0.17 及以上，当前 8.0.16"},
		{"次版本更高", "8.4.13", "MySQL Community Server - GPL", ""},
		{"带后缀的旧版本", "5.7.44-log", "MySQL Community Server (GPL)", "MySQL 版本不满足要求：需要 8.0.17 及以上，当前 5.7.44-log"},
		{"带后缀的新版本", "8.0.34-commercial", "MySQL Enterprise Server - Commercial", ""},
		{"版本串里写明 MariaDB", "11.4.2-MariaDB", "MariaDB Server",
			"不支持 MariaDB：NookMux 适配并验证的是 MySQL 8.0.17 及以上，当前 11.4.2-MariaDB"},
		{"只有 version_comment 里写明 MariaDB", "11.4.2", "mariadb.org binary distribution",
			"不支持 MariaDB：NookMux 适配并验证的是 MySQL 8.0.17 及以上，当前 11.4.2"},
		{"版本串只有两个数字", "8.0", "MySQL Community Server - GPL", "MySQL 版本不满足要求：需要 8.0.17 及以上，当前 8.0"},
		{"版本串为空", "", "", "MySQL 版本不满足要求：需要 8.0.17 及以上，当前 "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkMySQLServerInfo(c.version, c.comment)
			if c.want == "" {
				if err != nil {
					t.Fatalf("版本 %q（%s）报错 %v, want 支持", c.version, c.comment, err)
				}
				return
			}
			if err == nil || err.Error() != c.want {
				t.Fatalf("版本 %q（%s）的报错 = %v, want %q", c.version, c.comment, err, c.want)
			}
		})
	}
}
