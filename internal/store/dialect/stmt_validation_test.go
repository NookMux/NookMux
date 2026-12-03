package dialect

import (
	"strings"
	"testing"
)

// TestExecRejectsPlaceholderCountMismatch 占位符与值的个数不等时 exec 在用到 tx 之前报错，
// 传入 nil 句柄也不 panic。
func TestExecRejectsPlaceholderCountMismatch(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		vars []any
		want string
	}{
		{"值比占位符少", "INSERT INTO t (a, b) VALUES (?, ?), (?, ?)", []any{1, 2, 3}, "语句有 4 个占位符，值有 3 个"},
		{"值比占位符多", "INSERT INTO t (a) VALUES (?)", []any{1, 2}, "语句有 1 个占位符，值有 2 个"},
		{"有占位符没有值", "SELECT ?", nil, "语句有 1 个占位符，值有 0 个"},
	}
	for _, c := range cases {
		rows, err := exec(nil, c.sql, c.vars)
		if err == nil {
			t.Errorf("%s: 没有报错", c.name)
			continue
		}
		if rows != 0 {
			t.Errorf("%s: 出错时返回了 %d 行，应为 0 行", c.name, rows)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: 报错 %q，应包含 %q", c.name, err, c.want)
		}
	}
}

// TestCheckBatchReportsRowShapeBeforeKeyColumns 校验的次序与列名匹配：批自身不成立时先报批的问题；Key 与 Overwrite
// 按原样匹配 Columns，大小写不同就是另一个列名。
func TestCheckBatchReportsRowShapeBeforeKeyColumns(t *testing.T) {
	_, err := checkUpsert(UpsertBatch{Table: "t", Columns: []string{"key", "text"}, Rows: [][]any{{"k"}}})
	if err == nil || !strings.Contains(err.Error(), "第 1 行有 1 个值，列有 2 个") {
		t.Errorf("行里的值数与列数不符时应先报它，实际 %v", err)
	}
	_, err = checkInsert(InsertBatch{Table: "t", Columns: []string{"key", "text"}, Rows: [][]any{{"k", "a"}, {"k2"}}, Key: []string{"key"}})
	if err == nil || !strings.Contains(err.Error(), "第 2 行有 1 个值，列有 2 个") {
		t.Errorf("只插入批第 2 行值数不符时应报第 2 行，实际 %v", err)
	}
	_, err = checkUpsert(UpsertBatch{
		Table:   "t",
		Columns: []string{"key", "text"},
		Rows:    [][]any{{"k", "a"}},
		Spec:    UpsertSpec{Key: []string{"KEY"}, Overwrite: []string{"text"}},
	})
	if err == nil || !strings.Contains(err.Error(), "列 \"KEY\" 不在这一批的列里") {
		t.Errorf("Key 与列名大小写不同时应报列不在批里，实际 %v", err)
	}
}
