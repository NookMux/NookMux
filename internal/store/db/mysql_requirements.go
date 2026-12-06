package dbstore

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// mysqlMinimumVersion 是 NookMux 要求的 MySQL 最低版本：应用表与系统表的字符列按字节比较所用的排序规则
// mysqlRequiredCollation 从这个版本起提供。
const mysqlMinimumVersion = "8.0.17"

// mysqlRequiredCollation 是 MySQL 上应用表与系统表的字符列统一使用的排序规则，它按字节比较。
const mysqlRequiredCollation = "utf8mb4_0900_bin"

// mysqlVersionPrefix 匹配 VERSION() 开头的主版本、次版本与修订号：版本串里可以带着后缀（8.0.36、5.7.44-log、
// 8.0.34-commercial）。
var mysqlVersionPrefix = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

// checkMySQLServer 核对 db 所连的 MySQL 服务器满足 NookMux 的要求：版本不低于 mysqlMinimumVersion、不是 MariaDB，
// 并且提供排序规则 mysqlRequiredCollation。它在连接建立之后、执行任何迁移之前执行；不满足时返回写明要求与实际
// 取值的错误，由调用方关闭连接池。读取服务器的信息失败时同样返回错误：核对没有完成，不能当作满足要求。
func checkMySQLServer(db *gorm.DB) error {
	var version, comment string
	if err := db.Raw("SELECT VERSION(), @@version_comment").Row().Scan(&version, &comment); err != nil {
		return fmt.Errorf("读取 MySQL 服务器的版本失败: %w", err)
	}
	if err := checkMySQLServerInfo(version, comment); err != nil {
		return err
	}
	var offered int64
	if err := db.Raw("SELECT COUNT(*) FROM information_schema.COLLATIONS WHERE COLLATION_NAME = ?", mysqlRequiredCollation).
		Row().Scan(&offered); err != nil {
		return fmt.Errorf("确认 MySQL 服务器提供排序规则 %s 失败: %w", mysqlRequiredCollation, err)
	}
	if offered == 0 {
		return fmt.Errorf("MySQL 不提供排序规则 %s，NookMux 需要它来区分大小写；当前版本 %s", mysqlRequiredCollation, version)
	}
	return nil
}

// checkMySQLServerInfo 按 VERSION() 的结果 version 与 @@version_comment 的结果 comment 判定 MySQL 服务器是不是
// NookMux 支持的版本。版本取 version 开头的主版本、次版本与修订号与 mysqlMinimumVersion 比较，比较不了或者低于它
// 都报版本不满足要求；version 或 comment 里出现 MariaDB 时报不支持 MariaDB，它的版本号（例如 11.4）能通过版本比较，
// 所以单独判断。错误信息写出要求与当前的实际取值。
func checkMySQLServerInfo(version, comment string) error {
	if strings.Contains(strings.ToLower(version), "mariadb") || strings.Contains(strings.ToLower(comment), "mariadb") {
		return fmt.Errorf("不支持 MariaDB：NookMux 适配并验证的是 MySQL %s 及以上，当前 %s", mysqlMinimumVersion, version)
	}
	current, err := mysqlVersionNumbers(version)
	if err != nil || mysqlVersionLess(current, mysqlMinimum) {
		return fmt.Errorf("MySQL 版本不满足要求：需要 %s 及以上，当前 %s", mysqlMinimumVersion, version)
	}
	return nil
}

// mysqlMinimum 是 mysqlMinimumVersion 的主版本、次版本与修订号。
var mysqlMinimum = mysqlVersionNumbersOrPanic(mysqlMinimumVersion)

// mysqlVersionNumbersOrPanic 把 mysqlMinimumVersion 这样的常量拆成三个数字；常量写错时在初始化时暴露。
func mysqlVersionNumbersOrPanic(version string) [3]int {
	numbers, err := mysqlVersionNumbers(version)
	if err != nil {
		panic(err)
	}
	return numbers
}

// mysqlVersionNumbers 取出 version 开头的主版本、次版本与修订号；version 不是以这样三个数字开头时返回错误。
func mysqlVersionNumbers(version string) ([3]int, error) {
	var numbers [3]int
	match := mysqlVersionPrefix.FindStringSubmatch(version)
	if match == nil {
		return numbers, fmt.Errorf("版本 %q 的开头不是主版本.次版本.修订号", version)
	}
	for i := range numbers {
		n, err := strconv.Atoi(match[i+1])
		if err != nil {
			return numbers, fmt.Errorf("版本 %q 的第 %d 个数字读不出来: %w", version, i+1, err)
		}
		numbers[i] = n
	}
	return numbers, nil
}

// mysqlVersionLess 报告版本 a 是不是低于版本 b。
func mysqlVersionLess(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
