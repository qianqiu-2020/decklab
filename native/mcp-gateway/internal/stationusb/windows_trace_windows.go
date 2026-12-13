package stationusb

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"maps"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/windows"
)

var (
	ucxProvider = windows.GUID{Data1: 0x36da592d, Data2: 0xe43a, Data3: 0x4e28, Data4: [8]byte{0xaf, 0x6f, 0x4b, 0xc5, 0x7c, 0x5a, 0x11, 0xe8}}
	activeUCX   atomic.Pointer[ucxSample]
	// Windows callbacks cannot be released. Register once for the lifetime
	// of this process, not once per browser refresh.
	receiveUCX  = windows.NewCallback(ucxRecord)
	traceGate   sync.Mutex
	lastTrace   node
	lastTraceAt time.Time
	incomplete  = errors.New("incomplete Windows USB sample")
)

// x64 EVENT_RECORD prefix. The event payload is owned by ProcessTrace
// and is never retained beyond the callback.
type eventRecord struct {
	_        [4]byte
	Flags    uint16
	_        [18]byte
	Provider windows.GUID
	ID       uint16
	Version  byte
	_        [43]byte
	Length   uint16
	_        [8]byte
	Data     *byte
}

func ucxRecord(r *eventRecord) uintptr {
	if r != nil && r.Provider == ucxProvider && r.Flags&0x40 != 0 && r.Data != nil && r.Length != 0 {
		if s := activeUCX.Load(); s != nil {
			s.add(r.ID, r.Version, unsafe.Slice(r.Data, r.Length))
		}
	}
	return 0
}

func traceUCX(ctx context.Context) (*ucxSample, float64, uint64, error) {
	if unsafe.Sizeof(uintptr(0)) != 8 || unsafe.Offsetof(eventRecord{}.Data) != 96 {
		return nil, 0, 0, incomplete
	}
	adv := windows.NewLazySystemDLL("advapi32.dll")
	start, control, enable := adv.NewProc("StartTraceW"), adv.NewProc("ControlTraceW"), adv.NewProc("EnableTraceEx2")
	open, closeTrace, process := adv.NewProc("OpenTraceW"), adv.NewProc("CloseTrace"), adv.NewProc("ProcessTrace")
	for _, p := range []*windows.LazyProc{start, control, enable, open, closeTrace, process} {
		if e := p.Find(); e != nil {
			return nil, 0, 0, e
		}
	}
	var id [16]byte
	rand.Read(id[:])
	name, _ := windows.UTF16FromString("DeckLabUSB-" + hex.EncodeToString(id[:]))
	// EVENT_TRACE_PROPERTIES with room for the logger name, real-time only.
	properties := make([]byte, 120+2*len(name))
	le := binary.LittleEndian
	for off, v := range map[int]uint32{0: uint32(len(properties)), 40: 2, 44: 0x20000, 48: 64, 52: 8, 56: 64, 64: 0x100, 68: 1, 116: 120} {
		le.PutUint32(properties[off:], v)
	}
	var pinned runtime.Pinner
	pinned.Pin(&name[0])
	pinned.Pin(&properties[0])
	defer pinned.Unpin()
	var session uintptr
	result, _, _ := start.Call(uintptr(unsafe.Pointer(&session)), uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&properties[0])))
	if result != 0 {
		return nil, 0, 0, windows.Errno(result)
	}
	stop := func() bool {
		status, _, _ := control.Call(session, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&properties[0])), 1)
		return status == 0
	}
	stopped := false
	defer func() {
		if !stopped {
			stop()
		}
	}()
	// EVENT_TRACE_LOGFILEW with PROCESS_TRACE_MODE_REAL_TIME | EVENT_RECORD.
	var log struct {
		_        [8]byte
		Name     *uint16
		_        [12]byte
		Mode     uint32
		_        [392]byte
		Callback uintptr
		_        [16]byte
	}
	log.Name = &name[0]
	log.Mode = 0x10000100
	log.Callback = receiveUCX
	pinned.Pin(&log)
	handle, _, e := open.Call(uintptr(unsafe.Pointer(&log)))
	if handle == ^uintptr(0) {
		return nil, 0, 0, e
	}
	closed := false
	defer func() {
		if !closed {
			closeTrace.Call(handle)
		}
	}()
	for _, action := range []uintptr{1, 2} {
		// Enable and request a rundown. The mask excludes payload capture.
		result, _, _ = enable.Call(session, uintptr(unsafe.Pointer(&ucxProvider)), action, 5, 0x41, 0, 1200, 0)
		if result != 0 {
			return nil, 0, 0, windows.Errno(result)
		}
	}
	sample := newUCXSample()
	activeUCX.Store(sample)
	defer activeUCX.Store(nil)
	finish := make(chan struct{})
	joined := make(chan bool, 1)
	started := time.Now()
	go func() {
		select {
		case <-ctx.Done():
		case <-finish:
		case <-time.After(time.Second):
		}
		ok := stop()
		if !ok {
			closeTrace.Call(handle)
		}
		joined <- ok
	}()
	result, _, _ = process.Call(uintptr(unsafe.Pointer(&handle)), 1, 0, 0)
	close(finish)
	stopped = <-joined
	closed = !stopped
	if !stopped || result != 0 || len(sample.controllers) == 0 || ctx.Err() != nil {
		return nil, 0, 0, incomplete
	}
	lost := uint64(le.Uint32(properties[88:])) + uint64(le.Uint32(properties[100:]))
	return sample, time.Since(started).Seconds(), lost, nil
}

func WindowsThroughput(ctx context.Context) node {
	if !traceGate.TryLock() {
		return node{"available": true, "pending": true}
	}
	defer traceGate.Unlock()
	if time.Since(lastTraceAt) < 300*time.Millisecond {
		return maps.Clone(lastTrace)
	}
	collect := func() (node, error) {
		before, e := stationuart.ReadWindowsUSB(false)
		if e != nil {
			return nil, e
		}
		sample, seconds, lost, e := traceUCX(ctx)
		if e != nil {
			return nil, e
		}
		after, e := stationuart.ReadWindowsUSB(false)
		if e != nil {
			return nil, e
		}
		return sample.report(before, after, seconds, lost), nil
	}
	result, e := collect()
	if e != nil {
		reason := "当前控制机无法读取 USB 实时速率。"
		if errors.Is(e, windows.ERROR_ACCESS_DENIED) {
			reason = "Windows 实时测速需要管理员或性能日志权限。"
		}
		result = node{"available": false, "reason": reason}
	}
	if ctx.Err() == nil {
		lastTraceAt = time.Now()
		lastTrace = maps.Clone(result)
	}
	return result
}
