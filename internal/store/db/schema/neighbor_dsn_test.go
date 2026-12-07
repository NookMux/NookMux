package dbschema

import "testing"

// TestWithDamengSchemaReplacesSchemaValue 是达梦连接串里 schema 参数的值换成给定的模式：口令里的 @ 与其余参数
// 按原样保留。
func TestWithDamengSchemaReplacesSchemaValue(t *testing.T) {
	dsn := "dm://user:p@ss:word@127.0.0.1:5236?other=a%40b&schema=NOOKMUX"
	if got, want := withDamengSchema(t, dsn, "SYSDBA"), "dm://user:p@ss:word@127.0.0.1:5236?other=a%40b&schema=SYSDBA"; got != want {
		t.Errorf("替换 schema 之后的连接串 = %q, want %q", got, want)
	}
}
