package observe

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/projection"
)

var errNoPublication = errors.New("no publication")

type sourceState struct {
	Mode       string `json:"mode,omitempty"`
	ID         string `json:"id"`
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
	SampledAt  int64  `json:"sampledAt,omitempty"`
	ReceivedAt int64  `json:"receivedAt,omitempty"`
	ExpiresAt  int64  `json:"expiresAt,omitempty"`
}
type entry struct {
	sourceState
	raw      json.RawMessage
	next     int64
	failures int
	active   bool
}
type engine struct {
	mu           sync.Mutex
	profile      *Profile
	entries      map[string]*entry
	meter        meter
	bindings     projection.BindingTracker
	view         projection.View
	states       []sourceState
	hist         *history
	storageError bool
	generation   int
	lastWallMS   int64
	pollCancel   context.CancelFunc
}

func newEngine(p *Profile, h *history) *engine {
	e := &engine{profile: p, hist: h}
	e.reset()
	return e
}

// In-flight samples and counters belong to the old wall clock. Discard
// them together so a time correction cannot suspend collection for hours.
func (e *engine) checkClock(now time.Time) {
	ms := now.UnixMilli()
	if e.lastWallMS > ms && !e.storageError {
		if e.pollCancel != nil {
			e.pollCancel()
		}
		e.generation++
		e.reset()
	}
	e.lastWallMS = ms
}

func (e *engine) reset() {
	e.bindings = projection.BindingTracker{}
	previous := e.entries
	e.entries = map[string]*entry{}
	for _, id := range sourceIDs {
		status := "unconfigured"
		var mode string
		if s, ok := e.profile.Sources[id]; ok {
			switch {
			case s.localView:
				mode = "signed"
			case id == "devices" || id == "wan":
				mode = "local"
			case mihomo(id):
				mode = "controller"
			default:
				mode = "https"
			}
			status = "pending"
			if e.hist.paused {
				status = "paused"
			}
		}
		e.entries[id] = &entry{sourceState: sourceState{ID: id, Status: status, Mode: mode}}
		// A pause/resume or clock correction must not retry rejected credentials.
		if old := previous[id]; old != nil && old.Status == "denied" {
			e.entries[id].Status = "denied"
			e.entries[id].Reason = "credential"
		}
	}
	e.meter = meter{samples: []point{}, traffic: []perDevice{}}
	e.view, _ = projection.BuildWithHosts(e.inputs(), time.Now(), e.profile.ServiceHosts)
	e.setStates()
}
func (e *engine) inputs() map[string]json.RawMessage {
	in := map[string]json.RawMessage{}
	if e.profile.Topology != nil {
		in["topology"] = e.profile.Topology
	}
	for id, x := range e.entries {
		if x.Status == "ok" && id != "wan" && id != "devices" {
			in[id] = x.raw
		}
	}
	return in
}
func (x *entry) accept(src Source, raw json.RawMessage, err error, now time.Time) {
	at, ok := projection.SampleTime(x.ID, raw)
	if !ok {
		at = now
	}
	x.acceptAt(src, raw, err, now, at)
}

func (x *entry) acceptAt(src Source, raw json.RawMessage, err error, now, at time.Time) {
	x.active = false
	ms := now.UnixMilli()
	if x.next <= ms {
		x.next = ms + 1000*int64(src.Interval)
	}
	expiry := at.UnixMilli() + 1000*int64(src.TTL)
	if err == nil && (expiry <= ms || at.After(now.Add(time.Second*5)) || at.UnixMilli() < x.SampledAt) {
		err = projection.ErrStale
	}
	if err == nil {
		switch x.ID {
		case "wan":
			var c counters
			err = strict(raw, &c)
		case "devices":
			var d ledger
			err = strict(raw, &d)
		default:
			err = projection.Validate(x.ID, raw)
		}
	}
	if err != nil {
		x.raw = nil
		x.failures = min(6, x.failures+1)
		x.next = ms + min(int64(3600000), int64(src.Interval)*1000<<x.failures)
		if src.localView {
			// No upstream calls. Retry a missing tmpfs publication locally.
			x.next = ms + int64(src.Interval)*1000
		}
		x.Status = "unavailable"
		x.Reason = "read"
		if x.SampledAt > 0 || errors.Is(err, projection.ErrStale) {
			x.Status = "stale"
			x.Reason = "expired"
		}
		if src.localView && !errors.Is(err, projection.ErrStale) {
			x.Reason = "invalid"
			if errors.Is(err, errNoPublication) {
				x.Reason = "missing"
			}
		}
		if errors.Is(err, denied) || errors.Is(err, projection.ErrAuth) {
			x.Status = "denied"
			x.Reason = "credential"
		}
		return
	}
	x.Status = "ok"
	x.Reason = ""
	x.failures = 0
	x.raw = raw
	x.SampledAt = at.UnixMilli()
	x.ReceivedAt = ms
	x.ExpiresAt = expiry
}

