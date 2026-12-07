package dbschema

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// statementMarker 是脚本里开始一条语句的标记行：单独一行的 -- @statement。
const statementMarker = "-- @statement"

// kindDirs 把六个数据库种类映射到各自的脚本目录名。
var kindDirs = map[dialect.Kind]string{
	dialect.SQLite:     "sqlite",
	dialect.MySQL:      "mysql",
	dialect.PostgreSQL: "postgres",
	dialect.OpenGauss:  "opengauss",
	dialect.Kingbase:   "kingbase",
	dialect.Dameng:     "dameng",
}

// kindDirNames 按固定顺序列出全部数据库种类目录名。
var kindDirNames = []string{kindDirs[dialect.SQLite], kindDirs[dialect.MySQL], kindDirs[dialect.PostgreSQL], kindDirs[dialect.OpenGauss], kindDirs[dialect.Kingbase], kindDirs[dialect.Dameng]}

// allKinds 按固定顺序列出全部数据库种类。
var allKinds = []dialect.Kind{dialect.SQLite, dialect.MySQL, dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase, dialect.Dameng}

// familyDir 返回 kind 所属方言家族的目录名。PostgreSQL、openGauss、金仓共用 postgres 目录，其余三种
// 各自是一个家族。
func familyDir(kind dialect.Kind) string {
	if kind == dialect.OpenGauss || kind == dialect.Kingbase {
		return kindDirs[dialect.PostgreSQL]
	}
	return kindDirs[kind]
}

// scriptFileRE 匹配脚本文件名：四位版本号、下划线、名称、.sql。
var scriptFileRE = regexp.MustCompile(`^(\d{4})_([a-z][a-z0-9_]*)\.sql$`)

// versionName 匹配版本名称：以小写字母开头，只含小写字母、数字与下划线。
var versionName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Script 是某个数据库种类、某条轨道上实际执行的一个 SQL 脚本。
type Script struct {
	// Track 是脚本所在的轨道。
	Track Track
	// Version 是版本号。
	Version int
	// Name 是版本名称，与文件名里的名称相同。
	Name string
	// Dir 是脚本所在的目录名：自己的数据库种类目录，或者它回退到的方言家族目录。
	Dir string
	// Path 是脚本在脚本文件系统里的路径。
	Path string
	// Checksum 是脚本原始内容的 SHA-256，十六进制小写。
	Checksum string
	// RollbackSafe 是脚本里 -- @rollback_safe 声明的值。
	RollbackSafe bool
	// Only 是 -- @only 声明的只对它执行这个脚本的数据库种类；没有声明时为 nil，对全部数据库执行。
	Only []dialect.Kind
	// StatementTimeout 是 -- @statement_timeout 声明的这个版本里每条语句的执行时限，只在 openGauss 上生效；没有声明
	// 时为 0，语句受执行器设置的时限约束。
	StatementTimeout time.Duration
	// ForeignKeyChecksOff 表示脚本声明了 -- @foreign_key_checks off。MySQL 上执行器按它在执行这个脚本期间关闭执行
	// 迁移语句的连接上的外键检查，脚本结束时恢复。这个声明只能写在 mysql 目录的脚本里（见 scriptDeclarations 的
	// check）：SQLite 上整次迁移期间外键检查本来就是关闭的，与声明无关。
	ForeignKeyChecksOff bool

	// blocks 是按标记行切分出的语句块原文，templates 是各个语句块解析成的模板。
	blocks    []string
	templates []*template.Template
}

// appliesTo 报告这个脚本对 kind 这个数据库执行：声明了 -- @only 时只对列出的数据库种类执行，其余数据库不执行
// 脚本、直接把这个版本记为已应用。
func (s *Script) appliesTo(kind dialect.Kind) bool {
	return s.Only == nil || slices.Contains(s.Only, kind)
}

// Statements 返回脚本里的语句块个数。
func (s *Script) Statements() int {
	return len(s.blocks)
}

// Scripts 是从一个文件系统里读取并核对过的全部脚本。
type Scripts struct {
	scripts map[dialect.Kind]map[Track][]*Script
}

// Script 返回 kind 这个数据库在 track 这条轨道上实际执行的版本号为 number 的脚本，没有时返回 nil。
func (l *Scripts) Script(kind dialect.Kind, track Track, number int) *Script {
	for _, s := range l.scripts[kind][track] {
		if s.Version == number {
			return s
		}
	}
	return nil
}

// listScriptFiles 列出 fsys 里全部 .sql 文件并核对它们的位置与文件名：路径必须是
// <数据库种类目录>/<轨道目录>/<四位版本号>_<名称>.sql。目录里其余扩展名的文件不参与。
func listScriptFiles(fsys fs.FS) ([]string, error) {
	var paths []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".sql") {
			return nil
		}
		if !validScriptPath(p) {
			return fmt.Errorf("脚本 %s 的路径不符合 <数据库种类>/<轨道>/<四位版本号>_<名称>.sql：数据库种类目录取 sqlite、mysql、postgres、opengauss、kingbase、dameng，轨道目录取 main、log，名称以小写字母开头，只含小写字母、数字与下划线", p)
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	return paths, nil
}

