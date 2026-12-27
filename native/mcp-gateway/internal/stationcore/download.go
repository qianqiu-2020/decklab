//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

type controlledDownload struct {
	ports    [][]int
	adb      *stationadb.Device
	previous *flashSource
	uartHint string
}
type flashSource struct {
	id, gen, port string
	instance      string
	device        stationusb.Instance
}

func (s *Station) flashContract() object {
	return object{"configuration": "automatic-usb-or-explicit-board-binding", "discovery": "local-usb", "requires_executor": true,
		"automatic_actor": "web", "reset": "manual", "task_target": "board-or-usb-target", "download_target_resolution_field": "resolve_flash_target",
		"agent_preview_requires_board_lease": true, "reset_after": "explicit-preview-option",
		"availability_endpoint": "/api/flash-capabilities", "discovery_endpoint": "/api/flash-discover", "probe_endpoint": "/api/flash-target",
		"plan_endpoint": "/api/flash-plan", "selection_endpoint": "/api/flash-selection",
		"events_endpoint": "/api/flash-events", "recovery_endpoint": "/api/flash-recovery",
		"modes": []string{"full", "partitions"}, "verification": []string{"required", "if-supported", "none"}, "readback": "per-target",
		"nor_backup":        object{"submit_kind": "nor-backup", "task_kind": "flash", "availability_field": "nor_workspace_supported", "requires_supported_k3_usb_target": true},
		"storage_inventory": object{"availability_field": "storage_inventory_supported"},
		"removable_media":   object{"availability_field": "removable_media_supported", "modes": []string{"boot-card", "production-card"}, "inventory_field": "removable", "target_field": "media_id", "verify": "none", "verification_policies": []string{"none", "if-supported", "required"}},
	}
}
func (j *job) downloadEvent(q stationtask.ControlDownload) (stationtask.DownloadResult, error) {
	ctx := j.ctx
	q.Actor, q.TaskID = j.r.actor, j.id
	if q.Action == "stopped" {
		ctx = context.WithoutCancel(ctx)
	} else {
		q.Proof = j.admission.Proof
	}
	return j.s.registry.Download(ctx, q)
}

func (s *Station) activeLoader(ctx context.Context, rows []flashRow, serial string) (*flashSource, [][]int, error) {
	for _, row := range rows {
		if serialOf(row) != serial {
			continue
		}
		doc, e := usbDoc(row)
		if e != nil {
			return nil, nil, e
		}
		identity, link := child(doc, "identity"), child(doc, "uart_link")
		if doc["mode"] != "loader" || doc["supported"] != true || link["state"] == "ambiguous" || link["state"] == "mismatch" ||
			identity["eeprom-serial"] != serial || identity["serialno"] != serial {
			return nil, nil, nil
		}
		safe, e := s.registry.FlashSelection(ctx, row)
		if e != nil || !safe {
			return nil, nil, e
		}
		var src struct {
			Device struct {
				Address uint64 `json:"usb_address"`
				Ports   []int  `json:"port_path"`
				Vendor  uint64 `json:"vendor_id"`
				Product uint64 `json:"product_id"`
			} `json:"device"`
		}
		if json.Unmarshal(row.Document, &src) != nil || src.Device.Address == 0 {
			return nil, nil, nil
		}
		f := &flashSource{id: row.ID, gen: row.Generation, port: strings.Replace(text(doc, "endpoint"), ".", "-", 1)}
		// Outside Linux the executor already supplied the exact port and
		// attachment. The next scan must still match both target and generation.
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			if runtime.GOOS == "darwin" {
				f.instance = text(child(doc, "device"), "usb_instance")
			}
			return f, [][]int{src.Device.Ports}, nil
		}
		f.device, _ = stationusb.Device(f.port)
		if !f.device.Known() || f.device.Address != src.Device.Address || f.device.Vendor != src.Device.Vendor || f.device.Product != src.Device.Product {
			return nil, nil, nil
		}
		ports, e := stationuart.DownloadPorts(f.port)
		return f, ports, e
	}
	return nil, nil, nil
}

