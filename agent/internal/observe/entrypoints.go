package observe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

func pending(dir string) error {
	for _, name := range []string{"/etc/homelab-safeops/pending.json", filepath.Join(dir, "nikki-mixin.pending-rollback.yaml"), "/etc/init.d/homelab-agent", "/etc/init.d/homelab-guardian"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return errors.New("legacy service or recovery pending: require independent review")
		}
	}
	return nil
}

func (p *Profile) Serve(ctx context.Context, addr, dist, mihomoURL string) error {
	return p.ServeTrial(ctx, addr, dist, mihomoURL, 24*time.Hour)
}
func (p *Profile) ServeTrial(ctx context.Context, addr, dist, mihomoURL string, duration time.Duration) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if duration <= 0 || duration > 72*time.Hour {
		return errors.New("trial duration must be positive and at most 72h")
	}
	return p.serve(ctx, addr, dist, mihomoURL, duration)
}

// ServeService is deliberately separate from the bounded trial API. Only a
// validated observe profile in the installed household layout can opt in.
func (p *Profile) ServeService(ctx context.Context, addr, dist, mihomoURL string) error {
	if p.Mode != "observe" || p.Probes != nil || p.DataDir != "/mnt/hl-data/apps/hl-home" ||
		p.Site.StorageMounts.PrimaryMount != "/mnt/hl-data" {
		return errors.New("service requires an installed household observe profile")
	}
	return p.serve(ctx, addr, dist, mihomoURL, 0)
}
