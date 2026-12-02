package dbstore

import (
	"bytes"
	"cmp"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm/clause"
)

// formatNames 把一组列名写成逗号分隔的列表。
func formatNames(names []string) string {
	return strings.Join(names, ", ")
}

// formatKey 把一个 Key 的取值写成带括号的列表。
func formatKey(key []any) string {
	parts := make([]string, len(key))
	for i, value := range key {
		parts[i] = displayValue(value)
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// formatMissingKeys 写出核对时缺失的 key，最多列出 maxMissingKeysInError 个。
func formatMissingKeys(missing []keyedRow) string {
	const maxMissingKeysInError = 20
	limit := min(len(missing), maxMissingKeysInError)
	parts := make([]string, limit)
	for i := range parts {
		parts[i] = formatKey(missing[i].key)
	}
	if len(missing) > limit {
		return fmt.Sprintf("%s 等 %d 个", strings.Join(parts, " "), len(missing))
	}
	return strings.Join(parts, " ")
}

// isExpressionValue 报告取值会不会被 GORM 写进语句文本而不是绑定成一个参数：实现了 clause.Expression 的值
// （如带数据库默认值的列在零值行上取到的 DEFAULT）以及 clause.Column、clause.Table。
func isExpressionValue(value any) bool {
	switch value.(type) {
	case nil:
		return false
	case clause.Expression, clause.Column, clause.Table:
		return true
	}
	return false
}

// isNullValue 报告取值绑定后是不是 NULL：空接口、空指针、值为 nil 的 driver.Valuer 与空字节串。
func isNullValue(value any) bool {
	normalized, err := normalizeKeyValue(value)
	return err == nil && normalized == nil
}

// normalizeKeyValue 把一个 Key 列的取值换成可比较的规范形态：nil（NULL）、bool、int64、uint64、float64、
// time.Time、string 或 []byte。指针取其指向的值，driver.Valuer 取它交给驱动的值；序列化字段与自定义类型的
// 取值因此与写入语句时同一个形态。其余类型无法比较，返回错误。
func normalizeKeyValue(value any) (any, error) {
	base, err := unwrapKeyValue(value)
	if err != nil {
		return nil, err
	}
	return canonicalKeyValue(base)
}

// unwrapKeyValue 把一个 Key 列的取值层层解开，得到交给驱动的那个值：指针取其指向的值，driver.Valuer 取它
// 交给驱动的值。空接口、空指针与值为 NULL 的 driver.Valuer 都是 nil。
func unwrapKeyValue(value any) (any, error) {
	for value != nil {
		if valuer, ok := value.(driver.Valuer); ok && !isNilPointer(value) {
			driverValue, err := valuer.Value()
			if err != nil {
				return nil, err
			}
			value = driverValue
			continue
		}
		rv := reflect.ValueOf(value)
		if rv.Kind() != reflect.Ptr && rv.Kind() != reflect.Interface {
			return value, nil
		}
		if rv.IsNil() {
			return nil, nil
		}
		value = rv.Elem().Interface()
	}
	return nil, nil
}

// canonicalKeyValue 把解开后的取值换成规范形态。时间截到微秒：数据库的时间列最多保存到微秒，时间键写入时
// 同样截到微秒（见 newKeyedWrite），微秒以下的尾数不参与同批查重与事后核对。
func canonicalKeyValue(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Bool:
		return rv.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint(), nil
	case reflect.Float32, reflect.Float64:
		return rv.Float(), nil
	case reflect.String:
		return rv.String(), nil
	case reflect.Slice:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			if rv.IsNil() {
				return nil, nil
			}
			return rv.Bytes(), nil
		}
	case reflect.Struct:
		if t, ok := value.(time.Time); ok {
			return t.Truncate(time.Microsecond), nil
		}
	}
	return nil, fmt.Errorf("不支持 %T 类型的取值", value)
}

// isNilPointer 报告 value 是不是空指针。
func isNilPointer(value any) bool {
	rv := reflect.ValueOf(value)
	return rv.Kind() == reflect.Ptr && rv.IsNil()
}

