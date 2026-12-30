package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const core = "/etc/openclash/core/clash_meta"
const uci = "/sbin/uci"
const safeflags = unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
const noLinks = unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

type identity struct {
	Dev, Ino uint64
	CT, MT   unix.Timespec
	Size     int64
}

var trusted = map[string]identity{} // The CLI polls in a single thread of control.
func fileID(path string, mode uint32) (identity, error) {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || st.Uid != 0 || st.Gid != 0 || st.Nlink != 1 || st.Mode != unix.S_IFREG|mode || st.Size <= 0 || st.Size > 128<<20 {
		return identity{}, invalid
	}
	return identity{st.Dev, st.Ino, st.Ctim, st.Mtim, st.Size}, nil
}
func pinned(name, hash string) (identity, error) {
	id, e := fileID(name, 0755)
	if e != nil {
		return identity{}, invalid
	}
	if trusted[name+"#"+hash] == id {
		return id, nil
	}
	fd, e := unix.Openat2(unix.AT_FDCWD, name, &unix.OpenHow{Flags: safeflags | unix.O_RDONLY, Resolve: noLinks})
	if e != nil {
		return identity{}, invalid
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, id.Size+1))
	if e != nil || n != id.Size || hex.EncodeToString(h.Sum(nil)) != hash {
		return identity{}, invalid
	}
	if now, e := fileID(name, 0755); e != nil || now != id {
		return identity{}, invalid
	}
	trusted[name+"#"+hash] = id
	return id, nil
}

// Query two fixed keys only. Never supply a credential via argv, shell,
// diagnostics, disk, environment, DNS or a fallback store.
func uciGet(ctx context.Context, key string) ([]byte, error) {
	if key != "cn_port" && key != "dashboard_password" {
		return nil, invalid
	}
	cmd := exec.CommandContext(ctx, uci, "-q", "get", "openclash.config."+key)
	cmd.Env = []string{"PATH=/sbin:/bin:/usr/sbin:/usr/bin"}
	out, e := cmd.StdoutPipe()
	if e != nil || cmd.Start() != nil {
		return nil, invalid
	}
	b, e := io.ReadAll(io.LimitReader(out, 1026))
	out.Close()
	if cmd.Wait() != nil || e != nil || len(b) < 2 || len(b) > 1025 || b[len(b)-1] != '\n' {
		clear(b)
		return nil, invalid
	}
	b = b[:len(b)-1]
	for _, c := range b {
		if c < 33 || c > 126 {
			clear(b)
			return nil, invalid
		}
	}
	return b, nil
}
func ticket(ctx context.Context, c settings) ([]byte, error) {
	if _, e := pinned(uci, c.uciHash); e != nil {
		return nil, invalid
	}
	id, e := fileID("/etc/config/openclash", 0600)
	if e != nil {
		return nil, invalid
	}
	port, e := uciGet(ctx, "cn_port")
	if e != nil || string(port) != strconv.Itoa(c.port) {
		return nil, invalid
	}
	cred, e := uciGet(ctx, "dashboard_password")
	if e != nil {
		return nil, invalid
	}
	if next, e := fileID("/etc/config/openclash", 0600); e != nil || next != id {
		clear(cred)
		return nil, invalid
	}
	return cred, nil
}

type owner struct {
	proc, listener string
	exe            identity
	port           int
}

