package observe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/gateway"
	"homelab-agent/internal/model"
)

// These fixtures exercise the existing socket meter and speed samplers. They
// never start a worker or enable a probe handler in the deployed profile.
type transferLab struct {
	origin   *url.URL
	relay    *url.URL
	ready    chan struct{}
	done     chan struct{}
	slot     chan struct{}
	relayed  atomic.Int32
	received atomic.Int64
}

const (
	labUpload   = 128 << 10
	labDownload = 384 << 10
)

func loopbackServer(t *testing.T, h http.Handler) *url.URL {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		t.Fatal("loopback required")
	}
	return u
}

func newTransferLab(t *testing.T) *transferLab {
	l := &transferLab{ready: make(chan struct{}), done: make(chan struct{}), slot: make(chan struct{}, 1)}
	l.origin = loopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Lab-Hop") == "selected" {
			l.relayed.Add(1)
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /up":
			n, err := io.Copy(io.Discard, io.LimitReader(r.Body, labUpload+1))
			if err != nil || n != labUpload {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			l.received.Add(n)
			w.WriteHeader(http.StatusNoContent)
		case "GET /down":
			w.Write(bytes.Repeat([]byte{0x5a}, labDownload))
		case "GET /hold":
			close(l.ready)
			select {
			case <-r.Context().Done():
				close(l.done)
			case <-time.After(5 * time.Second):
				w.WriteHeader(http.StatusGatewayTimeout)
			}
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	// A fixed origin only. Never forward the authority, scheme or headers
	// supplied by the client. The lab does not contact any controller.
	proxy := new(httputil.ReverseProxy)
	proxy.Transport = &http.Transport{DisableKeepAlives: true}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("relay failed: %v", err)
		}
		w.WriteHeader(http.StatusBadGateway)
	}
	proxy.Rewrite = func(r *httputil.ProxyRequest) {
		r.SetURL(l.origin)
		r.Out.Header = http.Header{"X-Lab-Hop": {"selected"}}
	}
	l.relay = loopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != l.origin.Host || r.URL.Scheme != "http" || r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	return l
}

func (l *transferLab) client(t *testing.T, proxied bool) (*http.Client, *gateway.TrafficMeter) {
	t.Helper()
	var relay *url.URL
	allowed := l.origin.Host
	if proxied {
		relay = l.relay
		allowed = l.relay.Host
	}
	meter := new(gateway.TrafficMeter)
	tr, c := gateway.NewProxyBenchClient(relay, meter)
	t.Cleanup(tr.CloseIdleConnections)
	c.Timeout = 4 * time.Second
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	dial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != allowed {
			return nil, errors.New("unapproved lab endpoint")
		}
		return dial(ctx, network, addr)
	}
	return c, meter
}

func (l *transferLab) transfer(ctx context.Context, c *http.Client, endpoint string) (int64, error) {
	method := "GET"
	var body io.Reader
	switch endpoint {
	case "/down", "/hold":
	case "/up":
		method = "POST"
		body = bytes.NewReader(bytes.Repeat([]byte{0x41}, labUpload))
	default:
		return 0, errors.New("unapproved job")
	}
	select {
	case l.slot <- struct{}{}:
		defer func() { <-l.slot }()
	default:
		return 0, gateway.ErrProxySpeedBusy
	}
	req, err := http.NewRequestWithContext(ctx, method, l.origin.String()+endpoint, body)
	if err != nil {
		return 0, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return 0, errors.New("transfer refused")
	}
	return io.Copy(io.Discard, io.LimitReader(resp.Body, labDownload+1))
}

func TestT06LoopbackTraffic(t *testing.T) {
	for _, test := range []struct {
		name  string
		relay bool
	}{{"direct", false}, {"relay", true}} {
		t.Run(test.name, func(t *testing.T) {
			lab := newTransferLab(t)
			client, meter := lab.client(t, test.relay)
			if _, err := lab.transfer(t.Context(), client, "/up"); err != nil {
				t.Fatal(err)
			}
			up := meter.Sent()
			if up <= labUpload || meter.Received() >= labUpload || lab.received.Load() != labUpload {
				t.Fatalf("wrong uplink meter sent=%d received=%d", up, meter.Received())
			}
			before := meter.Received()
			n, err := lab.transfer(t.Context(), client, "/down")
			down := meter.Received() - before
			if err != nil || n != labDownload || down <= labDownload || meter.Sent()-up >= labDownload {
				t.Fatalf("wrong downlink meter payload=%d received=%d err=%v", n, down, err)
			}
			if test.relay && lab.relayed.Load() != 2 || !test.relay && lab.relayed.Load() != 0 {
				t.Fatal("unexpected path")
			}
			if _, err := lab.transfer(t.Context(), client, "/proxies"); err == nil {
				t.Fatal("accepted non-data endpoint")
			}
			t.Logf("payload upload=%d B download=%d B, HTTP sent=%d B received=%d B, relayed=%d", lab.received.Load(), n, meter.Sent(), meter.Received(), lab.relayed.Load())
			// A fixed interval tests units without treating loopback as a WAN score.
			for _, sample := range []struct {
				n    int64
				mbps float64
			}{{labUpload, 1.0}, {labDownload, 3.1}} {
				var got model.SpeedSample
				emit := func(s model.SpeedSample) { got = s }
				read := gateway.WANSpeedSampler(instant, time.Second, 0, emit)
				if test.relay {
					read = gateway.ProxySpeedSampler(instant, emit)
				}
				read(instant.Add(time.Second), sample.n, true)
				if got.Ms != 1000 || got.Mbps != sample.mbps {
					t.Fatalf("speed unit error %+v", got)
				}
			}
		})
	}
}

func TestT06CancelReleasesTransfer(t *testing.T) {
	for _, relay := range []bool{false, true} {
		lab := newTransferLab(t)
		client, _ := lab.client(t, relay)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, err := lab.transfer(ctx, client, "/hold")
			result <- err
		}()
		select {
		case <-lab.ready:
		case <-time.After(3 * time.Second):
			t.Fatal("request did not reach target")
		}
		if _, err := lab.transfer(ctx, client, "/down"); !errors.Is(err, gateway.ErrProxySpeedBusy) {
			t.Fatal("concurrent transfer accepted")
		}
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("wrong cancellation result %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("client retained request")
		}
		select {
		case <-lab.done:
		case <-time.After(3 * time.Second):
			t.Fatal("relay or origin retained request")
		}
		if n, err := lab.transfer(t.Context(), client, "/down"); err != nil || n != labDownload {
			t.Fatalf("job slot not reusable: %d, %v", n, err)
		}
		t.Logf("relay=%v competing request rejected, target canceled, slot reused", relay)
	}
}
