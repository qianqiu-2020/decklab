//go:build decklab_registry_slice

package stationvisual

// The model judges the actual focus, candidate text and unsaved document.
// Input policy and collector receipts are verified independently.
func pinyinInstructions(step int) string {
	const rule = "仅按本步操作，每次先核对最新画面及焦点，未确认时报告 INCONCLUSIVE。禁止直接输入文本或粘贴。"
	switch step {
	case 1:
		return rule + "先看最新画面。上方搜索框和底部程序坞表示已在 GNOME 总览，此时不要按 Super_L。仅在普通桌面按一次 Super_L，等总览出现。优先点击可确认的文本编辑器图标（通常是白纸和橙色铅笔）。若刚打开总览且没有图标，用 press_desktop_key 逐个搜 text，每次只发一个字母，核实搜索结果选中文本编辑器后才按 Return。等编辑器窗口位于前台，按一次 Control_L+n，再核对新文档、光标和正文。"
	case 2, 9:
		return rule + "仅发一次 Control_L 与 space 组合键。"
	case 8:
		return rule + "仅在候选可见时，用对应数字键、首选项的空格键或点击目标候选选字。"
	case 10:
		return rule + "只关闭本次文档，按 Ctrl+w。无保存提示时直接核对结果。有提示时点击放弃，或用 Tab 或方向键移动焦点，确认焦点在放弃后才按 Return。不要保存。"
	}
	return rule + "仅用 press_desktop_key 发一次本步要求的单个字母，不加修饰键。"
}
