package stationdesktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

var ErrReservation = errors.New("无法核实原控制台桌面占用，未执行图形操作")
var ErrActivity = errors.New("原控制台操作状态未确认，请核对原占用，未重放输入")

// The original console remains the reservation authority. No redirects,
// environment proxies, automatic write retries or credential-bearing errors.
func console(ctx context.Context, r Object, activity string) Object {
	raw, err := stationowner.ReadPrivate(str(r, "credential_file"), 65536)
	if err != nil {
		return nil
	}
	v, e := strictjson.Decode(raw)
	auth, ok := v.(Object)
	if e != nil || !ok || auth["origin"] != r["origin"] || auth["username"] != r["requester"] || str(auth, "password") == "" {
		return nil
	}
	target := strings.TrimRight(str(r, "origin"), "/") + "/api/ops/v1/devices"
	method := http.MethodGet
	limit := int64(1 << 20)
	var body io.Reader
	if activity != "" {
		method = http.MethodPost
		limit = 65536
		target += "/" + url.PathEscape(str(r, "device_id")) + "/reservations/" + url.PathEscape(str(r, "lease_id"))
		data, _ := json.Marshal(Object{"action": activity, "note": "DeckLab desktop input: " + activity})
		body = bytes.NewReader(data)
	}
	req, e := http.NewRequestWithContext(ctx, method, target, body)
	if e != nil {
		return nil
	}
	req.GetBody = nil
	req.SetBasicAuth(str(auth, "username"), str(auth, "password"))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := client.Do(req)
	if e != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	raw, e = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if e != nil || int64(len(raw)) > limit {
		return nil
	}
	reply, e := strictjson.Decode(raw)
	root, ok := reply.(Object)
	if e != nil || !ok {
		return nil
	}
	if activity != "" {
		lease, _ := root["data"].(Object)
		return lease
	}
	rows, _ := root["data"].([]any)
	var lease Object
	for _, v := range rows {
		row, _ := v.(Object)
		if row["id"] == r["device_id"] {
			if lease != nil {
				return nil
			}
			lease, _ = row["lease"].(Object)
			if lease == nil {
				return nil
			}
		}
	}
	return lease
}
func sameLease(r, lease Object) bool {
	return lease != nil && lease["id"] == r["lease_id"] && lease["task"] == r["task"] && lease["requester"] == r["requester"]
}
func CheckReservation(ctx context.Context, c Object, expected ...string) error {
	if c["reservation"] == nil {
		return nil
	}
	r, _ := c["reservation"].(Object)
	lease := console(ctx, r, "")
	if !sameLease(r, lease) || lease["state"] != "reserved" || len(expected) > 0 && !one(str(lease, "activity"), expected...) {
		return ErrReservation
	}
	actions, _ := lease["actions"].([]any)
	for _, a := range actions {
		if a == "desktop" {
			return nil
		}
	}
	return ErrReservation
}
func Activity(ctx context.Context, c Object, activity string) error {
	if c["reservation"] == nil {
		return nil
	}
	r, _ := c["reservation"].(Object)
	lease := console(ctx, r, activity)
	if !sameLease(r, lease) || lease["activity"] != activity {
		return ErrActivity
	}
	return nil
}
