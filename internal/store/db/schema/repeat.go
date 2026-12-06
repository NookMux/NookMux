package dbschema

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/template"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// checkedStatement 是语句块里的一条语句：从模板的文本节点里读出的语句、它的原文、包住它的守卫条件与分支。
type checkedStatement struct {
	stmt   sqlStatement
	text   string
	conds  []guardCond
	branch []branchStep
}

// guarded 报告语句是否整条处在守卫之内。
func (s checkedStatement) guarded() bool {
	return len(s.conds) > 0
}

// guardRule 是一种语句操作对守卫的一项要求：由哪个守卫函数判断、要求的形式，以及比较必须使用的字符串字面量。
type guardRule struct {
	// fns 是能满足这项要求的守卫函数，其中任意一个都可以。
	fns []string
	// negated 表示要求否定形式（not、ne，或者语句处在 if 的 else 分支里）。
	negated bool
	// anyDirection 表示肯定形式与否定形式都满足要求。
	anyDirection bool
	// literal 与 hasLiteral 表示比较必须使用字符串字面量 literal。
	literal    string
	hasLiteral bool
}

// columnAttributeFuncs 是判断一个列的四个属性的守卫函数。
var columnAttributeFuncs = []string{"columnType", "columnNullable", "columnDefault", "columnCollation"}

// callRule 给出「用函数 fn 判断语句的对象」的要求，negated 是要求的形式。
func callRule(fn string, negated bool) guardRule {
	return guardRule{fns: []string{fn}, negated: negated}
}

// guardRules 给出一种语句操作对守卫的要求。判断的对象由语句决定：表、列、索引、约束或序列。
func guardRules(stmt sqlStatement, dir string) []guardRule {
	switch stmt.op {
	case opCreateTable:
		return []guardRule{callRule("hasTable", true)}
	case opDropTable, opRenameTable:
		return []guardRule{callRule("hasTable", false)}
	case opAddColumn:
		return []guardRule{callRule("hasColumn", true)}
	case opDropColumn, opRenameColumn:
		return []guardRule{callRule("hasColumn", false)}
	case opCreateIndex:
		return []guardRule{callRule("hasIndex", true)}
	case opDropIndex:
		return []guardRule{callRule("hasIndex", false)}
	case opChangeType:
		return []guardRule{guardRule{fns: []string{"columnType"}, anyDirection: true}}
	case opModifyColumn:
		return []guardRule{guardRule{fns: columnAttributeFuncs, anyDirection: true}}
	case opSetNotNull:
		return []guardRule{callRule("columnNullable", false)}
	case opDropNotNull:
		return []guardRule{callRule("columnNullable", true)}
	case opSetDefault:
		// 已有这个默认值就不再执行；语句里的值在 columnDefault 里的形式能确定时，守卫比较的字面量必须是它。
		return []guardRule{{fns: []string{"columnDefault"}, negated: true, literal: stmt.defaultTarget, hasLiteral: stmt.defaultTargetKnown}}
	case opDropDefault:
		// 已有默认值才执行。
		return []guardRule{{fns: []string{"columnDefault"}, negated: true, literal: "", hasLiteral: true}}
	case opAddConstraint:
		// 达梦上重建主键约束的语句用主键约束现在的名字判断：表上没有主键约束时才执行。
		if stmt.constraintKind == constraintPrimaryKey && dir == kindDirs[dialect.Dameng] {
			return []guardRule{{fns: []string{"primaryKeyName"}, literal: "", hasLiteral: true}}
		}
		return []guardRule{callRule("hasConstraint", true)}
	case opDropConstraint, opRenameConstraint:
		return []guardRule{callRule("hasConstraint", false)}
	case opDropPrimaryKey:
		// 表上没有主键约束，或者主键约束已经是规范名时，这条语句不执行。
		return []guardRule{
			{fns: []string{"primaryKeyName"}, negated: true, literal: "", hasLiteral: true},
			{fns: []string{"primaryKeyName"}, negated: true, literal: "pk_" + stmt.table, hasLiteral: true},
		}
	case opRenameSequence:
		return []guardRule{callRule("hasSequence", false)}
	case opKeepAutoincrement:
		return []guardRule{callRule("hasTable", false)}
	}
	return nil
}