// validScriptPath 报告 p 是否符合 <数据库种类目录>/<轨道目录>/<四位版本号>_<名称>.sql 的形式。
func validScriptPath(p string) bool {
	dir, trackDir, file := splitScriptPath(p)
	return slices.Contains(kindDirNames, dir) && (trackDir == string(TrackMain) || trackDir == string(TrackLog)) &&
		scriptFileRE.MatchString(file)
}

// splitScriptPath 把脚本路径切成目录名、轨道目录名与文件名三段。
func splitScriptPath(p string) (string, string, string) {
	parts := strings.Split(path.Clean(p), "/")
	if len(parts) != 3 {
		return "", "", parts[len(parts)-1]
	}
	return parts[0], parts[1], parts[2]
}

// LoadScripts 从 fsys 读取全部脚本并做加载时的核对：回车字符、文件名、文件头的声明（取值，以及只对部分数据库生效的
// 声明是否写在它能生效的数据库的目录里）、按标记行切分、模板写法的白名单（按语法树核对，对全部版本执行），以及
// 版本 2 起的语句块的可重复执行核对与破坏性语句和 rollback_safe 声明的核对。读取之后为六个数据库种类各解析出实际执行的脚本序列（种类目录里没有的脚本取方言家族目录里的那
// 一份），并核对同一个版本号在各个目录里的名称相同，opengauss、kingbase 目录里的每个脚本在 postgres 目录里都有
// 同一个版本的脚本且 rollback_safe 与 -- @only 的声明相同。任何一项不成立都返回错误，错误里写明脚本与位置。
func LoadScripts(fsys fs.FS) (*Scripts, error) {
	paths, err := listScriptFiles(fsys)
	if err != nil {
		return nil, err
	}
	byDirTrack := make(map[string][]*Script)
	for _, p := range paths {
		script, err := parseScript(fsys, p)
		if err != nil {
			return nil, err
		}
		dir, trackDir, _ := splitScriptPath(p)
		key := dir + "/" + trackDir
		for _, other := range byDirTrack[key] {
			if other.Version == script.Version {
				return nil, fmt.Errorf("目录 %s 下版本 %d 有两个脚本：%s 与 %s", key, script.Version, other.Path, p)
			}
		}
		byDirTrack[key] = append(byDirTrack[key], script)
	}
	loaded := &Scripts{scripts: make(map[dialect.Kind]map[Track][]*Script, len(allKinds))}
	for _, kind := range allKinds {
		perTrack := make(map[Track][]*Script, len(tracks))
		for _, track := range tracks {
			trackDir := string(track)
			// 种类目录里的脚本覆盖方言家族目录里的同版本脚本。
			resolved := make(map[int]*Script)
			for _, dir := range []string{familyDir(kind), kindDirs[kind]} {
				for _, s := range byDirTrack[dir+"/"+trackDir] {
					resolved[s.Version] = s
				}
			}
			numbers := make([]int, 0, len(resolved))
			for number := range resolved {
				numbers = append(numbers, number)
			}
			slices.Sort(numbers)
			list := make([]*Script, 0, len(numbers))
			for _, number := range numbers {
				list = append(list, resolved[number])
			}
			perTrack[track] = list
		}
		loaded.scripts[kind] = perTrack
	}
	for _, track := range tracks {
		names := map[int]string{}
		for _, kind := range allKinds {
			for _, s := range loaded.scripts[kind][track] {
				if name, seen := names[s.Version]; seen && name != s.Name {
					return nil, fmt.Errorf("轨道 %s 的版本 %d 在各个数据库上的名称不同：%s 与 %s（%s）", track, s.Version, name, s.Name, s.Path)
				}
				names[s.Version] = s.Name
			}
		}
		if err := checkFamilyOverrides(byDirTrack, track); err != nil {
			return nil, err
		}
	}
	return loaded, nil
}

