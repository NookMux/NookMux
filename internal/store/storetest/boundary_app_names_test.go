package storetest

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"
)

// schemaScriptRelPath 是迁移脚本目录相对仓库根目录的路径。应用的表、列、索引与约束的名字取自其中各个数据库
// 脚本的建表与建索引语句。
const schemaScriptRelPath = storeDir + "/db/schema/sql"

// appNames 是应用在数据库里的名字，一律按小写存放：tables 是表名，columns 是列名，others 是索引与约束的名字。
type appNames struct {
	tables  map[string]bool
	columns map[string]bool
	others  map[string]bool
}

// repoAppNames 读取迁移脚本，取出应用在数据库里的名字。
var repoAppNames = sync.OnceValues(loadAppNames)

func loadAppNames() (appNames, error) {
	root, err := repoRootPath()
	if err != nil {
		return appNames{}, err
	}
	names := appNames{tables: map[string]bool{}, columns: map[string]bool{}, others: map[string]bool{}}
	err = filepath.WalkDir(filepath.Join(root, filepath.FromSlash(schemaScriptRelPath)), func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".sql") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("读取迁移脚本失败: %w", err)
		}
		names.addScript(string(data))
		return nil
	})
	if err != nil {
		return appNames{}, fmt.Errorf("读取 %s 下的迁移脚本失败: %w", schemaScriptRelPath, err)
	}
	if len(names.tables) == 0 || len(names.columns) == 0 || len(names.others) == 0 {
		return appNames{}, fmt.Errorf("%s 的脚本里没有读到应用的表、列或索引的名字", schemaScriptRelPath)
	}
	return names, nil
}

// written 列出 words 里直接写出的应用名字。应用的表名与索引、约束的名字总是算在内；应用的列名只在语句
// 引用了应用的表时才算（tableBound 为 true 表示表名经 ? 由 clause.Table 传入；表名直接写出时它已经算在
// 表名里）。语句里没有应用的表时，与应用的列名同名的单词是数据库自身对象的列，如 sqlite_master 的
// name、type。
func (a appNames) written(words []string, tableBound bool) []string {
	var found []string
	for _, word := range words {
		switch {
		case a.tables[word] || a.others[word]:
			found = append(found, word)
		case tableBound && a.columns[word]:
			found = append(found, word)
		}
	}
	return found
}

// addScript 取出脚本文本里建表语句的表名、列名与带名字的表级约束，以及建索引语句的索引名。
func (a *appNames) addScript(text string) {
	tokens := schemaTokens(text)
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i].ident != "create" {
			continue
		}
		switch tokens[i+1].ident {
		case "table":
			i = a.addTable(tokens, i+2)
		case "index":
			i = addIndex(a.others, tokens, i+2)
		case "unique":
			if i+2 < len(tokens) && tokens[i+2].ident == "index" {
				i = addIndex(a.others, tokens, i+3)
			}
		}
	}
}

// addIndex 从 tokens[i] 起读出索引名并登记，返回索引名之后一个位置的下标。建索引语句可以带 IF NOT EXISTS。
func addIndex(names map[string]bool, tokens []schemaToken, i int) int {
	if i < len(tokens) && tokens[i].ident == "if" {
		i += 3
	}
	if i < len(tokens) && tokens[i].ident != "" {
		names[tokens[i].ident] = true
	}
	return i
}