// foldDamengString 按达梦的字符串比较规则折叠字符串：不区分大小写、尾随空格视为相同。
func foldDamengString(s string) string {
	return strings.ToUpper(strings.TrimRight(s, " "))
}

// keyCode 给出 Key 取值的文本形态：同一段 Key 的两个取值相等都当且仅当文本相同。fold 为真时字符串按达梦的
// 比较规则折叠。字符串与字节串带长度前缀，拼接后不会歧义。
func keyCode(key []any, fold bool) string {
	var code strings.Builder
	for _, value := range key {
		switch v := value.(type) {
		case nil:
			code.WriteString("N")
		case bool:
			if v {
				code.WriteString("B1")
			} else {
				code.WriteString("B0")
			}
		case int64:
			code.WriteString("I" + strconv.FormatInt(v, 10))
		case uint64:
			code.WriteString("U" + strconv.FormatUint(v, 10))
		case float64:
			code.WriteString("F" + strconv.FormatFloat(v, 'g', -1, 64))
		case time.Time:
			code.WriteString("T" + v.UTC().Format(time.RFC3339Nano))
		case string:
			if fold {
				v = foldDamengString(v)
			}
			code.WriteString("S" + strconv.Itoa(len(v)) + ":" + v)
		case []byte:
			code.WriteString("D" + strconv.Itoa(len(v)) + ":")
			code.Write(v)
		}
		code.WriteByte(';')
	}
	return code.String()
}

// keyRank 给出规范形态在比较时的类别序：NULL 最小，其后依次是布尔、整数、无符号整数、浮点数、时间、
// 字符串、字节串。同一列的取值类别相同，只有 NULL 例外。
func keyRank(value any) int {
	switch value.(type) {
	case nil:
		return 0
	case bool:
		return 1
	case int64:
		return 2
	case uint64:
		return 3
	case float64:
		return 4
	case time.Time:
		return 5
	case string:
		return 6
	default:
		return 7
	}
}

// compareKeys 按 Key 的顺序逐列比较两个 Key，规范形态见 normalizeKeyValue。
func compareKeys(a, b []any) int {
	for i := range a {
		if c := compareKeyValues(a[i], b[i]); c != 0 {
			return c
		}
	}
	return 0
}

// compareKeyValues 比较两个规范形态的取值：NULL 最小；字节串按字节序；时间按先后。
func compareKeyValues(a, b any) int {
	rankA, rankB := keyRank(a), keyRank(b)
	if rankA != rankB {
		return cmp.Compare(rankA, rankB)
	}
	switch x := a.(type) {
	case nil:
		return 0
	case bool:
		if x == b.(bool) {
			return 0
		}
		if x {
			return 1
		}
		return -1
	case int64:
		return cmp.Compare(x, b.(int64))
	case uint64:
		return cmp.Compare(x, b.(uint64))
	case float64:
		return cmp.Compare(x, b.(float64))
	case time.Time:
		return x.Compare(b.(time.Time))
	case string:
		return strings.Compare(x, b.(string))
	case []byte:
		return bytes.Compare(x, b.([]byte))
	}
	return 0
}

// displayValue 把一个取值写成适合放进错误信息的短文本：过长的字符串与字节串截断。
func displayValue(value any) string {
	if normalized, err := normalizeKeyValue(value); err == nil {
		value = normalized
	}
	switch v := value.(type) {
	case nil:
		return "NULL"
	case bool:
		return strconv.FormatBool(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case time.Time:
		return v.Format(time.RFC3339Nano)
	case string:
		return strconv.Quote(truncateDisplay(v))
	case []byte:
		return strconv.Quote(truncateDisplay(string(v)))
	default:
		return fmt.Sprintf("%v", value)
	}
}

// truncateDisplay 把过长的文本截到 64 个字节以内并加上省略号。
func truncateDisplay(s string) string {
	const displayLimit = 64
	if len(s) <= displayLimit {
		return s
	}
	return s[:displayLimit] + "…"
}
