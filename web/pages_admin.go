package web

import (
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"relay/core"
	"relay/store"
)

// ----- Resellers ---------------------------------------------------------------------

func (s *Server) resellerList(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	status := r.URL.Query().Get("status")
	now := time.Now().Unix()
	var rows []ResellerRow
	s.st.Read(func(d *store.Data) {
		for _, u := range d.Resellers() {
			row := resellerRow(d, u, now)
			if q != "" && !strings.Contains(u.Username, q) && !strings.Contains(u.Tag, q) {
				continue
			}
			switch status {
			case "active":
				if u.Suspended || !row.Active {
					continue
				}
			case "ended":
				if u.Suspended || row.Active {
					continue
				}
			case "suspended":
				if !u.Suspended {
					continue
				}
			}
			rows = append(rows, row)
		}
	})
	sort.Slice(rows, func(i, j int) bool { return rows[i].Username < rows[j].Username })
	s.render(w, r, http.StatusOK, "resellers.html", "Resellers", map[string]any{"Rows": rows, "Q": q, "Status": status})
}

// resellerValues are the reseller form fields as typed.
type resellerValues struct {
	Username, Tag, Notes, Volume, Expiry string
	Suspended                            bool
	Inbounds                             []int
}

func (s *Server) resellerPage(w http.ResponseWriter, r *http.Request, status int, uid int64, v *resellerValues, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	now := time.Now().Unix()
	found := uid == 0
	s.st.Read(func(d *store.Data) {
		var all []store.Inbound
		for _, ib := range d.Inbounds {
			all = append(all, *ib)
		}
		data["AllInbounds"] = all
		if uid == 0 {
			return
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return
		}
		found = true
		row := resellerRow(d, u, now)
		data["R"] = row
		if v == nil {
			v = &resellerValues{Username: u.Username, Tag: u.Tag, Notes: u.Notes, Suspended: u.Suspended, Inbounds: u.Inbounds}
		}
		var moves []store.Move
		for i := len(d.Moves) - 1; i >= 0 && len(moves) < 20; i-- {
			if m := d.Moves[i]; m.UserID == uid {
				moves = append(moves, *m)
			}
		}
		data["Moves"] = moves
		feed, _ := events(d, userOf(r), "", uid, 0, 15)
		data["Feed"] = feed
		exp := now + 30*86400
		size := ""
		if u.Plan != nil {
			if u.Plan.Expires > now {
				exp = u.Plan.Expires
			}
			size = core.GBText(u.Plan.Size)
		}
		if _, ok := data["PlanExpiry"]; !ok {
			data["PlanExpiry"], data["PlanVolume"] = localInput(exp), size
			data["NewExpiry"] = localInput(max(now, exp) + 30*86400)
			if exp <= now {
				data["NewExpiry"] = localInput(now + 30*86400)
			}
		}
	})
	if !found {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	if v == nil {
		v = &resellerValues{Expiry: localInput(now + 30*86400)}
	}
	data["V"] = v
	tab := r.URL.Query().Get("tab")
	if t, ok := data["Tab"].(string); ok {
		tab = t
	}
	if tab != "plan" && tab != "activity" && tab != "danger" {
		tab = "overview"
	}
	data["Tab"] = tab
	title := "New reseller"
	if uid != 0 {
		title = v.Username
	}
	s.render(w, r, status, "reseller_form.html", title, data)
}

func readResellerForm(r *http.Request) (*resellerValues, core.ResellerForm) {
	v := &resellerValues{Username: r.PostFormValue("username"), Tag: r.PostFormValue("tag"), Notes: r.PostFormValue("notes"),
		Volume: r.PostFormValue("volume"), Expiry: r.PostFormValue("expiry"), Suspended: r.PostFormValue("suspended") == "on",
		Inbounds: formInts(r, "inbounds")}
	f := core.ResellerForm{Username: v.Username, Password: r.PostFormValue("password"), Tag: v.Tag, Notes: v.Notes,
		Suspended: v.Suspended, Volume: v.Volume, Inbounds: v.Inbounds}
	f.Expires, _ = parseLocal(v.Expiry)
	return v, f
}

func (s *Server) resellerNew(w http.ResponseWriter, r *http.Request) {
	s.resellerPage(w, r, http.StatusOK, 0, nil, nil)
}

func (s *Server) resellerCreate(w http.ResponseWriter, r *http.Request) {
	v, f := readResellerForm(r)
	id, err := s.svc.CreateReseller(userOf(r).ID, f)
	if err != nil {
		code := core.Code(err)
		field := fieldOf(code)
		if code == "invalid_identifier" || code == "identity_conflict" {
			field = "username"
		}
		s.resellerPage(w, r, http.StatusBadRequest, 0, v, map[string]any{"PageError": code, "Field": field})
		return
	}
	s.redirect(w, r, "/resellers/"+strconv.FormatInt(id, 10), "reseller_created", "")
}

func (s *Server) resellerDetail(w http.ResponseWriter, r *http.Request) {
	s.resellerPage(w, r, http.StatusOK, pathID(r), nil, nil)
}

func (s *Server) resellerSave(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	v, f := readResellerForm(r)
	if err := s.svc.UpdateReseller(userOf(r).ID, uid, f); err != nil {
		code := core.Code(err)
		field := fieldOf(code)
		if code == "invalid_identifier" || code == "identity_conflict" {
			field = "username"
		}
		s.resellerPage(w, r, http.StatusBadRequest, uid, v, map[string]any{"PageError": code, "Field": field})
		return
	}
	if f.Password != "" || f.Suspended {
		s.sessions.dropUser(uid) // a new password or a suspension signs the reseller out everywhere
	}
	go s.svc.Sync() // turns customers off or on in 3X-UI when the suspension changed
	s.redirect(w, r, "/resellers/"+strconv.FormatInt(uid, 10), "saved", "")
}

func (s *Server) resellerRenew(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	at, _ := parseLocal(r.PostFormValue("expiry"))
	if err := s.svc.RenewPlan(userOf(r).ID, uid, r.PostFormValue("volume"), at); err != nil {
		s.resellerPage(w, r, http.StatusBadRequest, uid, nil, map[string]any{"Tab": "plan", "RenewError": translate(core.Code(err)),
			"NewVolume": r.PostFormValue("volume"), "NewExpiry": r.PostFormValue("expiry")})
		return
	}
	s.redirect(w, r, "/resellers/"+strconv.FormatInt(uid, 10)+"?tab=plan", "plan_renewed", "")
}

func (s *Server) resellerAdjust(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	at, _ := parseLocal(r.PostFormValue("expiry"))
	if err := s.svc.AdjustPlan(userOf(r).ID, uid, r.PostFormValue("volume"), at); err != nil {
		s.resellerPage(w, r, http.StatusBadRequest, uid, nil, map[string]any{"Tab": "plan", "AdjustError": translate(core.Code(err)),
			"PlanVolume": r.PostFormValue("volume"), "PlanExpiry": r.PostFormValue("expiry")})
		return
	}
	s.redirect(w, r, "/resellers/"+strconv.FormatInt(uid, 10)+"?tab=plan", "plan_changed", "")
}

func (s *Server) resellerDelete(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	failed, err := s.svc.DeleteReseller(userOf(r).ID, uid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if failed > 0 {
		s.redirect(w, r, "/resellers/"+strconv.FormatInt(uid, 10)+"?tab=danger", "", "reseller_delete_partial")
		return
	}
	s.redirect(w, r, "/resellers", "reseller_deleted", "")
}

// ----- Inbounds, attention, requests, activity ----------------------------------------------

func (s *Server) inboundList(w http.ResponseWriter, r *http.Request) {
	type row struct {
		store.Inbound
		Customers, Resellers int
	}
	var rows []row
	s.st.Read(func(d *store.Data) {
		for _, ib := range d.Inbounds {
			x := row{Inbound: *ib}
			for _, c := range d.Customers {
				if containsInt(c.Inbound, ib.ID) {
					x.Customers++
				}
			}
			for _, u := range d.Users {
				if containsInt(u.Inbounds, ib.ID) {
					x.Resellers++
				}
			}
			rows = append(rows, x)
		}
	})
	s.render(w, r, http.StatusOK, "inbounds.html", "Inbounds", map[string]any{"Rows": rows})
}

func (s *Server) attentionPage(w http.ResponseWriter, r *http.Request) {
	var items []AttentionItem
	s.st.Read(func(d *store.Data) { items = attentionItems(d) })
	s.render(w, r, http.StatusOK, "attention.html", "Needs attention", map[string]any{"Items": items})
}

func (s *Server) requestApprove(w http.ResponseWriter, r *http.Request) {
	err := s.svc.DecideRequest(userOf(r).ID, pathID(r), true, r.PostFormValue("volume"), r.PostFormValue("days"), r.PostFormValue("answer"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "request_approved_msg", "")
}

func (s *Server) requestDecline(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DecideRequest(userOf(r).ID, pathID(r), false, "", "", r.PostFormValue("answer")); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "request_declined_msg", "")
}

func (s *Server) requestNew(w http.ResponseWriter, r *http.Request) {
	if userOf(r).IsAdmin() {
		s.errorPage(w, r, http.StatusForbidden, "forbidden")
		return
	}
	s.render(w, r, http.StatusOK, "request_form.html", "Request more data", map[string]any{"Volume": "", "Days": "0", "Note": ""})
}

func (s *Server) requestCreate(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue("days")))
	if strings.TrimSpace(r.PostFormValue("days")) != "" && days == 0 && r.PostFormValue("days") != "0" {
		days = -1
	}
	err := s.svc.CreateRequest(userOf(r).ID, r.PostFormValue("volume"), days, r.PostFormValue("note"))
	if err != nil {
		code := core.Code(err)
		s.render(w, r, http.StatusBadRequest, "request_form.html", "Request more data", map[string]any{"PageError": code,
			"Volume": r.PostFormValue("volume"), "Days": r.PostFormValue("days"), "Note": r.PostFormValue("note")})
		return
	}
	s.redirect(w, r, "/", "request_sent", "")
}

