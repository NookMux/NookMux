package dbschema

import (
	"bytes"
	"errors"
	"fmt"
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

// guardRequirement 给出一种语句操作要求的守卫：判断它操作的对象的守卫函数，以及这个守卫条件是否必须
// 是否定形式。改列类型的语句要求 columnType 比较，eq 与 ne 两种方向都可以。
func guardRequirement(op statementOp) (fn string, negated, anyDirection bool) {
	switch op {
	case opCreateTable:
		return "hasTable", true, false
	case opDropTable:
		return "hasTable", false, false
	case opAddColumn:
		return "hasColumn", true, false
	case opDropColumn:
		return "hasColumn", false, false
	case opCreateIndex:
		return "hasIndex", true, false
	case opDropIndex:
		return "hasIndex", false, false
	case opChangeType:
		return "columnType", false, true
	}
	return "", false, false
}

// guardAdvice 给出一种语句操作应当怎样写守卫。
func guardAdvice(op statementOp) string {
	switch op {
	case opCreateTable:
		return "建表的语句用 not (hasTable …) 判断这张表"
	case opDropTable:
		return "删表的语句用 hasTable … 判断这张表"
	case opAddColumn:
		return "加列的语句用 not (hasColumn …) 判断这一列，只用 hasTable 判断表不够"
	case opDropColumn:
		return "删列的语句用 hasColumn … 判断这一列"
	case opCreateIndex:
		return "建索引的语句用 not (hasIndex …) 判断这个索引"
	case opDropIndex:
		return "删索引的语句用 hasIndex … 判断这个索引"
	case opChangeType:
		return "改列类型的语句用 columnType 与字符串字面量的 eq 或 ne 比较判断这一列"
	}
	return ""
}

// checkStatementBlock 核对版本 2 起的一个语句块能不能重复执行，dir 是脚本所在的目录名。
//
// 语句块里的每段文本（去掉注释与空白后）必须是加载核对认识的一条 DDL 语句，首词只能是 CREATE、ALTER
// 或 DROP，不带分号，只带一个子句。语句块渲染之后只能有一条语句：块里的两条语句必须处在同一个 if 的不同
// 分支里（if 与 else 各写一条），同一次渲染里一起出现的两条语句是加载错误，因为一次执行只放一条语句。每条语句
// 必须可以重复执行：带有 IF NOT EXISTS 或 IF EXISTS，或者整条语句处在守卫之内；守卫之内有语句时，守卫之外
// 不得再出现语句。
//
// 守卫判断的对象必须与语句的对象一致：守卫里的表名与语句里的表名相同，加列与删列的语句里判断列的
// 守卫还要求列名相同，建索引与删索引的语句里判断索引的守卫要求索引名相同。每条处在守卫之内的语句
// 都要有判断它操作的对象的守卫，方向与语句一致：加列、建索引、建表用否定形式，删列、删索引、删表用
// 肯定形式，改列类型用 columnType 比较。
//
// mysql 目录里的 ALTER、CREATE INDEX、DROP INDEX 语句必须处在守卫之内：MySQL 没有这些操作的 IF NOT EXISTS
// 与 IF EXISTS 写法。dameng 目录里不得出现 ALTER TABLE … DROP INDEX：达梦上它是语法错误，删除索引用
// DROP INDEX。
func checkStatementBlock(tpl *template.Template, dir string) error {
	pieces, err := inspectBlock(tpl)
	if err != nil {
		return err
	}
	var statements []checkedStatement
	for _, piece := range pieces {
		text, err := stripSQLComments(piece.text)
		if err != nil {
			return err
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		stmt, err := parseStatement(text)
		if err != nil {
			return fmt.Errorf("语句 %s：%v", preview(text), err)
		}
		statements = append(statements, checkedStatement{stmt: stmt, text: preview(text), conds: piece.conds, branch: piece.branch})
	}
	if len(statements) == 0 {
		return errors.New("语句块里没有语句")
	}
	hasGuarded, hasOutside := false, false
	for _, s := range statements {
		if !s.guarded() {
			hasOutside = true
			continue
		}
		hasGuarded = true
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
			if err := checkGuard(s); err != nil {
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

// checkGuard 核对包住一条语句的全部守卫条件：每个条件判断的对象都与语句的对象一致，其中有判断它操作
// 的对象的条件，并且这个条件的方向与语句一致。
func checkGuard(s checkedStatement) error {
	// hasTable 判断的必须是语句的表。带列名的语句（加列、删列、改列类型）上的 hasColumn、改列类型语句上的
	// columnType 判断的必须是语句的列；带索引名的语句上的 hasIndex 判断的必须是语句的索引。其余的
	// hasColumn、hasIndex、columnType 条件是对同一张表上别的对象的附加判断。
	for _, cond := range s.conds {
		var problem string
		switch cond.fn {
		case "hasTable":
			if s.stmt.table == "" || !strings.EqualFold(s.stmt.table, cond.args[0]) {
				problem = fmt.Sprintf("守卫判断的是表 %s，语句的表名是 %s", cond.args[0], s.stmt.table)
			}
		case "hasColumn":
			if !strings.EqualFold(s.stmt.table, cond.args[0]) {
				problem = fmt.Sprintf("守卫判断的是表 %s，语句的表名是 %s", cond.args[0], s.stmt.table)
			} else if s.stmt.column != "" && !strings.EqualFold(s.stmt.column, cond.args[1]) {
				problem = fmt.Sprintf("守卫判断的是列 %s，语句的列名是 %s", cond.args[1], s.stmt.column)
			}
		case "columnType":
			if !strings.EqualFold(s.stmt.table, cond.args[0]) {
				problem = fmt.Sprintf("守卫判断的是表 %s，语句的表名是 %s", cond.args[0], s.stmt.table)
			} else if s.stmt.op == opChangeType && !strings.EqualFold(s.stmt.column, cond.args[1]) {
				problem = fmt.Sprintf("守卫判断的是列 %s，语句的列名是 %s", cond.args[1], s.stmt.column)
			}
		case "hasIndex":
			if s.stmt.table != "" && !strings.EqualFold(s.stmt.table, cond.args[0]) {
				problem = fmt.Sprintf("守卫判断的是表 %s，语句的表名是 %s", cond.args[0], s.stmt.table)
			} else if s.stmt.index != "" && !strings.EqualFold(s.stmt.index, cond.args[1]) {
				problem = fmt.Sprintf("守卫判断的是索引 %s，语句的索引名是 %s", cond.args[1], s.stmt.index)
			}
		}
		if problem != "" {
			return fmt.Errorf("语句 %s 的守卫判断的对象与语句的对象不一致：%s", s.text, problem)
		}
	}
	fn, negated, anyDirection := guardRequirement(s.stmt.op)
	var required *guardCond
	for i := range s.conds {
		if s.conds[i].fn == fn {
			required = &s.conds[i]
			break
		}
	}
	switch {
	case required == nil:
		return fmt.Errorf("语句 %s 的守卫没有判断它操作的对象：%s", s.text, guardAdvice(s.stmt.op))
	case !anyDirection && required.negated != negated:
		return fmt.Errorf("语句 %s 的守卫方向与语句不一致：%s", s.text, guardAdvice(s.stmt.op))
	}
	return nil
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
