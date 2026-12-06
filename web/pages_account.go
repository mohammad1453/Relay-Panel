package web

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"relay/activity"
	"relay/bot"
	"relay/core"
	"relay/store"
)

// ----- Sign in ---------------------------------------------------------------------

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if userOf(r) != nil {
		s.redirect(w, r, "/", "", "")
		return
	}
	s.loginForm(w, r, http.StatusOK, "", "")
}

// loginForm shows the sign-in form with a fresh pre-login session (for its CSRF token).
func (s *Server) loginForm(w http.ResponseWriter, r *http.Request, status int, username, errKey string) {
	token, sess := s.sessions.create(0)
	s.setCookie(w, token)
	st := state(r)
	st.csrf = sess.csrf
	s.render(w, r, status, "login.html", "Sign in", map[string]any{"Username": username, "PageError": errKey})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	username := strings.ToLower(strings.TrimSpace(r.PostFormValue("username")))
	ipKey, userKey := "ip:"+clientIP(r), "user:"+username
	// Per address the limit is tight; per account it is loose, so nobody can lock the admin out.
	if s.limits.blocked(ipKey, 8) || s.limits.blocked(userKey, 50) {
		s.loginForm(w, r, http.StatusTooManyRequests, username, "invalid_login")
		return
	}
	id := s.svc.Login(username, r.PostFormValue("password"), clientIP(r))
	if id == 0 {
		s.limits.allow(ipKey, 8, 15*time.Minute)
		s.limits.allow(userKey, 50, 15*time.Minute)
		s.loginForm(w, r, http.StatusUnauthorized, username, "invalid_login")
		return
	}
	s.limits.reset(userKey)
	if old := state(r).token; old != "" {
		s.sessions.drop(old)
	}
	token, _ := s.sessions.create(id)
	s.setCookie(w, token)
	s.redirect(w, r, "/", "", "")
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.svc.Logout(who(r))
	s.sessions.drop(state(r).token)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: s.base + "/", MaxAge: -1, HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteStrictMode})
	s.redirect(w, r, "/login", "", "")
}

// ----- Account ----------------------------------------------------------------------

func (s *Server) accountPage(w http.ResponseWriter, r *http.Request) {
	s.account(w, r, http.StatusOK, map[string]any{})
}

func (s *Server) account(w http.ResponseWriter, r *http.Request, status int, data map[string]any) {
	u := userOf(r)
	type pref struct {
		Key, Label string
		On         bool
	}
	var prefs []pref
	for _, p := range bot.Prefs[u.Role] {
		prefs = append(prefs, pref{p[0], p[1], bot.Wants(u, p[0])})
	}
	s.st.Read(func(d *store.Data) {
		data["BotOn"] = d.Settings.TelegramOn && d.Settings.TelegramToken != ""
	})
	data["Prefs"] = prefs
	data["BotName"] = s.bot.BotName()
	s.render(w, r, status, "account.html", "Account", data)
}

func (s *Server) accountPassword(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	if s.limits.blocked("user:"+u.Username, 50) {
		s.account(w, r, http.StatusTooManyRequests, map[string]any{"PageError": "rate_limited"})
		return
	}
	err := s.svc.ChangePassword(who(r), r.PostFormValue("current_password"), r.PostFormValue("new_password"))
	if err != nil {
		code := core.Code(err)
		if code == "wrong_password" {
			s.limits.allow("user:"+u.Username, 50, 15*time.Minute)
		}
		s.account(w, r, http.StatusBadRequest, map[string]any{"PageError": code, "Field": fieldOf(code)})
		return
	}
	s.sessions.dropUser(u.ID)
	token, _ := s.sessions.create(u.ID)
	s.setCookie(w, token)
	s.redirect(w, r, "/account", "password_changed", "")
}

func (s *Server) telegramConnect(w http.ResponseWriter, r *http.Request) {
	code, err := s.bot.NewCode(userOf(r).ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.account(w, r, http.StatusOK, map[string]any{"Code": code})
}

func (s *Server) telegramUnlink(w http.ResponseWriter, r *http.Request) {
	id := userOf(r).ID
	s.st.Update(func(d *store.Data) error {
		if u := d.User(id); u != nil {
			u.Telegram = nil
		}
		return nil
	})
	s.redirect(w, r, "/account", "telegram_unlinked", "")
}

func (s *Server) telegramPrefs(w http.ResponseWriter, r *http.Request) {
	id := userOf(r).ID
	chosen := map[string]bool{}
	for _, v := range r.Form["pref"] {
		chosen[v] = true
	}
	s.st.Update(func(d *store.Data) error {
		u := d.User(id)
		if u == nil || u.Telegram == nil {
			return nil
		}
		prefs := map[string]bool{}
		for _, p := range bot.Prefs[u.Role] {
			prefs[p[0]] = chosen[p[0]]
		}
		u.Telegram.Prefs = prefs
		return nil
	})
	s.redirect(w, r, "/account", "saved", "")
}

// ----- Dashboard ------------------------------------------------------------------------

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	now := time.Now().Unix()
	live := s.svc.Live
	data := map[string]any{"XUI": live.Status()}
	// Recent activity: for the admin what resellers did, for a reseller their own.
	f := activity.Filter{}
	if u.IsAdmin() {
		f.Role = "reseller"
	}
	recent, _ := s.svc.Log.Query(visibleFilter(u, f), 0, 8)
	s.st.Read(func(d *store.Data) {
		data["Feed"] = eventRows(d, u, recent)
		if u.IsAdmin() {
			var resellers []ResellerRow
			var size, sold int64
			for _, x := range d.Resellers() {
				row := resellerRow(d, live, x, now)
				resellers = append(resellers, row)
				if row.Active {
					size += row.Plan.Size
					sold += row.Plan.Sold
				}
			}
			sort.Slice(resellers, func(i, j int) bool { return resellers[i].Customers > resellers[j].Customers })
			if len(resellers) > 6 {
				resellers = resellers[:6]
			}
			online, requests := 0, 0
			for _, c := range d.Customers {
				if live.Online(c.Email) {
					online++
				}
			}
			for _, r := range d.Requests {
				if r.Status == "pending" {
					requests++
				}
			}
			data["Resellers"] = resellers
			data["ResellerCount"] = len(d.Resellers())
			data["Customers"] = len(d.Customers)
			data["Online"] = online
			data["Requests"] = requests
			data["Size"], data["Sold"] = size, sold
			data["Inbounds"] = len(live.Inbounds())
			data["Backup"], data["BackupError"] = d.State.LastBackupDay, d.State.LastBackupError
			return
		}
		data["Me"] = resellerRow(d, live, d.User(u.ID), now)
		counts := map[string]int{}
		for _, c := range d.Customers {
			if c.OwnerID == u.ID {
				row := rowOf(d, live, c, now)
				counts[row.State]++
				if row.Online {
					counts["online"]++
				}
			}
		}
		data["Counts"] = counts
		for i := len(d.Requests) - 1; i >= 0; i-- {
			if d.Requests[i].UserID == u.ID {
				req := *d.Requests[i]
				data["LastRequest"] = &req
				break
			}
		}
	})
	s.render(w, r, http.StatusOK, "dashboard.html", "Dashboard", data)
}

func (s *Server) syncNow(w http.ResponseWriter, r *http.Request) {
	if !s.limits.allow("sync:"+strconv.FormatInt(userOf(r).ID, 10), 1, 5*time.Second) {
		s.redirectBack(w, r, "", "sync_too_soon")
		return
	}
	if err := s.svc.RefreshNow(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "synced", "")
}
