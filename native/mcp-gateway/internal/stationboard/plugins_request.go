package stationboard

import (
	"context"
	"sync"
)

// The collector owns the catalog and the lifetime of every installation.
func (m *Market) Request(ctx context.Context, workers *sync.WaitGroup, base, version string, data object) (int, object) {
	if !Supported() || !driversAvailable(version) {
		const reason = "请使用 Apple 芯片的 macOS 完整包或 x86-64 的 Linux、Windows 工位安装板控插件。"
		if data == nil {
			return 200, object{"available": false, "plugins": []object{}, "unavailable_reason": reason}
		}
		return 409, object{"error": reason, "code": "conflict"}
	}
	if data == nil {
		return 200, object{"available": true, "plugins": m.List(base, version)}
	}
	if id, ok := data["id"].(string); ok && len(data) == 1 {
		if result, err := m.Queue(ctx, workers, base, version, id); err == nil {
			return 202, result
		}
	}
	return 400, object{"error": "插件安装请求无效。请刷新页面后重试。", "code": "invalid-argument"}
}