// checkFamilyOverrides 核对 opengauss、kingbase 目录里的脚本：它们是 postgres 目录里同一个版本的脚本在该数据库上的
// 替代，postgres 目录里必须有同一个版本的脚本，两者声明的 rollback_safe 与 -- @only 相同。statement_timeout 的声明
// 可以不同：它只在 openGauss 上生效。
func checkFamilyOverrides(byDirTrack map[string][]*Script, track Track) error {
	base := byDirTrack[kindDirs[dialect.PostgreSQL]+"/"+string(track)]
	for _, dir := range []string{kindDirs[dialect.OpenGauss], kindDirs[dialect.Kingbase]} {
		for _, s := range byDirTrack[dir+"/"+string(track)] {
			var replaced *Script
			for _, b := range base {
				if b.Version == s.Version {
					replaced = b
				}
			}
			switch {
			case replaced == nil:
				return fmt.Errorf("脚本 %s 在 postgres 目录里没有同一个版本的脚本：opengauss、kingbase 目录里的脚本代替 postgres 目录里同一个版本的脚本，postgres 目录里必须先有它", s.Path)
			case replaced.RollbackSafe != s.RollbackSafe:
				return fmt.Errorf("脚本 %s 与它代替的脚本 %s 声明的 rollback_safe 不同（%v 与 %v）：同一个版本在三个数据库上实际生效的脚本必须做相同的声明", s.Path, replaced.Path, s.RollbackSafe, replaced.RollbackSafe)
			case !sameKinds(replaced.Only, s.Only):
				return fmt.Errorf("脚本 %s 与它代替的脚本 %s 声明的 -- @only 不同：同一个版本在三个数据库上实际生效的脚本必须对相同的数据库种类执行", s.Path, replaced.Path)
			}
		}
	}
	return nil
}

// sameKinds 报告两个数据库种类清单是否包含相同的种类（不计先后）。清单里的种类没有重复，长度相同时逐个核对。
func sameKinds(a, b []dialect.Kind) bool {
	if len(a) != len(b) {
		return false
	}
	for _, kind := range a {
		if !slices.Contains(b, kind) {
			return false
		}
	}
	return true
}

// parseScript 读取并核对一个脚本文件。文件头的声明与模板写法的白名单对全部版本核对；可重复执行的核对与破坏性
// 语句对 rollback_safe 声明的核对只对版本 2 起的脚本执行，版本 1 的语句保持启动迁移发出的原文。只有文件头的脚本
// 没有语句，执行它时只写入版本行。
func parseScript(fsys fs.FS, p string) (*Script, error) {
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return nil, fmt.Errorf("读取脚本 %s 失败: %w", p, err)
	}
	if bytes.ContainsRune(data, '\r') {
		return nil, fmt.Errorf("脚本 %s 里含有回车字符：脚本文件必须用 LF 换行", p)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("脚本 %s 不是合法的 UTF-8 文本", p)
	}
	dir, trackDir, file := splitScriptPath(p)
	parts := scriptFileRE.FindStringSubmatch(file)
	number, _ := strconv.Atoi(parts[1])
	script := &Script{
		Track: Track(trackDir), Version: number, Name: parts[2], Dir: dir, Path: p,
		Checksum: checksumOf(data),
	}
	if number == 0 {
		return nil, fmt.Errorf("脚本 %s 的版本号是 0：版本号必须从 1 起", p)
	}
	header, blocks, err := splitScript(string(data), p)
	if err != nil {
		return nil, err
	}
	decl, err := parseScriptHeader(p, header)
	if err != nil {
		return nil, err
	}
	if err := decl.check(p, script); err != nil {
		return nil, err
	}
	script.RollbackSafe = decl.rollbackSafe == RollbackSafeYes
	script.Only, script.StatementTimeout, script.ForeignKeyChecksOff = decl.only, decl.statementTimeout, decl.foreignKeyChecksOff
	script.blocks = blocks
	script.templates = make([]*template.Template, len(blocks))
	for i, block := range blocks {
		if err := checkBlockActions(block); err != nil {
			return nil, fmt.Errorf("脚本 %s 的第 %d 个语句块：%v", p, i+1, err)
		}
		tpl, err := template.New(fmt.Sprintf("%s#%d", p, i+1)).Funcs(parseGuardFuncs()).Parse(block)
		if err != nil {
			return nil, fmt.Errorf("脚本 %s 的第 %d 个语句块不是合法的模板: %v", p, i+1, err)
		}
		script.templates[i] = tpl
	}
	for i, tpl := range script.templates {
		if _, err := inspectBlock(tpl); err != nil {
			return nil, fmt.Errorf("脚本 %s 的第 %d 个语句块：%v", p, i+1, err)
		}
	}
	if number >= 2 {
		var statements []checkedStatement
		for i, tpl := range script.templates {
			found, err := checkBlock(tpl, dir)
			if err != nil {
				return nil, fmt.Errorf("脚本 %s 的第 %d 个语句块：%v", p, i+1, err)
			}
			statements = append(statements, found...)
		}
		if len(statements) > 0 {
			if err := checkRollbackSafeDeclaration(script, statements); err != nil {
				return nil, err
			}
		}
	}
	return script, nil
}