// guardAdvice 给出一种语句操作应当怎样写守卫。
func guardAdvice(stmt sqlStatement, dir string) string {
	switch stmt.op {
	case opCreateTable:
		return "建表的语句用 not (hasTable …) 判断这张表"
	case opDropTable:
		return "删表的语句用 hasTable … 判断这张表"
	case opRenameTable:
		return "改表名的语句用 hasTable … 判断旧名字的表"
	case opAddColumn:
		return "加列的语句用 not (hasColumn …) 判断这一列，只用 hasTable 判断表不够"
	case opDropColumn:
		return "删列的语句用 hasColumn … 判断这一列"
	case opRenameColumn:
		return "改列名的语句用 hasColumn … 判断旧名字的列"
	case opCreateIndex:
		return "建索引的语句用 not (hasIndex …) 判断这个索引"
	case opDropIndex:
		return "删索引的语句用 hasIndex … 判断这个索引"
	case opChangeType:
		return "改列类型的语句用 columnType 与字符串字面量的 eq 或 ne 比较判断这一列"
	case opModifyColumn:
		return "改列定义的语句用针对这一列的 columnType、columnNullable、columnDefault、columnCollation 比较至少一个"
	case opSetNotNull:
		return "加非空的语句用 columnNullable … 判断这一列允许为空"
	case opDropNotNull:
		return "去非空的语句用 not (columnNullable …) 判断这一列不允许为空"
	case opSetDefault:
		return "加默认值的语句用 columnDefault 与目标值的 ne 比较判断这一列"
	case opDropDefault:
		return "去默认值的语句用 ne (columnDefault …) \"\" 判断这一列有默认值"
	case opAddConstraint:
		if stmt.constraintKind == constraintPrimaryKey && dir == kindDirs[dialect.Dameng] {
			return "达梦上重建主键约束的语句用 eq (primaryKeyName …) \"\" 判断这张表没有主键约束"
		}
		return "加约束的语句用 not (hasConstraint …) 判断这个约束"
	case opDropConstraint:
		return "删约束的语句用 hasConstraint … 判断这个约束"
	case opRenameConstraint:
		return "改约束名的语句用 hasConstraint … 判断旧名字的约束"
	case opDropPrimaryKey:
		return "删除主键约束的语句用 and 连接的两个比较判断这张表：ne (primaryKeyName …) \"\" 与 ne (primaryKeyName …) \"pk_表名\""
	case opRenameSequence:
		return "改序列名的语句用 hasSequence … 判断旧名字的序列"
	case opKeepAutoincrement:
		return "保留自增计数的语句用 hasTable … 判断临时表"
	}
	return ""
}

// blockStatements 读出一个语句块里的全部语句：每段文本（去掉注释与空白后）是加载核对认识的一条 DDL 语句，包住
// 它的守卫条件与分支随语句记下。
func blockStatements(tpl *template.Template, dir string) ([]checkedStatement, error) {
	pieces, err := inspectBlock(tpl)
	if err != nil {
		return nil, err
	}
	var statements []checkedStatement
	for _, piece := range pieces {
		text, err := stripSQLComments(piece.text)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		stmt, err := parseStatement(text, dir)
		if err != nil {
			return nil, fmt.Errorf("语句 %s：%v", preview(text), err)
		}
		statements = append(statements, checkedStatement{stmt: stmt, text: preview(text), conds: piece.conds, branch: piece.branch})
	}
	return statements, nil
}

