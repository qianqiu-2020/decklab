package stationimage

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

type FetchRequest struct {
	URL                 string
	Index, Organization bool
	Stage               func(string) error
}
type Exchange func(context.Context, FetchRequest) (*http.Response, error)

var unavailable = errors.New("image download failed; check backend connectivity and TLS trust")
var reservedIPv4 = netip.MustParsePrefix("240.0.0.0/4")
var reservedIPv6 = []netip.Prefix{netip.MustParsePrefix("::/8"), netip.MustParsePrefix("100::/8"), netip.MustParsePrefix("200::/7"), netip.MustParsePrefix("400::/6"), netip.MustParsePrefix("800::/5"), netip.MustParsePrefix("1000::/4"), netip.MustParsePrefix("4000::/3"), netip.MustParsePrefix("6000::/3"), netip.MustParsePrefix("8000::/3"), netip.MustParsePrefix("a000::/3"), netip.MustParsePrefix("c000::/3"), netip.MustParsePrefix("e000::/4"), netip.MustParsePrefix("f000::/5"), netip.MustParsePrefix("f800::/6"), netip.MustParsePrefix("fe00::/9")}

func usable(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.Zone() != "" || reservedIPv4.Contains(ip) {
		return false
	}
	if ip.Is6() {
		for _, p := range reservedIPv6 {
			if p.Contains(ip) {
				return false
			}
		}
	}
	return true
}
func identityBytes(r *http.Response) bool {
	v := r.Header.Values("Content-Encoding")
	return len(v) == 0 || len(v) == 1 && strings.EqualFold(v[0], "identity")
}
func (q FetchRequest) stage(phase string) error {
	if q.Stage == nil {
		return nil
	}
	return q.Stage(phase)
}

type liveConnection struct{ net.Conn }

func (c liveConnection) Read(p []byte) (int, error) {
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	return c.Conn.Read(p)
}

// Resolve once per hop. Reject mixed answers before dialing any address, then
// dial only the vetted IPs while retaining the original TLS and HTTP name.
// RoundTrip keeps redirects, retries and credential handling out of this layer.
func Fetch(ctx context.Context, q FetchRequest) (*http.Response, error) {
	u, e := ImageURL(q.URL)
	if e != nil {
		return nil, e
	}
	if e = q.stage("resolving-image-host"); e != nil {
		return nil, e
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if e != nil || len(ips) == 0 {
		return nil, errors.New("image URL has no reachable address")
	}
	for _, ip := range ips {
		if !usable(ip) {
			return nil, errors.New("image URL resolves to a host-local or reserved address")
		}
	}
	if e = q.stage("connecting-image-server"); e != nil {
		return nil, e
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	var conn net.Conn
	dial := net.Dialer{Timeout: 20 * time.Second}
	for _, ip := range ips {
		conn, e = dial.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if e == nil {
			break
		}
	}
	if e != nil {
		return nil, unavailable
	}
	raw := conn
	defer func() {
		if raw != nil {
			raw.Close()
		}
	}()
	if u.Scheme == "https" {
		phase := "checking-image-tls"
		if q.Organization {
			phase = "connecting-organization-tls"
		}
		if e = q.stage(phase); e != nil {
			return nil, e
		}
		// Only the administrator-selected organization source may use the old
		// private-CA exception. Its host and catalog path are checked at each hop.
		secured := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), InsecureSkipVerify: q.Organization})
		deadline, cancel := context.WithTimeout(ctx, 20*time.Second)
		e = secured.HandshakeContext(deadline)
		cancel()
		if e != nil {
			var cert *tls.CertificateVerificationError
			if errors.As(e, &cert) {
				return nil, errors.New("image server TLS certificate could not be verified")
			}
			return nil, unavailable
		}
		conn = secured
	}
	if e = q.stage("waiting-image-response"); e != nil {
		return nil, e
	}
	// A fresh single-use transport bounds response headers and never shares
	// connections across identities, TLS policies or redirects.
	give := func(context.Context, string, string) (net.Conn, error) { return liveConnection{conn}, nil }
	tr := http.Transport{DialContext: give, DialTLSContext: give, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 128 << 10, ResponseHeaderTimeout: 30 * time.Second}
	req, e := http.NewRequestWithContext(ctx, "GET", q.URL, nil)
	if e != nil {
		return nil, errURL
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "DeckLab-image-import/1")
	if q.Index {
		req.Header.Set("Accept", "text/html")
		req.Header.Set("User-Agent", "DeckLab-image-catalog/1")
	}
	resp, e := tr.RoundTrip(req)
	if e != nil {
		return nil, unavailable
	}
	raw = nil
	return resp, nil
}

