//go:build !linux && !darwin

package stationboard

func PortIdentity(path string) ([3]uint64, bool) { return [3]uint64{}, com.MatchString(path) }
func characterKey(port string) string            { return "" }