// addTable 从 tokens[i] 起读出表名与括号里的各项：列定义的首词是列名；表级约束不记列，带名字的约束记下
// 约束名。返回这条建表语句之后一个位置的下标。
func (a *appNames) addTable(tokens []schemaToken, i int) int {
	if i < len(tokens) && tokens[i].ident == "if" {
		i += 3
	}
	if i >= len(tokens) || tokens[i].ident == "" {
		return i
	}
	a.tables[tokens[i].ident] = true
	i++
	if i >= len(tokens) || tokens[i].punct != '(' {
		return i
	}
	depth := 1
	var item []schemaToken
	itemEnd := func() {
		if len(item) == 0 {
			return
		}
		if name, constraint := tableConstraint(item); constraint {
			if name != "" {
				a.others[name] = true
			}
		} else {
			a.columns[item[0].ident] = true
		}
		item = nil
	}
	for i++; i < len(tokens) && depth > 0; i++ {
		switch tokens[i].punct {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				itemEnd()
			}
		case ',':
			if depth == 1 {
				itemEnd()
				continue
			}
		}
		if depth > 0 {
			item = append(item, tokens[i])
		}
	}
	return i - 1
}

// tableConstraint 判断建表语句括号里的一个项 item 是不是表级约束，是则给出它的名字（没有名字时为空）。
// 首词是 CONSTRAINT、PRIMARY、FOREIGN、CHECK 的项是表级约束；首词是 UNIQUE、KEY、INDEX 的项只在后面是
// 索引的列清单时才是（UNIQUE (…)、INDEX 名字 (…)、UNIQUE INDEX 名字 (…)），列清单的第一项不是数字；
// 首词是 KEY、后面是类型名的是列（KEY varchar(64)、KEY text）。
func tableConstraint(item []schemaToken) (name string, constraint bool) {
	switch item[0].ident {
	case "constraint":
		if len(item) > 1 {
			name = item[1].ident
		}
		return name, true
	case "primary", "foreign", "check":
		return "", true
	case "unique", "key", "index":
	default:
		return "", false
	}
	columnList := func(i int) bool {
		if i+1 >= len(item) || item[i].punct != '(' || item[i+1].ident == "" || item[i+1].number != "" {
			return false
		}
		for _, token := range item[i+1:] {
			if token.punct == ')' {
				return true
			}
		}
		return false
	}
	switch {
	case item[0].ident == "unique" && len(item) > 1 && (item[1].ident == "index" || item[1].ident == "key"):
		if len(item) > 2 {
			name = item[2].ident
		}
		return name, true
	case len(item) > 1 && item[1].punct == '(':
		return "", true
	case len(item) > 3 && item[1].ident != "" && columnList(2):
		return item[1].ident, true
	}
	return "", false
}

// schemaToken 是迁移脚本里的一个词：标识符（引用符里的名字去掉了引用符，一律转成小写）、数字、单引号
// 字符串，或单个符号。
type schemaToken struct {
	ident  string // 标识符；其它词为空
	number string // 数字；其它词为空
	punct  byte   // 单个符号；其它词为 0
}

// schemaTokens 把脚本文本切成词。行注释与模板写法（{{ … }}，可以跨行）不是词。
func schemaTokens(text string) []schemaToken {
	var tokens []schemaToken
	runes := []rune(text)
	for i := 0; i < len(runes); {
		r := runes[i]
		switch {
		case unicode.IsSpace(r):
			i++
		case r == '-' && i+1 < len(runes) && runes[i+1] == '-':
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
		case r == '{' && i+1 < len(runes) && runes[i+1] == '{':
			for i+1 < len(runes) && (runes[i] != '}' || runes[i+1] != '}') {
				i++
			}
			i += 2
		case r == '"' || r == '`' || r == '[':
			tokens = append(tokens, quotedToken(runes, &i, closingQuote[r]))
		case r == '\'':
			for i++; i < len(runes); i++ {
				if runes[i] != '\'' {
					continue
				}
				if i+1 < len(runes) && runes[i+1] == '\'' {
					i++
					continue
				}
				break
			}
			i++
		case unicode.IsDigit(r):
			start := i
			for i < len(runes) && unicode.IsDigit(runes[i]) {
				i++
			}
			tokens = append(tokens, schemaToken{number: string(runes[start:i])})
		case r == '_' || unicode.IsLetter(r):
			start := i
			for i < len(runes) && (runes[i] == '_' || runes[i] == '$' || unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i])) {
				i++
			}
			tokens = append(tokens, schemaToken{ident: strings.ToLower(string(runes[start:i]))})
		default:
			tokens = append(tokens, schemaToken{punct: byte(r)})
			i++
		}
	}
	return tokens
}

