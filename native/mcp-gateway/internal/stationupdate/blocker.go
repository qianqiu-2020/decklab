package stationupdate

import "regexp"

var taskID = regexp.MustCompile("^[0-9a-f]{24}$")

// Blocker accepts only known collector reasons. Never copy an arbitrary
// diagnostic or a device identity into the update receipt.
type Blocker struct {
	TaskID string
	reason string
}

func (b *Blocker) Error() string { return b.reason }

func UpdateBlocker(reply object) *Blocker {
	b := &Blocker{reason: "采集器仍在使用，请结束任务或释放占用后重试"}
	switch get(reply, "blocker") {
	case "board-holds":
		b.reason = "存在设备操作占用或恢复保留，请先处理"
		if id := get(reply, "blocking_task_id"); taskID.MatchString(id) {
			b.TaskID = id
		}
	case "terminal-session":
		b.reason = "SSH 或 ADB 终端仍在使用，请在会话结束后再更新"
	case "desktop-session":
		b.reason = "远程桌面仍在使用，请在会话结束后再更新"
	case "active-tasks", "file-transfer", "serial-occupied":
		b.reason = "工位仍有任务、文件传输或串口操作，请在结束后再更新"
	}
	return b
}
