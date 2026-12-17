// Package web is Relay's panel: pages, forms and sign-in.
package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"relay/core"
	"relay/store"
	"relay/xui"
)

//go:embed templates/*.html static/*
var assets embed.FS

// Bot is what the panel needs from the Telegram bot.
type Bot interface {
	NewCode(userID int64) (string, error)
	BotName() string
	Test(userID int64) error
	Check() error
	SendBackup() error
}

// Version is shown in the sidebar; main sets it.
var Version = "dev"

// Server is the web panel.
type Server struct {
	svc      *core.Service
	st       *store.Store
	bot      Bot
	pages    map[string]*template.Template
	sessions *sessions
	limits   *limiter
	secure   bool // served over HTTPS
	base     string
}

// New builds the panel. base is the secret path, e.g. "/relay-k3j9" (may be "").
func New(svc *core.Service, bot Bot, base string, secure bool) (*Server, error) {
	s := &Server{svc: svc, st: svc.Store, bot: bot, sessions: newSessions(), limits: newLimiter(), secure: secure, base: strings.TrimRight(base, "/")}
	if err := s.loadTemplates(); err != nil {
		return nil, err
	}
	return s, nil
}

// Handler returns the HTTP handler for the whole panel.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", staticFiles())
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.auth(s.logout))
	mux.HandleFunc("GET /{$}", s.auth(s.fresh(s.dashboard)))
	mux.HandleFunc("POST /sync", s.auth(s.syncNow))
	mux.HandleFunc("GET /sync/wait", s.auth(s.syncDone))

	mux.HandleFunc("GET /customers", s.auth(s.fresh(s.customerList)))
	mux.HandleFunc("GET /customers/new", s.auth(s.customerNew))
	mux.HandleFunc("POST /customers/new", s.auth(s.customerCreate))
	mux.HandleFunc("GET /customers/{id}", s.auth(s.fresh(s.customerDetail)))
	mux.HandleFunc("GET /customers/{id}/edit", s.auth(s.fresh(s.customerEdit)))
	mux.HandleFunc("POST /customers/{id}/edit", s.auth(s.customerUpdate))
	mux.HandleFunc("GET /customers/{id}/links", s.auth(s.customerLinks))
	mux.HandleFunc("POST /customers/{id}/delete", s.auth(s.customerDelete))
	mux.HandleFunc("POST /customers/{id}/toggle", s.auth(s.customerToggle))
	mux.HandleFunc("POST /customers/{id}/reset", s.auth(s.customerReset))
	mux.HandleFunc("GET /bulk", s.auth(s.fresh(s.bulkPage)))
	mux.HandleFunc("POST /bulk", s.auth(s.bulkStep))
	mux.HandleFunc("GET /jobs/{id}", s.auth(s.jobPage))

	mux.HandleFunc("GET /resellers", s.admin(s.fresh(s.resellerList)))
	mux.HandleFunc("GET /resellers/new", s.admin(s.resellerNew))
	mux.HandleFunc("POST /resellers/new", s.admin(s.resellerCreate))
	mux.HandleFunc("GET /resellers/{id}", s.admin(s.fresh(s.resellerDetail)))
	mux.HandleFunc("POST /resellers/{id}", s.admin(s.resellerSave))
	mux.HandleFunc("POST /resellers/{id}/renew", s.admin(s.resellerRenew))
	mux.HandleFunc("POST /resellers/{id}/adjust", s.admin(s.resellerAdjust))
	mux.HandleFunc("POST /resellers/{id}/delete", s.admin(s.resellerDelete))
	mux.HandleFunc("POST /resellers/{id}/suspend", s.admin(s.resellerSuspend))
	mux.HandleFunc("GET /inbounds", s.admin(s.inboundList))
	mux.HandleFunc("GET /requests", s.admin(s.requestsPage))
	mux.HandleFunc("POST /requests/{id}/approve", s.admin(s.requestApprove))
	mux.HandleFunc("POST /requests/{id}/decline", s.admin(s.requestDecline))
	mux.HandleFunc("GET /requests/new", s.auth(s.requestNew))
	mux.HandleFunc("POST /requests/new", s.auth(s.requestCreate))
	mux.HandleFunc("GET /activity", s.auth(s.activityPage))
	mux.HandleFunc("GET /activity.csv", s.auth(s.activityCSV))

	mux.HandleFunc("GET /settings", s.admin(s.settingsPage))
	mux.HandleFunc("POST /settings/subscription", s.admin(s.settingsSubscription))
	mux.HandleFunc("POST /settings/xui", s.admin(s.settingsXUI))
	mux.HandleFunc("POST /settings/log", s.admin(s.settingsLog))
	mux.HandleFunc("POST /settings/telegram", s.admin(s.settingsTelegram))
	mux.HandleFunc("POST /settings/telegram/test", s.admin(s.settingsTelegramTest))
	mux.HandleFunc("POST /settings/backup/telegram", s.admin(s.backupToTelegram))
	mux.HandleFunc("POST /settings/remove-missing", s.admin(s.removeMissing))
	mux.HandleFunc("GET /settings/backup/download", s.admin(s.backupDownload))

	mux.HandleFunc("GET /account", s.auth(s.accountPage))
	mux.HandleFunc("POST /account/password", s.auth(s.accountPassword))
	mux.HandleFunc("POST /account/telegram/connect", s.auth(s.telegramConnect))
	mux.HandleFunc("POST /account/telegram/unlink", s.auth(s.telegramUnlink))
	mux.HandleFunc("POST /account/telegram/prefs", s.auth(s.telegramPrefs))

	var h http.Handler = s.protect(compress(mux))
	if s.base != "" {
		inner := h
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == s.base {
				http.Redirect(w, r, s.base+"/", http.StatusFound)
				return
			}
			if !strings.HasPrefix(r.URL.Path, s.base+"/") {
				http.NotFound(w, r) // the panel is invisible without the secret path
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, s.base)
			r2.URL.RawPath = ""
			inner.ServeHTTP(w, r2)
		})
	}
	return h
}