var categories = [][2]string{{"", "Everything"}, {"customers", "Customers"}, {"plan", "Plans & resellers"}, {"signin", "Sign-ins"}, {"system", "System"}}

func (s *Server) activityPage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	cat := r.URL.Query().Get("type")
	reseller, _ := strconv.ParseInt(r.URL.Query().Get("reseller"), 10, 64)
	data := map[string]any{"Page": page, "Type": cat, "Reseller": reseller, "Categories": categories}
	s.st.Read(func(d *store.Data) {
		rows, more := events(d, u, cat, reseller, (page-1)*50, 50)
		data["Feed"], data["HasNext"] = rows, more
		if u.IsAdmin() {
			var list []store.User
			for _, x := range d.Resellers() {
				list = append(list, *x)
			}
			data["Resellers"] = list
		}
	})
	s.render(w, r, http.StatusOK, "activity.html", "Activity", data)
}

// ----- Settings -------------------------------------------------------------------------------

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	s.settings(w, r, http.StatusOK, map[string]any{})
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request, status int, data map[string]any) {
	s.st.Read(func(d *store.Data) {
		st := d.Settings
		set := func(k string, v any) {
			if _, ok := data[k]; !ok {
				data[k] = v
			}
		}
		set("SubURL", st.SubURL)
		set("XUIURL", st.XUIURL)
		set("XUIUser", st.XUIUser)
		data["HasToken"] = st.XUIToken != ""
		data["Mode"] = st.RemoteChanges
		data["TelegramOn"] = st.TelegramOn
		data["HasBotToken"] = st.TelegramToken != ""
		set("ReportHour", strconv.Itoa(st.ReportHour))
		set("BackupTime", st.BackupTime)
		data["BotError"] = d.State.TelegramError
		data["LastBackup"] = d.State.LastBackupDay
		data["BackupError"] = d.State.LastBackupError
		data["XUIMode"], data["XUIVersion"] = d.State.XUIMode, d.State.XUIVersion
		if me := d.User(userOf(r).ID); me != nil {
			data["Linked"] = me.Telegram != nil
		}
		data["DataPath"] = s.st.Path()
		data["Example"] = core.SubscriptionLink(st.SubURL, "SUBSCRIPTION-ID")
	})
	data["BotName"] = s.bot.BotName()
	s.render(w, r, status, "settings.html", "Settings", data)
}