// checksumOf 返回 data 的 SHA-256，十六进制小写。
func checksumOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// splitScript 按标记行把脚本的原文切分成语句块：以顶格、单独一行的 -- @statement 开始一条语句，到
// 下一条标记或文件末尾结束。第一个标记行之前的文本是文件头，只交给 parseScriptHeader 核对。声明写在标记行之后
// 时报错。
func splitScript(text string, p string) (header []string, blocks []string, err error) {
	var current strings.Builder
	inBlock := false
	flush := func() {
		if inBlock {
			blocks = append(blocks, current.String())
			current.Reset()
		}
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.TrimRight(line, " \t") == statementMarker {
			flush()
			inBlock = true
			continue
		}
		if inBlock {
			if trimmed != statementMarker && strings.HasPrefix(trimmed, "-- @") {
				return nil, nil, fmt.Errorf("脚本 %s 的标记行之后出现了声明 %q：声明只能写在第一个标记行之前", p, trimmed)
			}
			current.WriteString(line)
			current.WriteByte('\n')
			continue
		}
		header = append(header, line)
	}
	flush()
	return header, blocks, nil
}

// scriptDeclarations 是脚本文件头里的声明。
type scriptDeclarations struct {
	// rollbackSafe 是 -- @rollback_safe 的取值。
	rollbackSafe RollbackSafe
	// only 是 -- @only 列出的数据库种类；没有声明时为 nil。
	only []dialect.Kind
	// statementTimeout 是 -- @statement_timeout 的取值；没有声明时为 0。
	statementTimeout time.Duration
	// foreignKeyChecksOff 表示声明了 -- @foreign_key_checks off。
	foreignKeyChecksOff bool
}

// declarationNames 是文件头里可以声明的四项。
var declarationNames = []string{"@rollback_safe", "@only", "@statement_timeout", "@foreign_key_checks"}

// maxStatementTimeout 是 -- @statement_timeout 可以声明的最大时限。
const maxStatementTimeout = 60 * time.Minute

// parseScriptHeader 核对脚本第一个标记行之前的文本：只允许空行、行注释与四项声明（-- @rollback_safe、-- @only、
// -- @statement_timeout、-- @foreign_key_checks），每一项最多声明一次，rollback_safe 必须声明一次，取值由各自的
// 解析函数核对。行注释的写法与语句块里的相同，由 dashCommentTouchesText 在裁剪空白之前的行上判断（与语句块里的
// 判断完全一致）：-- 的后面是空白（空格、制表符都算）或者行尾。
func parseScriptHeader(p string, header []string) (scriptDeclarations, error) {
	var decl scriptDeclarations
	seen := map[string]bool{}
	for _, line := range header {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(trimmed, "--") {
			return decl, fmt.Errorf("脚本 %s 的第一个标记行之前只能有注释与声明，这里是 %q", p, trimmed)
		}
		if dashCommentTouchesText(line, strings.Index(line, "--")) {
			return decl, fmt.Errorf("脚本 %s 的第一个标记行之前的注释 %q：%w", p, trimmed, errDashComment)
		}
		body := strings.TrimSpace(strings.TrimPrefix(trimmed, "--"))
		if !strings.HasPrefix(body, "@") {
			continue
		}
		// 声明的名字与取值之间隔着空白：空格、制表符都可以，取值前后的空白不算取值的一部分。
		name, value := body, ""
		if at := strings.IndexFunc(body, unicode.IsSpace); at >= 0 {
			name, value = body[:at], strings.TrimSpace(body[at:])
		}
		if !slices.Contains(declarationNames, name) {
			return decl, fmt.Errorf("脚本 %s 的声明 %q 无法识别：文件头只认识 -- @rollback_safe、-- @only、-- @statement_timeout 与 -- @foreign_key_checks", p, trimmed)
		}
		if seen[name] {
			return decl, fmt.Errorf("脚本 %s 重复声明了 %s", p, name[1:])
		}
		seen[name] = true
		var err error
		switch name {
		case "@rollback_safe":
			err = parseRollbackSafe(p, trimmed, value, &decl)
		case "@only":
			err = parseOnly(p, trimmed, value, &decl)
		case "@statement_timeout":
			err = parseStatementTimeout(p, trimmed, value, &decl)
		case "@foreign_key_checks":
			err = parseForeignKeyChecks(p, trimmed, value, &decl)
		}
		if err != nil {
			return decl, err
		}
	}
	if !seen["@rollback_safe"] {
		return decl, fmt.Errorf("脚本 %s 没有声明 rollback_safe：在第一个标记行之前写一行 -- @rollback_safe true 或 -- @rollback_safe false", p)
	}
	return decl, nil
}

// parseRollbackSafe 读出 -- @rollback_safe 的取值：true 或 false。
func parseRollbackSafe(p, line, value string, decl *scriptDeclarations) error {
	switch value {
	case "true":
		decl.rollbackSafe = RollbackSafeYes
	case "false":
		decl.rollbackSafe = RollbackSafeNo
	default:
		return fmt.Errorf("脚本 %s 的 rollback_safe 声明 %q 无法识别：取 true 或 false", p, line)
	}
	return nil
}

