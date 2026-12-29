package observe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxBody = 4 << 20

var denied = errors.New("access denied")
var invalid = errors.New("invalid response")

type readFunc func(context.Context, string, Source) (json.RawMessage, error)
type reader struct {
	mihomo   string
	command  func(context.Context, string, ...string) ([]byte, error)
	readFile func(string) ([]byte, error)
}

func newReader(origin string) (*reader, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Host != "127.0.0.1:"+u.Port() || origin != "http://"+u.Host {
		return nil, errors.New("expected loopback Mihomo origin with port")
	}
	return &reader{origin, readCommand, os.ReadFile}, nil
}
func (r *reader) fetch(ctx context.Context, id string, s Source) (json.RawMessage, error) {
	switch id {
	case "wan":
		return r.wan(ctx)
	case "devices":
		return r.devices(ctx)
	}
	if paths[id] == "" {
		return nil, invalid
	}
	origin := s.Origin
	if mihomo(id) {
		origin = r.mihomo
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+paths[id], nil)
	if err != nil {
		return nil, invalid
	}
	if s.Credential != "" {
		secret := os.Getenv(s.Credential)
		if secret == "" {
			return nil, denied
		}
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	// No DNS expansion, redirects, forward proxy or caller-supplied path.
	dial := &net.Dialer{}
	tr := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768, DialContext: func(c context.Context, network, target string) (net.Conn, error) {
		if !mihomo(id) {
			_, port, e := net.SplitHostPort(target)
			if e != nil {
				return nil, e
			}
			target = net.JoinHostPort(s.Address, port)
		}
		return dial.DialContext(c, network, target)
	}}
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, errors.New("source unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, denied
	}
	if resp.StatusCode != 200 {
		return nil, invalid
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(b) > maxBody || !json.Valid(b) {
		return nil, invalid
	}
	return b, nil
}

type limitedBuffer struct{ buf bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > maxBody-b.buf.Len() {
		return 0, invalid
	}
	return b.buf.Write(p)
}
func readCommand(ctx context.Context, bin string, args ...string) ([]byte, error) {
	var out limitedBuffer
	c := exec.CommandContext(ctx, bin, args...)
	c.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	c.Stdout = &out
	c.WaitDelay = time.Second
	if c.Run() != nil {
		return nil, errors.New("read failed")
	}
	return out.buf.Bytes(), nil
}

type pair struct {
	Upload   uint64 `json:"upload"`
	Download uint64 `json:"download"`
}
type counters struct {
	Up       bool     `json:"up"`
	Device   string   `json:"device"`
	L3       string   `json:"l3_device"`
	Proto    string   `json:"proto"`
	Physical *pair    `json:"physical,omitempty"`
	Logical  *pair    `json:"logical,omitempty"`
	Speed    int      `json:"speedMbps,omitempty"`
	Latency  *float64 `json:"latencyMs,omitempty"`
	Index    string   `json:"index,omitempty"`
	Uptime   int64    `json:"uptime,omitempty"`
}

var ifaceName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,14}$`)

func (r *reader) value(dev, file string) string {
	if !ifaceName.MatchString(dev) {
		return ""
	}
	raw, err := r.readFile("/sys/class/net/" + dev + "/" + file)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
func (r *reader) count(dev string) *pair {
	u, e1 := strconv.ParseUint(r.value(dev, "statistics/tx_bytes"), 10, 64)
	d, e2 := strconv.ParseUint(r.value(dev, "statistics/rx_bytes"), 10, 64)
	if e1 != nil || e2 != nil {
		return nil
	}
	return &pair{u, d}
}
func (r *reader) wan(ctx context.Context) (json.RawMessage, error) {
	b, e := r.command(ctx, "/bin/ubus", "call", "network.interface.wan", "status")
	var netif struct {
		Up     *bool `json:"up"`
		Device string
		L3     string `json:"l3_device"`
		Proto  string
		Uptime int64
	}
	if e != nil || json.Unmarshal(b, &netif) != nil || netif.Up == nil {
		return nil, invalid
	}
	c := counters{Up: *netif.Up, Device: netif.Device, L3: netif.L3, Proto: netif.Proto, Uptime: netif.Uptime}
	if c.Up {
		c.Index = r.value(c.Device, "ifindex") + "/" + r.value(c.L3, "ifindex")
		c.Physical = r.count(c.Device)
		c.Logical = r.count(c.L3)
		if c.Physical == nil && c.Logical == nil {
			return nil, invalid
		}
		if speed, e := strconv.Atoi(r.value(c.Device, "speed")); e == nil && speed > 0 {
			c.Speed = speed
		}
	}
	return json.Marshal(c)
}

type ledger struct {
	Totals map[string]pair `json:"totals"`           // full MAC + observed address
	Active map[string]int  `json:"active,omitempty"` // diagnostic only, never bytes
}

func parseLedger(raw []byte) (ledger, error) {
	var obj struct {
		Columns []string
		Data    [][]json.RawMessage
	}
	var l ledger
	if json.Unmarshal(raw, &obj) != nil || obj.Data == nil {
		return l, invalid
	}
	idx := map[string]int{}
	for i, k := range obj.Columns {
		idx[k] = i
	}
	for _, k := range []string{"ip", "mac", "tx_bytes", "rx_bytes"} {
		if _, ok := idx[k]; !ok {
			return l, invalid
		}
	}
	l.Totals = map[string]pair{}
	for _, row := range obj.Data {
		if len(row) != len(obj.Columns) {
			return l, invalid
		}
		var ip, mac string
		var p pair
		for k, dst := range map[string]any{"ip": &ip, "mac": &mac, "tx_bytes": &p.Upload, "rx_bytes": &p.Download} {
			if string(row[idx[k]]) == "null" || json.Unmarshal(row[idx[k]], dst) != nil {
				return l, invalid
			}
		}
		hw, err := net.ParseMAC(mac)
		addr, err2 := netip.ParseAddr(ip)
		if err != nil || len(hw) != 6 || err2 != nil || !addr.Is4() {
			continue
		}
		key := hw.String() + "@" + addr.String()
		if _, exists := l.Totals[key]; exists {
			return l, invalid
		}
		l.Totals[key] = p
	}
	return l, nil
}
func (r *reader) devices(ctx context.Context) (json.RawMessage, error) {
	raw, err := r.command(ctx, "/usr/sbin/nlbw", "-c", "json", "-g", "mac,ip")
	if err != nil {
		return nil, err
	}
	l, err := parseLedger(raw)
	if err != nil {
		return nil, err
	}
	// Count original-direction LAN origins only. NAT replies and endpoints
	// never enter the event log. A short read is unknown, not zero.
	if f, err := os.Open("/proc/net/nf_conntrack"); err == nil {
		defer f.Close()
		l.Active = flowCounts(ctx, f)
	}
	return json.Marshal(l)
}
func flowCounts(ctx context.Context, f io.Reader) map[string]int {
	left := &io.LimitedReader{R: f, N: 16 << 20}
	scan := bufio.NewScanner(left)
	counts := map[string]int{}
	for scan.Scan() {
		if ctx.Err() != nil || len(counts) > 4096 {
			return nil
		}
		for _, part := range strings.Fields(scan.Text()) {
			if ip, ok := strings.CutPrefix(part, "src="); ok {
				counts[ip]++
				break
			}
		}
	}
	if scan.Err() != nil || left.N <= 0 {
		return nil
	}
	return counts
}
