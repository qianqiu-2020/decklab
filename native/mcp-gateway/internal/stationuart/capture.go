package stationuart

import "sync/atomic"

// CaptureRequest comes from the collector after it selects an attachment.
// The listener serving this request is private to the collector process.
type CaptureRequest struct {
	Path         string        `json:"path"`
	Identity     [3]uint64     `json:"identity"`
	Baud         int           `json:"baud"`
	DataBits     int           `json:"data_bits"`
	Parity       string        `json:"parity"`
	StopBits     int           `json:"stop_bits"`
	Flow         string        `json:"flow_control"`
	PassiveModem bool          `json:"passive_modem,omitempty"`
	Written      *atomic.Int64 `json:"-"` // collector-local count, shared by all writers of the open port
}