func (s *Server) settingsSubscription(w http.ResponseWriter, r *http.Request) {
	value := strings.TrimSpace(r.PostFormValue("sub_url"))
	if value != "" {
		test := strings.ReplaceAll(value, "{subId}", "x")
		if !(strings.HasPrefix(test, "https://") || strings.HasPrefix(test, "http://")) || strings.ContainsAny(value, " \t\n") || len(value) > 300 {
			s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": "invalid_sub_url", "SubURL": value})
			return
		}
	}
	err := s.svc.SaveSettings(userOf(r).ID, "subscription address", func(st *store.Settings) error { st.SubURL = value; return nil })
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, "/settings", "saved", "")
}

func (s *Server) settingsXUI(w http.ResponseWriter, r *http.Request) {
	f := core.ConnectionForm{URL: r.PostFormValue("xui_url"), Token: strings.TrimSpace(r.PostFormValue("xui_token")),
		Username: strings.TrimSpace(r.PostFormValue("xui_user")), Password: r.PostFormValue("xui_password")}
	if err := s.svc.SaveConnection(userOf(r).ID, f); err != nil {
		s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": core.Code(err), "XUIURL": f.URL, "XUIUser": f.Username})
		return
	}
	go s.svc.Sync()
	s.redirect(w, r, "/settings", "xui_saved", "")
}

