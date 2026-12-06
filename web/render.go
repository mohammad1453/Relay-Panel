package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"

	"relay/core"
	"relay/store"
)

func withState(r *http.Request, st *reqState) context.Context {
	return context.WithValue(r.Context(), ctxKey{}, st)
}

func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// who is the signed-in person and their IP address, for the activity log.
func who(r *http.Request) core.Who {
	w := core.Who{IP: clientIP(r)}
	if u := userOf(r); u != nil {
		w.ID = u.ID
	}
	return w
}

// Page is what every template gets.
type Page struct {
	Title     string
	User      *store.User
	CSRF      string
	Path      string
	Base      string
	Msg       string
	Err       string
	Sync      SyncInfo
	Attention int
	Version   string
	Now       int64
	Live      bool // the page updates its numbers by itself
	D         map[string]any
}

// livePages update their numbers every few seconds while open. They must
// have no side effects when loaded (no 3X-UI calls, no log entries).
var livePages = map[string]bool{"dashboard.html": true, "customers.html": true, "customer_detail.html": true, "resellers.html": true}

// SyncInfo is the 3X-UI connection badge.
type SyncInfo struct {
	Missing int // customers missing in 3X-UI that Relay kept
	OK      int64
	Failing bool
	Code    string
}

func (s *Server) loadTemplates() error {
	s.pages = map[string]*template.Template{}
	files, err := fs.Glob(assets, "templates/*.html")
	if err != nil {
		return err
	}
	for _, f := range files {
		name := strings.TrimPrefix(f, "templates/")
		if name == "base.html" || strings.HasPrefix(name, "_") {
			continue
		}
		t, err := template.New(name).Funcs(s.funcs()).ParseFS(assets, "templates/base.html", "templates/_ui.html", f)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		s.pages[name] = t
	}
	return nil
}

// render draws a page. data becomes .D in the template.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name, title string, data map[string]any) {
	st := state(r)
	p := &Page{Title: title, User: userOf(r), CSRF: st.csrf, Path: r.URL.Path, Base: s.base, Version: Version, Now: time.Now().Unix(), D: data}
	if p.D == nil {
		p.D = map[string]any{}
	}
	p.Live = status == http.StatusOK && livePages[name]
	if m := r.URL.Query().Get("msg"); known(m) {
		p.Msg = translate(m)
	}
	if e := r.URL.Query().Get("err"); e != "" {
		p.Err = translate(e)
	}
	if code, ok := p.D["PageError"].(string); ok && code != "" {
		p.Err = translate(code)
	}
	// What 3X-UI itself said when it refused a change.
	why, _ := p.D["Why"].(string)
	if why == "" {
		why = r.URL.Query().Get("why")
	}
	if why != "" && p.Err != "" {
		if len(why) > 300 {
			why = why[:300]
		}
		p.Err += " 3X-UI said: “" + why + "”"
	}
	if p.User != nil {
		st := s.svc.Live.Status()
		p.Sync = SyncInfo{OK: st.OK, Failing: st.Failing, Code: st.Code}
		s.st.Read(func(d *store.Data) {
			p.Sync.Missing = d.State.MissingHold
			if p.User.IsAdmin() {
				for _, r := range d.Requests {
					if r.Status == "pending" {
						p.Attention++
					}
				}
			}
		})
	}
	t := s.pages[name]
	if t == nil {
		http.Error(w, "missing page "+name, 500)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "base", p); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "page error", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

func (s *Server) funcs() template.FuncMap {
	return template.FuncMap{
		"u":  func(path string) string { return s.base + path },
		"t":  translate,
		"gb": func(b int64) string { return core.GBText(b) },
		"date": func(unix int64) string {
			if unix <= 0 {
				return "—"
			}
			return time.Unix(unix, 0).Format("2006-01-02 15:04")
		},
		"rel":  relative,
		"day":  func(unix int64) string { return time.Unix(unix, 0).Format("2006-01-02") },
		"ms":   func(ms int64) int64 { return ms / 1000 },
		"list": func(v ...int) []int { return v },
		"pairs": func(v ...string) [][2]string {
			var out [][2]string
			for i := 0; i+1 < len(v); i += 2 {
				out = append(out, [2]string{v[i], v[i+1]})
			}
			return out
		},
		"expiry": expiryShort,
		"pct": func(part, whole int64) int {
			if whole <= 0 {
				return 0
			}
			p := int(part * 100 / whole)
			if p > 100 {
				p = 100
			}
			if p < 0 {
				p = 0
			}
			return p
		},
		"has": func(list []int, v int) bool {
			for _, x := range list {
				if x == v {
					return true
				}
			}
			return false
		},
		"bold": bold,
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[fmt.Sprint(kv[i])] = kv[i+1]
			}
			return m
		},
		"add":   func(a, b int) int { return a + b },
		"sub":   func(a, b int) int { return a - b },
		"deref": func(b *bool) bool { return b != nil && *b },
		"qr":    qrSVG,
		"deref64": func(v *int64) int64 {
			if v == nil {
				return 0
			}
			return *v
		},
		"initial": func(s string) string { return strings.ToUpper(string([]rune(s + "?")[0])) },
		"active":  func(cur, prefix string) bool { return cur == prefix || prefix != "/" && strings.HasPrefix(cur, prefix) },
		"plural": func(n int, one, many string) string {
			if n == 1 {
				return one
			}
			return many
		},
	}
}

// bold escapes text and turns **name** into <b>name</b>.
func bold(text string) template.HTML {
	parts := strings.Split(text, "**")
	var b strings.Builder
	for i, part := range parts {
		esc := template.HTMLEscapeString(part)
		if i%2 == 1 && i < len(parts)-1 {
			b.WriteString("<b>" + esc + "</b>")
		} else {
			if i%2 == 1 {
				b.WriteString("**")
			}
			b.WriteString(esc)
		}
	}
	return template.HTML(b.String())
}

// relative says "5 minutes ago" or "in 3 days".
func relative(unix int64) string {
	if unix <= 0 {
		return "never"
	}
	d := time.Now().Unix() - unix
	future := d < 0
	if future {
		d = -d
	}
	var text string
	switch {
	case d < 10 && !future:
		return "just now"
	case d < 60:
		text = fmt.Sprintf("%d seconds", d)
	case d < 3600:
		text = unit(d/60, "minute")
	case d < 86400:
		text = unit(d/3600, "hour")
	case d < 86400*60:
		text = unit(d/86400, "day")
	default:
		text = unit(d/(86400*30), "month")
	}
	if future {
		return "in " + text
	}
	return text + " ago"
}

func unit(n int64, name string) string {
	if n == 1 {
		return "1 " + name
	}
	return fmt.Sprintf("%d %ss", n, name)
}

// expiryShort describes when a customer's service ends.
func expiryShort(ms int64) string {
	switch {
	case ms == 0:
		return "Never"
	case ms < 0:
		return core.DurationText(-ms/1000) + " from first use"
	}
	left := ms/1000 - time.Now().Unix()
	switch {
	case left <= 0:
		return "Expired"
	case left < 86400:
		return fmt.Sprintf("%d h left", max(1, left/3600))
	case left < 2*86400:
		return "1 day left"
	}
	return fmt.Sprintf("%d days left", left/86400)
}
