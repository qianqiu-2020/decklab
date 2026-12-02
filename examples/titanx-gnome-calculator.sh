#!/bin/sh
# TitanX 上位机 Shell 用例。目标板应已登录 GNOME 测试桌面。
set -eu

exec case-cli visual-test -- \
    '从 GNOME 总览搜索并打开计算器。确认焦点在输入区，输入 19+23，按 Enter 求值并截图。每次输入前先截图。' \
    '计算器显示本次计算的结果 42。输入区只显示 19+23 时尚未通过。'
