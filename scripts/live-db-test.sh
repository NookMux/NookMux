#!/usr/bin/env bash
set -euo pipefail

# 在真实数据库上跑 Go 测试。每种数据库各起一个 go test 进程、只连一种库，与生产
# 进程一致；依赖真实库的测试经 internal/store/storetest 读取下面的环境变量，
# 未设置 NOOKMUX_TEST_KIND 的进程里这些测试直接跳过。
#
# 用法：
#   scripts/live-db-test.sh <kind|all> [go test 参数...]
#     kind: sqlite | mysql | postgres | opengauss | kingbase | dameng
#     all: 依次在六个库上各跑一遍，要求六个库的 DSN 齐全
#   例：scripts/live-db-test.sh all -run TestLive -v ./internal/store/...
#       只跑其中几个库时每个种类各运行一次，例如 scripts/live-db-test.sh mysql -run TestLive ./internal/store/...
#
# 环境变量：
#   NOOKMUX_TEST_DSN_<KIND>   各库的 DSN，KIND 为大写种类名：
#                             NOOKMUX_TEST_DSN_MYSQL / _POSTGRES / _OPENGAUSS /
#                             _KINGBASE / _DAMENG。SQLite 不需要 DSN，测试自建临时文件库
#   NOOKMUX_TEST_LOCK_DIR     可选。设置后在 <该目录>/live-db-test-<kind>.lock 上用 flock
#                             串行化各会话对同一种库的访问（多个会话共用同一组测试库时使用）。
#                             锁按 kind 划分：把另一种库用作日志库的测试会写入对方库，
#                             两个会话分别跑这两种库时不受锁保护
#
# 行为：
#   - 为每个 kind 导出 NOOKMUX_TEST_KIND、NOOKMUX_TEST_DSN 与全部已设置的
#     NOOKMUX_TEST_DSN_* 后运行 go test；
#   - all 依次跑六个 kind，每个 kind 的 DSN 都必须已设置：有库未设置 DSN 时不运行任何
#     库，列出缺少的库种类并以非零退出码结束。只跑其中几个库时逐个指定 kind，
#     指定的 kind 未设置 DSN 同样按错误退出；
#   - 任一库测试失败，脚本最终退出码非零；
#   - 数据库状态不在 go test 的缓存键里，参数未显式带 -count 时默认追加 -count=1，
#     保证每次都真正触达数据库；go test 默认并发运行多个包的测试二进制，同库的包
#     会互相清表，参数未显式带 -p 时默认追加 -p 1 让各包串行运行。
#
# 注意：测试会清空 DSN 所指库中的全部数据表，切勿指向生产库。

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

KINDS=(sqlite mysql postgres opengauss kingbase dameng)

usage() {
  cat <<'EOF'
用法: scripts/live-db-test.sh <kind|all> [go test 参数...]
  kind: sqlite | mysql | postgres | opengauss | kingbase | dameng
  all:  依次在六个库上各跑一遍，要求六个库的 DSN 齐全；只跑其中几个库时逐个指定 kind
EOF
}

if [ "$#" -eq 0 ] || [ "$1" = "-h" ] || [ "$1" = "--help" ]; then
  usage
  if [ "$#" -eq 0 ]; then
    exit 2
  fi
  exit 0
fi

TARGET_KIND="$1"
shift

if [ "$TARGET_KIND" != "all" ]; then
  known=0
  for kind in "${KINDS[@]}"; do
    if [ "$kind" = "$TARGET_KIND" ]; then
      known=1
    fi
  done
  if [ "$known" -ne 1 ]; then
    echo "未知的数据库种类: $TARGET_KIND" >&2
    usage >&2
    exit 2
  fi
fi