// checkBlock 核对版本 2 起的一个语句块能不能重复执行并返回块里的全部语句，dir 是脚本所在的目录名。
//
// 语句块里的每段文本（去掉注释与空白后）必须是加载核对认识的一条 DDL 语句，首词只能是 CREATE、ALTER 或 DROP，
// 以及 mysql、dameng 目录里的 RENAME TABLE，postgres、opengauss、kingbase 目录里的 ALTER SEQUENCE 与 sqlite 目录里的
// INSERT、UPDATE；不带分号，只带一个子句（多子句 ALTER TABLE、搬运数据与保留自增计数例外）。语句块渲染之后只能
// 有一条语句。每条语句必须可以重复执行：带有 IF NOT EXISTS 或 IF EXISTS，或者整条语句处在守卫之内；守卫之内有
// 语句时，守卫之外不得再出现语句。
//
// 处在守卫之内的语句，守卫必须判断它操作的对象，方向与语句一致，要求见 guardRules；守卫里其余的条件是对同一张表
// 上别的对象的附加判断，判断的表必须与语句的表一致。守卫函数只能在能取数的数据库的脚本里使用：hasConstraint
// 不用于 sqlite 目录，columnCollation 只用于 mysql 目录，primaryKeyName 用于 postgres、opengauss、kingbase、dameng
// 目录，hasSequence 用于 postgres、opengauss、kingbase 目录。
//
// mysql 目录里的 ALTER、RENAME TABLE、CREATE INDEX、DROP INDEX 语句必须处在守卫之内：MySQL 没有这些操作的
// IF NOT EXISTS 与 IF EXISTS 写法。dameng 目录里不得出现 ALTER TABLE … DROP INDEX：达梦上它是语法错误，删除索引
// 用 DROP INDEX。
func checkBlock(tpl *template.Template, dir string) ([]checkedStatement, error) {
	statements, err := blockStatements(tpl, dir)
	if err != nil {
		return nil, err
	}
	if len(statements) == 0 {
		return nil, errors.New("语句块里没有语句")
	}
	return statements, checkStatements(statements, dir)
}

// checkStatements 核对语句块里的全部语句 statements：语句块渲染之后只有一条语句，每条语句可以重复执行，mysql 与
// dameng 目录另有各自的限制。
func checkStatements(statements []checkedStatement, dir string) error {
	hasGuarded, hasOutside := false, false
	for _, s := range statements {
		if s.guarded() {
			hasGuarded = true
		} else {
			hasOutside = true
		}
	}
	if hasGuarded && hasOutside {
		for _, s := range statements {
			if !s.guarded() {
				return fmt.Errorf("守卫之内有语句时，守卫之外不得再出现语句：%s", s.text)
			}
		}
	}
	for i, s := range statements {
		for _, other := range statements[:i] {
			if exclusiveBranches(s.branch, other.branch) {
				continue
			}
			return fmt.Errorf("一个语句块里只能有一条语句，语句 %s 与语句 %s 会在同一次渲染里一起出现：一次执行只放一条语句，两条语句分写在两个语句块里，或者分别放进同一个 if 的两个分支", other.text, s.text)
		}
	}
	mysql := dir == kindDirs[dialect.MySQL]
	dameng := dir == kindDirs[dialect.Dameng]
	for _, s := range statements {
		switch {
		case dameng && s.stmt.op == opDropIndex && s.stmt.table != "":
			return fmt.Errorf("语句 %s：达梦上 ALTER TABLE … DROP INDEX 是语法错误，删除索引用 DROP INDEX", s.text)
		case s.guarded():
			if err := checkGuard(s, dir); err != nil {
				return err
			}
		case mysql && s.stmt.op != opCreateTable && s.stmt.op != opDropTable:
			return fmt.Errorf("语句 %s：MySQL 的 ALTER、CREATE INDEX、DROP INDEX 没有 IF NOT EXISTS 或 IF EXISTS 写法，必须整条写在守卫之内", s.text)
		case !s.stmt.conditional:
			return fmt.Errorf("语句 %s：既不处在守卫之内，也不带 IF NOT EXISTS 或 IF EXISTS，重复执行时会报错", s.text)
		}
	}
	return nil
}

