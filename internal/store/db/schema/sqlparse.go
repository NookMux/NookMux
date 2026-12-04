package dbschema

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// sqlToken 是 SQL 文本里的一个词法单元。
type sqlToken struct {
	kind tokenKind
	// text 是单元的文本：关键字与不带引用符的标识符大写化；带引用符的标识符去掉引用符；
	// 字符串字面量去掉引号；数字与标点原样。
	text string
	// raw 是标识符书写时的原文（保留大小写，带引用符的去掉引用符）；其余单元上与 text 相同。
	raw string
}

// 词法单元的种类。
type tokenKind int

const (
	tokenWord   tokenKind = iota // 关键字或不带引用符的标识符
	tokenQuoted                  // 带引用符的标识符
	tokenString                  // 字符串字面量
	tokenNumber                  // 数字
	tokenPunct                   // 标点
)

// errDashComment 表示行注释 -- 的后面直接接着文字：MySQL 把这种写法当作语法错误。行注释的后面必须是空白
// （换行也算空白）或者行尾。脚本头部与语句块里的行注释按同一个判断核对，报错都用它。
var errDashComment = fmt.Errorf("行注释 -- 的后面必须跟空白或是行尾")

// isSQLSpace 判断 c 是不是 SQL 文本里的空白字符：空格、制表符、换行、回车等。
func isSQLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// dashCommentTouchesText 判断 text 里从 i 起的行注释 -- 的后面是不是直接接着文字。行注释的后面必须是空白
// 或者行尾：注释之后是换行，或者文本到此结束。
func dashCommentTouchesText(text string, i int) bool {
	return i+2 < len(text) && !isSQLSpace(text[i+2])
}

// tokenizeSQL 把一段不含模板写法的 SQL 文本切成词法单元，跳过注释与空白。字符串字面量与带引用符的
// 标识符各成一个单元，里面的内容不再切分。行注释 -- 的后面直接接着文字时报错：它的后面必须是空白
// （换行也算空白）或者行尾。
func tokenizeSQL(text string) ([]sqlToken, error) {
	var tokens []sqlToken
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case isSQLSpace(c):
			i++
		case c == '-' && i+1 < len(text) && text[i+1] == '-':
			if dashCommentTouchesText(text, i) {
				return nil, errDashComment
			}
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(text) && text[i+1] == '*':
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				return nil, fmt.Errorf("块注释 /* 没有结束")
			}
			i += 2 + end + 2
		case c == '\'' || c == '"' || c == '`':
			closing := c
			var sb strings.Builder
			i++
			for {
				if i >= len(text) {
					return nil, fmt.Errorf("以 %c 开始的文本没有闭合", closing)
				}
				if text[i] == closing {
					if i+1 < len(text) && text[i+1] == closing {
						sb.WriteByte(closing)
						i += 2
						continue
					}
					i++
					break
				}
				sb.WriteByte(text[i])
				i++
			}
			kind := tokenString
			if closing != '\'' {
				kind = tokenQuoted
			}
			tokens = append(tokens, sqlToken{kind: kind, text: sb.String(), raw: sb.String()})
		case c >= '0' && c <= '9':
			start := i
			for i < len(text) && ((text[i] >= '0' && text[i] <= '9') || text[i] == '.') {
				i++
			}
			tokens = append(tokens, sqlToken{kind: tokenNumber, text: text[start:i], raw: text[start:i]})
		case isIdentStart(c):
			start := i
			i = identifierEnd(text, i+1)
			tokens = append(tokens, sqlToken{kind: tokenWord, text: strings.ToUpper(text[start:i]), raw: text[start:i]})
		case c >= utf8.RuneSelf:
			r, size := utf8.DecodeRuneInString(text[i:])
			if !unicode.IsLetter(r) {
				return nil, fmt.Errorf("无法识别的字符 %q", r)
			}
			start := i
			i = identifierEnd(text, i+size)
			tokens = append(tokens, sqlToken{kind: tokenWord, text: strings.ToUpper(text[start:i]), raw: text[start:i]})
		default:
			tokens = append(tokens, sqlToken{kind: tokenPunct, text: text[i : i+1], raw: text[i : i+1]})
			i++
		}
	}
	return tokens, nil
}

// identifierEnd 返回从 from 起第一个不能出现在标识符里的字符的下标。
func identifierEnd(text string, from int) int {
	i := from
	for i < len(text) {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !isIdentPart(r) {
			break
		}
		i += size
	}
	return i
}

