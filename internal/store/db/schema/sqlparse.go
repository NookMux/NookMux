package dbschema

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NookMux/NookMux/internal/store/dialect"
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

// 加载核对认识的语句操作。opTableOption 只作为多子句 ALTER TABLE 里的一个子句出现，不作为一条语句的操作。
const (
	opCreateTable statementOp = iota + 1
	opDropTable
	opAddColumn
	opDropColumn
	opChangeType
	opCreateIndex
	opDropIndex
	opRenameTable
	opRenameColumn
	opModifyColumn
	opSetNotNull
	opDropNotNull
	opSetDefault
	opDropDefault
	opAddConstraint
	opDropConstraint
	opRenameConstraint
	opDropPrimaryKey
	opRenameSequence
	opAlterMulti
	opCopyData
	opKeepAutoincrement
	opTableOption
)

// 加约束语句里约束的四种种类。
const (
	constraintCheck      = "CHECK"
	constraintUnique     = "UNIQUE"
	constraintPrimaryKey = "PRIMARY KEY"
	constraintForeignKey = "FOREIGN KEY"
)

// multiClauses 是多子句 ALTER TABLE 里允许出现的子句：加列、删列、改列名（CHANGE COLUMN 的两种写法都算）、
// 改列定义、加默认值、去默认值、建索引、删索引、加约束与表选项。加约束只限于检查约束与唯一约束，这一条在
// parseAlterClause 里核对。
var multiClauses = []statementOp{
	opAddColumn, opDropColumn, opRenameColumn, opModifyColumn, opSetDefault, opDropDefault,
	opCreateIndex, opDropIndex, opAddConstraint, opTableOption,
}

// destructive 报告 op 是不是破坏性语句：删表、改表名、改列名、改类型、改列定义、删列、删索引、加非空、加默认值、
// 去默认值、加约束、删约束、改主键约束名、删除主键约束、改序列名、多子句 ALTER TABLE、搬运数据与保留自增计数。
// 建表、加列、建索引与去非空不在其中。
func (op statementOp) destructive() bool {
	switch op {
	case opDropTable, opRenameTable, opRenameColumn, opChangeType, opModifyColumn, opDropColumn, opDropIndex,
		opSetNotNull, opSetDefault, opDropDefault, opAddConstraint, opDropConstraint, opRenameConstraint,
		opDropPrimaryKey, opRenameSequence, opAlterMulti, opCopyData, opKeepAutoincrement:
		return true
	}
	return false
}

// sqlStatement 是加载核对从一条语句里读出的操作与对象。改名的语句以旧名字为对象：改表名的语句 table 是旧表名，
// 改列名的语句 column 是旧列名，改约束名的语句 constraint 是旧约束名，改序列名的语句 sequence 是旧序列名。
type sqlStatement struct {
	// op 是语句做的操作；加载核对不认识这条语句时为零值。
	op statementOp
	// table 是语句里的表名，语句里没有表名时为空。搬运数据的语句是目标表，保留自增计数的语句是临时表。
	table string
	// column 是语句操作的列：加列、删列、改列类型、改列定义、改列名与加去非空、加去默认值的语句有，其余语句上为空。
	column string
	// index 是建索引与删索引语句的索引名，其余语句上为空。
	index string
	// conditional 表示语句带有 IF NOT EXISTS 或 IF EXISTS。
	conditional bool
	// newTable 与 newColumn 是改表名、改列名语句的新名字。
	newTable  string
	newColumn string
	// constraint 是加约束、删约束、改约束名语句里的约束名；constraintKind 是加约束语句里约束的种类。
	constraint     string
	constraintKind string
	// sequence 是改序列名语句里的旧序列名。
	sequence string
	// defaultTarget 是加默认值的语句 SET DEFAULT 之后的值在守卫函数 columnDefault 里的形式（见 defaultTarget）；
	// 语句里的值不属于能确定这种形式的写法时为空串，defaultTargetKnown 为 false。
	defaultTarget      string
	defaultTargetKnown bool
	// clauses 是多子句 ALTER TABLE 的各个子句，每个子句的操作与对象写在其中，表名在 table 里。
	clauses []sqlStatement
	// source 是搬运数据语句的源表。
	source string
}

// columnJudged 报告这一种操作的语句对象是不是它的列本身：加在它上面的 columnType、columnNullable、columnDefault 与
// columnCollation 比较必须判断这一列。其余带列名的语句（删列、改列名）上，这些比较是对同一张表上别的列的附加判断。
func (s sqlStatement) columnJudged() bool {
	switch s.op {
	case opChangeType, opModifyColumn, opSetNotNull, opDropNotNull, opSetDefault, opDropDefault:
		return true
	}
	return false
}

// dirKinds 把六个脚本目录名映射到各自的数据库种类。
var dirKinds = func() map[string]dialect.Kind {
	kinds := make(map[string]dialect.Kind, len(kindDirs))
	for kind, dir := range kindDirs {
		kinds[dir] = kind
	}
	return kinds
}()