// checkRollbackSafeDeclaration 核对一个脚本里有没有破坏性语句与它声明的 rollback_safe 是否相称，两个方向都查：含
// 破坏性语句的脚本必须声明 -- @rollback_safe false，声明 -- @rollback_safe false 的脚本必须至少含一条破坏性语句。
// 只有文件头的脚本不做这两项核对。statements 是脚本里全部语句块里的语句。
func checkRollbackSafeDeclaration(s *Script, statements []checkedStatement) error {
	var first string
	for _, statement := range statements {
		if statement.stmt.op.destructive() && first == "" {
			first = statement.text
		}
	}
	switch {
	case first != "" && s.RollbackSafe:
		return fmt.Errorf("脚本 %s 含破坏性语句（%s），文件头必须声明 -- @rollback_safe false：删表、改名、改类型、删列、删索引、加非空、改默认值、加删约束这类改动之后，只认识更早版本的程序不能保证对这个库启动", s.Path, first)
	case first == "" && !s.RollbackSafe:
		return fmt.Errorf("脚本 %s 声明了 -- @rollback_safe false，但不含破坏性语句：只建表、加列、建索引或去非空的脚本声明 -- @rollback_safe true", s.Path)
	}
	return nil
}

// guardFuncDirs 给出只能写在部分目录的脚本里的守卫函数与允许它的目录。
func guardFuncDirs(fn string) (kinds []dialect.Kind, restricted bool) {
	switch fn {
	case "hasConstraint":
		return []dialect.Kind{dialect.MySQL, dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase, dialect.Dameng}, true
	case "columnCollation":
		return []dialect.Kind{dialect.MySQL}, true
	case "primaryKeyName":
		return []dialect.Kind{dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase, dialect.Dameng}, true
	case "hasSequence":
		return []dialect.Kind{dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase}, true
	}
	return nil, false
}

// checkGuardFuncs 核对包住一条语句的守卫函数能不能写在这条语句所在目录的脚本里。
func checkGuardFuncs(dir string, conds []guardCond) error {
	for _, cond := range conds {
		kinds, restricted := guardFuncDirs(cond.fn)
		if restricted && !dirIs(dir, kinds...) {
			return fmt.Errorf("守卫函数 %s 只能写在 %s 目录的脚本里", cond.fn, dirNames(kinds...))
		}
	}
	return nil
}

// sameName 报告两个名字是不是同一个对象：加载核对不区分大小写比较脚本里书写的名字。
func sameName(a, b string) bool {
	return strings.EqualFold(a, b)
}

