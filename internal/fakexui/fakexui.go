// Package fakexui is a small in-memory 3X-UI (client API, 3.1+) for tests and
// the demo. It never connects to a real panel.
package fakexui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// checkClient rejects a client payload the way 3X-UI 3.12 does when a field
// has the wrong type (it decodes the body into a typed struct).
func checkClient(c map[string]any) string {
	for k, v := range c {
		switch k {
		case "allowedIPs", "clientHostRuleIds", "wireguardDevices":
			if _, ok := v.([]any); !ok {
				return "json: cannot unmarshal " + fmt.Sprintf("%T", v) + " into Go struct field Client." + k
			}
		case "reverse":
			if _, ok := v.(map[string]any); !ok {
				return "json: cannot unmarshal into Go struct field Client.reverse"
			}
		case "limitIp", "totalGB", "expiryTime", "tgId", "reset", "resetDay", "resetWeekday", "resetMax", "trafficResetDay", "wgDeviceLimit", "limitHwid":
			if _, ok := v.(float64); !ok {
				return "json: cannot unmarshal into Go struct field Client." + k
			}
		case "enable":
			if _, ok := v.(bool); !ok {
				return "json: cannot unmarshal into Go struct field Client.enable"
			}
		case "id", "email", "subId", "comment", "group", "password", "auth", "flow", "security":
			if _, ok := v.(string); !ok {
				return "json: cannot unmarshal into Go struct field Client." + k
			}
		}
	}
	return ""
}

// Panel is a fake 3X-UI. Change Mode to make it misbehave:
// "unavailable" (no answer), "drop" (writes lost before they apply),
// "timeout" (writes apply but the answer is lost).
type Panel struct {
	mu       sync.Mutex
	Clients  map[string]map[string]any
	Inbounds []map[string]any
	Online   []string
	Mode     string
	Refuse   string           // when set, every change is refused with this message
	Delay    time.Duration    // when set, every answer takes this long (a slow panel)
	NoSnap   bool             // the traffic snapshot fails
	Version  string           // panel version (default 3.12.0)
	Seen     map[string]int64 // last online per client, in milliseconds
	Calls    []string
	count    int
}

// New makes a panel with a few inbounds.
func New() *Panel {
	p := &Panel{Clients: map[string]map[string]any{}}
	for i, proto := range []string{"vless", "vless", "trojan", "vmess", "shadowsocks", "hysteria"} {
		id := i + 1
		p.Inbounds = append(p.Inbounds, map[string]any{"id": float64(id), "remark": fmt.Sprintf("Inbound %d", id), "protocol": proto,
			"port": float64(440 + id), "enable": true, "settings": map[string]any{"clients": []any{}},
			"streamSettings": map[string]any{"network": "ws", "wsSettings": map[string]any{"path": fmt.Sprintf("/p%d", id)}}})
	}
	return p
}

// Count is how many requests went to paths starting with prefix, and forgets them.
func (p *Panel) Count(prefix string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.Calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// ClearCalls forgets the requests seen so far.
func (p *Panel) ClearCalls() {
	p.mu.Lock()
	p.Calls = nil
	p.mu.Unlock()
}

// SetOnline sets which clients are connected.
func (p *Panel) SetOnline(emails ...string) {
	p.mu.Lock()
	p.Online = emails
	p.mu.Unlock()
}

// SetDelay makes every answer take d (a slow or overloaded panel).
func (p *Panel) SetDelay(d time.Duration) {
	p.mu.Lock()
	p.Delay = d
	p.mu.Unlock()
}

// SetUsage sets a client's traffic.
func (p *Panel) SetUsage(email string, used int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.Clients[email]; c != nil {
		c["traffic"] = map[string]any{"up": float64(0), "down": float64(used), "total": c["totalGB"]}
	}
}

// Edit changes a client directly, as an admin would in 3X-UI.
func (p *Panel) Edit(email string, fields map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.Clients[email]; c != nil {
		for k, v := range fields {
			c[k] = v
		}
	}
}

// Remove deletes a client directly in 3X-UI.
func (p *Panel) Remove(email string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.Clients, email)
}

