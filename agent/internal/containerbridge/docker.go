package containerbridge

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"
)

// Only these fields leave the Docker CLI. Never dump inspect metadata or env.
const inspectFormat = `{"id":{{json .Id}},"label":{{json (index .Config.Labels "homelab.managed")}},"status":{{json .State.Status}},"started":{{json .State.StartedAt}},"finished":{{json .State.FinishedAt}},"restartCount":{{json .RestartCount}},"privileged":{{json .HostConfig.Privileged}},"autoRemove":{{json .HostConfig.AutoRemove}},"restartPolicy":{{json .HostConfig.RestartPolicy.Name}}}`

type docker struct {
	run func(context.Context, ...string) ([]byte, error)
}

func (d docker) Inspect(ctx context.Context, id string) ([]byte, error) {
	if !idPattern.MatchString(id) {
		return nil, errUnknown
	}
	return d.run(ctx, "inspect", "--type=container", "--format", inspectFormat, id)
}
func (d docker) SetRunning(ctx context.Context, id string, running bool) error {
	if !idPattern.MatchString(id) {
		return errUnknown
	}
	args := []string{"start", id}
	if !running {
		// Wait indefinitely in Docker rather than escalate to SIGKILL. The
		// local client has its own deadline, and failure blocks future writes.
		args = []string{"stop", "--time", "-1", id}
	}
	out, err := d.run(ctx, args...)
	if err != nil || strings.TrimSpace(string(out)) != id {
		return errUnknown
	}
	return nil
}

type bounded struct{ buf bytes.Buffer }

func (b *bounded) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > 4096 {
		return 0, errUnknown
	}
	return b.buf.Write(p)
}

func runDocker(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var out bounded
	cmd := exec.CommandContext(ctx, "/usr/local/bin/docker", args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "DOCKER_CONFIG=/nonexistent", "LC_ALL=C"}
	cmd.Stdout = &out
	cmd.WaitDelay = 500 * time.Millisecond
	if cmd.Run() != nil || ctx.Err() != nil {
		return nil, errUnknown
	}
	return out.buf.Bytes(), nil
}
