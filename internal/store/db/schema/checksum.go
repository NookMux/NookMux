package dbschema

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// ChecksumManifest 是脚本目录里校验和清单的文件名。清单每行登记一个脚本：<脚本的 SHA-256>、两个空格、
// 脚本相对脚本目录的路径，与 sha256sum 的输出格式相同。清单只增不改：新增脚本时追加一行。
const ChecksumManifest = "checksums.txt"

// VerifyChecksumManifest 比对 fsys 里的全部脚本与清单 manifest：每个脚本的 SHA-256 必须与清单里登记的
// 一致，每个脚本都必须登记，清单里登记的每个脚本都必须存在。任何一项不成立都返回错误，逐条列出问题。
// 已经发布的脚本被改写时在这里被发现，实例启动时的校验和比对是它的第二道防线。
func VerifyChecksumManifest(fsys fs.FS, manifest []byte) error {
	paths, err := listScriptFiles(fsys)
	if err != nil {
		return err
	}
	registered := make(map[string]string)
	for no, line := range strings.Split(strings.ReplaceAll(string(manifest), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || !checksumHex.MatchString(fields[0]) {
			return fmt.Errorf("校验和清单第 %d 行 %q 无法识别：每行写 <64 位十六进制的 SHA-256>、两个空格、脚本路径", no+1, line)
		}
		if _, dup := registered[fields[1]]; dup {
			return fmt.Errorf("校验和清单里脚本 %s 登记了两次", fields[1])
		}
		if !validScriptPath(fields[1]) {
			return fmt.Errorf("校验和清单第 %d 行的脚本路径 %s 不符合 <数据库种类>/<轨道>/<四位版本号>_<名称>.sql", no+1, fields[1])
		}
		registered[fields[1]] = fields[0]
	}
	var problems []string
	for _, p := range paths {
		want, ok := registered[p]
		if !ok {
			problems = append(problems, fmt.Sprintf("脚本 %s 没有登记在校验和清单里：新增脚本时在清单里追加它的一行", p))
			continue
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return fmt.Errorf("读取脚本 %s 失败: %w", p, err)
		}
		if got := checksumOf(data); got != want {
			problems = append(problems, fmt.Sprintf("脚本 %s 的 SHA-256 与清单不一致：清单里是 %s，文件是 %s。脚本入库之后不再修改，结构变更一律新增版本", p, want, got))
		}
	}
	registeredPaths := make([]string, 0, len(registered))
	for p := range registered {
		registeredPaths = append(registeredPaths, p)
	}
	slices.Sort(registeredPaths)
	for _, p := range registeredPaths {
		if !slices.Contains(paths, p) {
			problems = append(problems, fmt.Sprintf("校验和清单里登记的脚本 %s 不存在：清单只增不改，不移除已经登记的行", p))
		}
	}
	if len(problems) > 0 {
		return errors.New("脚本与校验和清单不一致：\n" + strings.Join(problems, "\n"))
	}
	return nil
}