// parseOnly 读出 -- @only 的取值：一个或几个数据库种类，用逗号分隔，种类取六个脚本目录的名字。
func parseOnly(p, line, value string, decl *scriptDeclarations) error {
	invalid := fmt.Errorf("脚本 %s 的 -- @only 声明 %q 无法识别：写出一个或几个数据库种类，用逗号分隔，种类取 postgres、opengauss、kingbase、mysql、sqlite、dameng", p, line)
	if value == "" {
		return invalid
	}
	for _, item := range strings.Split(value, ",") {
		kind, known := dirKinds[strings.TrimSpace(item)]
		if !known || slices.Contains(decl.only, kind) {
			return invalid
		}
		decl.only = append(decl.only, kind)
	}
	return nil
}

// parseStatementTimeout 读出 -- @statement_timeout 的取值：用 Go 的写法给出的时长（例如 30m），不超过
// maxStatementTimeout。
func parseStatementTimeout(p, line, value string, decl *scriptDeclarations) error {
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return fmt.Errorf("脚本 %s 的 statement_timeout 声明 %q 无法识别：时长用 Go 的写法，例如 30m", p, line)
	}
	if duration > maxStatementTimeout {
		return fmt.Errorf("脚本 %s 的 statement_timeout 声明 %q 超过上限 %s", p, line, maxStatementTimeout)
	}
	decl.statementTimeout = duration
	return nil
}

// parseForeignKeyChecks 读出 -- @foreign_key_checks 的取值：只有 off。
func parseForeignKeyChecks(p, line, value string, decl *scriptDeclarations) error {
	if value != "off" {
		return fmt.Errorf("脚本 %s 的 foreign_key_checks 声明 %q 无法识别：只认识 -- @foreign_key_checks off", p, line)
	}
	decl.foreignKeyChecksOff = true
	return nil
}

// check 核对文件头的声明：只对部分数据库生效的声明写在它能生效的数据库的目录里（见 checkDirectory）；
// statement_timeout 与 foreign_key_checks 只允许出现在声明为 rollback_safe false 的脚本里。statement_timeout 的
// 唯一例外是 opengauss 目录里主库轨道版本 8 的 add_structure：它新建的索引在行数多的存量库上会超过默认的语句
// 时限，而它的语句都处在守卫之内或带 IF NOT EXISTS，中断之后重新执行时跳过已经生效的部分。
func (d scriptDeclarations) check(p string, s *Script) error {
	if err := d.checkDirectory(p, s.Dir); err != nil {
		return err
	}
	if d.rollbackSafe == RollbackSafeNo {
		return nil
	}
	exception := s.Dir == kindDirs[dialect.OpenGauss] && s.Track == TrackMain && s.Version == 8 && s.Name == "add_structure"
	switch {
	case d.statementTimeout > 0 && !exception:
		return fmt.Errorf("脚本 %s 声明了 -- @rollback_safe true，又声明了 -- @statement_timeout：放宽语句时限只用于不向后兼容的脚本，它必须声明 -- @rollback_safe false（主库轨道版本 8 add_structure 在 opengauss 目录里的脚本除外）", p)
	case d.foreignKeyChecksOff:
		return fmt.Errorf("脚本 %s 声明了 -- @rollback_safe true，又声明了 -- @foreign_key_checks off：关闭外键检查只用于不向后兼容的脚本，它必须声明 -- @rollback_safe false", p)
	}
	return nil
}

// checkDirectory 核对只对部分数据库生效的声明写在它能生效的数据库的脚本目录 dir 里，写在别的目录里时它不会起任何
// 作用，是加载错误。-- @statement_timeout 只在 openGauss 上生效：可以写在 opengauss 目录里，也可以写在 postgres
// 目录里（openGauss 没有自己的同名脚本时使用 postgres 目录的脚本）。-- @foreign_key_checks off 只在 MySQL 上生效，
// 只能写在 mysql 目录里。
func (d scriptDeclarations) checkDirectory(p, dir string) error {
	switch {
	case d.statementTimeout > 0 && !dirIs(dir, dialect.PostgreSQL, dialect.OpenGauss):
		return fmt.Errorf("脚本 %s 声明了 -- @statement_timeout，它只在 openGauss 上生效，只能写在 opengauss 目录或 postgres 目录的脚本里（openGauss 没有自己的同名脚本时使用 postgres 目录的脚本），不能写在 %s 目录的脚本里", p, dir)
	case d.foreignKeyChecksOff && !dirIs(dir, dialect.MySQL):
		return fmt.Errorf("脚本 %s 声明了 -- @foreign_key_checks off，它只在 MySQL 上生效，只能写在 mysql 目录的脚本里，不能写在 %s 目录的脚本里", p, dir)
	}
	return nil
}

