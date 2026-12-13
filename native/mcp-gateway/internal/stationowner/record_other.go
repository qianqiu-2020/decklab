//go:build !windows

package stationowner

func receiptBusy(error) bool        { return false }
func RecordBusy(string, error) bool { return false }