func process() (string, error) {
	list, e := os.ReadDir("/proc")
	if e != nil {
		return "", invalid
	}
	name := ""
	for _, pid := range list {
		if _, e := strconv.ParseUint(pid.Name(), 10, 32); e != nil {
			continue
		}
		p := "/proc/" + pid.Name()
		if path, e := os.Readlink(p + "/exe"); e == nil && path == core {
			if name != "" {
				return "", invalid
			}
			name = p
		}
	}
	if name == "" {
		return "", invalid
	}
	return name, nil
}
func socket(port, peer int) (string, error) {
	hexPort := fmt.Sprintf("%04X", port)
	sock := ""
	for _, name := range []string{"tcp", "tcp6"} {
		f, e := os.Open("/proc/net/" + name)
		if e != nil {
			return "", invalid
		}
		defer f.Close()
		rows := bufio.NewScanner(f)
		loop := "0100007F:"
		anyIP := "00000000:"
		if name == "tcp6" {
			loop = "0000000000000000FFFF00000100007F:"
			anyIP = "00000000000000000000000000000000:"
		}
		target := loop + fmt.Sprintf("%04X", peer)
		for rows.Scan() {
			line := rows.Bytes()
			if !bytes.Contains(line, []byte(":"+hexPort+" ")) {
				continue
			}
			fields := strings.Fields(string(line))
			if len(fields) < 10 || !strings.HasSuffix(fields[1], ":"+hexPort) {
				continue
			}
			if peer == 0 {
				if fields[3] != "0A" {
					continue
				}
				if fields[1] != loop+hexPort && fields[1] != anyIP+hexPort {
					return "", invalid
				}
			} else if fields[3] != "01" || fields[1] != loop+hexPort || fields[2] != target {
				continue
			}
			id, e := strconv.ParseUint(fields[9], 10, 64)
			if sock != "" || e != nil || id == 0 {
				return "", invalid
			}
			sock = "socket:[" + fields[9] + "]"
		}
		if rows.Err() != nil {
			return "", invalid
		}
	}
	if sock == "" {
		return "", invalid
	}
	return sock, nil
}
func (o owner) owns(sock string) bool {
	path, e := os.Readlink(o.proc + "/exe")
	if e != nil || path != core {
		return false
	}
	var st unix.Stat_t
	if unix.Stat(o.proc+"/exe", &st) != nil || st.Dev != o.exe.Dev || st.Ino != o.exe.Ino || st.Ctim != o.exe.CT || st.Mtim != o.exe.MT {
		return false
	}
	fds, e := os.ReadDir(o.proc + "/fd")
	if e != nil {
		return false
	}
	for _, fd := range fds {
		if name, e := os.Readlink(o.proc + "/fd/" + fd.Name()); e == nil && name == sock {
			return true
		}
	}
	return false
}
func detect(c settings) (owner, error) {
	if c.port == 0 {
		return owner{}, invalid
	}
	var fs unix.Statfs_t
	if unix.Statfs("/proc", &fs) != nil || fs.Type != unix.PROC_SUPER_MAGIC {
		return owner{}, invalid
	}
	proc, e := process()
	if e != nil {
		return owner{}, invalid
	}
	exe, e := pinned(core, c.coreHash)
	if e != nil {
		return owner{}, invalid
	}
	sock, e := socket(c.port, 0)
	if e != nil {
		return owner{}, invalid
	}
	o := owner{proc, sock, exe, c.port}
	if !o.owns(sock) {
		return owner{}, invalid
	}
	return o, nil
}

// Verify the server-side connected socket, not just the listener. Even a
// listener replacement between the preflight and connect cannot obtain a token.
func (o owner) dial(ctx context.Context, network, address string) (net.Conn, error) {
	control := net.JoinHostPort("127.0.0.1", strconv.Itoa(o.port))
	if network != "tcp" || address != control {
		return nil, invalid
	}
	d := net.Dialer{Timeout: 300 * time.Millisecond}
	c, e := d.DialContext(ctx, "tcp4", control)
	if e != nil {
		return nil, invalid
	}
	p := c.LocalAddr().(*net.TCPAddr)
	if p.IP.IsLoopback() {
		for i := 0; i < 6 && ctx.Err() == nil; i++ {
			if sock, e := socket(o.port, p.Port); e == nil && o.owns(sock) && o.owns(o.listener) {
				return c, nil
			}
			time.Sleep(4 * time.Millisecond)
		}
	}
	c.Close()
	return nil, invalid
}
func local(ctx context.Context, c settings) ([]byte, error) {
	control := net.JoinHostPort("127.0.0.1", strconv.Itoa(c.port))
	o, e := detect(c)
	if e != nil {
		return nil, invalid
	}
	secret, e := ticket(ctx, c)
	if e != nil {
		return nil, invalid
	}
	defer clear(secret)
	tr := &http.Transport{DialContext: o.dial, MaxResponseHeaderBytes: 16 << 10, DisableCompression: true, MaxIdleConns: 1, MaxConnsPerHost: 1, IdleConnTimeout: time.Second}
	defer tr.CloseIdleConnections()
	at := time.Now().UnixMilli()
	b, e := project(at, func(path string) ([]byte, error) {
		switch path {
		case "version", "configs", "proxies", "connections":
		default:
			return nil, invalid
		}
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+control+"/"+path, nil)
		if e != nil {
			return nil, invalid
		}
		req.Header.Set("Authorization", "Bearer "+string(secret))
		req.Header.Set("Accept", "application/json")
		res, e := tr.RoundTrip(req)
		if e != nil {
			return nil, invalid
		}
		defer res.Body.Close()
		ct, _, e := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if e != nil || ct != "application/json" || res.StatusCode != 200 || res.ContentLength > limit || res.Header.Get("Content-Encoding") != "" {
			return nil, invalid
		}
		return io.ReadAll(io.LimitReader(res.Body, limit+1))
	}, secret)
	if e != nil || ctx.Err() != nil {
		return nil, invalid
	}
	after, e := detect(c)
	if e != nil || after != o {
		return nil, invalid
	}
	return b, nil
}