// Client returns a copy of one client, or nil.
func (p *Panel) Client(email string) map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.Clients[email]
	if c == nil {
		return nil
	}
	return clone(c)
}

func clone(m map[string]any) map[string]any {
	raw, _ := json.Marshal(m)
	out := map[string]any{}
	json.Unmarshal(raw, &out)
	return out
}

func reply(obj any, ok bool) *http.Response {
	raw, _ := json.Marshal(map[string]any{"success": ok, "msg": "", "obj": obj})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Header: http.Header{"Content-Type": {"application/json"}}}
}

var errNetwork = errors.New("fake network error")

func replyMsg(msg string) *http.Response {
	raw, _ := json.Marshal(map[string]any{"success": false, "msg": msg, "obj": nil})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Header: http.Header{"Content-Type": {"application/json"}}}
}

// snapshot mirrors 3X-UI 3.12's traffic snapshot: usage per client plus a
// revision that changes when anything but usage changes.
func (p *Panel) snapshot(known string) map[string]any {
	emails := make([]string, 0, len(p.Clients))
	for e := range p.Clients {
		emails = append(emails, e)
	}
	sort.Strings(emails)
	h := sha256.New()
	clients := []any{}
	for _, e := range emails {
		c := p.Clients[e]
		fmt.Fprintf(h, "%s|%v|%v|%v|%v\n", e, c["totalGB"], c["expiryTime"], c["enable"], c["inboundIds"])
		up, down := float64(0), float64(0)
		if t, ok := c["traffic"].(map[string]any); ok {
			up, _ = t["up"].(float64)
			down, _ = t["down"].(float64)
		}
		clients = append(clients, map[string]any{"id": float64(len(clients) + 1), "email": e, "up": up, "down": down,
			"enable": c["enable"], "total": c["totalGB"], "expiryTime": c["expiryTime"]})
	}
	rev := hex.EncodeToString(h.Sum(nil))
	out := map[string]any{"version": float64(1), "revision": rev, "inboundTraffic": []any{}, "clients": clients,
		"onlineEmails": p.Online, "onlineTree": map[string]any{}, "activeInboundTree": map[string]any{}}
	if rev != known {
		out["structure"] = map[string]any{"inbounds": p.Inbounds, "attachments": []any{}}
	}
	return out
}

