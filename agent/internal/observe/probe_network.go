package observe

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"
)

// Tests replace only the dialer and the root pool. Runtime profiles cannot
// override TLS trust, CONNECT destination, paths, headers or response checks.
type probeNetwork struct {
	dial  func(context.Context, string, string) (net.Conn, error)
	roots *x509.CertPool
}

func (n probeNetwork) transport(ctx context.Context, t ProbeTarget) *http.Transport {
	dst := net.JoinHostPort(t.Address, "443")
	tr := &http.Transport{
		TLSClientConfig:     &tls.Config{ServerName: t.Host, RootCAs: n.roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 4 * time.Second, ResponseHeaderTimeout: 5 * time.Second,
		DisableCompression: true, MaxResponseHeaderBytes: 8192, MaxConnsPerHost: 1,
	}
	if t.Proxy != nil {
		dst = net.JoinHostPort("127.0.0.1", strconv.Itoa(t.Proxy.Port))
		tr.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: dst})
	}
	// Preflight and both directions must use the same verified tunnel. A dead
	// connection, a proxy outage or any redial attempt is a hard stop.
	var dialed atomic.Bool
	tr.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != dst || dialed.Swap(true) {
			return nil, errors.New("probe route changed")
		}
		dial := n.dial
		if dial == nil {
			dial = (&net.Dialer{Timeout: 4 * time.Second}).DialContext
		}
		c, err := dial(ctx, "tcp4", dst)
		if err == nil {
			if d, ok := ctx.Deadline(); ok {
				_ = c.SetDeadline(d)
			}
			context.AfterFunc(ctx, func() { _ = c.Close() })
		}
		return c, err
	}
	return tr
}

type probeCounter struct{ n atomic.Int64 }

func (c *probeCounter) Write(b []byte) (int, error) { c.n.Add(int64(len(b))); return len(b), nil }

// Cancel and the connection deadline can close a TLS tunnel before
// RoundTrip reports the context error. Never expose that as an ordinary
// transport failure or retry the measurement on a different connection.
func networkProbeFailure(ctx context.Context, err error) string {
	if cause := ctx.Err(); cause != nil {
		return probeOutcome(cause)
	}
	if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
		return "timeout"
	}
	return probeOutcome(err)
}

func (n probeNetwork) run(ctx context.Context, t ProbeTarget, egress string, out *probeResult) string {
	if t.Proxy != nil {
		egress = t.Proxy.Egress
	}
	tr := n.transport(ctx, t)
	defer tr.CloseIdleConnections()
	for _, method := range []string{"HEAD", "GET", "POST"} {
		nonce := rand.Text()
		req, err := http.NewRequestWithContext(ctx, method, "https://"+t.Address+"/v1/probe", nil)
		if err != nil {
			return "failed"
		}
		req.Host = t.Host
		req.Header.Set("Cache-Control", "no-store, no-transform")
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("X-Probe-Nonce", nonce)
		var sent probeCounter
		if method == "POST" {
			req.Body = io.NopCloser(io.TeeReader(io.LimitReader(rand.Reader, probeBytes), &sent))
			req.ContentLength = probeBytes
			req.Header.Set("Content-Type", "application/octet-stream")
		}
		start := time.Now()
		// RoundTrip never follows redirects. No cookie jar or forwarded headers.
		resp, err := tr.RoundTrip(req)
		if method == "POST" {
			out.Upload = sent.n.Load()
		}
		if err != nil {
			return networkProbeFailure(ctx, err)
		}
		h := resp.Header
		if len(h.Values("X-Probe-Egress")) != 1 || h.Get("X-Probe-Egress") != egress ||
			len(h.Values("X-Probe-Nonce")) != 1 || h.Get("X-Probe-Nonce") != nonce {
			resp.Body.Close()
			return "unverified"
		}
		if h.Get("Content-Encoding") != "" || len(resp.TransferEncoding) != 0 ||
			method == "GET" && (resp.StatusCode != 200 || resp.ContentLength != probeBytes || h.Get("Content-Type") != "application/octet-stream") ||
			method != "GET" && resp.StatusCode != 204 {
			resp.Body.Close()
			return "failed"
		}
		if method == "GET" {
			out.Download, err = io.CopyN(io.Discard, resp.Body, probeBytes)
			if err != nil || out.Download != probeBytes {
				resp.Body.Close()
				return networkProbeFailure(ctx, err)
			}
			out.DownloadMbps = probeBytes * 8 / time.Since(start).Seconds() / 1e6
		} else if method == "POST" {
			if out.Upload != probeBytes || h.Get("X-Probe-Received") != strconv.Itoa(probeBytes) {
				resp.Body.Close()
				return "failed"
			}
			out.UploadMbps = probeBytes * 8 / time.Since(start).Seconds() / 1e6
		}
		resp.Body.Close()
	}
	out.Verified = true
	return "done"
}