// dirIs 报告脚本目录 dir 是不是 kinds 中某个数据库种类的目录。
func dirIs(dir string, kinds ...dialect.Kind) bool {
	return slices.ContainsFunc(kinds, func(kind dialect.Kind) bool { return kindDirs[kind] == dir })
}

// dirIsPostgresFamily 报告脚本目录 dir 是不是 PostgreSQL 方言家族的目录（postgres、opengauss、kingbase）。
func dirIsPostgresFamily(dir string) bool {
	return dirIs(dir, dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase)
}

// dirNames 按固定顺序给出 kinds 的目录名，用于错误信息。
func dirNames(kinds ...dialect.Kind) string {
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = kindDirs[kind]
	}
	return strings.Join(names, "、")
}

// errUnknownAlter 是 ALTER TABLE 语句里加载核对不认识的子句。
var errUnknownAlter = errors.New("加载核对只认识 ALTER TABLE 的这些子句：ADD COLUMN、DROP COLUMN、RENAME TO、RENAME COLUMN、ALTER COLUMN … TYPE、ALTER COLUMN … SET NOT NULL、ALTER COLUMN … DROP NOT NULL、ALTER COLUMN … SET DEFAULT、ALTER COLUMN … DROP DEFAULT、MODIFY、CHANGE COLUMN、ADD INDEX、DROP INDEX、ADD CONSTRAINT、DROP CONSTRAINT、DROP CHECK、DROP FOREIGN KEY、RENAME CONSTRAINT、DROP PRIMARY KEY；其余改动写成它们的等价形式，一条语句只带一个子句")

// 语句的结构不成立时的错误。
var (
	// errUnbalancedParen 表示语句里的左括号与右括号不配对。
	errUnbalancedParen = errors.New("语句里的括号不配对")
	// errSecondStatement 表示一条语句的对象之后又出现了以 CREATE、ALTER 或 DROP 开始的内容。
	errSecondStatement = errors.New("一个语句块里只能有一条语句，一条语句只带一个子句")
	// errMultiClauses 表示一条语句的括号外出现了逗号，而它不是可以带多个子句的那几种语句。
	errMultiClauses = errors.New("一条语句只带一个子句：括号外的逗号把多个子句写在了一起")
	// errMultiClause 是多子句 ALTER TABLE 里出现了不在 multiClauses 里的子句。
	errMultiClause = errors.New("多子句 ALTER TABLE 的子句只能是加列、删列、改列名、CHANGE COLUMN、MODIFY COLUMN、加默认值、去默认值、建索引、删索引、加检查约束与唯一约束、表选项；外键不写进多子句语句")
	// errUnnamedConstraint 表示加约束的子句没有给约束起名字。
	errUnnamedConstraint = errors.New("约束必须显式命名：写成 ADD CONSTRAINT 名字 CHECK (…)、ADD CONSTRAINT 名字 UNIQUE (…)、ADD CONSTRAINT 名字 PRIMARY KEY (…) 或 ADD CONSTRAINT 名字 FOREIGN KEY (…)")
	// errUnnamedIndex 表示建索引的子句没有给索引起名字。
	errUnnamedIndex = errors.New("索引必须显式命名：MySQL 没有 CREATE INDEX IF NOT EXISTS 写法，脚本用 hasIndex 判断这个名字的索引")
)

