// hl-container-bridge is a separate HTTPS-only NAS process. The gateway
// does not start, install or register any of its handlers.
package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"homelab-agent/internal/containerbridge"
)

const directory = "/etc/hl-container-bridge"

var invalid = errors.New("invalid bridge files")

func loadFile(name string) ([]byte, error) {
	path := directory + "/" + name
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 65536 {
		return nil, invalid
	}
	return os.ReadFile(path)
}
func serveContainerBridge() error {
	st, err := os.Lstat(directory)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return invalid
	}
	raw, err := loadFile("bridge.json")
	if err != nil {
		return err
	}
	var cfg containerbridge.Config
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&cfg) != nil || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	h, err := containerbridge.New(cfg, nil)
	if err != nil {
		return err
	}
	certPEM, err := loadFile("cert.pem")
	if err != nil {
		return err
	}
	keyPEM, err := loadFile("key.pem")
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return invalid
	}
	server := &http.Server{
		Addr: cfg.ListenAddress(), Handler: h,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}},
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 12 * time.Second,
		IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0),
	}
	return server.ListenAndServeTLS("", "")
}
func main() {
	if len(os.Args) != 1 || serveContainerBridge() != nil {
		fmt.Fprintln(os.Stderr, "container bridge unavailable")
		os.Exit(1)
	}
}
