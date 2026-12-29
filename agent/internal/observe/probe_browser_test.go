package observe

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homelab-agent/internal/auth"
)

// Local-only browser fixture. No remote targets or collectors are enabled.
// The caller supplies a temporary working directory containing dist/ and an
// isolated TLS reverse proxy on localhost:18443. See docs/PROBES.zh-CN.md.
func TestProbeBrowserFixture(t *testing.T) {
	dir := os.Getenv("HL_TEST_PROBE_BROWSER")
	if dir == "" {
		t.Skip("optional loopback browser test")
	}
	e := fixture(t)
	p := e.profile
	p.Mode = "probe"
	p.Clients = []string{"127.0.0.1"}
	p.Probes = &Probes{LAN: true, AdminClients: p.Clients}
	p.Site.AllowedHosts = []string{"localhost:18443"}
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(p.DataDir, "auth.json"), encoded(t, a), 0600))
	static, err := staticRoot(filepath.Join(dir, "dist"))
	must(t, err)
	defer static.Close()
	f, err := os.OpenFile(filepath.Join(dir, "header.conf"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	must(t, err)
	_, err = f.WriteString("proxy_set_header X-HL-Proxy " + a.ProxySecretHex + ";\n")
	must(t, err)
	must(t, f.Close())
	srv := http.Server{Addr: "127.0.0.1:18418", Handler: handler(e, static.FS()), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second}
	must(t, srv.ListenAndServe())
}