// 语句形式与它所在的目录不符时的错误：这些写法只在部分数据库上可用，目录写错时脚本在那个数据库上执行会报错。
var (
	errRenameTableDir          = errors.New("RENAME TABLE 旧表 TO 新表 的写法只能写在 mysql、dameng 目录的脚本里，其余数据库写 ALTER TABLE 旧表 RENAME TO 新表")
	errModifyDir               = errors.New("改列定义的语句 ALTER TABLE 表 MODIFY 列 定义 只能写在 mysql、dameng 目录的脚本里，其余数据库用 ALTER COLUMN 逐项修改")
	errChangeDir               = errors.New("ALTER TABLE 表 CHANGE COLUMN 旧列 新列 定义 是 MySQL 的写法，只能写在 mysql 目录的脚本里")
	errNotNullDir              = errors.New("MySQL 与达梦上不写 ALTER COLUMN … SET NOT NULL 与 DROP NOT NULL：加非空写成 MODIFY 列 类型 NOT NULL，去掉非空写成 MODIFY 列 类型 NULL")
	errSetDefaultDir           = errors.New("SQLite 不能给已有的列加默认值：默认值写在重建表的建表语句里；达梦上加默认值写成 ALTER TABLE 表 MODIFY 列 类型 DEFAULT 值")
	errDropDefaultDir          = errors.New("SQLite 不能去掉已有列的默认值：默认值写在重建表的建表语句里")
	errAddConstraintDir        = errors.New("SQLite 不能给已有的表加约束：约束写在重建表的建表语句里")
	errDropConstraintDir       = errors.New("MySQL 8.0.17 没有 DROP CONSTRAINT：删除检查约束写 DROP CHECK 名，删除外键写 DROP FOREIGN KEY 名")
	errDropConstraintSqliteDir = errors.New("SQLite 不能删除已有表上的约束：约束写在重建表的建表语句里")
	errDropCheckDir            = errors.New("DROP CHECK 与 DROP FOREIGN KEY 是 MySQL 的写法，只能写在 mysql 目录的脚本里，其余数据库写 DROP CONSTRAINT 名")
	errRenameConstraintDir     = errors.New("改主键约束名的语句 ALTER TABLE 表 RENAME CONSTRAINT 旧名 TO 新名 只能写在 postgres、opengauss、kingbase 目录的脚本里；达梦上系统起名的主键约束不能改名，写成 DROP PRIMARY KEY 与 ADD CONSTRAINT … PRIMARY KEY 两条语句")
	errDropPrimaryKeyDir       = errors.New("ALTER TABLE 表 DROP PRIMARY KEY 是达梦上改主键约束名的写法，只能写在 dameng 目录的脚本里")
	errRenameSequenceDir       = errors.New("改序列名的语句 ALTER SEQUENCE 旧名 RENAME TO 新名 只能写在 postgres、opengauss、kingbase 目录的脚本里")
	errMultiAlterDir           = errors.New("带多个子句的 ALTER TABLE 只能写在 mysql 目录的脚本里，其余数据库一个子句一条语句")
	errCopyDataDir             = errors.New("搬运数据的语句 INSERT INTO 目标表 (列…) SELECT 列… FROM 源表 只能写在 sqlite 目录的脚本里")
	errKeepAutoincrementDir    = errors.New("保留自增计数的语句 UPDATE sqlite_sequence … 只能写在 sqlite 目录的脚本里")
)

// allowsComma 报告一种语句的括号外可不可以有逗号：多子句 ALTER TABLE 的子句之间用逗号分隔，搬运数据的 SELECT
// 清单里有逗号。其余语句一个子句，括号外的逗号意味着写进了第二个子句。
func allowsComma(op statementOp) bool {
	return op == opAlterMulti || op == opCopyData || op == opKeepAutoincrement
}