// closingQuote 给出引用标识符的三种引用符各自的结束引用符。
var closingQuote = map[rune]rune{'"': '"', '`': '`', '[': ']'}

// quotedToken 从 runes[*i]（一个开始引用符）起读出引用符里的标识符，结束引用符是 closing。
func quotedToken(runes []rune, i *int, closing rune) schemaToken {
	var name []rune
	for *i++; *i < len(runes) && runes[*i] != closing; *i++ {
		name = append(name, runes[*i])
	}
	*i++
	return schemaToken{ident: strings.ToLower(string(name))}
}

// TestBoundaryAppNames 固定应用名字的读取：名字取自迁移脚本的建表与建索引语句，约束与类型的关键词不是
// 列名；建表与建索引语句的各种引用写法都认得。
func TestBoundaryAppNames(t *testing.T) {
	names, err := repoAppNames()
	if err != nil {
		t.Fatalf("读取应用在数据库里的名字失败: %v", err)
	}
	for _, table := range []string{"users", "channels", "logs", "quota_data"} {
		if !names.tables[table] {
			t.Errorf("迁移脚本建出的表 %s 没有读到", table)
		}
	}
	for _, column := range []string{"id", "username", "model_name", "key", "group", "model"} {
		if !names.columns[column] {
			t.Errorf("迁移脚本建出的列 %s 没有读到", column)
		}
	}
	for _, word := range []string{"primary", "constraint", "unique", "index", "integer", "varchar", "text", "default"} {
		if names.columns[word] {
			t.Errorf("%s 是建表语句里约束或类型的关键词，不是列名", word)
		}
	}
	for _, name := range []string{"idx_users_username", "uni_users_username"} {
		if !names.others[name] {
			t.Errorf("迁移脚本建出的索引或约束 %s 没有读到", name)
		}
	}

	parsed := appNames{tables: map[string]bool{}, columns: map[string]bool{}, others: map[string]bool{}}
	parsed.addScript("-- @rollback_safe true\n-- @statement\n" +
		"CREATE TABLE IF NOT EXISTS `t` (`id` integer PRIMARY KEY AUTOINCREMENT, `name` text DEFAULT 'a, b', `key` varchar(64), `count` integer DEFAULT 0,\n" +
		"\tCONSTRAINT `uni_t_name` UNIQUE (`name`), INDEX idx_t_key (`key`))\n" +
		"{{- if not (hasIndex \"t\" \"idx_t_id\") }}\n" +
		"-- @statement\nCREATE UNIQUE INDEX IF NOT EXISTS \"idx_t_id\" ON \"t\" (\"id\")\n" +
		"{{- end }}\n")
	want := appNames{
		tables:  map[string]bool{"t": true},
		columns: map[string]bool{"id": true, "name": true, "key": true, "count": true},
		others:  map[string]bool{"uni_t_name": true, "idx_t_key": true, "idx_t_id": true},
	}
	if !maps.Equal(parsed.tables, want.tables) {
		t.Errorf("读到的表名 = %v, want %v", slices.Sorted(maps.Keys(parsed.tables)), slices.Sorted(maps.Keys(want.tables)))
	}
	if !maps.Equal(parsed.columns, want.columns) {
		t.Errorf("读到的列名 = %v, want %v", slices.Sorted(maps.Keys(parsed.columns)), slices.Sorted(maps.Keys(want.columns)))
	}
	if !maps.Equal(parsed.others, want.others) {
		t.Errorf("读到的索引与约束的名字 = %v, want %v", slices.Sorted(maps.Keys(parsed.others)), slices.Sorted(maps.Keys(want.others)))
	}
}