// guardObjectProblem 给出一个守卫条件判断的对象与语句的对象不一致的原因，一致时返回空串。判断表的条件必须判断
// 语句的表（改表名的语句是旧表名，搬运数据的语句可以是目标表或源表）；带列名的语句上判断列的 hasColumn、以
// 语句的列为对象的那几种语句上的四个属性比较，判断的必须是语句的列；带索引名、约束名、序列名的语句同理。其余
// 判断同一张表上别的列、索引的条件是对它们的附加判断。
func guardObjectProblem(stmt sqlStatement, cond guardCond) string {
	// 语句不带表名时（DROP INDEX、ALTER SEQUENCE），判断表的条件是对它的附加判断。
	tableProblem := func(table string) string {
		if stmt.table != "" && !sameName(stmt.table, table) && !(stmt.op == opCopyData && sameName(stmt.source, table)) {
			return fmt.Sprintf("守卫判断的是表 %s，语句的表名是 %s", table, stmt.table)
		}
		return ""
	}
	switch cond.fn {
	case "hasTable":
		if stmt.table != "" {
			return tableProblem(cond.args[0])
		}
	case "hasColumn", "columnType", "columnNullable", "columnDefault", "columnCollation":
		if problem := tableProblem(cond.args[0]); problem != "" {
			return problem
		}
		// 改列名的语句以旧列名为对象：判断新列名的 hasColumn 在语句生效之后重新成立，不能作它的守卫。
		if stmt.column != "" && (cond.fn == "hasColumn" || stmt.columnJudged()) && !sameName(stmt.column, cond.args[1]) {
			return fmt.Sprintf("守卫判断的是列 %s，语句的列名是 %s", cond.args[1], stmt.column)
		}
	case "hasIndex":
		if problem := tableProblem(cond.args[0]); problem != "" {
			return problem
		}
		if stmt.index != "" && !sameName(stmt.index, cond.args[1]) {
			return fmt.Sprintf("守卫判断的是索引 %s，语句的索引名是 %s", cond.args[1], stmt.index)
		}
	case "hasConstraint":
		if problem := tableProblem(cond.args[0]); problem != "" {
			return problem
		}
		if stmt.constraint != "" && !sameName(stmt.constraint, cond.args[1]) {
			return fmt.Sprintf("守卫判断的是约束 %s，语句的约束名是 %s", cond.args[1], stmt.constraint)
		}
	case "primaryKeyName":
		return tableProblem(cond.args[0])
	case "hasSequence":
		if !sameName(stmt.sequence, cond.args[0]) {
			return fmt.Sprintf("守卫判断的是序列 %s，语句的序列名是 %s", cond.args[0], stmt.sequence)
		}
	}
	return ""
}

// multiAlterObjects 给出多子句 ALTER TABLE 改变其存在与否的列与索引：删除的旧列、新建的列、改名的列在执行前后的
// 名字、删除的旧索引、新建的索引与唯一约束。MySQL 上唯一约束靠一个与它同名的唯一索引实现，它的存在与否由
// hasIndex 判断。
func multiAlterObjects(stmt sqlStatement) (columns, indexes []string) {
	for _, clause := range stmt.clauses {
		switch clause.op {
		case opAddColumn, opDropColumn:
			columns = append(columns, clause.column)
		case opRenameColumn:
			columns = append(columns, clause.column, clause.newColumn)
		case opDropIndex, opCreateIndex:
			indexes = append(indexes, clause.index)
		case opAddConstraint:
			if clause.constraintKind == constraintUnique {
				indexes = append(indexes, clause.constraint)
			}
		}
	}
	return columns, indexes
}

// multiAlterProblem 给出多子句 ALTER TABLE 的守卫不满足要求的原因，满足时返回空串。
func multiAlterProblem(stmt sqlStatement, conds []guardCond) string {
	columns, indexes := multiAlterObjects(stmt)
	if len(columns)+len(indexes) > 0 {
		// 语句增删列或索引：守卫用 hasColumn 或 hasIndex 判断其中一个对象，语句生效之后这个条件不再成立。
		// 排序规则、类型、可空性、默认值的比较不能用来判断：库的默认排序规则已经是目标排序规则时，这类比较在
		// 语句执行之前就不成立，整条语句被跳过。
		for _, cond := range conds {
			switch cond.fn {
			case "hasColumn":
				if slices.ContainsFunc(columns, func(column string) bool { return sameName(column, cond.args[1]) }) {
					return ""
				}
			case "hasIndex":
				if slices.ContainsFunc(indexes, func(index string) bool { return sameName(index, cond.args[1]) }) {
					return ""
				}
			}
		}
		return "这条语句增删列、给列改名或者增删索引与唯一约束，守卫用 hasColumn 或 hasIndex 判断其中一个对象：新建的列、删除的旧列、改名前后的列名、删除的旧索引、新建的索引或唯一约束，方向不限；columnCollation、columnType、columnNullable、columnDefault 的比较不能单独作它的守卫"
	}
	for _, cond := range conds {
		if slices.Contains(columnAttributeFuncs, cond.fn) {
			return ""
		}
	}
	return "这条语句的全部子句都是排序规则、类型、可空性、默认值的改写，守卫用针对同一张表的 columnType、columnNullable、columnDefault、columnCollation 比较至少一个"
}