// checkBlockActions 按语句块的原文核对每一处模板写法：只能是 if、else 与 end。语句正文里出现两个左花括号
// 时同样在这里报错，模板注释也在这里报错（解析器不把它放进语法树）。写法的结构由 inspectBlock 按语法树核对。
func checkBlockActions(block string) error {
	for i := 0; ; {
		start := strings.Index(block[i:], "{{")
		if start < 0 {
			return nil
		}
		start += i
		end := strings.Index(block[start+2:], "}}")
		if end < 0 {
			return fmt.Errorf("语句里出现了没有结束的模板写法 %q", preview(block[start:]))
		}
		end += start + 2
		action := strings.TrimSpace(block[start+2 : end])
		action = strings.TrimSpace(strings.TrimPrefix(action, "-"))
		action = strings.TrimSpace(strings.TrimSuffix(action, "-"))
		if action != "end" && action != "else" && !strings.HasPrefix(action, "if ") && !strings.HasPrefix(action, "else if ") {
			return fmt.Errorf("模板写法 %q 不被允许：语句块里只能用 if、else、end 与守卫函数 %s", preview(block[start:end+2]), guardFuncNames)
		}
		i = end + 2
	}
}

// guardFuncNames 是十个守卫函数的名字，用在错误信息里。
const guardFuncNames = "hasTable、hasColumn、hasIndex、columnType、hasConstraint、columnNullable、columnDefault、columnCollation、primaryKeyName、hasSequence"

// guardCond 是包住一段语句的一个守卫条件。
type guardCond struct {
	// fn 是守卫函数的名字：hasTable、hasColumn、hasIndex、hasConstraint、columnNullable、hasSequence 之一，或者
	// eq、ne 比较里的 columnType、columnDefault、columnCollation、primaryKeyName。
	fn string
	// args 是守卫函数的实参：表名，以及列名、索引名或约束名；hasSequence 只有序列名，primaryKeyName 与 hasTable
	// 只有表名。
	args []string
	// literal 是 eq、ne 比较另一侧的字符串字面量，其余条件上为空串。
	literal string
	// negated 表示条件取反：not 形式、ne 比较，或者语句处在 if 的 else 分支里。
	negated bool
}

// branchStep 是包住一段文本的一个分支：if 节点 node 的 then 分支，或者它的 else 分支（inElse）。
type branchStep struct {
	node   *parse.IfNode
	inElse bool
}

// textPiece 是语句块模板里的一段文本：conds 是包住它的守卫条件（由外到内，用 and 连接的条件拆成几个条件），branch
// 是包住它的分支（由外到内）。
type textPiece struct {
	text   string
	conds  []guardCond
	branch []branchStep
}

// exclusiveBranches 报告处在分支 a 里的一段文本与处在分支 b 里的一段文本会不会在同一次渲染里一起出现：两段
// 文本处在同一个 if 节点的不同分支里时不会一起出现；处在同一个分支里、其中一段包在另一段的外面，或者分属
// 并列的 if 时，都可能一起出现。
func exclusiveBranches(a, b []branchStep) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i].node != b[i].node {
			return false
		}
		if a[i].inElse != b[i].inElse {
			return true
		}
	}
	return false
}

// inspectBlock 按模板的语法树核对一个语句块，并取出其中的全部文本节点：只允许 if、else、end 与十个守卫函数。if 的
// 条件是下面三种写法之一，外面可以带括号、带 not：hasTable、hasColumn、hasIndex、hasConstraint、columnNullable、
// hasSequence 的调用；columnType、columnDefault、columnCollation、primaryKeyName 与字符串字面量的相等或不等比较；
// 用 and 连接的两个以上这样的条件（见 parseGuardConds）。实参都必须是字符串字面量。and 连接的条件只能用在没有
// else 分支的 if 上：else 分支里的语句在 and 的任何一个条件不成立时执行，不能按逐个条件核对方向。
func inspectBlock(tpl *template.Template) ([]textPiece, error) {
	if tpl.Tree == nil || tpl.Tree.Root == nil {
		return nil, nil
	}
	var pieces []textPiece
	var walk func(list *parse.ListNode, conds []guardCond, branch []branchStep) error
	walk = func(list *parse.ListNode, conds []guardCond, branch []branchStep) error {
		if list == nil {
			return nil
		}
		for _, node := range list.Nodes {
			switch n := node.(type) {
			case *parse.TextNode:
				pieces = append(pieces, textPiece{text: string(n.Text), conds: conds, branch: branch})
			case *parse.IfNode:
				conditions, err := parseGuardConds(n.Pipe)
				if err != nil {
					return fmt.Errorf("位于语句块第 %d 个字符的 if 条件：%v", int(n.Pipe.Position()), err)
				}
				if len(conditions) > 1 && n.ElseList != nil {
					return fmt.Errorf("位于语句块第 %d 个字符的 if 条件：用 and 连接的条件只能用在没有 else 分支的 if 上", int(n.Pipe.Position()))
				}
				then := append(slices.Clip(branch), branchStep{node: n})
				if err := walk(n.List, append(slices.Clip(conds), conditions...), then); err != nil {
					return err
				}
				// else 分支里的语句在条件不成立时执行：同一个守卫条件对它是取反的。
				inner := make([]guardCond, len(conditions))
				for i, cond := range conditions {
					cond.negated = !cond.negated
					inner[i] = cond
				}
				els := append(slices.Clip(branch), branchStep{node: n, inElse: true})
				if err := walk(n.ElseList, append(slices.Clip(conds), inner...), els); err != nil {
					return err
				}
			default:
				return fmt.Errorf("位于语句块第 %d 个字符的模板写法 %v 只允许 if、else、end 与守卫函数 %s", int(node.Position()), describeNode(node), guardFuncNames)
			}
		}
		return nil
	}
	if err := walk(tpl.Tree.Root, nil, nil); err != nil {
		return nil, err
	}
	return pieces, nil
}

