package core

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"relay/store"
)

// NormalizeXUIURL cleans up the 3X-UI address a person typed. When 3X-UI
// runs on this same server over plain HTTP, Relay talks to it on 127.0.0.1
// (nothing leaves the server) and keeps the public host for customer links.
func NormalizeXUIURL(raw string) (address, linkHost string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", Err("invalid_xui_url")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", Err("invalid_xui_url")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/"
	host := u.Hostname()
	if u.Scheme == "http" && !isLoopback(host) && IsThisServer(host) {
		linkHost = host
		u.Host = "127.0.0.1"
		if p := u.Port(); p != "" {
			u.Host += ":" + p
		}
		host = "127.0.0.1"
	}
	if u.Scheme == "http" && !isLoopback(host) {
		return "", "", Err("xui_needs_https")
	}
	return u.String(), linkHost, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsThisServer reports whether host points at an address of this machine.
func IsThisServer(host string) bool {
	addrs, err := net.LookupIP(host)
	if err != nil {
		return false
	}
	for _, ip := range addrs {
		l, err := net.ListenPacket("udp", net.JoinHostPort(ip.String(), "0"))
		if err == nil {
			l.Close()
			return true
		}
	}
	return false
}

// SubscriptionLink is the customer's subscription address, or "" when none is set.
func SubscriptionLink(template, subID string) string {
	template = strings.TrimSpace(template)
	if template == "" || subID == "" {
		return ""
	}
	id := url.PathEscape(subID)
	if strings.Contains(template, "{subId}") {
		return strings.ReplaceAll(template, "{subId}", id)
	}
	return strings.TrimRight(template, "/") + "/" + id
}

// Link is one config link with a readable title.
type Link struct {
	URI    string
	Title  string
	Server string
}

// CustomerLinks returns the config links of a customer, named by inbound,
// and its subscription ID. Looking at them is written to the activity log
// (where says from where: "panel" or "telegram").
func (s *Service) CustomerLinks(who Who, cid int64, where string) (*store.Customer, string, []Link, error) {
	var c store.Customer
	var err error
	s.Store.Read(func(d *store.Data) {
		actor := d.User(who.ID)
		if actor == nil {
			err = ErrStatus("forbidden", 403)
			return
		}
		x, e := owned(d, actor, cid)
		if e != nil {
			err = e
			return
		}
		c = *x
	})
	if err != nil {
		return nil, "", nil, err
	}
	rec := s.Live.Client(c.Email)
	if rec == nil {
		if rec, err = s.Remote().Client(c.Email); err != nil || rec == nil {
			return &c, "", nil, firstErr(err, ErrStatus("remote_missing", 409))
		}
	}
	var inbounds []store.Inbound
	for _, id := range sortedUnique(rec.InboundIDs) {
		if ib := s.Live.Inbound(id); ib != nil {
			inbounds = append(inbounds, *ib)
		}
	}
	uris, err := s.Remote().Links(c.Email)
	if err != nil {
		return &c, rec.SubID, nil, err
	}
	// Subscription addresses are shown on their own; keep the config links.
	segment := "/" + url.PathEscape(rec.SubID)
	var keep []string
	seen := map[string]bool{}
	for _, u := range uris {
		if p, err := url.Parse(u); err == nil && (p.Scheme == "http" || p.Scheme == "https") && strings.HasSuffix(strings.TrimRight(p.Path, "/"), segment) {
			continue
		}
		if !seen[u] {
			seen[u] = true
			keep = append(keep, u)
		}
	}
	s.Store.Read(func(d *store.Data) {
		s.record(d, &who, logged{Kind: "customer_links", OwnerID: c.OwnerID, Customer: c.Email,
			Text: fmt.Sprintf("looked at the links of customer **%s** (%s)", c.Email, where)})
	})
	return &c, rec.SubID, LabelLinks(keep, inbounds, c.Email), nil
}

var schemes = map[string]string{"vless": "vless", "vmess": "vmess", "trojan": "trojan", "ss": "shadowsocks", "hysteria2": "hysteria",
	"hy2": "hysteria", "hysteria": "hysteria", "tuic": "tuic", "wireguard": "wireguard", "wg": "wireguard", "tg": "mtproto"}

type linkInfo struct {
	protocol, network, path, server, remark string
	port                                    int
}

func parseLink(uri string) linkInfo {
	var info linkInfo
	scheme, rest, ok := strings.Cut(uri, "://")
	if !ok {
		return info
	}
	scheme = strings.ToLower(scheme)
	info.protocol = schemes[scheme]
	if info.protocol == "" {
		info.protocol = scheme
	}
	if scheme == "vmess" {
		body, _, _ := strings.Cut(rest, "#")
		raw, err := base64.StdEncoding.DecodeString(body + strings.Repeat("=", (4-len(body)%4)%4))
		if err != nil {
			return info
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			info.network, info.path, info.server, info.remark = fmt.Sprint(orEmpty(m["net"])), fmt.Sprint(orEmpty(m["path"])), fmt.Sprint(orEmpty(m["add"])), fmt.Sprint(orEmpty(m["ps"]))
			info.port, _ = strconv.Atoi(fmt.Sprint(orEmpty(m["port"])))
		}
		return info
	}
	u, err := url.Parse(uri)
	if err != nil {
		return info
	}
	q := u.Query()
	info.network = q.Get("type")
	info.path = q.Get("path")
	if info.path == "" {
		info.path = q.Get("serviceName")
	}
	info.server = u.Hostname()
	info.port, _ = strconv.Atoi(u.Port())
	info.remark, _ = url.PathUnescape(u.Fragment)
	return info
}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	if f, ok := v.(float64); ok {
		return strconv.FormatInt(int64(f), 10)
	}
	return v
}

// LabelLinks titles each link "Inbound name · customer". 3X-UI returns
// links grouped by inbound; each is matched to the inbound with the same
// protocol, transport and path, and on a tie the previous link's inbound.
func LabelLinks(uris []string, inbounds []store.Inbound, email string) []Link {
	var out []Link
	var previous *store.Inbound
	counts := map[string]int{}
	names := make([]string, len(uris))
	for i, uri := range uris {
		info := parseLink(uri)
		var best *store.Inbound
		bestScore := -1.0
		for j := range inbounds {
			c := &inbounds[j]
			if c.Protocol != "" && info.protocol != "" && c.Protocol != info.protocol {
				continue
			}
			score := 0.0
			if info.network != "" && c.Network == info.network {
				score += 2
			}
			if info.path != "" && c.Path == info.path {
				score += 2
			}
			if info.port != 0 && c.Port == info.port {
				score++
			}
			if previous == c {
				score += 0.5
			}
			if score > bestScore {
				best, bestScore = c, score
			}
		}
		if best == nil && len(inbounds) == 1 {
			best = &inbounds[0]
		}
		if best != nil {
			previous = best
		}
		name := info.remark
		if best != nil {
			name = best.Name
			if name == "" {
				name = fmt.Sprintf("Inbound #%d", best.ID)
			}
		}
		if name == "" {
			name = strings.ToUpper(info.protocol)
		}
		names[i] = name
		counts[name]++
		server := info.server
		if server != "" && info.port != 0 {
			server = net.JoinHostPort(info.server, strconv.Itoa(info.port))
		}
		out = append(out, Link{URI: uri, Server: server})
	}
	seen := map[string]int{}
	for i := range out {
		title := names[i]
		if counts[title] > 1 {
			seen[title]++
			title = fmt.Sprintf("%s (%d)", title, seen[title])
		}
		out[i].Title = title + " · " + email
	}
	return out
}