// parseStatement 从一条不带注释与模板写法的 SQL 语句里读出操作与对象，dir 是脚本所在的目录名：只在部分数据库上
// 可用的语句形式同时按它核对。首词只能是 CREATE、ALTER 或 DROP，另有三种目录限定的写法：RENAME TABLE
// （mysql、dameng）、ALTER SEQUENCE（postgres、opengauss、kingbase）、SQLite 的搬运数据与保留自增计数。语句里
// 不得有分号；括号必须配对；语句形式必须是加载核对认识的那几种；括号外不得有逗号，多子句 ALTER TABLE、搬运数据
// 与保留自增计数三类语句例外。语句的对象之后只能跟着这一条语句自己的内容：建表的表选项与 ON COMMIT 子句、DROP
// TABLE … CASCADE、部分索引的 WHERE 子句、列的类型与默认值都可以出现在那里，它们的具体写法不在核对范围内；但
// 括号外不得再出现以 CREATE、ALTER 或 DROP 开始的内容，那是另一条语句的开头。任何一项不成立都返回错误并写明原因。
func parseStatement(sql, dir string) (sqlStatement, error) {
	tokens, err := tokenizeSQL(sql)
	if err != nil {
		return sqlStatement{}, err
	}
	if len(tokens) == 0 {
		return sqlStatement{}, errors.New("语句为空")
	}
	depth, commas := 0, 0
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
				commas++
			}
		}
	}
	if depth != 0 {
		return sqlStatement{}, errUnbalancedParen
	}
	var (
		stmt  sqlStatement
		tail  []sqlToken
		tails [][]sqlToken
	)
	switch {
	case isWord(tokens[0], "CREATE"):
		stmt, tail, err = parseCreate(tokens)
	case isWord(tokens[0], "DROP"):
		stmt, tail, err = parseDrop(tokens)
	case isWord(tokens[0], "ALTER"):
		stmt, tails, err = parseAlter(tokens, dir)
	case isWord(tokens[0], "RENAME"):
		stmt, tail, err = parseRenameTable(tokens, dir)
	case isWord(tokens[0], "INSERT"):
		stmt, tail, err = parseCopyData(tokens, dir)
	case isWord(tokens[0], "UPDATE"):
		stmt, tail, err = parseKeepAutoincrement(tokens, dir)
	default:
		return sqlStatement{}, fmt.Errorf("首词只能是 CREATE、ALTER、DROP，这里是 %s", describeToken(tokens[0]))
	}
	if err != nil {
		return sqlStatement{}, err
	}
	// 多子句 ALTER TABLE 逐个子句给出剩下的词法单元，其余语句只有一个。
	if tails == nil {
		tails = [][]sqlToken{tail}
	}
	if commas > 0 && !allowsComma(stmt.op) {
		return sqlStatement{}, errMultiClauses
	}
	// 语句的对象到括号清单或名字为止，后面是表选项、级联与限制、部分索引的条件、列的类型与选项这些属于这一条
	// 语句的内容，另一条语句可以出现在它们之后：对象之后的词法单元逐个核对到结尾。括号里的内容是列的类型、
	// 默认值与存储参数，不属于语句的结构，只跟踪括号的层数。建表语句的 ON COMMIT DROP 是它自己的子句，其中的
	// DROP 不是语句的开头。多子句 ALTER TABLE 的每个子句各自核对到它的结尾。
	for _, tail := range tails {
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

// skipColumnWord 吃掉子句里可选的 COLUMN 关键字，返回它之后 tokens 的下标。
func skipColumnWord(tokens []sqlToken, i int) int {
	if i < len(tokens) && isWord(tokens[i], "COLUMN") {
		return i + 1
	}
	return i
}

// readColumnType 读出 tokens[i] 起的列名，要求它后面还带着类型，返回列名之后 tokens 的下标。
func readColumnType(tokens []sqlToken, i int, what string) (string, int, error) {
	name, next, err := readName(tokens, i, what)
	if err != nil {
		return "", 0, err
	}
	if next >= len(tokens) {
		return "", 0, errors.New("列名后面缺少类型")
	}
	return name, next, nil
}

// expectWord 要求 tokens[i] 是关键字 word，missing 是它不是时的报错，返回它之后的下标。
func expectWord(tokens []sqlToken, i int, word, missing string) (int, error) {
	if i >= len(tokens) || !isWord(tokens[i], word) {
		return 0, errors.New(missing)
	}
	return i + 1, nil
}

// splitClauses 把 ALTER TABLE 表名 之后的词法单元按括号外的逗号切成各个子句。括号里的逗号属于同一个子句：列的
// 类型、默认值与索引的列清单都写在括号里。
func splitClauses(tokens []sqlToken) [][]sqlToken {
	var clauses [][]sqlToken
	depth, start := 0, 0
	for i, tok := range tokens {
		switch {
		case isPunct(tok, "("):
			depth++
		case isPunct(tok, ")"):
			depth--
		case isPunct(tok, ",") && depth == 0:
			clauses = append(clauses, tokens[start:i])
			start = i + 1
		}
	}
	return append(clauses, tokens[start:])
}

// tableOptionWords 是 MySQL 表选项的首词，DEFAULT、CHARACTER、DATA 与 INDEX 四个词另按后面跟着的词判断。
var tableOptionWords = []string{
	"ENGINE", "AUTO_INCREMENT", "AVG_ROW_LENGTH", "CHARSET", "COLLATE", "CHECKSUM", "COMMENT", "COMPRESSION",
	"CONNECTION", "DELAY_KEY_WRITE", "ENCRYPTION", "INSERT_METHOD", "KEY_BLOCK_SIZE", "MAX_ROWS", "MIN_ROWS",
	"PACK_KEYS", "PASSWORD", "ROW_FORMAT", "SECONDARY_ENGINE", "STATS_AUTO_RECALC", "STATS_PERSISTENT",
	"STATS_SAMPLE_PAGES", "TABLESPACE", "UNION",
}

// isTableOption 报告子句 tokens 是不是 MySQL 的表选项：ENGINE = …、AUTO_INCREMENT = …、DEFAULT CHARACTER SET = …、
// COLLATE = …、ROW_FORMAT = … 这类以表选项的关键字开始的子句。
func isTableOption(tokens []sqlToken) bool {
	switch {
	case isWord(tokens[0], "DEFAULT"):
		return len(tokens) > 1 && isAnyWord(tokens[1], "CHARACTER", "CHARSET", "COLLATE")
	case isWord(tokens[0], "CHARACTER"):
		return len(tokens) > 1 && isWord(tokens[1], "SET")
	case isAnyWord(tokens[0], "DATA", "INDEX"):
		return len(tokens) > 1 && isWord(tokens[1], "DIRECTORY")
	}
	return slices.ContainsFunc(tableOptionWords, func(word string) bool { return isWord(tokens[0], word) })
}

// readConstraintKind 读出 ADD CONSTRAINT 名字 后面的约束种类（CHECK、UNIQUE、PRIMARY KEY 或 FOREIGN KEY），返回
// 约束种类之后的下标。
func readConstraintKind(tokens []sqlToken, i int) (string, int, error) {
	if i >= len(tokens) {
		return "", 0, errors.New("ADD CONSTRAINT 的约束名后面缺少约束种类")
	}
	var kind, keyword string
	switch {
	case isWord(tokens[i], "CHECK"):
		return constraintCheck, i + 1, nil
	case isWord(tokens[i], "UNIQUE"):
		// UNIQUE KEY (…) 与 UNIQUE INDEX (…) 是同一种约束的两种写法。
		if i+1 < len(tokens) && isAnyWord(tokens[i+1], "KEY", "INDEX") {
			return constraintUnique, i + 2, nil
		}
		return constraintUnique, i + 1, nil
	case isWord(tokens[i], "PRIMARY"):
		kind, keyword = constraintPrimaryKey, "KEY"
	case isWord(tokens[i], "FOREIGN"):
		kind, keyword = constraintForeignKey, "KEY"
	default:
		return "", 0, fmt.Errorf("加载核对只认识 ADD CONSTRAINT 名字 CHECK (…)、UNIQUE (…)、PRIMARY KEY (…) 与 FOREIGN KEY (…)，这里的约束种类是 %s", describeToken(tokens[i]))
	}
	next, err := expectWord(tokens, i+1, keyword, "ADD CONSTRAINT 的约束种类 "+kind+" 后面缺少 "+keyword)
	return kind, next, err
}

// parseAlter 解析 ALTER 语句：ALTER SEQUENCE 旧名 RENAME TO 新名，以及带一个子句或多个子句的 ALTER TABLE。
// 返回语句的操作与对象，以及对象之后剩下的词法单元（多子句 ALTER TABLE 是各个子句剩下的词法单元，按子句的先后）。
func parseAlter(tokens []sqlToken, dir string) (stmt sqlStatement, tails [][]sqlToken, err error) {
	if len(tokens) < 2 {
		return sqlStatement{}, nil, errors.New("ALTER 后面没有对象")
	}
	if isWord(tokens[1], "SEQUENCE") {
		stmt, tail, err := parseAlterSequence(tokens, dir)
		return stmt, [][]sqlToken{tail}, err
	}
	if len(tokens) < 4 || !isWord(tokens[1], "TABLE") {
		return sqlStatement{}, nil, errors.New("加载核对只认识 ALTER TABLE 与 ALTER SEQUENCE 语句")
	}
	var i int
	if stmt.table, i, err = readName(tokens, 2, "表名"); err != nil {
		return sqlStatement{}, nil, err
	}
	clauses := splitClauses(tokens[i:])
	multi := len(clauses) > 1
	if multi && dir != kindDirs[dialect.MySQL] {
		return sqlStatement{}, nil, errMultiAlterDir
	}
	if !multi {
		parsed, tail, err := parseAlterClause(clauses[0], false, dir)
		if err != nil {
			return sqlStatement{}, nil, err
		}
		parsed.table = stmt.table
		return parsed, [][]sqlToken{tail}, nil
	}
	stmt.op = opAlterMulti
	for _, clause := range clauses {
		parsed, tail, err := parseAlterClause(clause, true, dir)
		if err != nil {
			return sqlStatement{}, nil, err
		}
		stmt.clauses = append(stmt.clauses, parsed)
		tails = append(tails, tail)
	}
	return stmt, tails, nil
}

// parseAlterClause 解析 ALTER TABLE 的一个子句 rest，读出它的操作与对象，返回对象之后剩下的词法单元。multi 为 true
// 时子句来自多子句的 ALTER TABLE：子句的种类限于 multiClauses，其中加约束只限于检查约束与唯一约束。
func parseAlterClause(rest []sqlToken, multi bool, dir string) (stmt sqlStatement, tail []sqlToken, err error) {
	if len(rest) == 0 {
		return sqlStatement{}, nil, errors.New("ALTER TABLE 后面没有子句")
	}
	if multi && isTableOption(rest) {
		return sqlStatement{op: opTableOption}, nil, nil
	}
	if multi && isWord(rest[0], "RENAME") {
		return sqlStatement{}, nil, errMultiClause
	}
	var i int
	switch {
	case isWord(rest[0], "RENAME"):
		i = 1
		switch {
		case i < len(rest) && isWord(rest[i], "COLUMN"):
			if stmt.column, i, err = readName(rest, i+1, "旧列名"); err != nil {
				return sqlStatement{}, nil, err
			}
			if i, err = expectWord(rest, i, "TO", "改列名的语句在旧列名后面缺少 TO"); err != nil {
				return sqlStatement{}, nil, err
			}
			if stmt.newColumn, i, err = readName(rest, i, "新列名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opRenameColumn
		case i < len(rest) && isWord(rest[i], "CONSTRAINT"):
			if !dirIsPostgresFamily(dir) {
				return sqlStatement{}, nil, errRenameConstraintDir
			}
			if stmt.constraint, i, err = readName(rest, i+1, "旧约束名"); err != nil {
				return sqlStatement{}, nil, err
			}
			if i, err = expectWord(rest, i, "TO", "改约束名的语句在旧约束名后面缺少 TO"); err != nil {
				return sqlStatement{}, nil, err
			}
			// 新约束名是这条语句的内容，守卫判断的是旧约束名。
			stmt.op = opRenameConstraint
			if _, i, err = readName(rest, i, "新约束名"); err != nil {
				return sqlStatement{}, nil, err
			}
		default:
			// RENAME TO 新表名；MySQL 另接受 RENAME AS 新表名 与 RENAME 新表名。
			if i < len(rest) && isAnyWord(rest[i], "TO", "AS") {
				i++
			}
			if stmt.newTable, i, err = readName(rest, i, "新表名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opRenameTable
		}
	case isWord(rest[0], "ADD"):
		i = skipColumnWord(rest, 1)
		i, stmt.conditional = skipIf(rest, i, true)
		if i >= len(rest) {
			return sqlStatement{}, nil, errors.New("ADD 子句没有对象")
		}
		if isWord(rest[i], "CONSTRAINT") {
			if dir == kindDirs[dialect.SQLite] {
				return sqlStatement{}, nil, errAddConstraintDir
			}
			var kind string
			if stmt.constraint, i, err = readName(rest, i+1, "约束名"); err != nil {
				return sqlStatement{}, nil, err
			}
			if kind, i, err = readConstraintKind(rest, i); err != nil {
				return sqlStatement{}, nil, err
			}
			if multi && kind != constraintCheck && kind != constraintUnique {
				return sqlStatement{}, nil, errMultiClause
			}
			stmt.op, stmt.constraintKind = opAddConstraint, kind
		} else {
			// ADD [UNIQUE|FULLTEXT|SPATIAL] INDEX|KEY 索引名 (…) 是建索引；其余以约束的关键字开始的写法是没有名字的约束。
			j := i
			for j < len(rest) && isAnyWord(rest[j], "UNIQUE", "FULLTEXT", "SPATIAL") {
				j++
			}
			switch {
			case j < len(rest) && isAnyWord(rest[j], "INDEX", "KEY"):
				if j+1 >= len(rest) || !isName(rest[j+1]) {
					return sqlStatement{}, nil, errUnnamedIndex
				}
				stmt.index, i = rest[j+1].raw, j+2
				stmt.op = opCreateIndex
			case isClauseKeyword(rest[i]):
				return sqlStatement{}, nil, errUnnamedConstraint
			default:
				if stmt.column, i, err = readColumnType(rest, i, "列名"); err != nil {
					return sqlStatement{}, nil, err
				}
				stmt.op = opAddColumn
			}
		}
	case isWord(rest[0], "DROP"):
		i = skipColumnWord(rest, 1)
		i, stmt.conditional = skipIf(rest, i, false)
		if i >= len(rest) {
			return sqlStatement{}, nil, errors.New("DROP 子句没有对象")
		}
		switch {
		case isAnyWord(rest[i], "INDEX", "KEY"):
			if stmt.index, i, err = readName(rest, i+1, "索引名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opDropIndex
		case isWord(rest[i], "CONSTRAINT"):
			switch {
			case dir == kindDirs[dialect.MySQL]:
				return sqlStatement{}, nil, errDropConstraintDir
			case dir == kindDirs[dialect.SQLite]:
				return sqlStatement{}, nil, errDropConstraintSqliteDir
			}
			if stmt.constraint, i, err = readName(rest, i+1, "约束名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opDropConstraint
		case isAnyWord(rest[i], "CHECK", "FOREIGN"):
			if dir != kindDirs[dialect.MySQL] {
				return sqlStatement{}, nil, errDropCheckDir
			}
			i += 1
			if isWord(rest[i-1], "FOREIGN") {
				if i, err = expectWord(rest, i, "KEY", "DROP FOREIGN KEY 后面缺少约束名"); err != nil {
					return sqlStatement{}, nil, err
				}
			}
			if stmt.constraint, i, err = readName(rest, i, "约束名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opDropConstraint
		case isWord(rest[i], "PRIMARY"):
			if dir != kindDirs[dialect.Dameng] {
				return sqlStatement{}, nil, errDropPrimaryKeyDir
			}
			if _, err = expectWord(rest, i+1, "KEY", "DROP PRIMARY KEY 的 PRIMARY 后面缺少 KEY"); err != nil {
				return sqlStatement{}, nil, err
			}
			if i+2 != len(rest) {
				return sqlStatement{}, nil, errors.New("DROP PRIMARY KEY 后面不能再跟内容")
			}
			stmt.op = opDropPrimaryKey
			i += 2
		default:
			if isClauseKeyword(rest[i]) {
				return sqlStatement{}, nil, errUnknownAlter
			}
			if stmt.column, i, err = readName(rest, i, "列名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opDropColumn
		}
	case isWord(rest[0], "ALTER"):
		i = skipColumnWord(rest, 1)
		if stmt.column, i, err = readName(rest, i, "列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		// 两个词的关键字 SET NOT NULL、DROP NOT NULL、SET DEFAULT、DROP DEFAULT。
		two := func(first, second string) bool {
			return i+1 < len(rest) && isWord(rest[i], first) && isWord(rest[i+1], second)
		}
		switch {
		case i < len(rest) && isWord(rest[i], "TYPE"):
			stmt.op, i = opChangeType, i+1
		case two("SET", "NOT") || two("DROP", "NOT"):
			if i+2 >= len(rest) || !isWord(rest[i+2], "NULL") {
				return sqlStatement{}, nil, errUnknownAlter
			}
			if dirIs(dir, dialect.MySQL, dialect.Dameng) {
				return sqlStatement{}, nil, errNotNullDir
			}
			stmt.op, i = opSetNotNull, i+3
			if isWord(rest[i-3], "DROP") {
				stmt.op = opDropNotNull
			}
		case two("SET", "DEFAULT"):
			if dirIs(dir, dialect.SQLite, dialect.Dameng) {
				return sqlStatement{}, nil, errSetDefaultDir
			}
			stmt.op, i = opSetDefault, i+2
			stmt.defaultTarget, stmt.defaultTargetKnown = defaultTarget(dirKinds[dir], rest[i:])
		case two("DROP", "DEFAULT"):
			if dir == kindDirs[dialect.SQLite] {
				return sqlStatement{}, nil, errDropDefaultDir
			}
			stmt.op, i = opDropDefault, i+2
		default:
			return sqlStatement{}, nil, errUnknownAlter
		}
	case isWord(rest[0], "MODIFY"):
		if !dirIs(dir, dialect.MySQL, dialect.Dameng) {
			return sqlStatement{}, nil, errModifyDir
		}
		i = skipColumnWord(rest, 1)
		if stmt.column, i, err = readColumnType(rest, i, "列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		stmt.op = opModifyColumn
	case isWord(rest[0], "CHANGE"):
		if dir != kindDirs[dialect.MySQL] {
			return sqlStatement{}, nil, errChangeDir
		}
		// MySQL 的 CHANGE [COLUMN] 旧列名 新列名 完整定义：新旧列名相同时是改列定义，不同时是改列名。
		i = skipColumnWord(rest, 1)
		var old string
		if old, i, err = readName(rest, i, "旧列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		if stmt.column, i, err = readColumnType(rest, i, "新列名"); err != nil {
			return sqlStatement{}, nil, err
		}
		if strings.EqualFold(old, stmt.column) {
			stmt.op = opModifyColumn
		} else {
			stmt.op, stmt.column, stmt.newColumn = opRenameColumn, old, stmt.column
		}
	default:
		return sqlStatement{}, nil, errUnknownAlter
	}
	if multi && !slices.Contains(multiClauses, stmt.op) {
		return sqlStatement{}, nil, errMultiClause
	}
	return stmt, rest[i:], nil
}

// defaultTarget 给出 kind 这个数据库的脚本目录里加默认值的语句 SET DEFAULT 之后的值 value 在 columnDefault 里的形式：
// 守卫比较的字面量与它相同，语句生效之后守卫才为假。数据字典按数据库自己的写法保存默认值的原文，只有原文由语句
// 本身确定的几种写法参与核对：字符串字面量（MySQL 的数据字典里不带引号，PostgreSQL 系带引号）、不带符号的数字，
// 以及 PostgreSQL 系的 TRUE 与 FALSE。其余写法（表达式、带类型转换的值、带括号的值、带符号的数字、NULL）在数据字典里
// 的写法随数据库而不同，例如 MySQL 把括号里的 CURRENT_TIMESTAMP 存成 now()、把 TRUE 存成 1，openGauss 把 -1
// 存成 (-1)，返回 ok 为 false，加载核对对它们只核对守卫的函数与方向。
func defaultTarget(kind dialect.Kind, value []sqlToken) (target string, ok bool) {
	text := func(s string) string { return normalizeDefault(kind, sql.NullString{String: s, Valid: true}) }
	if len(value) != 1 {
		return "", false
	}
	tok := value[0]
	switch {
	case tok.kind == tokenString && kind == dialect.MySQL:
		return text(tok.text), true
	case tok.kind == tokenString && isPostgresFamily(kind):
		// 字符串里的单引号在数据字典的写法里写成两个。
		return text("'" + strings.ReplaceAll(tok.text, "'", "''") + "'"), true
	case tok.kind == tokenNumber:
		return text(tok.text), true
	case isPostgresFamily(kind) && isAnyWord(tok, "TRUE", "FALSE"):
		return text(tok.text), true
	}
	return "", false
}

// parseAlterSequence 解析改序列名的语句 ALTER SEQUENCE 旧名 RENAME TO 新名，返回旧序列名与新序列名之后的词法单元。
func parseAlterSequence(tokens []sqlToken, dir string) (stmt sqlStatement, tail []sqlToken, err error) {
	if !dirIsPostgresFamily(dir) {
		return sqlStatement{}, nil, errRenameSequenceDir
	}
	var i int
	if stmt.sequence, i, err = readName(tokens, 2, "序列名"); err != nil {
		return sqlStatement{}, nil, err
	}
	if i, err = expectWord(tokens, i, "RENAME", "改序列名的语句在序列名后面缺少 RENAME TO"); err != nil {
		return sqlStatement{}, nil, err
	}
	if i, err = expectWord(tokens, i, "TO", "改序列名的语句在 RENAME 后面缺少 TO"); err != nil {
		return sqlStatement{}, nil, err
	}
	if stmt.newTable, i, err = readName(tokens, i, "新序列名"); err != nil {
		return sqlStatement{}, nil, err
	}
	stmt.op = opRenameSequence
	return stmt, tokens[i:], nil
}

// parseRenameTable 解析 MySQL 与达梦的改表名语句 RENAME TABLE 旧表名 TO 新表名，返回新表名之后的词法单元。
func parseRenameTable(tokens []sqlToken, dir string) (stmt sqlStatement, tail []sqlToken, err error) {
	if !dirIs(dir, dialect.MySQL, dialect.Dameng) {
		return sqlStatement{}, nil, errRenameTableDir
	}
	if len(tokens) < 4 || !isWord(tokens[1], "TABLE") {
		return sqlStatement{}, nil, errors.New("加载核对只认识 RENAME TABLE 旧表名 TO 新表名 这种语句形式")
	}
	var i int
	if stmt.table, i, err = readName(tokens, 2, "旧表名"); err != nil {
		return sqlStatement{}, nil, err
	}
	if i, err = expectWord(tokens, i, "TO", "改表名的语句在旧表名后面缺少 TO"); err != nil {
		return sqlStatement{}, nil, err
	}
	if stmt.newTable, i, err = readName(tokens, i, "新表名"); err != nil {
		return sqlStatement{}, nil, err
	}
	stmt.op = opRenameTable
	return stmt, tokens[i:], nil
}

// parseCopyData 解析 SQLite 的搬运数据语句 INSERT INTO 目标表 (列…) SELECT 列… FROM 源表 …，返回目标表、源表与
// 源表名之后的词法单元。SELECT 清单里可以有子查询，源表是括号外第一个 FROM 后面的名字。
func parseCopyData(tokens []sqlToken, dir string) (stmt sqlStatement, tail []sqlToken, err error) {
	if dir != kindDirs[dialect.SQLite] {
		return sqlStatement{}, nil, errCopyDataDir
	}
	missing := "搬运数据的语句写成 INSERT INTO 目标表 (列…) SELECT 列… FROM 源表"
	if len(tokens) < 3 || !isWord(tokens[1], "INTO") {
		return sqlStatement{}, nil, errors.New(missing)
	}
	var i int
	if stmt.table, i, err = readName(tokens, 2, "目标表名"); err != nil {
		return sqlStatement{}, nil, err
	}
	if i < len(tokens) && isPunct(tokens[i], "(") {
		if i, err = afterParenList(tokens, i, missing); err != nil {
			return sqlStatement{}, nil, err
		}
	}
	if i, err = expectWord(tokens, i, "SELECT", missing); err != nil {
		return sqlStatement{}, nil, err
	}
	depth := 0
	for ; i < len(tokens); i++ {
		switch tok := tokens[i]; {
		case isPunct(tok, "("):
			depth++
		case isPunct(tok, ")"):
			depth--
		case depth == 0 && isWord(tok, "FROM"):
			if stmt.source, i, err = readName(tokens, i+1, "源表名"); err != nil {
				return sqlStatement{}, nil, err
			}
			stmt.op = opCopyData
			return stmt, tokens[i:], nil
		}
	}
	return sqlStatement{}, nil, errors.New(missing)
}

// parseKeepAutoincrement 解析 SQLite 的保留自增计数的语句 UPDATE sqlite_sequence SET … WHERE name = '临时表'，
// 临时表是 WHERE name = 后面字符串字面量里的表名，返回它之后的词法单元。
func parseKeepAutoincrement(tokens []sqlToken, dir string) (stmt sqlStatement, tail []sqlToken, err error) {
	if dir != kindDirs[dialect.SQLite] {
		return sqlStatement{}, nil, errKeepAutoincrementDir
	}
	missing := "保留自增计数的语句写成 UPDATE sqlite_sequence SET … WHERE name = '临时表'"
	if len(tokens) < 4 || !isWord(tokens[1], "SQLITE_SEQUENCE") || !isWord(tokens[2], "SET") {
		return sqlStatement{}, nil, errors.New(missing)
	}
	depth := 0
	for i := 3; i+3 < len(tokens); i++ {
		switch tok := tokens[i]; {
		case isPunct(tok, "("):
			depth++
		case isPunct(tok, ")"):
			depth--
		case depth == 0 && isWord(tok, "WHERE"):
			if !isWord(tokens[i+1], "NAME") || !isPunct(tokens[i+2], "=") || tokens[i+3].kind != tokenString {
				return sqlStatement{}, nil, errors.New(missing)
			}
			stmt = sqlStatement{op: opKeepAutoincrement, table: tokens[i+3].text}
			return stmt, tokens[i+4:], nil
		}
	}
	return sqlStatement{}, nil, errors.New(missing)
}