// ----- Request context ---------------------------------------------------------------

type ctxKey struct{}

type reqState struct {
	user    store.User
	token   string
	csrf    string
	syncing bool // the page shows the last data while a read of 3X-UI finishes
}

// Event sync: a page with customers reads 3X-UI first when the data is older
// than syncAge, waiting up to syncWait. There is no reading in the background.
const (
	syncAge  = time.Minute
	syncWait = 2 * time.Second
)

// fresh reads 3X-UI before a page that shows customers, when the data is
// older than syncAge. If the read takes longer than syncWait the page shows
// the last data and reloads itself once when the read is done.
func (s *Server) fresh(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.svc.SyncIfOld(syncAge, syncWait) {
			state(r).syncing = true
		}
		fn(w, r)
	}
}

// syncWait answers when the read in progress has ended (the page then reloads).
func (s *Server) syncDone(w http.ResponseWriter, r *http.Request) {
	s.svc.SyncIfOld(syncAge, 20*time.Second)
	w.WriteHeader(http.StatusNoContent)
}

func state(r *http.Request) *reqState {
	if v, ok := r.Context().Value(ctxKey{}).(*reqState); ok {
		return v
	}
	return &reqState{}
}

func userOf(r *http.Request) *store.User {
	st := state(r)
	if st.user.ID == 0 {
		return nil
	}
	return &st.user
}

