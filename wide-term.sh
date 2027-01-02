#!/bin/bash
# wide-term.sh — 把当前终端的逻辑宽度设为很长（默认 2048 列），
# 避免安装日志、面板日志等长行被折叠错位。
#
# 用法：
#   bash wide-term.sh          # 设置当前终端宽度（2048 列）
#   bash wide-term.sh 4096     # 自定义列数
#   source wide-term.sh        # 同上，并让当前 shell 的 COLUMNS 也生效
#
# 说明：通过 stty cols 修改伪终端窗口大小，对终端本身生效；
# 浏览器/网页终端里无法拉长的是你本地浏览器窗口，这里只是让程序不再按窄屏排版。
set -u

cols="${1:-2048}"
case "$cols" in
    ''|*[!0-9]*) echo "[wide-term] 列数必须是正整数: $cols" >&2; exit 1 ;;
esac
(( cols >= 80 )) || { echo "[wide-term] 列数至少为 80: $cols" >&2; exit 1; }

COLUMNS="$cols"
export COLUMNS

if [[ -t 1 ]]; then
    stty cols "$cols" 2>/dev/null || echo "[wide-term] 警告: stty cols 设置失败（当前不是可设置的终端？）" >&2
fi

echo "[wide-term] 终端宽度已设置为 $cols 列"
