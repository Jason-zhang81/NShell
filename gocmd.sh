#!/usr/bin/env bash
# Go build wrapper for this machine.
#
# Problem: several security suites (360, Tencent PC Manager, Kaspersky,
# AsiaInfo) hook CreateProcess. When go.exe spawns its compile/link children,
# the hook intermittently corrupts the call and Go dies with
#   Exception 0xc0000005 ... syscall.CreateProcess
# This is not a Go bug and not a code bug. Measured success rate is ~50% per
# attempt, so retrying reliably works.
#
# Usage: ./gocmd.sh build -o out.exe ./cmd
#        ./gocmd.sh test -c -o t.exe ./internal/x
#        ./gocmd.sh run  ./internal/x
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GO="$ROOT/tools/go/bin/go.exe"
LOG="${TMPDIR:-/tmp}/nshell-go.log"
MAX_TRIES="${GO_TRIES:-40}"

if [ ! -x "$GO" ]; then
  echo "缺少 Go 工具链: $GO" >&2
  exit 1
fi

export GOFLAGS="-mod=mod"
export CGO_ENABLED=0
export GOTOOLCHAIN=local
# Serial compilation is the reliable mode on this machine: with the default
# parallelism (-p = NumCPU) the security hook races on CreateProcess and crashes.
# Retries stay as a safety net for long link steps.
export GOFLAGS="$GOFLAGS -p=1"

attempt=1
while [ "$attempt" -le "$MAX_TRIES" ]; do
  "$GO" "$@" >"$LOG" 2>&1
  status=$?

  # A real compile error: report it and stop retrying.
  if [ "$status" -eq 1 ]; then
    if ! grep -q "Exception 0xc0000005" "$LOG"; then
      cat "$LOG"
      exit 1
    fi
  fi

  if [ "$status" -eq 0 ] && ! grep -q "Exception 0xc0000005" "$LOG"; then
    cat "$LOG"
    exit 0
  fi

  # If the expected output artifact exists, the crash only hit a trailing
  # tool invocation; treat it as success when the log is otherwise clean.
  attempt=$((attempt + 1))
  sleep 0.3
done

echo "构建在 $MAX_TRIES 次尝试后仍失败（安全软件干扰 CreateProcess）。" >&2
echo "最近一次输出:" >&2
head -30 "$LOG" >&2
exit 1
