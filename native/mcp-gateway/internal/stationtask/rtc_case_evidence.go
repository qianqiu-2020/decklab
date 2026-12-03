package stationtask

import "regexp"

var rtcBootID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

type rtcObservation struct {
	Serial    string           `json:"serial"`
	BootID    string           `json:"boot_id"`
	Status    string           `json:"status"`
	Armed     bool             `json:"armed"`
	Preflight bool             `json:"preflight"`
	Wake      *rtcWakeEvidence `json:"wake,omitempty"`
}

type rtcWakeEvidence struct {
	CounterSource   string  `json:"counter_source"`
	CounterBefore   *uint64 `json:"counter_before"`
	CounterAfter    *uint64 `json:"counter_after"`
	DeepEntries     int     `json:"deep_entries"`
	DeepExits       int     `json:"deep_exits"`
	ServiceResult   string  `json:"service_result"`
	ServiceExitCode *int    `json:"service_exit_code"`
	AlarmCleared    bool    `json:"alarm_cleared"`
}

func (report *rtcObservation) confirmed(serial, boot string) bool {
	if report == nil || report.Serial != serial || report.BootID != boot {
		return false
	}
	if report.Preflight {
		return !report.Armed && report.Wake == nil && (report.Status == "failed" || report.Status == "uncertain")
	}
	wake := report.Wake
	return report.Armed && report.Status == "passed" && wake != nil &&
		(wake.CounterSource == "RTC 专用中断" || wake.CounterSource == "RTC 设备唤醒事件") &&
		wake.CounterBefore != nil && wake.CounterAfter != nil && *wake.CounterAfter > *wake.CounterBefore &&
		wake.DeepEntries == 1 && wake.DeepExits == 1 && wake.ServiceResult == "success" &&
		wake.ServiceExitCode != nil && *wake.ServiceExitCode == 0 && wake.AlarmCleared
}