// protect adds security headers, limits form size, loads the session and checks CSRF.
func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'")
		if s.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		h.Set("Cache-Control", "no-store")

		st := &reqState{}
		if c, err := r.Cookie(cookieName); err == nil {
			if sess := s.sessions.get(c.Value); sess != nil {
				st.token, st.csrf = c.Value, sess.csrf
				if sess.userID != 0 {
					s.st.Read(func(d *store.Data) {
						if u := d.User(sess.userID); u != nil && !u.Suspended {
							st.user = *u
						}
					})
					if st.user.ID == 0 {
						s.sessions.drop(c.Value)
						st.token, st.csrf = "", ""
					}
				}
			}
		}
		r = r.WithContext(withState(r, st))

		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
			if err := r.ParseForm(); err != nil {
				s.redirectBack(w, r, "", "too_large")
				return
			}
			origin := r.Header.Get("Origin")
			okOrigin := origin == "" || sameHost(origin, r.Host)
			if st.csrf == "" || !okOrigin || subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(st.csrf)) != 1 {
				if r.URL.Path == "/login" || st.user.ID == 0 {
					s.redirect(w, r, "/login", "", "session_expired")
				} else {
					s.redirectBack(w, r, "", "session_expired")
				}
				return
			}
			if st.user.ID != 0 && !s.limits.allow("write:"+strconv.FormatInt(st.user.ID, 10), 120, time.Minute) {
				s.redirectBack(w, r, "", "rate_limited")
				return
			}
		}
		if st.user.ID != 0 && st.user.MustChange && st.user.IsAdmin() && r.URL.Path != "/account" && r.URL.Path != "/account/password" && r.URL.Path != "/logout" {
			s.redirect(w, r, "/account", "must_change", "")
			return
		}
		defer func() {
			if p := recover(); p != nil {
				log.Printf("panic on %s %s: %v", r.Method, r.URL.Path, p)
				s.errorPage(w, r, http.StatusInternalServerError, "error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host == host
}

// auth lets only signed-in people through.
func (s *Server) auth(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userOf(r) == nil {
			s.redirect(w, r, "/login", "", "")
			return
		}
		fn(w, r)
	}
}

// admin lets only the admin through.
func (s *Server) admin(fn http.HandlerFunc) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request) {
		if !userOf(r).IsAdmin() {
			s.errorPage(w, r, http.StatusForbidden, "forbidden")
			return
		}
		fn(w, r)
	})
}

// ----- Redirects and errors -------------------------------------------------------------

