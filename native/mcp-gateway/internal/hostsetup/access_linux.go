package hostsetup

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"time"
)

type links struct {
	URLs        []string `json:"urls"`
	Expires     *float64 `json:"expires_in"`
	BrowserOnly bool     `json:"browser_only"`
	Setup       bool     `json:"setup_required,omitempty"`
}

var sharePath = regexp.MustCompile(`^/share/[A-Za-z0-9_.-]+$`)
var (
	errUnavailable = errors.New("DeckLab 服务未就绪，请查看 systemctl status decklab 和 journalctl -u decklab。")
	errDenied      = errors.New("DeckLab 访问凭证与运行服务不一致，请核对服务配置。")
	errRequest     = errors.New("DeckLab 访问地址请求失败，请核对服务配置。")
)

func (c webConfig) host() string {
	if host := browserHost(c.bind); host != "" {
		return host
	}
	return c.bind
}
func (c webConfig) wildcard() bool  { return c.bind == "0.0.0.0" || c.bind == "::" }
func (c webConfig) address() string { return fmt.Sprintf("http://%s:%d", urlHost(c.host()), c.port) }

func (c webConfig) setupURL() (string, error) {
	if browserHost(c.bind) == "" {
		return "", errors.New(browserText("请先启用本机回环监听，再打开 DeckLab 设置管理员密码。",
			"Enable the local loopback listener before setting an administrator password."))
	}
	return c.address() + "/", nil
}

// Neither the desktop launcher nor the share API should use a proxy or
// follow redirects. The launcher never supplies any credentials.
func localClient() *http.Client {
	return &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (c webConfig) query(ctx context.Context, method, path string, v any) (int, error) {
	req, e := http.NewRequestWithContext(ctx, method, c.address()+path, nil)
	if e != nil {
		return 0, errConfig
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, e := localClient().Do(req)
	if e != nil {
		return 0, errUnavailable
	}
	defer response.Body.Close()
	status := response.StatusCode
	switch {
	case status == 401 || status == 403:
		return status, errDenied
	case status >= 500:
		return status, errUnavailable
	case status < 200 || status >= 300:
		return status, errRequest
	}
	data, e := io.ReadAll(io.LimitReader(response.Body, 65537))
	if e != nil || len(data) > 65536 || json.Unmarshal(data, v) != nil {
		return status, errConfig
	}
	return status, nil
}

func (c webConfig) links(ctx context.Context, wait time.Duration) (links, error) {
	var access struct {
		Public string          `json:"public_origin"`
		Open   bool            `json:"open_access"`
		Hosts  []string        `json:"lan_hosts"`
		HTTPS  json.RawMessage `json:"share_https_port"`
	}
	deadline := time.Now().Add(wait)
	// Only retry the readiness check. Never repeat a link-creation POST.
	for {
		status, e := c.query(ctx, "GET", "/api/access", &access)
		if status == 428 && c.token == "" {
			local, err := c.setupURL()
			if err != nil {
				return links{}, err
			}
			return links{URLs: []string{local}, BrowserOnly: true, Setup: true}, nil
		}
		if e == nil {
			break
		}
		left := time.Until(deadline)
		if left <= 0 || e != errUnavailable {
			return links{}, e
		}
		select {
		case <-ctx.Done():
			return links{}, errUnavailable
		case <-time.After(min(left, 250*time.Millisecond)):
		}
	}
	public, e := origin(access.Public)
	if e != nil {
		return links{}, e
	}
	result := links{BrowserOnly: true}
	path := "/"
	if !access.Open {
		var share struct {
			Path    string   `json:"path"`
			Expires *float64 `json:"expires_in"`
		}
		if _, e = c.query(ctx, "POST", "/api/share-link", &share); e != nil {
			return links{}, e
		}
		if !sharePath.MatchString(share.Path) {
			return links{}, errConfig
		}
		path = share.Path
		result.Expires = share.Expires
	}
	if public != "" {
		result.URLs = []string{public + path}
		return result, nil
	}
	hosts := []string{c.host()}
	if c.wildcard() {
		for _, item := range access.Hosts {
			ip, e := netip.ParseAddr(item)
			if e == nil && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast() && !ip.IsMulticast() && ip.Zone() == "" {
				hosts = append(hosts, ip.String())
			}
		}
	}
	var tls int
	if json.Unmarshal(access.HTTPS, &tls) != nil || tls < 1 || tls > 65535 {
		tls = 0
	}
	seen := map[string]bool{}
	for _, host := range hosts {
		if seen[host] {
			continue
		}
		seen[host] = true
		protocol, port := "http", c.port
		addr, _ := netip.ParseAddr(host)
		if tls > 0 && !addr.IsLoopback() {
			protocol, port = "https", tls
		}
		result.URLs = append(result.URLs, fmt.Sprintf("%s://%s:%d%s", protocol, urlHost(host), port, path))
	}
	return result, nil
}

func Access(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("decklab-access", flag.ContinueOnError)
	fs.SetOutput(out)
	config := fs.String("config", configFile, "configuration file")
	asJSON := fs.Bool("json", false, "print link data as JSON")
	wait := fs.Float64("wait", 0, "wait up to 60 seconds for the installed Web service")
	if e := fs.Parse(args); e != nil {
		if e == flag.ErrHelp {
			return nil
		}
		return errors.New("invalid decklab-access arguments")
	}
	if fs.NArg() != 0 || math.IsNaN(*wait) || *wait < 0 || *wait > 60 {
		return errors.New("--wait must be between 0 and 60 seconds")
	}
	env, e := ReadEnvironment(*config)
	if e != nil {
		return errors.New("无法读取 DeckLab 配置，请使用 sudo decklab-access。")
	}
	c, e := env.web("127.0.0.1")
	if e != nil {
		return errConfig
	}
	result, e := c.links(context.Background(), time.Duration(*wait*float64(time.Second)))
	if e != nil {
		return e
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(result)
	}
	if result.Setup {
		fmt.Fprintln(out, "请在控制机打开以下地址设置管理员密码。")
	} else {
		fmt.Fprintln(out, "在浏览器打开以下链接即可访问工位。")
	}
	for _, link := range result.URLs {
		fmt.Fprintln(out, "  "+link)
	}
	if result.Expires != nil && *result.Expires != 0 {
		fmt.Fprintf(out, "访问授权有效期为 %s 小时。需要新链接时运行 sudo decklab-access。\n", strconv.FormatFloat(*result.Expires/3600, 'f', -1, 64))
	}
	return nil
}