# go test 参数：未显式带 -count 时默认 -count=1，避免拿到缓存结果而不触达数据库；
# 未显式带 -p 时默认 -p 1，各包的测试二进制串行运行，不会在同库上互相清表。
GO_TEST_ARGS=("$@")
HAS_COUNT=0
HAS_PARALLEL=0
for arg in "${GO_TEST_ARGS[@]}"; do
  case "$arg" in
    -count|--count|-count=*|--count=*) HAS_COUNT=1 ;;
    -p|--p|-p=*|--p=*) HAS_PARALLEL=1 ;;
  esac
done
if [ "$HAS_COUNT" -eq 0 ]; then
  GO_TEST_ARGS=(-count=1 "${GO_TEST_ARGS[@]}")
fi
if [ "$HAS_PARALLEL" -eq 0 ]; then
  GO_TEST_ARGS=(-p 1 "${GO_TEST_ARGS[@]}")
fi

# dsn_var <kind>: 该库 DSN 的环境变量名
dsn_var() {
  printf 'NOOKMUX_TEST_DSN_%s\n' "${1^^}"
}

# all 要在六个库上各跑一遍，先核对 DSN 是否齐全：缺了任何一个都不运行，列出缺少的库并
# 以非零退出码结束。只配了一部分库的 all 不得以成功退出，被当成六个库都跑过了。
if [ "$TARGET_KIND" = "all" ]; then
  missing=()
  for kind in "${KINDS[@]}"; do
    var="$(dsn_var "$kind")"
    if [ "$kind" != "sqlite" ] && [ -z "${!var:-}" ]; then
      missing+=("$kind（未设置 $var）")
    fi
  done
  if [ "${#missing[@]}" -ne 0 ]; then
    echo "错误：all 要在六个库上各跑一遍，以下库未设置 DSN：" >&2
    for item in "${missing[@]}"; do
      echo "  $item" >&2
    done
    echo "只跑其中几个库时逐个指定种类，每个种类各运行一次，例如：scripts/live-db-test.sh mysql <go test 参数...>" >&2
    exit 1
  fi
fi

# with_lock <kind> <命令...>: 设置了 NOOKMUX_TEST_LOCK_DIR 时，先持有该库的排它锁再执行
with_lock() {
  local kind="$1"
  shift
  if [ -z "${NOOKMUX_TEST_LOCK_DIR:-}" ]; then
    "$@"
    return
  fi
  local lock_file="$NOOKMUX_TEST_LOCK_DIR/live-db-test-$kind.lock"
  mkdir -p "$NOOKMUX_TEST_LOCK_DIR"
  exec 9>"$lock_file"
  if ! flock -n 9; then
    echo "等待其它会话释放 $kind 的测试库（$lock_file）..."
    flock 9
  fi
  echo "已取得 $kind 的测试库锁: $lock_file"

  local rc=0
  "$@" || rc=$?
  exec 9>&-
  return "$rc"
}

# run_kind <kind>: 在子 shell 里为该库导出环境变量并起一个 go test 进程
run_kind() (
  local kind="$1"
  local var dsn
  var="$(dsn_var "$kind")"
  dsn="${!var:-}"
  echo "===== $kind ====="

  if [ "$kind" != "sqlite" ] && [ -z "$dsn" ]; then
    echo "错误：未设置 $var，无法在 $kind 上运行" >&2
    exit 1
  fi

  # 其余库的 DSN 一并导出，供「主库与日志库不同种类」的测试选用
  local other name
  for other in "${KINDS[@]}"; do
    name="$(dsn_var "$other")"
    if [ -n "${!name:-}" ]; then
      export "$name"
    fi
  done
  export NOOKMUX_TEST_KIND="$kind" NOOKMUX_TEST_DSN="$dsn"

  with_lock "$kind" go test "${GO_TEST_ARGS[@]}"
)

if [ "$TARGET_KIND" = "all" ]; then
  rc=0
  for kind in "${KINDS[@]}"; do
    run_kind "$kind" || rc=1
  done
  exit "$rc"
fi
run_kind "$TARGET_KIND"