func (e *engine) refresh(now time.Time) {
	ms := now.UnixMilli()
	for _, x := range e.entries {
		if x.Status == "ok" && (ms >= x.ExpiresAt || ms < x.SampledAt-5000) {
			x.raw = nil
			x.Status = "stale"
			x.Reason = "expired"
		}
	}
	next, err := projection.BuildWithHosts(e.inputs(), now, e.profile.ServiceHosts)
	if err != nil {
		e.storageError = true
		return
	}
	ips, flows := e.entries["ips"], e.entries["connections"]
	e.bindings.Apply(&next, now, ips.SampledAt, ips.ExpiresAt, flows.SampledAt)
	next.MapRooms(e.profile.Site.RoomPresence)
	old := e.meter.live
	hours := e.meter.update(ms, e.entries, e.profile.Sources, next)
	events := changes(ms, e.view, next, old, e.meter.live)
	e.view = next
	e.setStates()
	if e.hist.append(ms, events, hours) != nil {
		e.storageError = true
	}
}

type result struct {
	id         string
	generation int
	now        time.Time
	raw        json.RawMessage
	err        error
}

func readOne(ctx context.Context, id string, src Source, generation int, fetch readFunc, out chan<- result) {
	r := result{id: id, generation: generation, err: invalid}
	defer func() {
		if recover() != nil {
			r.err = invalid
		}
		r.now = time.Now()
		select {
		case out <- r:
		case <-ctx.Done():
		}
	}()
	child, cancel := context.WithTimeout(ctx, time.Duration(src.Timeout)*time.Second)
	defer cancel()
	r.raw, r.err = fetch(child, id, src)
}
func (e *engine) schedule(ctx context.Context, now time.Time, fetch readFunc, out chan<- result, wg *sync.WaitGroup) {
	if e.hist.paused || e.storageError {
		return
	}
	slots := 4
	for _, x := range e.entries {
		if x.active {
			slots--
		}
	}
	for _, id := range sourceIDs {
		x := e.entries[id]
		if slots <= 0 {
			break
		}
		// One worker reads all four signed controller views together.
		if id != "version" && mihomo(id) && e.profile.Sources[id].localView {
			continue
		}
		if x.Status == "unconfigured" || x.Status == "denied" || x.active || now.UnixMilli() < x.next {
			continue
		}
		x.active = true
		x.next = now.UnixMilli() + int64(e.profile.Sources[id].Interval)*1000
		slots--
		wg.Add(1)
		generation := e.generation
		go func() {
			defer wg.Done()
			defer func() {
				if recover() != nil {
					return
				}
			}()
			readOne(ctx, id, e.profile.Sources[id], generation, fetch, out)
		}()
	}
}