// RoundTrip answers one request like 3X-UI would.
func (p *Panel) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	delay := p.Delay
	p.mu.Unlock()
	time.Sleep(delay)
	p.mu.Lock()
	defer p.mu.Unlock()
	_, path, _ := strings.Cut(r.URL.Path, "/panel/api/")
	p.Calls = append(p.Calls, r.Method+" "+path)
	if p.Mode == "unavailable" {
		return nil, errNetwork
	}
	switch {
	case path == "server/status":
		v := p.Version
		if v == "" {
			v = "3.12.0"
		}
		return reply(map[string]any{"panelVersion": v}, true), nil
	case path == "inbounds/list":
		return reply(p.Inbounds, true), nil
	case path == "clients/list":
		list := []any{}
		for _, c := range p.Clients {
			list = append(list, clone(c))
		}
		return reply(list, true), nil
	case strings.HasPrefix(path, "clients/get/"):
		email, _ := url.PathUnescape(strings.TrimPrefix(path, "clients/get/"))
		c := p.Clients[email]
		if c == nil {
			return replyMsg("record not found"), nil
		}
		rec := clone(c)
		ids := rec["inboundIds"]
		used := float64(0)
		if t, ok := rec["traffic"].(map[string]any); ok {
			used = t["up"].(float64) + t["down"].(float64)
		}
		delete(rec, "inboundIds")
		delete(rec, "traffic")
		return reply(map[string]any{"client": rec, "inboundIds": ids, "usedTraffic": used}, true), nil
	case path == "clients/onlines":
		return reply(p.Online, true), nil
	case path == "clients/lastOnline":
		return reply(p.Seen, true), nil
	case path == "inbounds/trafficSnapshot" && !p.NoSnap:
		return reply(p.snapshot(r.URL.Query().Get("revision")), true), nil
	case strings.HasPrefix(path, "clients/links/"):
		email, _ := url.PathUnescape(strings.TrimPrefix(path, "clients/links/"))
		c := p.Clients[email]
		if c == nil {
			return reply(nil, false), nil
		}
		var links []string
		for _, id := range c["inboundIds"].([]any) {
			links = append(links, fmt.Sprintf("vless://%v@example.invalid:%d?type=ws&path=%%2Fp%d#%s", c["uuid"], 440+int(id.(float64)), int(id.(float64)), email))
		}
		links = append(links, "https://sub.example.invalid/sub/"+fmt.Sprint(c["subId"]))
		return reply(links, true), nil
	}
	if p.Mode == "drop" {
		return nil, errNetwork
	}
	if p.Refuse != "" {
		return replyMsg(p.Refuse), nil
	}
	var body map[string]any
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &body)
	}
	switch {
	case path == "clients/add":
		client := body["client"].(map[string]any)
		if msg := checkClient(client); msg != "" {
			return replyMsg(msg), nil
		}
		email := client["email"].(string)
		if p.Clients[email] != nil {
			return reply(nil, false), nil
		}
		p.count++
		rec := clone(client)
		rec["id"] = float64(p.count)
		rec["uuid"] = client["id"]
		if pw, _ := rec["password"].(string); pw == "" {
			rec["password"] = "generated-" + email
		}
		rec["inboundIds"] = body["inboundIds"]
		rec["traffic"] = map[string]any{"up": float64(0), "down": float64(0), "total": client["totalGB"]}
		// Fields the real client list has, with the list's own types.
		for k, v := range map[string]any{"allowedIPs": "", "reverse": "", "forwardedPorts": "", "keepAlive": float64(0), "limitIp": float64(0), "tgId": float64(0), "wireguardDevices": nil} {
			if _, ok := rec[k]; !ok || k == "allowedIPs" || k == "reverse" {
				rec[k] = v
			}
		}
		if rec["group"] == nil {
			rec["group"] = ""
		}
		p.Clients[email] = rec
	case strings.HasPrefix(path, "clients/update/"):
		email, _ := url.PathUnescape(strings.TrimPrefix(path, "clients/update/"))
		rec := p.Clients[email]
		if rec == nil {
			return reply(nil, false), nil
		}
		if msg := checkClient(body); msg != "" {
			return replyMsg(msg), nil
		}
		for k, v := range body {
			if k == "allowedIPs" {
				raw, _ := json.Marshal(v)
				rec[k] = string(raw) // the list stores it as text
				continue
			}
			if k == "id" {
				rec["uuid"] = v
				continue
			}
			rec[k] = v
		}
	case strings.HasPrefix(path, "clients/del/"):
		email, _ := url.PathUnescape(strings.TrimPrefix(path, "clients/del/"))
		delete(p.Clients, email)
	case strings.HasPrefix(path, "clients/resetTraffic/"):
		email, _ := url.PathUnescape(strings.TrimPrefix(path, "clients/resetTraffic/"))
		c := p.Clients[email]
		if c == nil {
			return replyMsg("record not found"), nil
		}
		c["traffic"] = map[string]any{"up": float64(0), "down": float64(0), "total": c["totalGB"]}
	case strings.HasSuffix(path, "/attach") || strings.HasSuffix(path, "/detach"):
		parts := strings.Split(path, "/")
		email, _ := url.PathUnescape(parts[1])
		rec := p.Clients[email]
		if rec == nil {
			return reply(nil, false), nil
		}
		ids := rec["inboundIds"].([]any)
		change := body["inboundIds"].([]any)
		if parts[2] == "attach" {
			ids = append(ids, change...)
		} else {
			var keep []any
			for _, id := range ids {
				drop := false
				for _, x := range change {
					drop = drop || x == id
				}
				if !drop {
					keep = append(keep, id)
				}
			}
			ids = keep
		}
		rec["inboundIds"] = ids
	default:
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	if p.Mode == "timeout" {
		return nil, errNetwork
	}
	return reply(nil, true), nil
}