func (d *controlledDownload) prepare(j *job, check checkControl) error {
	if e := j.stage("recording-existing-usb-targets"); e != nil {
		return e
	}
	v := j.target
	if !j.admission.DownloadUSBOnly {
		if !v.live() {
			return staleWiring()
		}
		d.ports = [][]int{}
		// An unreadable or ambiguous ADB listing supplies no USB identity.
		// A fresh unique echo can still prove the board on the current UART.
		if adb, e := j.s.findADB(j.ctx, v, true, nil); e == nil {
			if adb.Serial != v.serial() || !j.s.current(v) {
				return staleWiring()
			}
			if adb.Generation.Known() && stationusb.ValidPath(adb.Port) {
				d.ports, e = stationuart.DownloadPorts(adb.Port)
				if e != nil {
					return problem(409, "已核实的 ADB 接线位置无效，请重新检测")
				}
				d.adb = &adb
			}
		}
	}
	if e := check(); e != nil {
		return e
	}
	rows, e := j.s.scanFlash(j.ctx, true)
	if e != nil {
		return e
	}
	if !j.admission.DownloadUSBOnly && len(d.ports) == 0 {
		previous, ports, e := j.s.activeLoader(j.ctx, rows, v.serial())
		if e != nil {
			return e
		}
		if previous != nil {
			d.previous, d.ports = previous, ports
		}
	}
	// Some hubs have no reciprocal sysfs peer links. Use the observed hub
	// layout to start a UART check sooner, never to widen the trusted ports.
	if len(d.ports) == 1 {
		if runtime.GOOS == "darwin" {
			d.uartHint = d.macDownloadHint(j.s.directoryUSB(j.ctx))
		} else if d.adb != nil {
			d.uartHint = downloadCompanion(d.adb.Port)
		} else if d.previous != nil {
			d.uartHint = downloadCompanion(d.previous.port)
		}
	}
	if e := check(); e != nil {
		return e
	}
	if e := d.recheck(j); e != nil {
		return e
	}
	_, e = j.downloadEvent(stationtask.ControlDownload{Action: "prepare", Ports: d.ports, Serial: v.serial(), Connection: j.admission.ConnectionID, USBOnly: j.admission.DownloadUSBOnly})
	return e
}

// On a Mac the USB-C connector can expose two IORegistry paths. The other
// path is only a hint for an independent UART check, never a trusted port.
func (d *controlledDownload) macDownloadHint(snap *usbSnapshot) string {
	if snap == nil || snap.companion == nil {
		return ""
	}
	var path string
	switch {
	case d.adb != nil && d.adb.Generation.Known() && snap.adb[d.adb.Port] == d.adb.Generation:
		path = d.adb.Port
	case d.previous != nil && snap.matchSession(d.previous.port, d.previous.instance):
		path = d.previous.port
	default:
		return ""
	}
	return strings.Replace(snap.companion(path), "-", ".", 1)
}

func (d *controlledDownload) macSourceGone(snap *usbSnapshot) bool {
	if snap == nil || snap.device == nil {
		return false
	}
	// A missing property on an occupied port is inconclusive.
	if d.adb != nil {
		id, _ := snap.inspect(d.adb.Port)
		return snap.mac.KnownEmpty(d.adb.Port) || (id.Known() && id != d.adb.Generation)
	}
	if d.previous != nil {
		return snap.mac.KnownEmpty(d.previous.port) || (snap.sessions[d.previous.port] != 0 && !snap.matchSession(d.previous.port, d.previous.instance))
	}
	return false
}

func (d *controlledDownload) recheck(j *job) error {
	if d.adb != nil && !j.s.config.ADB.Verify(*d.adb) {
		return problem(409, "实时 ADB USB 连接在控制器下发前发生变化")
	}
	if d.previous != nil {
		rows, e := j.s.scanFlash(j.ctx, true)
		if e != nil {
			return e
		}
		src, _, e := j.s.activeLoader(j.ctx, rows, j.target.serial())
		if e != nil {
			return e
		}
		if src == nil || *src != *d.previous {
			return problem(409, "已核实的刷机 USB 连接在控制器下发前发生变化")
		}
	}
	return nil
}

func waitUSB(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(250 * time.Millisecond):
		return nil
	}
}

// The other branch is useful only after the original USB instance disappears.
// Never treat the hint as a verified port, even if the two hubs have peers.
func (d *controlledDownload) candidateQuery(j *job, expired, seen bool) stationtask.ControlDownload {
	q := stationtask.ControlDownload{Action: "candidate"}
	if !j.target.live() || j.admission.DownloadUSBOnly {
		return q
	}
	q.AllowUART = len(d.ports) == 0 || expired
	if q.AllowUART || !seen || d.uartHint == "" {
		return q
	}
	if runtime.GOOS == "darwin" {
		if d.macSourceGone(j.s.directoryUSB(j.ctx)) {
			q.UARTEndpoint = d.uartHint
		}
		return q
	}
	if d.adb != nil && !j.s.config.ADB.Verify(*d.adb) {
		q.UARTEndpoint = d.uartHint
	}
	if d.previous != nil {
		if id, _ := stationusb.Device(d.previous.port); id != d.previous.device {
			q.UARTEndpoint = d.uartHint
		}
	}
	return q
}