func (s *Server) settingsRemoteChanges(w http.ResponseWriter, r *http.Request) {
	mode := r.PostFormValue("mode")
	if mode != "ask" {
		mode = "auto"
	}
	if err := s.svc.SaveSettings(userOf(r).ID, "changes made in 3X-UI", func(st *store.Settings) error { st.RemoteChanges = mode; return nil }); err != nil {
		s.fail(w, r, err)
		return
	}
	go s.svc.Sync()
	s.redirect(w, r, "/settings", "saved", "")
}

var timeRE = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

func (s *Server) settingsTelegram(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PostFormValue("token"))
	hour, err := strconv.Atoi(r.PostFormValue("report_hour"))
	backup := strings.TrimSpace(r.PostFormValue("backup_time"))
	bad := ""
	switch {
	case token != "" && (!strings.Contains(token, ":") || strings.ContainsAny(token, " \t") || len(token) > 100):
		bad = "telegram_bad_token"
	case err != nil || hour < 0 || hour > 23:
		bad = "invalid_input"
	case !timeRE.MatchString(backup):
		bad = "invalid_time"
	}
	if bad != "" {
		s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": bad, "ReportHour": r.PostFormValue("report_hour"), "BackupTime": backup})
		return
	}
	on := r.PostFormValue("enabled") == "on"
	err = s.svc.SaveSettings(userOf(r).ID, "Telegram", func(st *store.Settings) error {
		st.TelegramOn, st.ReportHour, st.BackupTime = on, hour, backup
		if token != "" && token != st.TelegramToken {
			st.TelegramToken = token
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if token != "" {
		s.st.Update(func(d *store.Data) error {
			d.State.TelegramBot, d.State.TelegramOffset, d.State.TelegramError = "", 0, ""
			return nil
		})
	}
	if on {
		if err := s.bot.Check(); err != nil {
			s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": "telegram_unreachable", "Detail": err.Error()})
			return
		}
	}
	s.redirect(w, r, "/settings", "saved", "")
}

func (s *Server) settingsTelegramTest(w http.ResponseWriter, r *http.Request) {
	if err := s.bot.Test(userOf(r).ID); err != nil {
		code := core.Code(err)
		if code == "error" {
			code = "telegram_unreachable"
		}
		s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": code, "Detail": err.Error()})
		return
	}
	s.redirect(w, r, "/settings", "telegram_test_sent", "")
}

func (s *Server) backupToTelegram(w http.ResponseWriter, r *http.Request) {
	if err := s.bot.SendBackup(); err != nil {
		s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": "backup_failed", "Detail": err.Error()})
		return
	}
	s.redirect(w, r, "/settings", "backup_sent", "")
}

// backupDownload gives the admin the whole data file (to move Relay to another server).
func (s *Server) backupDownload(w http.ResponseWriter, r *http.Request) {
	raw := s.st.Snapshot()
	name := fmt.Sprintf("relay-backup-%s.json", time.Now().Format("2006-01-02-1504"))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Write(raw)
}

func (s *Server) removeMissing(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.RemoveMissing(userOf(r).ID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "synced", "")
}
