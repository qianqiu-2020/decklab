package stationflash

import "os/exec"

// StartBoardHelper applies the same process-group or suspended Job Object
// containment used for the flashing worker. Call stop once, with Wait running.
func StartBoardHelper(cmd *exec.Cmd) (stop func() bool, err error) { return startGroup(cmd) }
