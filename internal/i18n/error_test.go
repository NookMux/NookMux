package i18n

import (
	"errors"
	"testing"
)

// TestErrorMessageResolvesCauseAndErrorParams Error() 的文本与默认语言下 TranslateLocalized 的文本相同：Cause 与参数里的
// 错误（错误值或本地化错误）都翻译后写进信息，带 {{.Error}} 占位的文案不会剩下 <no value>；Fallback 非空时 Error()
// 返回 Fallback，本地化的文本仍由翻译得到；错误链上的 Cause 照常取得到。
func TestErrorMessageResolvesCauseAndErrorParams(t *testing.T) {
	if err := Init(); err != nil {
		t.Fatalf("i18n.Init() failed: %v", err)
	}

	raw := errors.New("kb: 权限拒绝")
	inner := NewError(MsgDBMigrateGetMaxValueFail, map[string]any{"Target": "public.users.id", "Error": raw.Error()}).WithCause(raw)
	const prefix = "修复 PostgreSQL 系（主库）自增序列失败："
	for _, c := range []struct {
		name string
		err  *Error
		want string
	}{
		{name: "没有参数，Cause 是普通错误", err: NewError(MsgDBMigrateFixPGSeqMainFail).WithCause(raw), want: prefix + raw.Error()},
		{name: "没有参数，Cause 是本地化错误", err: NewError(MsgDBMigrateFixPGSeqMainFail).WithCause(inner),
			want: prefix + "获取 public.users.id 最大值失败：" + raw.Error()},
		{name: "Error 参数是普通错误", err: NewError(MsgDBMigrateFixPGSeqMainFail, map[string]any{"Error": raw}), want: prefix + raw.Error()},
		{name: "Error 参数是本地化错误", err: NewError(MsgDBMigrateFixPGSeqMainFail, map[string]any{"Error": inner}),
			want: prefix + "获取 public.users.id 最大值失败：" + raw.Error()},
		{name: "Error 参数是文本，另有 Cause", err: NewError(MsgDBMigrateFixPGSeqMainFail, map[string]any{"Error": "写入失败"}).WithCause(raw),
			want: prefix + "写入失败"},
		{name: "没有参数也没有 Cause", err: NewError(MsgDBMigrateTargetLogTypeMismatch), want: "目标日志库类型必须与目标主库一致"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.err.Error(); got != c.want {
				t.Errorf("Error() = %q, want %q", got, c.want)
			}
			if got := c.err.TranslateLocalized(DefaultLang); got != c.want {
				t.Errorf("TranslateLocalized(%s) = %q, want %q", DefaultLang, got, c.want)
			}
		})
	}

	nested := NewError(MsgDBMigrateFixPGSeqMainFail).WithCause(inner)
	wantEn := "Failed to fix PostgreSQL-family sequences on main database: Failed to query max value for public.users.id: " + raw.Error()
	if got := nested.TranslateLocalized(LangEn); got != wantEn {
		t.Errorf("TranslateLocalized(%s) = %q, want %q", LangEn, got, wantEn)
	}

	withFallback := NewErrorWithFallback("固定的文本", MsgDBMigrateFixPGSeqMainFail).WithCause(raw)
	if got := withFallback.Error(); got != "固定的文本" {
		t.Errorf("设置了 Fallback 的错误 Error() = %q, want 固定的文本", got)
	}
	if got := withFallback.TranslateLocalized(DefaultLang); got != prefix+raw.Error() {
		t.Errorf("设置了 Fallback 的错误 TranslateLocalized(%s) = %q, want %q", DefaultLang, got, prefix+raw.Error())
	}

	if !errors.Is(nested, raw) || !errors.Is(nested, inner) {
		t.Error("带 Cause 的错误应当在错误链上带着 Cause 与它自己的 Cause")
	}
}