// isIdentStart 判断 c 能否作为标识符的第一个字符。
func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isIdentPart 判断 r 能否作为标识符第一个字符之后的部分。
func isIdentPart(r rune) bool {
	return r == '_' || r == '$' || r == '#' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// isWord 判断 tok 是不是关键字 word；比较不区分大小写（词法单元的文本已经大写化）。
func isWord(tok sqlToken, word string) bool {
	return tok.kind == tokenWord && tok.text == word
}

// describeToken 给出词法单元在错误信息里的样子：字符串字面量与带引用符的标识符带上引号，与其余单元的文本
// 区分开。
func describeToken(tok sqlToken) string {
	switch tok.kind {
	case tokenString:
		return "'" + tok.text + "'"
	case tokenQuoted:
		return "\"" + tok.text + "\""
	}
	return tok.text
}

// isName 判断 tok 能不能作表名、列名或索引名。
func isName(tok sqlToken) bool {
	return tok.kind == tokenWord || tok.kind == tokenQuoted
}

// isAnyWord 判断 tok 是不是 words 里的一个关键字。
func isAnyWord(tok sqlToken, words ...string) bool {
	return tok.kind == tokenWord && slices.Contains(words, tok.text)
}

// isPunct 判断 tok 是不是标点 punct。语句结构里的分号、括号、逗号与点只认标点单元：字符串字面量里恰好是这些
// 字符的文本（例如列的默认值 ';'、'('）不是语句结构。
func isPunct(tok sqlToken, punct string) bool {
	return tok.kind == tokenPunct && tok.text == punct
}

// statementOp 是加载核对认识的一种语句操作。
type statementOp int

// 加载核对认识的语句操作：建表、删表、加列、删列、改列类型、建索引、删索引。
const (
	opCreateTable statementOp = iota + 1
	opDropTable
	opAddColumn
	opDropColumn
	opChangeType
	opCreateIndex
	opDropIndex
)

// sqlStatement 是加载核对从一条语句里读出的操作与对象。
type sqlStatement struct {
	// op 是语句做的操作；加载核对不认识这条语句时为零值。
	op statementOp
	// table 是语句里的表名，语句里没有表名时为空。
	table string
	// column 是加列、删列与改列类型语句的列名（改列名的是新列名），其余语句上为空。
	column string
	// index 是建索引与删索引语句的索引名，其余语句上为空。
	index string
	// conditional 表示语句带有 IF NOT EXISTS 或 IF EXISTS。
	conditional bool
}

// errUnknownAlter 是 ALTER TABLE 语句里加载核对不认识的子句。
var errUnknownAlter = errors.New("加载核对只认识 ALTER TABLE 的这些子句：ADD COLUMN、DROP COLUMN、ALTER COLUMN … TYPE、MODIFY COLUMN、CHANGE COLUMN、ADD INDEX、DROP INDEX；其余改动写成它们的等价形式，一条语句只带一个子句")

// 语句的结构不成立时的两种错误。
var (
	// errUnbalancedParen 表示语句里的左括号与右括号不配对。
	errUnbalancedParen = errors.New("语句里的括号不配对")
	// errSecondStatement 表示一条语句的对象之后又出现了以 CREATE、ALTER 或 DROP 开始的内容。
	errSecondStatement = errors.New("一个语句块里只能有一条语句，一条语句只带一个子句")
)

// parseStatement 从一条不带注释与模板写法的 SQL 语句里读出操作与对象。首词只能是 CREATE、ALTER 或
// DROP；语句里不得有分号；括号必须配对；语句形式必须是加载核对认识的那几种，括号外不得有逗号（一条
// 语句只带一个子句）。语句的对象之后只能跟着这一条语句自己的内容：建表的表选项与 ON COMMIT 子句、DROP
// TABLE … CASCADE、部分索引的 WHERE 子句、列的类型与默认值都可以出现在那里，它们的具体写法不在核对范围内；
// 但括号外不得再出现以 CREATE、ALTER 或 DROP 开始的内容，那是另一条语句的开头。任何一项不成立都返回错误
// 并写明原因。
func parseStatement(sql string) (sqlStatement, error) {
	tokens, err := tokenizeSQL(sql)
	if err != nil {
		return sqlStatement{}, err
	}
	if len(tokens) == 0 {
		return sqlStatement{}, errors.New("语句为空")
	}
	depth := 0
	for _, tok := range tokens {
		switch {
		case isPunct(tok, ";"):
			return sqlStatement{}, errors.New("脚本里的语句不带分号")
		case isPunct(tok, "("):
			depth++
		case isPunct(tok, ")"):
			depth--
			if depth < 0 {
				return sqlStatement{}, errUnbalancedParen
			}
		case isPunct(tok, ","):
			if depth == 0 {
				return sqlStatement{}, errors.New("一条语句只带一个子句：括号外的逗号把多个子句写在了一起")
			}
		}
	}
	if depth != 0 {
		return sqlStatement{}, errUnbalancedParen
	}
	var (
		stmt sqlStatement
		tail []sqlToken
	)
	switch {
	case isWord(tokens[0], "CREATE"):
		stmt, tail, err = parseCreate(tokens)
	case isWord(tokens[0], "DROP"):
		stmt, tail, err = parseDrop(tokens)
	case isWord(tokens[0], "ALTER"):
		stmt, tail, err = parseAlter(tokens)
	default:
		return sqlStatement{}, fmt.Errorf("首词只能是 CREATE、ALTER、DROP，这里是 %s", describeToken(tokens[0]))
	}
	if err != nil {
		return sqlStatement{}, err
	}
	// 语句的对象到括号清单或名字为止，后面是表选项、级联与限制、部分索引的条件、列的类型与选项这些属于这一条
	// 语句的内容，另一条语句可以出现在它们之后：对象之后的词法单元逐个核对到结尾。括号里的内容是列的类型、
	// 默认值与存储参数，不属于语句的结构，只跟踪括号的层数。建表语句的 ON COMMIT DROP 是它自己的子句，其中的
	// DROP 不是语句的开头。
	depth = 0
	for i := 0; i < len(tail); i++ {
		tok := tail[i]
		switch {
		case isPunct(tok, "("):
			depth++
		case isPunct(tok, ")"):
			depth--
		case depth == 0 && isOnCommitDrop(tail, i):
			i += 2
		case depth == 0 && startsStatement(tok):
			return sqlStatement{}, secondStatementError(tok)
		}
	}
	return stmt, nil
}

// isOnCommitDrop 判断 tokens[i] 起是不是建表语句的 ON COMMIT DROP 子句。
func isOnCommitDrop(tokens []sqlToken, i int) bool {
	return i+2 < len(tokens) && isWord(tokens[i], "ON") && isWord(tokens[i+1], "COMMIT") && isWord(tokens[i+2], "DROP")
}

// startsStatement 判断 tok 是不是加载核对认识的语句的首词：CREATE、ALTER 或 DROP。
func startsStatement(tok sqlToken) bool {
	return isWord(tok, "CREATE") || isWord(tok, "ALTER") || isWord(tok, "DROP")
}

// secondStatementError 给出语句里又出现一条以 tok 开始的语句时的错误。
func secondStatementError(tok sqlToken) error {
	return fmt.Errorf("%w：语句里还有以 %s 开始的内容", errSecondStatement, tok.text)
}

// afterParenList 要求 tokens[i] 是语句的表名后面的左括号（列清单开始的地方），返回与它配对的右括号之后的下标。
// missing 是 tokens[i] 不是左括号时的报错，说明是哪种语句以及表名后面允许出现什么。
func afterParenList(tokens []sqlToken, i int, missing string) (int, error) {
	if i >= len(tokens) || !isPunct(tokens[i], "(") {
		return 0, errors.New(missing)
	}
	depth := 0
	for ; i < len(tokens); i++ {
		switch {
		case isPunct(tokens[i], "("):
			depth++
		case isPunct(tokens[i], ")"):
			depth--
			if depth == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, errUnbalancedParen
}

// skipIf 吃掉从 tokens[i] 起的 IF NOT EXISTS（not 为 true）或 IF EXISTS，返回新的下标与是否吃到。
func skipIf(tokens []sqlToken, i int, not bool) (int, bool) {
	if i+2 >= len(tokens) || !isWord(tokens[i], "IF") {
		return i, false
	}
	if not {
		if isWord(tokens[i+1], "NOT") && isWord(tokens[i+2], "EXISTS") {
			return i + 3, true
		}
		return i, false
	}
	if isWord(tokens[i+1], "EXISTS") {
		return i + 2, true
	}
	return i, false
}

// readName 读出从 tokens[i] 起的一个名字。带限定的名字（schema.table）取最后一段。
func readName(tokens []sqlToken, i int, what string) (string, int, error) {
	if i >= len(tokens) || !isName(tokens[i]) {
		return "", i, fmt.Errorf("缺少%s", what)
	}
	name := tokens[i].raw
	i++
	for i+1 < len(tokens) && isPunct(tokens[i], ".") && isName(tokens[i+1]) {
		name = tokens[i+1].raw
		i += 2
	}
	return name, i, nil
}

// parseCreate 解析 CREATE 语句：CREATE TABLE 与 CREATE INDEX（含 UNIQUE、FULLTEXT、SPATIAL INDEX，以及
// PostgreSQL 系在表名后面用 USING 指定的访问方法），返回语句的操作与对象，以及对象后面的括号清单之后剩下的
// 词法单元。
func parseCreate(tokens []sqlToken) (stmt sqlStatement, tail []sqlToken, err error) {
	i := 1
	missing := "建表语句在表名后面没有列清单的左括号"
	for i < len(tokens) && isAnyWord(tokens[i], "TEMP", "TEMPORARY", "UNLOGGED", "UNIQUE", "FULLTEXT", "SPATIAL") {
		i++
	}
	if i >= len(tokens) {
		return sqlStatement{}, nil, errors.New("CREATE 后面没有对象")
	}
	switch {
	case isWord(tokens[i], "TABLE"):
		i++
		i, stmt.conditional = skipIf(tokens, i, true)
		if stmt.table, i, err = readName(tokens, i, "表名"); err != nil {
			return sqlStatement{}, nil, err
		}
		stmt.op = opCreateTable
	case isWord(tokens[i], "INDEX"):
		i++
		i, stmt.conditional = skipIf(tokens, i, true)
		if stmt.index, i, err = readName(tokens, i, "索引名"); err != nil {
			return sqlStatement{}, nil, err
		}
		if i >= len(tokens) || !isWord(tokens[i], "ON") {
			return sqlStatement{}, nil, errors.New("建索引语句在索引名后面缺少 ON")
		}
		if stmt.table, i, err = readName(tokens, i+1, "表名"); err != nil {
			return sqlStatement{}, nil, err
		}
		// PostgreSQL 系在表名后面用 USING 指定访问方法（btree、hash、gist、gin、brin 等），访问方法后面是列清单。
		missing = "建索引语句在表名后面没有列清单的左括号：表名后面只能再写 USING <访问方法>（PostgreSQL 系用它指定访问方法）"
		if i < len(tokens) && isWord(tokens[i], "USING") {
			if i+1 >= len(tokens) || !isName(tokens[i+1]) {
				return sqlStatement{}, nil, errors.New("建索引语句的 USING 后面缺少访问方法的名字")
			}
			i += 2
		}
		stmt.op = opCreateIndex
	default:
		return sqlStatement{}, nil, fmt.Errorf("加载核对不认识 CREATE %s 这种语句形式，只认识 CREATE TABLE 与 CREATE INDEX", describeToken(tokens[i]))
	}
	if i, err = afterParenList(tokens, i, missing); err != nil {
		return sqlStatement{}, nil, err
	}
	return stmt, tokens[i:], nil
}

// parseDrop 解析 DROP 语句：DROP TABLE 与 DROP INDEX，返回语句的操作与对象，以及对象之后剩下的词法单元。
func parseDrop(tokens []sqlToken) (stmt sqlStatement, tail []sqlToken, err error) {
	if len(tokens) < 2 {
		return sqlStatement{}, nil, errors.New("DROP 后面没有对象")
	}
	i := 1
	switch {
	case isWord(tokens[i], "TABLE"):
		i, stmt.conditional = skipIf(tokens, i+1, false)
		if stmt.table, i, err = readName(tokens, i, "表名"); err != nil {
			return sqlStatement{}, nil, err
		}
		stmt.op = opDropTable
	case isWord(tokens[i], "INDEX"):
		i, stmt.conditional = skipIf(tokens, i+1, false)
		if stmt.index, i, err = readName(tokens, i, "索引名"); err != nil {
			return sqlStatement{}, nil, err
		}
		// MySQL 的写法带 ON <表名>。
		if i < len(tokens) && isWord(tokens[i], "ON") {
			if stmt.table, i, err = readName(tokens, i+1, "表名"); err != nil {
				return sqlStatement{}, nil, err
			}
		}
		stmt.op = opDropIndex
	default:
		return sqlStatement{}, nil, fmt.Errorf("加载核对不认识 DROP %s 这种语句形式，只认识 DROP TABLE 与 DROP INDEX", describeToken(tokens[i]))
	}
	return stmt, tokens[i:], nil
}

// clauseKeywords 是 ADD、DROP 子句里表示约束的名字：它们不是列名或索引名。
var clauseKeywords = []string{"CONSTRAINT", "PRIMARY", "FOREIGN", "UNIQUE", "CHECK", "FULLTEXT", "SPATIAL"}

// isClauseKeyword 判断 tok 是不是表示约束的子句关键字。
func isClauseKeyword(tok sqlToken) bool {
	return slices.ContainsFunc(clauseKeywords, func(keyword string) bool { return isWord(tok, keyword) })
}

// parseAlter 解析 ALTER TABLE 语句，读出它的表名与子句里的列名或索引名，返回语句的操作与对象，以及列名或
// 索引名之后剩下的词法单元。加载核对认识的子句是加列（ADD COLUMN）、删列（DROP COLUMN）、改列类型
// （ALTER COLUMN … TYPE 与 MODIFY COLUMN）、改列名（MySQL 的 CHANGE COLUMN，按新列名当作加列）以及
// MySQL 的 ADD INDEX、DROP INDEX。
func parseAlter(tokens []sqlToken) (stmt sqlStatement, tail []sqlToken, err error) {
	if len(tokens) < 4 || !isWord(tokens[1], "TABLE") {
		return sqlStatement{}, nil, errors.New("加载核对只认识 ALTER TABLE 语句")
	}
	var i int
	if stmt.table, i, err = readName(tokens, 2, "表名"); err != nil {
		return sqlStatement{}, nil, err
	}
	rest := tokens[i:]
	// readColumn 读出 rest[from] 起的列名，要求它后面还带着类型，返回列名之后 rest 的下标。
	readColumn := func(from int, what string) (string, int, error) {
		name, next, err := readName(rest, from, what)
		if err != nil {
			return "", 0, err
		}
		if next >= len(rest) {
			return "", 0, errors.New("列名后面缺少类型")
		}
		return name, next, nil
	}
	// skipColumn 吃掉子句里可选的 COLUMN。
	skipColumn := func(from int) int {
		if from < len(rest) && isWord(rest[from], "COLUMN") {
			return from + 1
		}
		return from
	}
	if len(rest) == 0 {
		return sqlStatement{}, nil, errors.New("ALTER TABLE 后面没有子句")
	}
	switch {
	case isWord(rest[0], "ADD"):
		i = skipColumn(1)
		i, stmt.conditional = skipIf(rest, i, true)
		if i >= len(rest) {
			return sqlStatement{}, nil, errors.New("ADD 子句没有对象")
		}
		for i < len(rest) && (isWord(rest[i], "UNIQUE") || isWord(rest[i], "FULLTEXT") || isWord(rest[i], "SPATIAL")) {
			i++
		}
		switch {
		case i < len(rest) && (isWord(rest[i], "INDEX") || isWord(rest[i], "KEY")):
			if stmt.index, i, err = readName(rest, i+1, "索引名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opCreateIndex
		case i >= len(rest) || isClauseKeyword(rest[i]):
			return sqlStatement{}, nil, errUnknownAlter
		default:
			if stmt.column, i, err = readColumn(i, "列名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opAddColumn
		}
	case isWord(rest[0], "DROP"):
		i = skipColumn(1)
		i, stmt.conditional = skipIf(rest, i, false)
		if i >= len(rest) {
			return sqlStatement{}, nil, errors.New("DROP 子句没有对象")
		}
		switch {
		case isWord(rest[i], "INDEX") || isWord(rest[i], "KEY"):
			if stmt.index, i, err = readName(rest, i+1, "索引名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opDropIndex
		case isClauseKeyword(rest[i]):
			return sqlStatement{}, nil, errUnknownAlter
		default:
			if stmt.column, i, err = readName(rest, i, "列名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opDropColumn
		}
	case isWord(rest[0], "ALTER"):
		i = skipColumn(1)
		if stmt.column, i, err = readName(rest, i, "列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		if i >= len(rest) || !isWord(rest[i], "TYPE") {
			return sqlStatement{}, nil, errUnknownAlter
		}
		stmt.op = opChangeType
	case isWord(rest[0], "MODIFY"):
		i = skipColumn(1)
		if stmt.column, i, err = readColumn(i, "列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		stmt.op = opChangeType
	case isWord(rest[0], "CHANGE"):
		// MySQL 的 CHANGE [COLUMN] 旧列名 新列名 类型：按新列名当作加列。
		i = skipColumn(1)
		if _, i, err = readName(rest, i, "旧列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		if stmt.column, i, err = readColumn(i, "新列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		stmt.op = opAddColumn
	default:
		return sqlStatement{}, nil, errUnknownAlter
	}
	return stmt, rest[i:], nil
}
