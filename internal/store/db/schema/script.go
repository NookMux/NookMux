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

	// blocks 是按标记行切分出的语句块原文，templates 是各个语句块解析成的模板。
	blocks    []string
	templates []*template.Template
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

// LoadScripts 从 fsys 读取全部脚本并做加载时的核对：回车字符、文件名、rollback_safe 声明、按标记行
// 切分、模板写法的白名单（按语法树核对，对全部版本执行），以及版本 2 起的语句块的可重复执行核对。读取之后
// 为六个数据库种类各解析出实际执行的脚本序列（种类目录里没有的脚本取方言家族目录里的那一份），并核对同一个
// 版本号在各个目录里的名称相同。任何一项不成立都返回错误，错误里写明脚本与位置。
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
	}
	return loaded, nil
}

// parseScript 读取并核对一个脚本文件。模板写法的白名单对全部版本核对；可重复执行的核对只对版本 2 起的脚本
// 执行，版本 1 的语句保持启动迁移发出的原文。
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
	script.RollbackSafe, err = parseScriptHeader(p, header)
	if err != nil {
		return nil, err
	}
	if len(blocks) == 0 {
		return nil, fmt.Errorf("脚本 %s 没有语句块：每条语句以单独一行的 -- @statement 开始", p)
	}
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
		for i, tpl := range script.templates {
			if err := checkStatementBlock(tpl, dir); err != nil {
				return nil, fmt.Errorf("脚本 %s 的第 %d 个语句块：%v", p, i+1, err)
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

// parseScriptHeader 核对脚本第一个标记行之前的文本：只允许空行、行注释与 -- @rollback_safe 声明，并且
// rollback_safe 必须恰好声明一次。行注释的写法与语句块里的相同，由 dashCommentTouchesText 在裁剪空白之前的行上
// 判断（与语句块里的判断完全一致）：-- 的后面是空白（空格、制表符都算）或者行尾。
func parseScriptHeader(p string, header []string) (bool, error) {
	rollbackSafe := RollbackSafeUnset
	for _, line := range header {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(trimmed, "--") {
			return false, fmt.Errorf("脚本 %s 的第一个标记行之前只能有注释与声明，这里是 %q", p, trimmed)
		}
		if dashCommentTouchesText(line, strings.Index(line, "--")) {
			return false, fmt.Errorf("脚本 %s 的第一个标记行之前的注释 %q：%w", p, trimmed, errDashComment)
		}
		body := strings.TrimSpace(strings.TrimPrefix(trimmed, "--"))
		if !strings.HasPrefix(body, "@") {
			continue
		}
		fields := strings.Fields(body)
		if len(fields) != 2 || fields[0] != "@rollback_safe" {
			return false, fmt.Errorf("脚本 %s 的声明 %q 无法识别：只认识 -- @rollback_safe true 与 -- @rollback_safe false", p, trimmed)
		}
		if rollbackSafe != RollbackSafeUnset {
			return false, fmt.Errorf("脚本 %s 重复声明了 rollback_safe", p)
		}
		switch fields[1] {
		case "true":
			rollbackSafe = RollbackSafeYes
		case "false":
			rollbackSafe = RollbackSafeNo
		default:
			return false, fmt.Errorf("脚本 %s 的 rollback_safe 声明 %q 无法识别：取 true 或 false", p, fields[1])
		}
	}
	if rollbackSafe == RollbackSafeUnset {
		return false, fmt.Errorf("脚本 %s 没有声明 rollback_safe：在第一个标记行之前写一行 -- @rollback_safe true 或 -- @rollback_safe false", p)
	}
	return rollbackSafe == RollbackSafeYes, nil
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
			return fmt.Errorf("模板写法 %q 不被允许：语句块里只能用 if、else、end 与守卫函数 hasTable、hasColumn、hasIndex、columnType", preview(block[start:end+2]))
		}
		i = end + 2
	}
}

// guardCond 是包住一段语句的一个守卫条件。
type guardCond struct {
	// fn 是守卫函数的名字：hasTable、hasColumn、hasIndex 或 columnType。
	fn string
	// args 是守卫函数的实参：表名，以及列名或索引名。
	args []string
	// negated 表示条件取反：not 形式，或者语句处在 if 的 else 分支里。
	negated bool
}

// branchStep 是包住一段文本的一个分支：if 节点 node 的 then 分支，或者它的 else 分支（inElse）。
type branchStep struct {
	node   *parse.IfNode
	inElse bool
}

// textPiece 是语句块模板里的一段文本：conds 是包住它的守卫条件（由外到内），branch 是包住它的分支（由外到内）。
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

