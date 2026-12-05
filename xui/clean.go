package xui

import (
	"encoding/json"
	"strconv"
	"strings"
)

// The client fields 3X-UI accepts when a client is created or changed, and
// their types. 3X-UI's client list uses other types for some of them (for
// example allowedIPs is text there but a list here); sending them back as
// they were read makes 3X-UI reject the whole change.
var (
	textFields = []string{"id", "security", "password", "flow", "auth", "privateKey", "publicKey", "preSharedKey",
		"secret", "adTag", "email", "subId", "group", "comment", "trafficReset"}
	numberFields = []string{"limitIp", "totalGB", "expiryTime", "tgId", "reset", "resetDay", "resetWeekday", "resetMax",
		"trafficResetDay", "wgDeviceLimit", "limitHwid"}
)

// CleanClient returns a copy of a client holding only the fields 3X-UI accepts,
// each with the type it expects. Unknown fields and fields that can't be
// converted are left out; 3X-UI keeps its own value for anything left out.
func CleanClient(in map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range textFields {
		if v, ok := in[k].(string); ok {
			out[k] = v
		}
	}
	for _, k := range numberFields {
		switch v := in[k].(type) {
		case float64:
			out[k] = int64(v)
		case int64, int:
			out[k] = v
		case json.Number:
			if n, err := v.Int64(); err == nil {
				out[k] = n
			}
		case string:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				out[k] = n
			}
		}
	}
	if v, ok := in["enable"].(bool); ok {
		out["enable"] = v
	}
	if v, ok := in["forwardedPorts"].(string); ok && v != "" {
		out["forwardedPorts"] = v
	}
	switch v := in["keepAlive"].(type) {
	case float64:
		if v != 0 {
			out["keepAlive"] = int64(v)
		}
	case string:
		if v != "" && v != "0" {
			out["keepAlive"] = v
		}
	}
	if ips := allowedIPs(in["allowedIPs"]); len(ips) > 0 {
		out["allowedIPs"] = ips
	}
	return out
}

// allowedIPs reads allowedIPs as a list, whether it came as a list or as text.
func allowedIPs(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case []string:
		out = append(out, x...)
	case string:
		x = strings.TrimSpace(x)
		if strings.HasPrefix(x, "[") {
			json.Unmarshal([]byte(x), &out)
			return out
		}
		for _, part := range strings.Split(x, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}