type Download struct {
	URL, Actor, Name string
	Sources          map[string]Source
	Do               Exchange
	Limit            int64
	Stage            func(string, int64, int64) error
	Receipt          func(Fields) error
	Reserve          func(int64) error
	Append           func(int64, []byte) error
}

func (d Download) read(ctx context.Context, r *http.Response, info Fields) error {
	if r.StatusCode != 200 {
		return fmt.Errorf("image server returned HTTP %d", r.StatusCode)
	}
	if !identityBytes(r) {
		return errors.New("image server must provide original file bytes")
	}
	size := r.ContentLength
	if size == 0 || size > d.Limit {
		return errors.New("image exceeds the configured file size limit")
	}
	limit := d.Limit
	if size >= 0 {
		limit = size
		info["declared_bytes"] = size
	}
	info["cache_reservation_bytes"] = limit
	if e := d.Receipt(info); e != nil {
		return e
	}
	if e := d.Stage("reserving-image-cache", 0, max(0, size)); e != nil {
		return e
	}
	if e := d.Reserve(limit); e != nil {
		return e
	}
	if e := d.Stage("image-download", 0, max(0, size)); e != nil {
		return e
	}
	buf := make([]byte, 1<<20)
	var offset int64
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n := 0
		var err error
		want := min(len(buf), int(limit-offset+1))
		for n < want && err == nil {
			var m int
			m, err = r.Body.Read(buf[n:want])
			n += m
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if offset+int64(n) > limit {
			return errors.New("image exceeds the reserved size")
		}
		if n > 0 {
			if e := d.Append(offset, buf[:n]); e != nil {
				return e
			}
			offset += int64(n)
			if e := d.Stage("image-download", offset, max(0, size)); e != nil {
				return e
			}
		}
		if err == io.EOF {
			break
		}
		if err == io.ErrUnexpectedEOF {
			return errors.New("image download was truncated")
		}
		if err != nil {
			return unavailable
		}
	}
	if size >= 0 && size != offset || offset == 0 {
		return errors.New("image download was truncated")
	}
	return d.Stage("sealing-image-cache", offset, offset)
}

func (d Download) Run(ctx context.Context) (Fields, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	info := Fields{"name": d.Name}
	if e := d.Receipt(info); e != nil {
		return nil, e
	}
	if d.Do == nil {
		d.Do = Fetch
	}
	original := d.Sources["internal"]
	allowInternal := d.Actor == "web" && original.Contains(d.URL)
	link := d.URL
	for i := 0; i <= 5; i++ {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		u, e := ImageURL(link)
		if e != nil {
			return nil, e
		}
		if strings.HasPrefix(d.Actor, "fleet/") && !FleetDownload(d.Sources, link) {
			return nil, errors.New("中心任务只能下载工位镜像商店中的镜像")
		}
		org := allowInternal && original.Contains(link)
		method := "verified-https"
		if u.Scheme == "http" {
			method = "http"
		} else if org {
			method = "organization-https"
		}
		info["transport"], info["redirects"] = method, i
		delete(info, "http_status")
		if e = d.Receipt(info); e != nil {
			return nil, e
		}
		r, e := d.Do(ctx, FetchRequest{URL: link, Organization: org, Stage: func(p string) error { return d.Stage(p, 0, 0) }})
		if e != nil {
			return nil, e
		}
		info["http_status"] = r.StatusCode
		if e = d.Receipt(info); e != nil {
			r.Body.Close()
			return nil, e
		}
		switch r.StatusCode {
		case 301, 302, 303, 307, 308:
			r.Body.Close()
			if e = d.Stage("following-image-redirect", 0, 0); e != nil {
				return nil, e
			}
			where := r.Header.Get("Location")
			if i == 5 || where == "" {
				return nil, errors.New("image redirect limit exceeded")
			}
			next, err := u.Parse(where)
			if err != nil {
				return nil, errURL
			}
			if u.Scheme == "https" && next.Scheme != "https" {
				return nil, errors.New("HTTPS image redirect must remain HTTPS")
			}
			link = next.String()
		default:
			defer r.Body.Close()
			return info, d.read(ctx, r, info)
		}
	}
	return nil, unavailable
}