// inspectBlock 按模板的语法树核对一个语句块，并取出其中的全部文本节点：只允许 if、else、end 与四个
// 守卫函数，if 的条件必须是 hasTable、hasColumn、hasIndex 的调用（可以带 not）、columnType 与字符串
// 字面量的相等或不等比较（可以带 not），实参都必须是字符串字面量；条件外面可以带括号。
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
				cond, err := parseGuardCond(n.Pipe)
				if err != nil {
					return fmt.Errorf("位于语句块第 %d 个字符的 if 条件：%v", int(n.Pipe.Position()), err)
				}
				then := append(slices.Clip(branch), branchStep{node: n})
				inner := append(slices.Clip(conds), cond)
				if err := walk(n.List, inner, then); err != nil {
					return err
				}
				// else 分支里的语句在条件不成立时执行：同一个守卫条件对它是取反的。
				cond.negated = !cond.negated
				els := append(slices.Clip(branch), branchStep{node: n, inElse: true})
				if err := walk(n.ElseList, append(slices.Clip(conds), cond), els); err != nil {
					return err
				}
			default:
				return fmt.Errorf("位于语句块第 %d 个字符的模板写法 %v 只允许 if、else、end 与守卫函数 hasTable、hasColumn、hasIndex、columnType", int(node.Position()), describeNode(node))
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

// parseGuardCond 把 if 的条件归约为一个守卫条件。
func parseGuardCond(pipe *parse.PipeNode) (guardCond, error) {
	invalid := fmt.Errorf("条件只能是 hasTable、hasColumn、hasIndex 的调用（可以带 not），或者 columnType 与字符串字面量的 eq、ne 比较（可以带 not）")
	if len(pipe.Decl) > 0 || pipe.IsAssign || len(pipe.Cmds) != 1 {
		return guardCond{}, invalid
	}
	args := pipe.Cmds[0].Args
	if len(args) == 0 {
		return guardCond{}, invalid
	}
	// 条件外面带的括号不改变条件：括号里的条件按同样的规则核对。
	if inner, ok := args[0].(*parse.PipeNode); ok && len(args) == 1 {
		return parseGuardCond(inner)
	}
	head, ok := args[0].(*parse.IdentifierNode)
	if !ok {
		return guardCond{}, invalid
	}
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
	switch head.Ident {
	case "columnType":
		return guardCond{}, errors.New("columnType 返回列的类型名，只能出现在与字符串字面量的 eq、ne 比较里")
	case "hasTable", "hasColumn", "hasIndex":
		count := 2
		if head.Ident == "hasTable" {
			count = 1
		}
		values, err := literalArgs(1, count)
		if err != nil {
			return guardCond{}, err
		}
		return guardCond{fn: head.Ident, args: values}, nil
	case "not":
		if len(args) != 2 {
			return guardCond{}, invalid
		}
		inner, ok := args[1].(*parse.PipeNode)
		if !ok {
			return guardCond{}, invalid
		}
		cond, err := parseGuardCond(inner)
		cond.negated = !cond.negated
		return cond, err
	case "eq", "ne":
		if len(args) != 3 {
			return guardCond{}, invalid
		}
		var call *parse.PipeNode
		literals := 0
		for _, arg := range args[1:] {
			switch a := arg.(type) {
			case *parse.PipeNode:
				call = a
			case *parse.StringNode:
				if _, err := stringLiteral(a); err != nil {
					return guardCond{}, fmt.Errorf("%s 的实参：%v", head.Ident, err)
				}
				literals++
			default:
				return guardCond{}, invalid
			}
		}
		if call == nil || literals != 1 {
			return guardCond{}, invalid
		}
		cond, err := parseColumnTypeCall(call)
		if err != nil {
			return guardCond{}, err
		}
		// ne 比较等价于对 eq 取反。
		cond.negated = head.Ident == "ne"
		return cond, nil
	}
	return guardCond{}, invalid
}

// parseColumnTypeCall 解析 eq、ne 比较里的 columnType 调用：它只带两个字符串字面量实参。
func parseColumnTypeCall(pipe *parse.PipeNode) (guardCond, error) {
	invalid := errors.New("eq、ne 的一侧只能是 columnType 的调用，另一侧是字符串字面量")
	if len(pipe.Decl) > 0 || pipe.IsAssign || len(pipe.Cmds) != 1 {
		return guardCond{}, invalid
	}
	args := pipe.Cmds[0].Args
	if len(args) != 3 {
		return guardCond{}, invalid
	}
	head, ok := args[0].(*parse.IdentifierNode)
	if !ok || head.Ident != "columnType" {
		return guardCond{}, invalid
	}
	values := make([]string, 2)
	for i, arg := range args[1:] {
		lit, ok := arg.(*parse.StringNode)
		if !ok {
			return guardCond{}, fmt.Errorf("columnType 的第 %d 个实参：%v", i+1, errNotStringLiteral)
		}
		values[i] = lit.Text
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
