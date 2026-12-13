#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT"

usage() {
  cat <<'EOF'
用法: ./start.sh [选项]

选项:
  -h, --help       显示帮助
  --reset          停止服务后恢复初始状态，交互选择是否清理远端源文件
  --reset-access   停止服务后把管理员重置为 admin/admin123，其他数据保留

不传选项时构建并启动服务。配置文件为同目录的 config.conf。
EOF
}

case "${1:-}" in
  -h|--help|help)
    usage
    exit 0
    ;;
  --reset|--reset-access|"") ;;
  *)
    echo "未知参数: $1" >&2
    usage >&2
    exit 2
    ;;
esac

trim() {
  local value="$1"
  value="${value#"${value%%[![:space:]]*}"}"
  value="${value%"${value##*[![:space:]]}"}"
  printf '%s' "$value"
}

unquote() {
  local value="$1"
  if [[ "$value" == \"*\" && "$value" == *\" ]]; then
    value="${value:1:${#value}-2}"
  elif [[ "$value" == \'*\' && "$value" == *\' ]]; then
    value="${value:1:${#value}-2}"
  fi
  printf '%s' "$value"
}

GO_BIN="go"
LISTEN_ADDR="0.0.0.0"
LISTEN_PORT="6044"
CONFIG_JSON="data/config.json"

if [[ ! -f "$ROOT/config.conf" ]]; then
  echo "缺少 $ROOT/config.conf，可先复制 config.conf.example 为 config.conf" >&2
  exit 1
fi
while IFS='=' read -r raw_key raw_value; do
  key="$(trim "$raw_key")"
  [[ -z "$key" || "$key" == \#* ]] && continue
  value="$(unquote "$(trim "$raw_value")")"
  case "$key" in
    GO_BIN) GO_BIN="$value" ;;
    LISTEN_ADDR) LISTEN_ADDR="$value" ;;
    LISTEN_PORT) LISTEN_PORT="$value" ;;
    CONFIG_JSON) CONFIG_JSON="$value" ;;
    *) echo "忽略未知配置项: $key" >&2 ;;
  esac
done < "$ROOT/config.conf"

if [[ -z "$GO_BIN" ]]; then
  echo "config.conf 的 GO_BIN 不能为空" >&2
  exit 1
fi
if [[ "$GO_BIN" == */* ]]; then
  if [[ ! -x "$GO_BIN" ]]; then
    echo "Go 不可执行: $GO_BIN" >&2
    exit 1
  fi
elif ! command -v "$GO_BIN" >/dev/null 2>&1; then
  echo "找不到 Go 命令: $GO_BIN，请在 config.conf 的 GO_BIN 填写绝对路径，例如 /usr/lib/go-1.27/bin/go" >&2
  exit 1
fi

if [[ -z "$LISTEN_ADDR" ]]; then
  LISTEN_ADDR="0.0.0.0"
fi
if [[ ! "$LISTEN_PORT" =~ ^[0-9]+$ ]] || (( LISTEN_PORT < 1 || LISTEN_PORT > 65535 )); then
  echo "监听端口无效: $LISTEN_PORT" >&2
  exit 1
fi

if [[ "$LISTEN_ADDR" == \[*\] ]]; then
  LISTEN="$(printf '%s:%s' "$LISTEN_ADDR" "$LISTEN_PORT")"
  PROBE_HOST="${LISTEN_ADDR:1:${#LISTEN_ADDR}-2}"
elif [[ "$LISTEN_ADDR" == *:* ]]; then
  LISTEN="[$LISTEN_ADDR]:$LISTEN_PORT"
  PROBE_HOST="$LISTEN_ADDR"
else
  LISTEN="$LISTEN_ADDR:$LISTEN_PORT"
  PROBE_HOST="$LISTEN_ADDR"
fi
case "$PROBE_HOST" in
  0.0.0.0|"") PROBE_HOST="127.0.0.1" ;;
  ::) PROBE_HOST="::1" ;;
esac
if [[ "$PROBE_HOST" == *:* ]]; then
  PROBE_ADDR="[$PROBE_HOST]:$LISTEN_PORT"
else
  PROBE_ADDR="$PROBE_HOST:$LISTEN_PORT"
fi

HEALTH_OK=0
PORT_IN_USE=0
if command -v curl >/dev/null 2>&1; then
  if body="$(curl -fsS --max-time 2 "http://$PROBE_ADDR/api/health" 2>/dev/null)"; then
    if [[ "$body" == *'"app":"tinymr"'* ]]; then
      HEALTH_OK=1
    fi
  fi
fi
if command -v ss >/dev/null 2>&1; then
  if ss -ltn "sport = :$LISTEN_PORT" 2>/dev/null | tail -n +2 | grep -q .; then
    PORT_IN_USE=1
  fi
elif (exec 3<>"/dev/tcp/$PROBE_HOST/$LISTEN_PORT") 2>/dev/null; then
  exec 3>&-
  PORT_IN_USE=1
fi

if [[ "${1:-}" == "--reset" || "${1:-}" == "--reset-access" ]]; then
  if [[ "$HEALTH_OK" == 1 || "$PORT_IN_USE" == 1 ]]; then
    echo "检测到 $PROBE_ADDR 已有监听，请先停止 TinyMR 或占用该端口的进程。" >&2
    exit 1
  fi
else
  if [[ "$HEALTH_OK" == 1 ]]; then
    echo "TinyMR 已在 $PROBE_ADDR 运行。"
    exit 0
  fi
  if [[ "$PORT_IN_USE" == 1 ]]; then
    echo "$PROBE_ADDR 已被其他程序占用，请修改 config.conf 的监听端口。" >&2
    exit 1
  fi
fi

mkdir -p "$ROOT/.build"
TMP_BIN="$ROOT/.build/tinymr.tmp.$$"
trap 'rm -f "$TMP_BIN"' EXIT
echo "正在构建 TinyMR..."
CGO_ENABLED=0 "$GO_BIN" build -trimpath -o "$TMP_BIN" ./cmd/tinymr
mv -f "$TMP_BIN" "$ROOT/.build/tinymr"
trap - EXIT

export TINYMR_LISTEN="$LISTEN"
cd "$ROOT"
case "${1:-}" in
  --reset)
    exec "$ROOT/.build/tinymr" -config "$CONFIG_JSON" -reset
    ;;
  --reset-access)
    exec "$ROOT/.build/tinymr" -config "$CONFIG_JSON" -reset-access
    ;;
  *)
    exec "$ROOT/.build/tinymr" -config "$CONFIG_JSON"
    ;;
esac
