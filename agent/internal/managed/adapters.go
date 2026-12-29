package managed

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

type snapshot struct {
	value string
	match string
}

var etag = regexp.MustCompile(`^"[A-Za-z0-9._-]{1,128}"$`)

func (s session) statePath() string {
	switch s.Kind {
	case "ha":
		return "/api/states/" + s.ID
	case "pve":
		return "/api2/json/nodes/" + s.Node + "/qemu/" + s.ID + "/status/current"
	case "nas":
		return "/v1/containers/" + s.ID
	case "mihomo":
		return "/proxies/" + url.PathEscape(s.ID)
	}
	return ""
}

func (s session) read(ctx context.Context) (snapshot, error) {
	raw, tag, err := s.request(ctx, "GET", s.statePath(), "", "", 200)
	if err != nil {
		return snapshot{}, err
	}
	var snap snapshot
	switch s.Kind {
	case "ha":
		var r struct {
			ID         string `json:"entity_id"`
			State      string
			Attributes struct {
				Members  json.RawMessage `json:"entity_id"`
				Restored bool
			}
		}
		if json.Unmarshal(raw, &r) != nil || r.ID != s.ID || len(r.Attributes.Members) > 0 || r.Attributes.Restored {
			return snapshot{}, ErrUnavailable
		}
		snap.value = r.State
	case "pve":
		var r struct {
			Data struct {
				VMID                          json.Number
				Status, QMPStatus, Lock, Node string
				Template                      int
			}
		}
		if json.Unmarshal(raw, &r) != nil || r.Data.VMID.String() != s.ID || r.Data.Lock != "" || r.Data.Template != 0 ||
			(r.Data.QMPStatus != "" && r.Data.QMPStatus != r.Data.Status) || (r.Data.Node != "" && r.Data.Node != s.Node) {
			return snapshot{}, ErrUnavailable
		}
		snap.value = r.Data.Status
	case "nas":
		var r struct {
			ID, State   string
			NonCritical bool
		}
		if json.Unmarshal(raw, &r) != nil || r.ID != s.ID || !r.NonCritical || !etag.MatchString(tag) {
			return snapshot{}, ErrUnavailable
		}
		snap.value, snap.match = r.State, tag
	case "mihomo":
		var r struct {
			Name, Type, Now string
			All             []string
		}
		if json.Unmarshal(raw, &r) != nil || r.Name != s.ID || r.Type != "Selector" {
			return snapshot{}, ErrUnavailable
		}
		// Both directions must exist in the active selector at the time of use.
		for _, choice := range s.Choices {
			if !slices.Contains(r.All, choice) {
				return snapshot{}, ErrUnavailable
			}
		}
		snap.value = r.Now
	}
	if !s.Allows(snap.value) {
		return snapshot{}, ErrUnavailable
	}
	return snap, nil
}

func (s session) write(ctx context.Context, snap snapshot, after string) error {
	switch s.Kind {
	case "ha":
		domain, _, _ := strings.Cut(s.ID, ".")
		body, err := json.Marshal(map[string]string{"entity_id": s.ID})
		if err != nil {
			return ErrInvalid
		}
		raw, _, err := s.request(ctx, "POST", "/api/services/"+domain+"/turn_"+after, string(body), "", 200)
		if err != nil {
			return err
		}
		var changed []json.RawMessage
		if json.Unmarshal(raw, &changed) != nil || changed == nil {
			return ErrUncertain
		}
		return nil
	case "nas":
		action := "/start"
		if after == "stopped" {
			action = "/stop"
		}
		_, _, err := s.request(ctx, "POST", s.statePath()+action, "", snap.match, 204)
		return err
	case "mihomo":
		body, err := json.Marshal(map[string]string{"name": after})
		if err != nil {
			return ErrInvalid
		}
		_, _, err = s.request(ctx, "PUT", s.statePath(), string(body), "", 204)
		return err
	case "pve":
		return s.power(ctx, after)
	}
	return ErrInvalid
}

// Accept only a UPID for this VM and action. Never follow a returned URL.
var upidFormat = regexp.MustCompile(`^UPID:[a-z0-9-]+:[0-9A-Fa-f]{8,16}:[0-9A-Fa-f]{8,16}:[0-9A-Fa-f]{8,16}:(qmstart|qmshutdown):[0-9]{3,9}:[A-Za-z0-9_.!@-]{1,160}:$`)

func (s session) power(ctx context.Context, after string) error {
	action, body := "start", ""
	if after == "stopped" {
		action, body = "shutdown", "forceStop=0&timeout=30"
	}
	base := "/api2/json/nodes/" + s.Node
	raw, _, err := s.request(ctx, "POST", base+"/qemu/"+s.ID+"/status/"+action, body, "", 200)
	if err != nil {
		return err
	}
	var task struct{ Data string }
	if json.Unmarshal(raw, &task) != nil || !upidFormat.MatchString(task.Data) {
		return ErrUncertain
	}
	fields := strings.Split(task.Data, ":")
	if fields[1] != s.Node || fields[5] != "qm"+action || fields[6] != s.ID {
		return ErrUncertain
	}
	for {
		raw, _, err = s.request(ctx, "GET", base+"/tasks/"+url.PathEscape(task.Data)+"/status", "", "", 200)
		var r struct {
			Data struct{ UPID, Status, ExitStatus string }
		}
		if err != nil || json.Unmarshal(raw, &r) != nil || r.Data.UPID != task.Data {
			return ErrUncertain
		}
		switch r.Data.Status {
		case "stopped":
			if r.Data.ExitStatus == "OK" {
				return nil
			}
			return ErrUncertain
		case "running":
			select {
			case <-ctx.Done():
				return ErrUncertain
			case <-time.After(500 * time.Millisecond):
			}
		default:
			return ErrUncertain
		}
	}
}
