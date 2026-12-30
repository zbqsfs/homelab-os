package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
)

type route struct {
	group, path string
	endpoint
}

func target(id string) (route, error) {
	switch id {
	case "ips", "nav", "status":
		return route{group: "home", path: "/api/" + id}, nil
	case "nas", "pve":
		return route{group: id, path: "/v1/" + id}, nil
	}
	return route{}, invalid
}
func ids(routeID string) []string {
	if routeID == "ips" {
		return []string{"ips", "ac"}
	}
	return []string{routeID}
}
func pool(ca string) (*x509.CertPool, error) {
	if ca == "" {
		return x509.SystemCertPool()
	}
	if !strings.HasPrefix(ca, "-----BEGIN CERTIFICATE-----") || strings.Count(ca, "-----BEGIN") != 1 {
		return nil, invalid
	}
	block, rest := pem.Decode([]byte(ca))
	if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) > 0 {
		return nil, invalid
	}
	root, e := x509.ParseCertificate(block.Bytes)
	now := time.Now()
	if e != nil || !root.IsCA || !root.BasicConstraintsValid || root.KeyUsage&x509.KeyUsageCertSign == 0 || now.Before(root.NotBefore) || !now.Before(root.NotAfter) || root.CheckSignatureFrom(root) != nil {
		return nil, invalid
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	return roots, nil
}
func validTicket(x string) bool {
	if len(x) != 48 || !strings.HasPrefix(x, "hli1_") {
		return false
	}
	raw, e := base64.RawURLEncoding.Strict().DecodeString(x[5:])
	return e == nil && len(raw) == 32 && base64.RawURLEncoding.EncodeToString(raw) == x[5:] && !bytes.Equal(raw, make([]byte, 32))
}

var retry = errors.New("temporarily unavailable")
var revoked = errors.New("endpoint refused")

type dialFunc func(context.Context, string, string) (net.Conn, error)
type client struct {
	route  route
	roots  *x509.CertPool
	ticket string
	dial   dialFunc
}

func (c client) get(ctx context.Context, id string) ([]byte, error) {
	fixed, e := target(id)
	r := c.route
	if e != nil || r.group != fixed.group || r.path != fixed.path || c.roots == nil || c.dial == nil {
		return nil, invalid
	}
	if (r.group == "home" && c.ticket != "") || (r.group != "home" && !validTicket(c.ticket)) {
		return nil, invalid
	}
	endpoint := net.JoinHostPort(r.host, r.port)
	transport := &http.Transport{
		Proxy: nil, DisableCompression: true, DisableKeepAlives: true, ForceAttemptHTTP2: false,
		TLSClientConfig:     &tls.Config{ServerName: r.host, MinVersion: tls.VersionTLS12, RootCAs: c.roots, NextProtos: []string{"http/1.1"}},
		TLSHandshakeTimeout: 4 * time.Second, ResponseHeaderTimeout: 5 * time.Second, MaxResponseHeaderBytes: 16384,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if network != "tcp" || addr != endpoint {
				return nil, invalid
			}
			return c.dial(ctx, "tcp4", net.JoinHostPort(r.address, r.port))
		},
	}
	defer transport.CloseIdleConnections()
	h := &http.Client{Timeout: 9 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	authority := endpoint
	if r.port == "443" {
		authority = r.host
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+authority+r.path, nil)
	if e != nil {
		return nil, invalid
	}
	if c.ticket != "" {
		req.Header.Set("X-HomeLab-Read", c.ticket)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "hl-inputs/1")
	res, e := h.Do(req)
	if e != nil {
		var certErr *tls.CertificateVerificationError
		if errors.As(e, &certErr) {
			return nil, revoked
		}
		return nil, retry
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return nil, revoked
	}
	if res.StatusCode >= 500 && res.StatusCode <= 599 {
		return nil, retry
	}
	typ, params, e := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != 200 || res.TLS == nil || len(res.TLS.VerifiedChains) == 0 || res.ContentLength > limit || len(res.Header.Values("Content-Type")) != 1 || e != nil || typ != "application/json" || len(params) > 1 || len(params) == 1 && !strings.EqualFold(params["charset"], "utf-8") {
		return nil, invalid
	}
	for _, header := range []string{"Location", "Set-Cookie", "Content-Encoding", "Content-Range"} {
		if len(res.Header.Values(header)) != 0 {
			return nil, invalid
		}
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if e != nil || len(b) == 0 || len(b) > limit || len(res.Trailer) > 0 {
		return nil, invalid
	}
	return b, nil
}
func extract(routeID string, b []byte, now time.Time) map[string][]byte {
	out := map[string][]byte{}
	if _, e := target(routeID); e != nil {
		return out
	}
	if routeID != "ips" {
		if cleaned, e := project(routeID, b, now); e == nil {
			out[routeID] = cleaned
		}
		return out
	}
	x, e := parse(b)
	if e != nil || !validMeta(x) {
		return out
	}
	ips, ac, e := addresses(x)
	if e != nil {
		return out
	}
	data, e := json.Marshal(ips)
	if e != nil || validate("ips", data, now) != nil {
		return out
	}
	out["ips"] = data
	if ac != nil {
		data, e = json.Marshal(ac)
		if e == nil && validate("ac", data, now) == nil {
			out["ac"] = data
		}
	}
	return out
}