func (e *engine) run(ctx context.Context, fetch readFunc) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	var last int64
	defer ticker.Stop()
	results := make(chan result, len(sourceIDs))
	var wg sync.WaitGroup
	var poll context.Context
	var gen = -1
	defer func() {
		if e.pollCancel != nil {
			e.pollCancel()
		}
		wg.Wait()
	}()
	for {
		e.mu.Lock()
		e.checkClock(time.Now())
		if gen != e.generation {
			gen = e.generation
			poll, e.pollCancel = context.WithCancel(ctx)
		}
		raw, readErr := privateFile(e.profile.DataDir, "auth.json")
		_, parseErr := checkAuth(raw)
		if readErr != nil || parseErr != nil || !e.profile.unchanged() {
			e.mu.Unlock()
			return errors.New("profile changed, restart after validation")
		}
		if poll.Err() == nil {
			e.schedule(poll, time.Now(), fetch, results, &wg)
		}
		e.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case r := <-results:
			e.mu.Lock()
			if r.generation == e.generation && !e.storageError {
				e.acceptResult(r)
			}
			e.mu.Unlock()
		case <-ticker.C:
			now := time.Now()
			if now.Unix() == last {
				continue
			}
			last = now.Unix()
			e.mu.Lock()
			e.checkClock(now)
			if e.hist.ready() != nil {
				e.storageError = true
			}
			if !e.storageError {
				e.refresh(now)
			}
			if e.storageError {
				e.pollCancel()
				e.mu.Unlock()
				return errors.New("storage or trial prerequisites lost")
			}
			e.mu.Unlock()
		}
	}
}

func (e *engine) protected() []string {
	ids := append([]string{}, e.profile.Protected...)
	var infrastructure []string
	for _, addr := range e.profile.Site.InfraMACs {
		infrastructure = append(infrastructure, strings.ToLower(addr))
	}
	for _, ap := range e.profile.Site.APNodes {
		if ap.MAC != "" {
			infrastructure = append(infrastructure, strings.ToLower(ap.MAC))
		}
	}
	for _, ap := range e.view.APs {
		if ap.MAC != "" {
			infrastructure = append(infrastructure, strings.ToLower(ap.MAC))
		}
	}
	for _, d := range e.view.Devices {
		if slices.Contains(infrastructure, strings.ToLower(d.MAC)) {
			ids = append(ids, d.ID)
			continue
		}
		for _, ip := range d.Addresses {
			if slices.Contains(e.profile.Clients, ip) || ip == e.profile.Site.GatewayIP {
				ids = append(ids, d.ID)
				break
			}
			for _, ap := range e.view.APs {
				if ap.IP == ip {
					ids = append(ids, d.ID)
					break
				}
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
func (e *engine) setStates() {
	states := make([]sourceState, 0, len(sourceIDs))
	for _, id := range sourceIDs {
		states = append(states, e.entries[id].sourceState)
	}
	e.states = states
}
func (e *engine) snapshot(now time.Time) map[string]any {
	return map[string]any{
		"time": now.UnixMilli(), "paused": e.hist.paused, "sources": e.states, "links": e.profile.Links, "view": e.view,
		"wan": e.meter.live, "samples": e.meter.samples, "hours": e.hist.hours, "events": e.hist.events,
		"traffic": e.meter.traffic, "protected": e.protected(), "retentionDays": e.profile.RetentionDays, "storageError": e.storageError,
	}
}

type preference struct {
	Paused  *bool  `json:"paused"`
	Clear   string `json:"clear"`
	Confirm bool   `json:"confirm"`
}

func (e *engine) preference(p preference, now time.Time) error {
	if e.storageError {
		return errors.New("storage unavailable")
	}
	h := *e.hist
	switch {
	case p.Paused != nil && p.Clear == "":
		h.paused = *p.Paused
	case p.Paused == nil && p.Confirm && p.Clear == "events":
		h.events = []event{}
	case p.Paused == nil && p.Confirm && p.Clear == "traffic":
		h.hours = []window{}
	default:
		return invalid
	}
	if err := h.flush(now.UnixMilli()); err != nil {
		e.storageError = true
		return err
	}
	*e.hist = h
	if p.Clear == "traffic" {
		e.meter = meter{samples: []point{}, traffic: []perDevice{}}
	}
	if p.Paused != nil {
		if e.pollCancel != nil {
			e.pollCancel()
		}
		e.generation++
		e.reset()
	}
	return nil
}