// copyDataProblem 给出搬运数据语句的守卫不满足要求的原因，满足时返回空串：判断临时表或源表的 hasTable（方向
// 不限），或者判断源表的列的 hasColumn 的肯定形式。
func copyDataProblem(stmt sqlStatement, conds []guardCond) string {
	for _, cond := range conds {
		switch cond.fn {
		case "hasTable":
			return ""
		case "hasColumn":
			if !cond.negated && sameName(stmt.source, cond.args[0]) {
				return ""
			}
		}
	}
	return "搬运数据的语句用 hasTable … 判断临时表或源表，或者用 hasColumn … 判断源表里一个在最终结构里不存在的旧列"
}

// checkGuard 核对包住一条语句的全部守卫条件：守卫函数能在这个目录的脚本里使用，每个条件判断的对象都与语句的
// 对象一致，其中有满足 guardRules 全部要求的条件。多子句 ALTER TABLE 与搬运数据的语句的守卫方向不限，按它们各自
// 的规则核对。
func checkGuard(s checkedStatement, dir string) error {
	if err := checkGuardFuncs(dir, s.conds); err != nil {
		return fmt.Errorf("语句 %s：%w", s.text, err)
	}
	for _, cond := range s.conds {
		if problem := guardObjectProblem(s.stmt, cond); problem != "" {
			return fmt.Errorf("语句 %s 的守卫判断的对象与语句的对象不一致：%s", s.text, problem)
		}
	}
	switch s.stmt.op {
	case opAlterMulti:
		if problem := multiAlterProblem(s.stmt, s.conds); problem != "" {
			return fmt.Errorf("语句 %s 的守卫没有判断它操作的对象：%s", s.text, problem)
		}
		return nil
	case opCopyData:
		if problem := copyDataProblem(s.stmt, s.conds); problem != "" {
			return fmt.Errorf("语句 %s 的守卫没有判断它操作的对象：%s", s.text, problem)
		}
		return nil
	}
	for _, rule := range guardRules(s.stmt, dir) {
		related := slices.ContainsFunc(s.conds, func(cond guardCond) bool { return slices.Contains(rule.fns, cond.fn) })
		switch {
		case !related:
			return fmt.Errorf("语句 %s 的守卫没有判断它操作的对象：%s", s.text, guardAdvice(s.stmt, dir))
		case !slices.ContainsFunc(s.conds, rule.satisfied):
			return fmt.Errorf("语句 %s 的守卫方向与语句不一致：%s", s.text, guardAdvice(s.stmt, dir))
		}
	}
	return nil
}

// satisfied 报告条件 cond 是否满足这项要求：守卫函数是其中之一，形式相符，比较的字面量相符。
func (rule guardRule) satisfied(cond guardCond) bool {
	if !slices.Contains(rule.fns, cond.fn) {
		return false
	}
	if cond.negated != rule.negated && !rule.anyDirection {
		return false
	}
	return !rule.hasLiteral || cond.literal == rule.literal
}

// render 把脚本的第 index 个语句块按守卫的当前取值渲染成要下发的语句。渲染结果去掉注释与首尾空白之后
// 为空时返回空串，这条语句不下发。
func (s *Script) render(index int, guards *guardQueries) (string, error) {
	var out bytes.Buffer
	tpl := s.templates[index].Funcs(guards.funcs())
	if err := tpl.Execute(&out, nil); err != nil {
		return "", fmt.Errorf("脚本 %s 的第 %d 个语句块求值失败: %w", s.Path, index+1, err)
	}
	text, err := stripSQLComments(out.String())
	if err != nil {
		return "", fmt.Errorf("脚本 %s 的第 %d 个语句块：%v", s.Path, index+1, err)
	}
	return strings.TrimSpace(text), nil
}