// errNotStringLiteral 表示守卫函数的实参不是字符串字面量。
var errNotStringLiteral = errors.New("实参必须是字符串字面量")

// stringLiteral 返回模板里一个字符串字面量实参的取值。
func stringLiteral(arg parse.Node) (string, error) {
	lit, ok := arg.(*parse.StringNode)
	if !ok {
		return "", errNotStringLiteral
	}
	return lit.Text, nil
}

// describeNode 给出模板节点在错误信息里的名字。
func describeNode(node parse.Node) string {
	switch node.(type) {
	case *parse.ActionNode:
		return "{{ … }}"
	case *parse.RangeNode:
		return "{{range}}"
	case *parse.WithNode:
		return "{{with}}"
	case *parse.TemplateNode:
		return "{{template}}"
	default:
		return fmt.Sprintf("%T", node)
	}
}

// guardFuncArity 给出直接作条件使用的六个守卫函数的实参个数。
var guardFuncArity = map[string]int{
	"hasTable": 1, "hasColumn": 2, "hasIndex": 2, "hasConstraint": 2, "columnNullable": 2, "hasSequence": 1,
}

// valueGuardArity 给出只能出现在 eq、ne 比较里的四个守卫函数的实参个数。
var valueGuardArity = map[string]int{
	"columnType": 2, "columnDefault": 2, "columnCollation": 2, "primaryKeyName": 1,
}

// errInvalidCondition 是 if 的条件不是加载核对认识的写法时的错误。
var errInvalidCondition = errors.New("条件只能是 hasTable、hasColumn、hasIndex、hasConstraint、columnNullable、hasSequence 的调用，columnType、columnDefault、columnCollation、primaryKeyName 与字符串字面量的 eq、ne 比较，以及用 and 连接的两个以上这样的条件；每一种都可以带 not，外面可以带括号")

