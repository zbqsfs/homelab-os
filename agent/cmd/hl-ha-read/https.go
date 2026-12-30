package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const resource = "/api/homelab_observe/v1/ha"

func trust(text string, now time.Time) (*x509.CertPool, error) {
	block, rest := pem.Decode([]byte(text))
	if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || !strings.HasPrefix(text, "-----BEGIN CERTIFICATE-----") ||
		strings.Count(text, "-----BEGIN") != 1 || len(bytes.TrimSpace(rest)) > 0 {
		return nil, refused
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !ca.IsCA || ca.KeyUsage&x509.KeyUsageCertSign == 0 || now.Before(ca.NotBefore) || !now.Before(ca.NotAfter) || ca.CheckSignatureFrom(ca) != nil {
		return nil, refused
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return roots, nil
}

type dialer func(context.Context, string, string) (net.Conn, error)

// Only one TLS name, one numeric destination, one method and one resource.
// The ticket is sent after both ordinary verification and an exact leaf match.
func (id *identity) request(ctx context.Context, dial dialer) ([]byte, error) {
	dst := id.server
	roots, err := trust(id.roots, time.Now())
	if !dst.active() || !ticketOK(id.token) || err != nil {
		return nil, refused
	}
	port := strconv.Itoa(dst.Port)
	hostPort := net.JoinHostPort(dst.Host, port)
	t := &http.Transport{
		DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10,
		TLSHandshakeTimeout: 4 * time.Second, ResponseHeaderTimeout: 5 * time.Second,
		TLSClientConfig: &tls.Config{
			RootCAs: roots, ServerName: dst.Host, MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"},
			VerifyConnection: func(s tls.ConnectionState) error {
				if len(s.VerifiedChains) == 0 || len(s.PeerCertificates) == 0 || hash(s.PeerCertificates[0].Raw) != dst.Leaf {
					return refused
				}
				return nil
			},
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if network != "tcp" || addr != hostPort {
				return nil, refused
			}
			return dial(ctx, "tcp4", net.JoinHostPort(dst.Address, port))
		},
	}
	defer t.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+hostPort+resource, nil)
	if err != nil {
		return nil, refused
	}
	req.Header.Set("X-HomeLab-Read", id.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hl-ha-read/1")
	c := http.Client{Timeout: 10 * time.Second, Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := c.Do(req)
	if err != nil {
		var cert *tls.CertificateVerificationError
		if errors.Is(err, refused) || errors.As(err, &cert) {
			return nil, refused
		}
		return nil, temporary
	}
	defer r.Body.Close()
	if r.StatusCode >= 500 && r.StatusCode < 600 {
		return nil, temporary
	}
	typ, param, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.StatusCode != http.StatusOK || r.TLS == nil || err != nil || typ != "application/json" || len(r.Header.Values("Content-Type")) != 1 ||
		len(param) > 1 || len(param) == 1 && !strings.EqualFold(param["charset"], "utf-8") || r.ContentLength > maxPayload {
		return nil, refused
	}
	for _, k := range []string{"Location", "Set-Cookie", "Content-Encoding", "Content-Range"} {
		if len(r.Header.Values(k)) != 0 {
			return nil, refused
		}
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPayload+1))
	if err != nil || len(r.Trailer) != 0 || bytes.Contains(raw, []byte(id.token)) {
		return nil, refused
	}
	return decodeReport(raw, time.Now())
}
