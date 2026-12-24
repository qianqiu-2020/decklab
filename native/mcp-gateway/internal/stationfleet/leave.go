//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationdb"
)

// LeaveCenter uses the existing enrollment only. The local admin command
// holds the Web and collector locks before applying. Do not call Open here:
// the station is stopped, so no bootstrap, heartbeat or work may be started.
func LeaveCenter(ctx context.Context, base, root string, https map[string]string, apply bool) (object, error) {
	public, err := hostnetwork.HTTPSOrigin(https["PUBLIC_ORIGIN"])
	if err != nil {
		return nil, err
	}
	db, err := stationdb.ExistingRegistry(filepath.Join(base, "fleet-node.sqlite3"), !apply)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// Load the stored identity without defaults. A missing center_url must
	// not be silently filled from a newly installed package.
	n := &Node{base: base, db: db, publicOrigin: public}
	c, err := n.config(ctx)
	if err != nil {
		return nil, failure(err)
	}
	report := object{"applied": false, "enrolled": c.Enrolled, "retired": false, "self_enrolled": c.Automatic}
	if !c.Enrolled && c.Token != "" {
		return nil, errors.New("原登记尚未确认，请保留工位数据并核对中心登记")
	}
	// An invitation cannot be recovered just by typing the same name.
	if !c.Enrolled || !c.Automatic {
		return report, nil
	}
	n.defaults = deploymentCenter(root)
	n.SetTLSMode(https["HTTPS_CERT_MODE"], https["HTTPS_CERT"])
	if !n.automatic() || c.Center != n.defaults.url || !stationName.MatchString(c.Name) ||
		c.Revision < 1 || len(c.Token) < 32 || len(c.Token) > 256 || !invitation.MatchString(c.Token) {
		return nil, errors.New("无法核对原自动登记及可信中心，请保留工位数据")
	}
	report["name"] = c.Name
	if !apply {
		return report, nil
	}
	answer, err := n.Apply(ctx, object{"action": "unenroll", "revision": json.Number(strconv.FormatInt(c.Revision, 10))})
	if err != nil {
		return nil, failure(err)
	}
	if answer["enrolled"] != false {
		return nil, errors.New("中心退出结果未确认，请保留工位数据")
	}
	report["applied"], report["enrolled"], report["retired"] = true, false, true
	report["domain_released"] = answer["domain_released"] == true
	return report, nil
}
