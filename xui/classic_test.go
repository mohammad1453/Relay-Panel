package xui

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// classicPanel is a tiny 3X-UI 2.x: no client API, clients live inside inbounds.
type classicPanel struct {
	inbounds []map[string]any
	calls    []string
}

func newClassic() *classicPanel {
	p := &classicPanel{}
	for i, proto := range []string{"vless", "trojan"} {
		settings, _ := json.Marshal(map[string]any{"clients": []any{map[string]any{"email": "keep-" + proto, "id": "k", "password": "k"}}})
		p.inbounds = append(p.inbounds, map[string]any{"id": float64(i + 1), "remark": proto, "protocol": proto, "port": float64(443 + i),
			"enable": true, "settings": string(settings), "streamSettings": "{}", "clientStats": []any{}})
	}
	return p
}

func (p *classicPanel) clients(i int) []any {
	var s map[string]any
	json.Unmarshal([]byte(p.inbounds[i]["settings"].(string)), &s)
	list, _ := s["clients"].([]any)
	return list
}

func (p *classicPanel) setClients(i int, list []any) {
	raw, _ := json.Marshal(map[string]any{"clients": list})
	p.inbounds[i]["settings"] = string(raw)
}

func ok(obj any) *http.Response {
	raw, _ := json.Marshal(map[string]any{"success": true, "obj": obj})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Header: http.Header{}}
}

func (p *classicPanel) RoundTrip(r *http.Request) (*http.Response, error) {
	_, path, _ := strings.Cut(r.URL.Path, "/panel/api/")
	p.calls = append(p.calls, path)
	if path == "clients/list" {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	if path == "server/status" {
		return ok(map[string]any{"panelVersion": "2.6.0"}), nil
	}
	if path == "inbounds/list" {
		return ok(p.inbounds), nil
	}
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(r.Body)
	}
	form, _ := url.ParseQuery(string(raw))
	idx := 0
	if form.Get("id") == "2" {
		idx = 1
	}
	var incoming []any
	if s := form.Get("settings"); s != "" {
		var m map[string]any
		json.Unmarshal([]byte(s), &m)
		incoming, _ = m["clients"].([]any)
	}
	switch {
	case path == "inbounds/addClient":
		p.setClients(idx, append(p.clients(idx), incoming...))
	case strings.HasPrefix(path, "inbounds/updateClient/"):
		list := p.clients(idx)
		for i, c := range list {
			if c.(map[string]any)["email"] == incoming[0].(map[string]any)["email"] {
				list[i] = incoming[0]
			}
		}
		p.setClients(idx, list)
	case strings.Contains(path, "/delClient/"):
		if strings.HasPrefix(path, "inbounds/2/") {
			idx = 1
		}
		key, _ := url.PathUnescape(path[strings.LastIndex(path, "/")+1:])
		var keep []any
		for _, c := range p.clients(idx) {
			m := c.(map[string]any)
			if m["id"] != key && m["password"] != key {
				keep = append(keep, c)
			}
		}
		p.setClients(idx, keep)
	default:
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	return ok(nil), nil
}

func TestClassicPanel(t *testing.T) {
	panel := newClassic()
	c := New(Config{URL: "http://127.0.0.1:1/x/", Token: "t"})
	c.SetTransport(panel)
	client := map[string]any{"email": "ali", "id": "uuid-1", "subId": "s1", "totalGB": float64(1 << 30), "expiryTime": float64(0), "enable": true}
	if err := c.Create(client, []int{1}); err != nil {
		t.Fatal(err)
	}
	if mode, version := c.Info(); mode != ModeClassic || version != "2.6.0" || !c.SingleInbound() {
		t.Fatalf("mode %s %s", mode, version)
	}
	recs, err := c.Clients()
	if err != nil {
		t.Fatal(err)
	}
	var ali *Record
	for _, r := range recs {
		if r.Email == "ali" {
			ali = r
		}
	}
	if ali == nil || ali.UUID != "uuid-1" || len(ali.InboundIDs) != 1 || ali.InboundIDs[0] != 1 {
		t.Fatalf("record %+v", ali)
	}
	client["enable"] = false
	if err := c.Update("ali", client); err != nil {
		t.Fatal(err)
	}
	if got := panel.clients(0)[1].(map[string]any)["enable"]; got != false {
		t.Fatalf("update not applied: %v", got)
	}
	if err := c.Delete("ali"); err != nil {
		t.Fatal(err)
	}
	if len(panel.clients(0)) != 1 {
		t.Fatalf("delete left %d clients", len(panel.clients(0)))
	}
}