// redirect sends the browser to a panel page with an optional message or error key.
func (s *Server) redirect(w http.ResponseWriter, r *http.Request, path, msg, errKey string) {
	q := url.Values{}
	if msg != "" {
		q.Set("msg", msg)
	}
	if errKey != "" {
		q.Set("err", errKey)
	}
	target := s.base + path
	if len(q) > 0 {
		if strings.Contains(path, "?") {
			target += "&" + q.Encode()
		} else {
			target += "?" + q.Encode()
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// redirectBack returns to the page the form was on.
func (s *Server) redirectBack(w http.ResponseWriter, r *http.Request, msg, errKey string) {
	s.redirect(w, r, s.backPath(r, "/"), msg, errKey)
}

func (s *Server) backPath(r *http.Request, fallback string) string {
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Host != r.Host || !strings.HasPrefix(ref.Path, s.base+"/") {
		return fallback
	}
	p := strings.TrimPrefix(ref.Path, s.base)
	q := ref.Query()
	q.Del("msg")
	q.Del("err")
	q.Del("why")
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	return p
}

// fail shows a rule error: on a form post as a message on the previous page.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	code := core.Code(err)
	status := http.StatusBadRequest
	var re *core.RuleError
	if errors.As(err, &re) {
		status = re.Status
	}
	if code == "error" {
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	if r.Method == http.MethodPost {
		target := s.backPath(r, "/")
		if why := xui.Message(err); why != "" {
			sep := "?"
			if strings.Contains(target, "?") {
				sep = "&"
			}
			target += sep + "why=" + url.QueryEscape(why)
		}
		s.redirect(w, r, target, "", code)
		return
	}
	s.errorPage(w, r, status, code)
}

func (s *Server) errorPage(w http.ResponseWriter, r *http.Request, status int, code string) {
	s.render(w, r, status, "error.html", "Problem", map[string]any{"Code": code})
}

// ----- Sessions -------------------------------------------------------------------------

const (
	cookieName      = "relay_session"
	sessionLifetime = 12 * time.Hour
	sessionIdle     = 60 * time.Minute
	anonymousCap    = 5000
)

type session struct {
	userID  int64
	csrf    string
	created time.Time
	seen    time.Time
}

// sessions live in memory: a restart signs everybody out, nothing else.
type sessions struct {
	mu sync.Mutex
	m  map[string]*session
}

func newSessions() *sessions { return &sessions{m: map[string]*session{}} }

func digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (ss *sessions) create(userID int64) (token string, sess *session) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	now := time.Now()
	anonymous := 0
	for k, v := range ss.m {
		if expired(v, now) {
			delete(ss.m, k)
		} else if v.userID == 0 {
			anonymous++
		}
	}
	if userID == 0 && anonymous >= anonymousCap {
		for k, v := range ss.m { // drop some pre-login sessions; unauthenticated visits must not grow memory
			if v.userID == 0 {
				delete(ss.m, k)
				anonymous--
				if anonymous < anonymousCap/2 {
					break
				}
			}
		}
	}
	token = randomToken(32)
	sess = &session{userID: userID, csrf: randomToken(24), created: now, seen: now}
	ss.m[digest(token)] = sess
	return token, sess
}

func expired(s *session, now time.Time) bool {
	if s.userID == 0 {
		return now.Sub(s.created) > 30*time.Minute
	}
	return now.Sub(s.created) > sessionLifetime || now.Sub(s.seen) > sessionIdle
}

func (ss *sessions) get(token string) *session {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	sess := ss.m[digest(token)]
	if sess == nil {
		return nil
	}
	if expired(sess, time.Now()) {
		delete(ss.m, digest(token))
		return nil
	}
	sess.seen = time.Now()
	copy := *sess
	return &copy
}

func (ss *sessions) drop(token string) {
	ss.mu.Lock()
	delete(ss.m, digest(token))
	ss.mu.Unlock()
}

// dropUser signs a user out everywhere (after a password change).
func (ss *sessions) dropUser(userID int64) {
	ss.mu.Lock()
	for k, v := range ss.m {
		if v.userID == userID {
			delete(ss.m, k)
		}
	}
	ss.mu.Unlock()
}

func (s *Server) setCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: s.base + "/", HttpOnly: true, Secure: s.secure,
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionLifetime.Seconds())})
}

// ----- Rate limits -----------------------------------------------------------------------

type bucket struct {
	count int
	until time.Time
}

type limiter struct {
	mu sync.Mutex
	m  map[string]*bucket
}

func newLimiter() *limiter { return &limiter{m: map[string]*bucket{}} }

// allow counts one attempt and reports whether it is within limit per window.
func (l *limiter) allow(key string, limit int, window time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.m) > 50000 {
		for k, b := range l.m {
			if now.After(b.until) {
				delete(l.m, k)
			}
		}
	}
	b := l.m[key]
	if b == nil || now.After(b.until) {
		b = &bucket{until: now.Add(window)}
		l.m[key] = b
	}
	b.count++
	return b.count <= limit
}

// blocked reports whether a key has used up its attempts, without counting.
func (l *limiter) blocked(key string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.m[key]
	return b != nil && time.Now().Before(b.until) && b.count >= limit
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// health answers "is Relay running". Asked from the server itself (relay
// status), it also says how the connection to 3X-UI is doing.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	out := map[string]any{"status": "ok"}
	if ip := net.ParseIP(clientIP(r)); ip != nil && ip.IsLoopback() {
		st := s.svc.Live.Status()
		out["xui_ok"], out["xui_failing"], out["xui_error"], out["xui_version"] = st.OK, st.Failing, st.Code, st.Version
	}
	json.NewEncoder(w).Encode(out)
}
