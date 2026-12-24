//go:build decklab_registry_slice

package stationvisual

// The model judges the actual focus, candidate text and unsaved document.
// Input policy and collector receipts are verified independently.
func pinyinInstructions(step int) string {
	const rule = "仅按本步操作，每次先核对最新画面及焦点，未确认时报告 INCONCLUSIVE。禁止直接输入文本或粘贴。"
	switch step {
	case 1:
		return rule + "点击可见的 GNOME 文本编辑器图标，或按 Super_L 后用 press_desktop_key 逐键搜索 text 或 text editor（空格为 space），选中正确程序后按 Return。确认已打开该编辑器后按 Ctrl+n 新建空白文档。"
	case 2, 9:
		return rule + "仅发一次 Control_L 与 space 组合键。"
	case 8:
		return rule + "仅在候选可见时，用对应数字键、首选项的空格键或点击目标候选选字。"
	case 10:
		return rule + "只关闭本次文档，按 Ctrl+w。无保存提示时直接核对结果。有提示时点击放弃，或用 Tab 或方向键移动焦点，确认焦点在放弃后才按 Return。不要保存。"
	}
	return rule + "仅用 press_desktop_key 发一次本步要求的单个字母，不加修饰键。"
}
