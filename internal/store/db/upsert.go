package dbstore

import (
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// keyedWriteAttempts 是达梦上一批最多执行的次数，含首次。
const keyedWriteAttempts = 3

// savepointSeq 给出保存点名字的序号，进程内不重复。
var savepointSeq atomic.Uint64

// Upsert 按唯一键写入或覆盖一批行：Key 没有既有行时插入整行，已有既有行时只把 Overwrite 里的列换成本次
// 写入值，其余列保持既有值。不做累加，累加用普通 UPDATE。
//
// rows 是单个模型或模型切片的指针。spec.Key 须是模型的全部主键列，或某个完整唯一键（NOT NULL 列上的唯一
// 索引，或 unique 标签）的全部列；spec.Overwrite 是命中既有行后被覆盖的列，不含 Key 的列，必填。
// MySQL 上表里不能有 Key 以外的唯一键（自增主键不计）：ON DUPLICATE KEY UPDATE 不认冲突目标，
// 撞到别的唯一键时会改写被撞到的那一行。违者返回错误，不触库。
//
// 取值规则与 Create 相同（带 default 标签的零值字段取默认值，创建时间取当前时间，自增主键由数据库
// 生成，取非零值被拒绝），但取值在 rows 的副本上进行：调用方的内容不被修改，主键不回填，创建与保存的
// 钩子都不触发。Key 含时间列时，时间键截到微秒后写入、查重与核对：数据库的时间列最多保存到微秒，
// 微秒以下的尾数不参与比较。
//
// 多批按 Key 排序后依次执行，全部在同一个事务里，任一批失败整体回滚；已在事务里则沿用调用方的事务。
// 达梦上每一批先按键锁住既有行再写入，落库行数不足时整批重做，重做仍不足返回 ErrUpsertIncomplete。
func (h *Handle) Upsert(rows any, spec dialect.UpsertSpec) error {
	db := h.gormDB()
	if db == nil {
		return errors.New("Upsert 需要一个数据库句柄")
	}
	if db.Error != nil {
		return db.Error
	}
	kind := h.Dialect.Kind()
	write, err := newKeyedWrite(db, h.Dialect, rows, spec.Key, kind == dialect.Dameng)
	if err != nil {
		return err
	}
	if err := write.checkOverwrite(kind, spec.Overwrite); err != nil {
		return err
	}
	return write.run(h, func(r *batchRunner, no int, batch []keyedRow) error {
		return r.upsert(no, batch, spec)
	})
}

// InsertIgnore 插入一批行：key 上已有既有行的行被跳过，既有行不被改写，其余行照常插入。
//
// rows 是单个模型或模型切片的指针，key 是冲突目标，须是模型的全部主键列，或某个完整唯一键（NOT NULL 列
// 上的唯一索引，或 unique 标签）的全部列；每一行 key 的每一列都不得为 NULL。表上可以有 key 以外的唯一键，
// 但撞到它的行在 MySQL 与 openGauss 上被静默跳过，表现为核对不等。
//
// 取值、排序、切批、事务与 Upsert 相同：取值在副本上进行，调用方的内容不被修改，钩子不触发；多批在同一
// 个事务里，已在事务里则沿用。每一批的语句之后在同一事务里取出表里这批 key 的行核对，全部都在表里才算
// 成功：MySQL 与 openGauss 上撞到 key 以外的唯一键的行被跳过，这里返回 ErrInsertIgnoreIncomplete。达梦上
// 语句出错或核对不等时整批重做，重做 3 次后仍失败时核对不等返回 ErrInsertIgnoreIncomplete，语句错误
// 原样返回。
func (h *Handle) InsertIgnore(rows any, key []string) error {
	db := h.gormDB()
	if db == nil {
		return errors.New("InsertIgnore 需要一个数据库句柄")
	}
	if db.Error != nil {
		return db.Error
	}
	write, err := newKeyedWrite(db, h.Dialect, rows, key, h.Dialect.Kind() == dialect.Dameng)
	if err != nil {
		return err
	}
	if err := write.checkKeysNotNull(); err != nil {
		return err
	}
	return write.run(h, func(r *batchRunner, no int, batch []keyedRow) error {
		return r.insertIgnore(no, batch)
	})
}

// newSavepointName 给出一个进程内不重复的保存点名。
func newSavepointName() string {
	return "dbstore_sp" + strconv.FormatUint(savepointSeq.Add(1), 10)
}

// upsert 在事务里按键写入一批。
//
// 达梦上每一次尝试按「先按键锁住既有行 → 打保存点 → 执行语句」进行。语句报告的受影响行数等于批里的行数
// 即做满：MERGE 在并发下会不报错而少做，没做满时受影响行数小于批里的行数，但它不是落库行数。做满就释放
// 保存点；不足就作废保存点后整批重做，重做的值与首次相同，回滚到保存点后这一批没有留下任何写入；
// 语句出错也作废保存点，随后立即返回这个错误，不重做：撞唯一键、违反非空这类错误重做也不会成功，
// 新键的批互相重叠时的死锁也走这里。其余五个数据库只执行语句，不建保存点、不重做。
func (r *batchRunner) upsert(no int, batch []keyedRow, spec dialect.UpsertSpec) error {
	dialectBatch := dialect.UpsertBatch{
		Table:   r.write.table,
		Columns: r.write.columns,
		Rows:    r.valuesOf(batch),
		Spec:    spec,
	}
	dameng := r.dialect.Kind() == dialect.Dameng
	attempts := 1
	if dameng {
		attempts = keyedWriteAttempts
	}

	for attempt := 1; ; attempt++ {
		name := ""
		if dameng {
			if err := r.lockKeys(batch); err != nil {
				return err
			}
			name = newSavepointName()
			if err := r.control("SAVEPOINT " + name); err != nil {
				return fmt.Errorf("第 %d 批建立保存点失败: %w", no, err)
			}
		}

		applied, err := r.dialect.Upsert(r.private, dialectBatch)
		if err == nil && applied == len(batch) {
			if !dameng {
				return nil
			}
			if err := r.control("RELEASE SAVEPOINT " + name); err != nil {
				return fmt.Errorf("第 %d 批已写入，释放保存点失败: %w", no, err)
			}
			return nil
		}

		failure := err
		if failure == nil {
			failure = fmt.Errorf("%w：第 %d 批期望写入 %d 行，语句报告的受影响行数是 %d（它不等于落库行数）",
				ErrUpsertIncomplete, no, len(batch), applied)
		}
		if !dameng {
			return failure
		}
		if err := r.discardSavepoint(name, failure); err != nil {
			return err
		}
		if err != nil || attempt == attempts {
			return failure
		}
	}
}

// insertIgnore 在事务里只插入一批，语句之后核对这一批的 key 是否都在表里。
//
// 达梦上每一次尝试打自己的保存点，语句出错或核对不等都作废保存点后整批重做，核对通过后释放保存点。
// 其余五个数据库不建保存点、不重做：语句出错原样返回，核对不等返回 ErrInsertIgnoreIncomplete。
func (r *batchRunner) insertIgnore(no int, batch []keyedRow) error {
	dialectBatch := dialect.InsertBatch{
		Table:   r.write.table,
		Columns: r.write.columns,
		Rows:    r.valuesOf(batch),
		Key:     r.write.key,
	}
	dameng := r.dialect.Kind() == dialect.Dameng
	attempts := 1
	if dameng {
		attempts = keyedWriteAttempts
	}

	for attempt := 1; ; attempt++ {
		name := ""
		if dameng {
			name = newSavepointName()
			if err := r.control("SAVEPOINT " + name); err != nil {
				return fmt.Errorf("第 %d 批建立保存点失败: %w", no, err)
			}
		}

		failure := r.dialect.InsertIgnore(r.private, dialectBatch)
		if failure == nil {
			missing, err := r.verify(batch)
			switch {
			case err != nil:
				failure = err
			case len(missing) > 0:
				failure = fmt.Errorf("%w：第 %d 批期望 %d 个 key 的行都在表里，核对到 %d 行，缺 %s",
					ErrInsertIgnoreIncomplete, no, len(batch), len(batch)-len(missing), formatMissingKeys(missing))
			}
		}
		if failure == nil {
			if !dameng {
				return nil
			}
			if err := r.control("RELEASE SAVEPOINT " + name); err != nil {
				return fmt.Errorf("第 %d 批已写入并核对，释放保存点失败: %w", no, err)
			}
			return nil
		}

		if !dameng {
			return failure
		}
		if err := r.discardSavepoint(name, failure); err != nil {
			return err
		}
		if attempt == attempts {
			return failure
		}
	}
}

// discardSavepoint 回滚到这一批的保存点并释放它。cause 是让这一批作废的错误，作废保存点的命令自己出错时
// 与它的错误一起返回。ROLLBACK TO 不删除保存点，而一个事务里未释放的保存点最多 512 个，所以回滚之后
// 随即释放。ROLLBACK TO 出错说明这个事务已经不能再用，这时不再释放，返回的错误里同时带着两次的错误，
// 外层事务不得再在这个连接上执行。
func (r *batchRunner) discardSavepoint(name string, cause error) error {
	if err := r.control("ROLLBACK TO SAVEPOINT " + name); err != nil {
		return fmt.Errorf("%w；回滚到保存点也失败: %w", cause, err)
	}
	if err := r.control("RELEASE SAVEPOINT " + name); err != nil {
		return fmt.Errorf("%w；释放保存点失败: %w", cause, err)
	}
	return nil
}

// lockKeys 先按键做 SELECT … FOR UPDATE，把这一批里已经有既有行的行锁住（达梦）。取回的 key 不用。
func (r *batchRunner) lockKeys(batch []keyedRow) error {
	for _, segment := range r.write.keySegments(batch) {
		if _, err := r.selectKeys(segment, true); err != nil {
			return fmt.Errorf("按键锁住表 %s 的既有行失败: %w", r.write.table, err)
		}
	}
	return nil
}

// verify 取出表里这一批 key 的 key 列，返回表里找不到的行。核对语句只取 key 列，不用 COUNT 或 DISTINCT。
// 读回的 key 与批里的 key 按同批查重时的规则比较（规范形态见 normalizeKeyValue）：达梦上字符串不区分
// 大小写、尾随空格视为相同，时间按微秒。
func (r *batchRunner) verify(batch []keyedRow) ([]keyedRow, error) {
	// MySQL 默认的可重复读下，事务做过一次普通读之后普通 SELECT 只能看到那次读取时的快照，核对必须是
	// 当前读。其余四个数据库默认读提交，普通 SELECT 就能读到别的连接刚提交的行；达梦上核对带 FOR UPDATE
	// 在并发下会报死锁。
	lock := r.dialect.Kind() == dialect.MySQL
	found := make(map[string]struct{}, len(batch))
	for _, segment := range r.write.keySegments(batch) {
		keys, err := r.selectKeys(segment, lock)
		if err != nil {
			return nil, fmt.Errorf("核对表 %s 的 key 失败: %w", r.write.table, err)
		}
		for _, key := range keys {
			normalized := make([]any, len(key))
			for i, value := range key {
				if normalized[i], err = normalizeKeyValue(value); err != nil {
					return nil, fmt.Errorf("读回表 %s 的 Key 列失败: %w", r.write.table, err)
				}
			}
			found[keyCode(normalized, r.write.fold)] = struct{}{}
		}
	}

	var missing []keyedRow
	for _, row := range batch {
		if _, ok := found[row.code]; !ok {
			missing = append(missing, row)
		}
	}
	return missing, nil
}