// Reserve each candidate in the same registry transaction as the task. Once
// a command has been sent all subsequent operations are observations, never
// another reset. A different verified board ends the attempt immediately.
func (d *controlledDownload) verify(j *job, check checkControl) (err error) {
	observation := ""
	published := false
	defer func() {
		if published || err == nil || j.s.registry.Lost() {
			return
		}
		if !confirmedCleanup(err) {
			if e := j.change("retain", nil, ""); e != nil {
				err = e
			}
			return
		}
		if _, e := j.downloadEvent(stationtask.ControlDownload{Action: "stopped", USBObservation: observation}); e != nil {
			err = e
		}
	}()
	if e := j.stage("checking-usb-identity"); e != nil {
		return e
	}
	deadline := time.Now().Add(30 * time.Second)
	var prior error
	var reader *eepromAttempt
	for {
		if e := check(); e != nil {
			return e
		}
		rows, e := j.s.scanFlash(j.ctx, true)
		if e != nil {
			return e
		}
		expired := !time.Now().Before(deadline)
		choice, e := j.downloadEvent(d.candidateQuery(j, expired, len(rows) > 0))
		if e != nil {
			return e
		}
		if choice.Target == nil || *choice.Target == nil {
			if expired {
				if prior != nil {
					return prior
				}
				observation = "no-matching-download-device"
				if d.adb != nil && j.s.config.ADB.Verify(*d.adb) {
					observation = "original-adb-still-enumerated"
				}
				if j.admission.DownloadUSBOnly {
					return problem(409, "控制器已确认，但已知 USB 口没有出现新的下载设备")
				}
				return problem(409, "控制请求已发出，但未发现唯一的新下载设备")
			}
			if e := waitUSB(j.ctx); e != nil {
				return e
			}
			continue
		}
		row := **choice.Target
		request := stationtask.ControlDownload{TargetID: row.ID, Generation: row.Generation}
		want := probeExpectation{board: j.target.serial()}
		if choice.RequireUART != nil && *choice.RequireUART {
			want.console = j.admission.ConnectionID
		}
		if j.admission.DownloadUSBOnly {
			doc, e := usbDoc(row)
			if e != nil {
				return e
			}
			if doc["mode"] != "loader" {
				if reader != nil {
					return problem(409, "RAM 加载器没有重新枚举，板卡仍停在 BootROM")
				}
				if e = check(); e != nil {
					return e
				}
				request.Action = "discard-candidate"
				if _, e = j.downloadEvent(request); e != nil {
					return e
				}
				if reader, e = j.downloadReader(row); e != nil {
					return e
				}
				deadline = time.Now().Add(30 * time.Second)
				prior = nil
				continue
			}
			if reader != nil && (row.ID != reader.q.TargetID || row.Generation != reader.q.Generation) {
				return problem(409, "下载加载器的 USB 连接已变化")
			}
		}
		facts, e := j.s.inspectUSB(j.ctx, row, want)
		if e != nil {
			var missing unverified
			if !errors.As(e, &missing) || !time.Now().Before(deadline) {
				return e
			}
			prior = e
			if e := check(); e != nil {
				return e
			}
			request.Action = "discard-candidate"
			if _, e = j.downloadEvent(request); e != nil {
				return e
			}
			if e = waitUSB(j.ctx); e != nil {
				return e
			}
			continue
		}
		if j.admission.DownloadUSBOnly && facts.strong != want.board {
			return problem(409, "下载设备没有返回与目标板卡一致的强序列号")
		}
		if e = check(); e != nil {
			return e
		}
		if _, e = j.s.scanFlash(j.ctx, true); e != nil {
			return e
		}
		if e = check(); e != nil {
			return e
		}
		request.Action, request.Selector, request.StrongSerial = "publish", facts.selector, facts.strong == want.board
		if request.Observation, e = facts.encode(); e != nil {
			return e
		}
		if _, e = j.downloadEvent(request); e != nil {
			return e
		}
		published = true
		return j.stage("board-usb-identity-verified")
	}
}

func (j *job) downloadReader(row flashRow) (*eepromAttempt, error) {
	if e := j.stage("reading-board-serial"); e != nil {
		return nil, e
	}
	digest, e := j.s.registry.Digest(j.ctx, object{"parent": j.id, "target": row.ID, "generation": row.Generation})
	if e != nil {
		return nil, e
	}
	q := stationtask.FlashPrepare{Actor: "web", TaskID: randomID(), Action: "accept", EEPROMOperation: "eeprom-read", ParentTaskID: j.id, RequestID: "usb-download-eeprom-" + j.id, ClientID: j.r.client, InputDigest: digest}
	reader, e := j.s.beginEEPROM(j.ctx, row, q)
	if e != nil {
		return nil, e
	}
	reader.expected = j.target.serial()
	accepted, e := flashAccepted(j.s.registry.EEPROM(j.ctx, reader.q))
	if e != nil {
		return nil, e
	}
	if accepted.TaskID != q.TaskID || accepted.Replayed {
		return nil, problem(409, "EEPROM child is already active")
	}
	if e = reader.run(j); e != nil {
		return nil, e
	}
	resp, e := j.s.registry.Receipt(j.ctx, stationtask.ReceiptQuery{Actor: "web", TaskID: &q.TaskID})
	if e != nil {
		return nil, e
	}
	var result object
	if resp.Task == nil || resp.Task.State != "completed" || json.Unmarshal(resp.Task.Result, &result) != nil || result["target_generation"] != reader.q.Generation || result["serial"] != reader.expected {
		return nil, problem(409, "未能读取下载加载器的板载序列号")
	}
	return reader, nil
}
