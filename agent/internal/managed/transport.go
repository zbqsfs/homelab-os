package managed

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxResponse = 512 << 10

var (
	bearer   = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)
	pveToken = regexp.MustCompile(`^[a-zA-Z0-9_.-]+@[a-zA-Z0-9_.-]+![a-zA-Z0-9_.-]+=[a-zA-Z0-9-]+$`)
)

type session struct {
	Target
	origin string
	auth   string
	rt     http.RoundTripper
}

func (t Target) session() (session, error) {
	if err := t.Validate(); err != nil {
		return session{}, err
	}
	secret := os.Getenv(t.Credential)
	if len(secret) == 0 || len(secret) > 8192 {
		return session{}, ErrUnavailable
	}
	auth := "Bearer " + secret
	if t.Kind == "pve" {
		if !pveToken.MatchString(secret) || strings.HasPrefix(secret, "root@") {
			return session{}, ErrUnavailable
		}
		auth = "PVEAPIToken=" + secret
	} else if !bearer.MatchString(secret) {
		return session{}, ErrUnavailable
	}
	port := strconv.Itoa(t.Port)
	destination := net.JoinHostPort(t.Address, port)
	origin := "https://" + net.JoinHostPort(t.Host, port)
	if t.Kind == "mihomo" {
		origin = "http://" + destination
	}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	rt := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 32 << 10,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: t.Host},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", destination)
		},
	}
	return session{Target: t, origin: origin, auth: auth, rt: rt}, nil
}

// RoundTrip intentionally bypasses redirect handling, cookies, retry middleware,
// and environment proxies. Transport errors and upstream bodies never leave here
// as error strings, even for credential failures.
func (s session) request(ctx context.Context, method, path, body, match string, want int) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return nil, "", ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, method, s.origin+path, strings.NewReader(body))
	if err != nil {
		return nil, "", ErrInvalid
	}
	req.Header.Set("Authorization", s.auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache, no-store")
	if match != "" {
		req.Header.Set("If-Match", match)
	}
	if method != http.MethodGet {
		if s.Kind == "pve" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	resp, err := s.rt.RoundTrip(req)
	if err != nil {
		return nil, "", ErrUnavailable
	}
	defer resp.Body.Close()
	if match != "" && resp.StatusCode == http.StatusPreconditionFailed {
		return nil, "", ErrConflict
	}
	if resp.StatusCode != want {
		return nil, "", ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse || ctx.Err() != nil {
		return nil, "", ErrUnavailable
	}
	return raw, resp.Header.Get("ETag"), nil
}
