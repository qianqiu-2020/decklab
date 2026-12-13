package stationboard

import (
	"context"
	"sync"
)

// Request is shared with the Web process for upgrades from a local collector
// that predates this endpoint. Only Queue chooses a release and installer.
func (m *Market) Request(ctx context.Context, workers *sync.WaitGroup, base, version string, data object) (int, object) {
	if !Supported() {
		const reason = "此平台不支持板控插件在线安装，请在连接控制器的 Linux 或 Windows x86-64 后端安装插件。"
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