// parseGuardConds 把 if 的条件归约为一个或几个守卫条件：and 连接的条件拆成它连接的各个条件，它们必须同时成立。
func parseGuardConds(pipe *parse.PipeNode) ([]guardCond, error) {
	if len(pipe.Decl) > 0 || pipe.IsAssign || len(pipe.Cmds) != 1 {
		return nil, errInvalidCondition
	}
	args := pipe.Cmds[0].Args
	if len(args) == 0 {
		return nil, errInvalidCondition
	}
	// 条件外面带的括号不改变条件：括号里的条件按同样的规则核对。
	if inner, ok := args[0].(*parse.PipeNode); ok && len(args) == 1 {
		return parseGuardConds(inner)
	}
	head, ok := args[0].(*parse.IdentifierNode)
	if !ok {
		return nil, errInvalidCondition
	}
	// literalArgs 读出函数从 from 起的 count 个字符串字面量实参。
	literalArgs := func(from, count int) ([]string, error) {
		if len(args) != from+count {
			return nil, fmt.Errorf("%s 需要 %d 个字符串字面量实参", head.Ident, count)
		}
		values := make([]string, count)
		for i := range count {
			value, err := stringLiteral(args[from+i])
			if err != nil {
				return nil, fmt.Errorf("%s 的第 %d 个实参：%v", head.Ident, i+1, err)
			}
			values[i] = value
		}
		return values, nil
	}
	switch {
	case head.Ident == "and":
		if len(args) < 3 {
			return nil, errors.New("and 至少连接两个条件")
		}
		var conds []guardCond
		for _, arg := range args[1:] {
			inner, ok := arg.(*parse.PipeNode)
			if !ok {
				return nil, errInvalidCondition
			}
			part, err := parseGuardConds(inner)
			if err != nil {
				return nil, err
			}
			conds = append(conds, part...)
		}
		return conds, nil
	case head.Ident == "not":
		if len(args) != 2 {
			return nil, errInvalidCondition
		}
		inner, ok := args[1].(*parse.PipeNode)
		if !ok {
			return nil, errInvalidCondition
		}
		conds, err := parseGuardConds(inner)
		if err != nil {
			return nil, err
		}
		if len(conds) != 1 {
			return nil, errors.New("not 只能加在一个条件上，不能加在 and 连接的条件上")
		}
		conds[0].negated = !conds[0].negated
		return conds, nil
	case head.Ident == "eq" || head.Ident == "ne":
		if len(args) != 3 {
			return nil, errInvalidCondition
		}
		var call *parse.PipeNode
		var literal *parse.StringNode
		for _, arg := range args[1:] {
			switch a := arg.(type) {
			case *parse.PipeNode:
				call = a
			case *parse.StringNode:
				literal = a
			default:
				return nil, errInvalidCondition
			}
		}
		if call == nil || literal == nil {
			return nil, errInvalidCondition
		}
		cond, err := parseValueGuardCall(call)
		if err != nil {
			return nil, err
		}
		// ne 比较等价于对 eq 取反。
		cond.literal = literal.Text
		cond.negated = head.Ident == "ne"
		return []guardCond{cond}, nil
	case guardFuncArity[head.Ident] > 0:
		values, err := literalArgs(1, guardFuncArity[head.Ident])
		if err != nil {
			return nil, err
		}
		return []guardCond{{fn: head.Ident, args: values}}, nil
	case valueGuardArity[head.Ident] > 0:
		return nil, fmt.Errorf("%s 返回%s，只能出现在与字符串字面量的 eq、ne 比较里", head.Ident, valueGuardReturns[head.Ident])
	}
	return nil, errInvalidCondition
}

// valueGuardReturns 给出只能出现在比较里的四个守卫函数各自返回什么，用于错误信息。
var valueGuardReturns = map[string]string{
	"columnType": "列的类型名", "columnDefault": "列的默认值", "columnCollation": "列的排序规则", "primaryKeyName": "表的主键约束名",
}

// errValueGuardSide 表示 eq、ne 比较里守卫函数一侧不是四个只出现在比较里的守卫函数的调用。
var errValueGuardSide = errors.New("eq、ne 的一侧只能是 columnType、columnDefault、columnCollation、primaryKeyName 的调用，另一侧是字符串字面量")

// parseValueGuardCall 解析 eq、ne 比较里守卫函数一侧的调用：它是 columnType、columnDefault、columnCollation、
// primaryKeyName 之一的调用，实参都是字符串字面量。
func parseValueGuardCall(pipe *parse.PipeNode) (guardCond, error) {
	if len(pipe.Decl) > 0 || pipe.IsAssign || len(pipe.Cmds) != 1 {
		return guardCond{}, errValueGuardSide
	}
	args := pipe.Cmds[0].Args
	if len(args) == 0 {
		return guardCond{}, errValueGuardSide
	}
	head, ok := args[0].(*parse.IdentifierNode)
	if !ok || valueGuardArity[head.Ident] == 0 {
		return guardCond{}, errValueGuardSide
	}
	if len(args) != 1+valueGuardArity[head.Ident] {
		return guardCond{}, fmt.Errorf("%s 需要 %d 个字符串字面量实参", head.Ident, valueGuardArity[head.Ident])
	}
	values := make([]string, valueGuardArity[head.Ident])
	for i, arg := range args[1:] {
		value, err := stringLiteral(arg)
		if err != nil {
			return guardCond{}, fmt.Errorf("%s 的第 %d 个实参：%v", head.Ident, i+1, err)
		}
		values[i] = value
	}
	return guardCond{fn: head.Ident, args: values}, nil
}

// preview 取 text 的前 limit 个字符，去掉换行，用于错误信息。
func preview(text string) string {
	const limit = 60
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

// stripSQLComments 去掉 SQL 文本里的注释，保留其余内容。行注释 -- 的后面直接接着文字时报错：它的后面必须是
// 空白或者行尾。
func stripSQLComments(text string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			closing := c
			out.WriteByte(c)
			i++
			for i < len(text) {
				out.WriteByte(text[i])
				if text[i] == closing {
					if i+1 < len(text) && text[i+1] == closing {
						out.WriteByte(text[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case c == '-' && i+1 < len(text) && text[i+1] == '-':
			if dashCommentTouchesText(text, i) {
				return "", errDashComment
			}
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(text) && text[i+1] == '*':
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				return "", fmt.Errorf("块注释 /* 没有结束")
			}
			i += 2 + end + 2
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), nil
}
