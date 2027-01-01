#!/usr/bin/env bash
# Launch the Go + Vue graphical installer wizard.
set -Eeuo pipefail

WIZARD_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="$WIZARD_DIR/dst-install-wizard-linux-amd64"

if [[ ! -x "$BIN" ]]; then
    if command -v go >/dev/null 2>&1; then
        (cd "$WIZARD_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o "$BIN" .)
    else
        printf '[dst-wizard] 错误: 缺少预编译二进制 %s，且未找到 go 编译器\n' "$BIN" >&2
        exit 1
    fi
fi

exec "$BIN" "$@"
