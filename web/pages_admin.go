package web

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"relay/activity"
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
			row := resellerRow(d, s.svc.Live, u, now)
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

// Week is one row of a reseller's weekly totals.
type Week struct {
	From              int64
	Created, Deleted  int
	Sold, Refunded    int64
	SignIns, Failures int
	Refused           int
}

func (s *Server) resellerPage(w http.ResponseWriter, r *http.Request, status int, uid int64, v *resellerValues, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	now := time.Now().Unix()
	found := uid == 0
	data["AllInbounds"] = s.svc.Live.Inbounds()
	s.st.Read(func(d *store.Data) {
		if uid == 0 {
			return
		}
		u := d.User(uid)
		if u == nil || u.Role != "reseller" {
			return
		}
		found = true
		data["R"] = resellerRow(d, s.svc.Live, u, now)
		if v == nil {
			v = &resellerValues{Username: u.Username, Tag: u.Tag, Notes: u.Notes, Suspended: u.Suspended, Inbounds: u.Inbounds}
		}
		exp, size := now+30*86400, ""
		if u.Plan != nil {
			if u.Plan.Expires > now {
				exp = u.Plan.Expires
			}
			size = core.GBText(u.Plan.Size)
		}
		if _, ok := data["PlanExpiry"]; !ok {
			data["PlanExpiry"], data["PlanVolume"] = localInput(exp), size
		}
		if _, ok := data["NewExpiry"]; !ok {
			data["NewExpiry"] = localInput(max(now, exp) + 30*86400)
		}
	})
	if !found {
		s.errorPage(w, r, http.StatusNotFound, "not_found")
		return
	}
	if v == nil {
		v = &resellerValues{Expiry: localInput(now + 30*86400)}
	}
	tab := r.URL.Query().Get("tab")
	if t, ok := data["Tab"].(string); ok {
		tab = t
	}
	if tab != "plan" && tab != "activity" && tab != "danger" {
		tab = "overview"
	}
	if uid != 0 && (tab == "activity" || tab == "plan") {
		s.resellerActivity(r, uid, tab, data)
	}
	data["V"], data["Tab"] = v, tab
	title := "New reseller"
	if uid != 0 {
		title = v.Username
	}
	s.render(w, r, status, "reseller_form.html", title, data)
}

// resellerActivity adds a reseller's timeline, weekly totals and plan movements.
func (s *Server) resellerActivity(r *http.Request, uid int64, tab string, data map[string]any) {
	u := userOf(r)
	if tab == "plan" {
		var moves []activity.Entry
		list, _ := s.svc.Log.Query(activity.Filter{UserID: uid}, 0, 400)
		for _, e := range list {
			if (e.Charge != 0 || e.Refund != 0 || e.Kind == "plan_new" || e.Kind == "plan_change" || e.Kind == "request_approved" || e.Kind == "reseller_create") && len(moves) < 25 {
				moves = append(moves, e)
			}
		}
		data["Moves"] = moves
		return
	}
	// Weekly totals for the last 8 weeks.
	start := time.Now().Truncate(24*time.Hour).AddDate(0, 0, -7*8+1)
	weeks := make([]Week, 8)
	for i := range weeks {
		weeks[i].From = start.AddDate(0, 0, 7*i).Unix()
	}
	all, _ := s.svc.Log.Query(activity.Filter{UserID: uid, From: start.Unix()}, 0, 1<<30)
	for _, e := range all {
		i := int((e.At - start.Unix()) / (7 * 86400))
		if i < 0 || i >= len(weeks) {
			continue
		}
		wk := &weeks[i]
		wk.Sold += e.Charge
		wk.Refunded += e.Refund
		switch {
		case e.Result == "refused" || e.Result == "failed":
			if e.Kind == "login_failed" {
				wk.Failures++
			} else {
				wk.Refused++
			}
		case e.Kind == "customer_create":
			wk.Created++
		case e.Kind == "customer_delete":
			wk.Deleted++
		case e.Kind == "login" && e.ActorID == uid:
			wk.SignIns++
		}
	}
	for i, j := 0, len(weeks)-1; i < j; i, j = i+1, j-1 {
		weeks[i], weeks[j] = weeks[j], weeks[i]
	}
	data["Weeks"] = weeks
	list, more := s.svc.Log.Query(activity.Filter{UserID: uid}, 0, 50)
	s.st.Read(func(d *store.Data) { data["Feed"] = eventRows(d, u, list) })
	data["MoreFeed"] = more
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

func formField(code string) string {
	if code == "invalid_identifier" || code == "identity_conflict" {
		return "username"
	}
	return fieldOf(code)
}

func (s *Server) resellerNew(w http.ResponseWriter, r *http.Request) {
	s.resellerPage(w, r, http.StatusOK, 0, nil, nil)
}

func (s *Server) resellerCreate(w http.ResponseWriter, r *http.Request) {
	v, f := readResellerForm(r)
	id, err := s.svc.CreateReseller(who(r), f)
	if err != nil {
		code := core.Code(err)
		s.resellerPage(w, r, http.StatusBadRequest, 0, v, map[string]any{"PageError": code, "Field": formField(code)})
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
	if err := s.svc.UpdateReseller(who(r), uid, f); err != nil {
		code := core.Code(err)
		s.resellerPage(w, r, http.StatusBadRequest, uid, v, map[string]any{"PageError": code, "Field": formField(code)})
		return
	}
	if f.Password != "" || f.Suspended {
		s.sessions.dropUser(uid) // a new password or a suspension signs the reseller out everywhere
	}
	go s.svc.Refresh() // turns customers off or on in 3X-UI when the suspension changed
	s.redirect(w, r, "/resellers/"+strconv.FormatInt(uid, 10), "saved", "")
}

func (s *Server) resellerRenew(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	at, _ := parseLocal(r.PostFormValue("expiry"))
	if err := s.svc.RenewPlan(who(r), uid, r.PostFormValue("volume"), at); err != nil {
		s.resellerPage(w, r, http.StatusBadRequest, uid, nil, map[string]any{"Tab": "plan", "RenewError": translate(core.Code(err)),
			"NewVolume": r.PostFormValue("volume"), "NewExpiry": r.PostFormValue("expiry")})
		return
	}
	s.redirect(w, r, "/resellers/"+strconv.FormatInt(uid, 10)+"?tab=plan", "plan_renewed", "")
}

func (s *Server) resellerAdjust(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	at, _ := parseLocal(r.PostFormValue("expiry"))
	if err := s.svc.AdjustPlan(who(r), uid, r.PostFormValue("volume"), at); err != nil {
		s.resellerPage(w, r, http.StatusBadRequest, uid, nil, map[string]any{"Tab": "plan", "AdjustError": translate(core.Code(err)),
			"PlanVolume": r.PostFormValue("volume"), "PlanExpiry": r.PostFormValue("expiry")})
		return
	}
	s.redirect(w, r, "/resellers/"+strconv.FormatInt(uid, 10)+"?tab=plan", "plan_changed", "")
}

// resellerSuspend is the on/off switch in the resellers list.
func (s *Server) resellerSuspend(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	suspend := r.PostFormValue("suspend") == "1"
	if err := s.svc.SetSuspended(who(r), uid, suspend); err != nil {
		s.fail(w, r, err)
		return
	}
	if suspend {
		s.sessions.dropUser(uid)
	}
	go s.svc.Refresh() // turns their customers off or back on in 3X-UI
	s.redirectBack(w, r, "saved", "")
}

func (s *Server) resellerDelete(w http.ResponseWriter, r *http.Request) {
	uid := pathID(r)
	failed, err := s.svc.DeleteReseller(who(r), uid)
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

// ----- Inbounds and requests ----------------------------------------------------------------

func (s *Server) inboundList(w http.ResponseWriter, r *http.Request) {
	type row struct {
		store.Inbound
		Customers, Resellers int
	}
	var rows []row
	inbounds := s.svc.Live.Inbounds()
	s.st.Read(func(d *store.Data) {
		for _, ib := range inbounds {
			x := row{Inbound: ib}
			for _, c := range d.Customers {
				if rec := s.svc.Live.Client(c.Email); rec != nil && containsInt(rec.InboundIDs, ib.ID) {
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

// RequestRow is a request waiting for the admin.
type RequestRow struct {
	store.Request
	Reseller string
	Plan     *store.Plan
}

func (s *Server) requestsPage(w http.ResponseWriter, r *http.Request) {
	var list []RequestRow
	s.st.Read(func(d *store.Data) {
		for _, q := range d.Requests {
			if q.Status != "pending" {
				continue
			}
			row := RequestRow{Request: *q}
			if u := d.User(q.UserID); u != nil {
				row.Reseller = u.Username
				if u.Plan != nil {
					p := *u.Plan
					row.Plan = &p
				}
			}
			list = append(list, row)
		}
	})
	s.render(w, r, http.StatusOK, "requests.html", "Requests", map[string]any{"Items": list})
}

func (s *Server) requestApprove(w http.ResponseWriter, r *http.Request) {
	err := s.svc.DecideRequest(who(r), pathID(r), true, r.PostFormValue("volume"), r.PostFormValue("days"), r.PostFormValue("answer"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "request_approved_msg", "")
}

func (s *Server) requestDecline(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DecideRequest(who(r), pathID(r), false, "", "", r.PostFormValue("answer")); err != nil {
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
	days, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("days")))
	if err != nil && strings.TrimSpace(r.PostFormValue("days")) != "" {
		days = -1
	}
	if err := s.svc.CreateRequest(who(r), r.PostFormValue("volume"), days, r.PostFormValue("note")); err != nil {
		s.render(w, r, http.StatusBadRequest, "request_form.html", "Request more data", map[string]any{"PageError": core.Code(err),
			"Volume": r.PostFormValue("volume"), "Days": r.PostFormValue("days"), "Note": r.PostFormValue("note")})
		return
	}
	s.redirect(w, r, "/", "request_sent", "")
}

// ----- Activity ------------------------------------------------------------------------------

var categories = [][2]string{{"", "Everything"}, {"customers", "Customers"}, {"xui", "Changes in 3X-UI"}, {"plans", "Plans, resellers & requests"},
	{"signin", "Sign-ins"}, {"system", "System"}}

// activityFilter reads the filters of the Activity page.
func activityFilter(r *http.Request) (activity.Filter, url.Values) {
	q := r.URL.Query()
	f := activity.Filter{Category: q.Get("type"), Customer: strings.ToLower(strings.TrimSpace(q.Get("customer"))), Text: strings.TrimSpace(q.Get("q"))}
	f.UserID, _ = strconv.ParseInt(q.Get("reseller"), 10, 64)
	f.From = parseDay(q.Get("from"))
	if to := parseDay(q.Get("to")); to != 0 {
		f.To = to + 86400
	}
	keep := url.Values{}
	for _, k := range []string{"type", "customer", "q", "reseller", "from", "to", "problems"} {
		if v := q.Get(k); v != "" {
			keep.Set(k, v)
		}
	}
	return f, keep
}

func (s *Server) activityPage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	f, keep := activityFilter(r)
	f = visibleFilter(u, f)
	problems := r.URL.Query().Get("problems") == "1"
	var list []activity.Entry
	var more bool
	if problems {
		all, _ := s.svc.Log.Query(f, 0, (page)*100+1)
		var bad []activity.Entry
		for _, e := range all {
			if e.Result != "" || e.Flag != "" {
				bad = append(bad, e)
			}
		}
		from := min((page-1)*100, len(bad))
		to := min(from+100, len(bad))
		list, more = bad[from:to], len(bad) > to
	} else {
		list, more = s.svc.Log.Query(f, (page-1)*100, 100)
	}
	data := map[string]any{"Page": page, "HasNext": more, "Categories": categories, "F": r.URL.Query(), "Keep": keep.Encode(), "Problems": problems}
	s.st.Read(func(d *store.Data) {
		data["Feed"] = eventRows(d, u, list)
		if u.IsAdmin() {
			var resellers []store.User
			for _, x := range d.Resellers() {
				resellers = append(resellers, *x)
			}
			data["Resellers"] = resellers
		}
	})
	s.render(w, r, http.StatusOK, "activity.html", "Activity", data)
}

// activityCSV exports the filtered activity log as a spreadsheet file.
func (s *Server) activityCSV(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	f, _ := activityFilter(r)
	f = visibleFilter(u, f)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="relay-activity-%s.csv"`, time.Now().Format("2006-01-02")))
	w.Write([]byte("\xef\xbb\xbf")) // so Excel reads UTF-8
	out := csv.NewWriter(w)
	out.Write([]string{"Time", "Who", "Role", "IP", "Reseller", "Customer", "What", "Changes", "Charged GB", "Returned GB", "Plan left GB", "Result", "Reason"})
	gb := func(b int64) string {
		if b == 0 {
			return ""
		}
		return core.GBText(b)
	}
	s.svc.Log.Each(f, func(e activity.Entry) {
		var changes []string
		for _, c := range e.Changes {
			changes = append(changes, fmt.Sprintf("%s: %s → %s", c[0], c[1], c[2]))
		}
		ip := e.IP
		if !u.IsAdmin() && e.ActorID != u.ID {
			ip = ""
		}
		leftText := ""
		if e.Left != nil {
			leftText = core.GBText(*e.Left)
		}
		result := e.Result
		if result == "" {
			result = "done"
		}
		out.Write([]string{time.Unix(e.At, 0).Format("2006-01-02 15:04:05"), firstNonEmpty(e.Actor, "Relay"), e.Role, ip, e.Owner, e.Customer,
			strings.ReplaceAll(e.Text, "**", ""), strings.Join(changes, "; "), gb(e.Charge), gb(e.Refund), leftText, result, e.Reason})
	})
	out.Flush()
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ----- Settings -------------------------------------------------------------------------------

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	s.settings(w, r, http.StatusOK, map[string]any{})
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request, status int, data map[string]any) {
	st := s.svc.Live.Status()
	data["XUIMode"], data["XUIVersion"] = st.Mode, st.Version
	s.st.Read(func(d *store.Data) {
		set := func(k string, v any) {
			if _, ok := data[k]; !ok {
				data[k] = v
			}
		}
		cfg := d.Settings
		set("SubURL", cfg.SubURL)
		set("XUIURL", cfg.XUIURL)
		set("XUIUser", cfg.XUIUser)
		set("ReportHour", strconv.Itoa(cfg.ReportHour))
		set("BackupTime", cfg.BackupTime)
		set("LogDays", strconv.Itoa(cfg.LogDays))
		data["HasToken"] = cfg.XUIToken != ""
		data["TelegramOn"], data["HasBotToken"] = cfg.TelegramOn, cfg.TelegramToken != ""
		data["BotError"], data["LastBackup"], data["BackupError"] = d.State.TelegramError, d.State.LastBackupDay, d.State.LastBackupError
		if me := d.User(userOf(r).ID); me != nil {
			data["Linked"] = me.Telegram != nil
		}
		data["DataPath"] = s.st.Path()
		data["Example"] = core.SubscriptionLink(cfg.SubURL, "SUBSCRIPTION-ID")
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
	if err := s.svc.SaveSettings(who(r), "subscription address", func(st *store.Settings) error { st.SubURL = value; return nil }); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, "/settings", "saved", "")
}

func (s *Server) settingsXUI(w http.ResponseWriter, r *http.Request) {
	f := core.ConnectionForm{URL: r.PostFormValue("xui_url"), Token: strings.TrimSpace(r.PostFormValue("xui_token")),
		Username: strings.TrimSpace(r.PostFormValue("xui_user")), Password: r.PostFormValue("xui_password")}
	if err := s.svc.SaveConnection(who(r), f); err != nil {
		s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": core.Code(err), "XUIURL": f.URL, "XUIUser": f.Username})
		return
	}
	go s.svc.Refresh()
	s.redirect(w, r, "/settings", "xui_saved", "")
}

func (s *Server) settingsLog(w http.ResponseWriter, r *http.Request) {
	days, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("log_days")))
	if err != nil || days < 7 || days > 3650 {
		s.settings(w, r, http.StatusBadRequest, map[string]any{"PageError": "invalid_log_days", "LogDays": r.PostFormValue("log_days")})
		return
	}
	if err := s.svc.SaveSettings(who(r), "activity log", func(st *store.Settings) error { st.LogDays = days; return nil }); err != nil {
		s.fail(w, r, err)
		return
	}
	s.svc.Log.SetKeepDays(days)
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
	err = s.svc.SaveSettings(who(r), "Telegram", func(st *store.Settings) error {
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
	name := fmt.Sprintf("relay-backup-%s.json", time.Now().Format("2006-01-02-1504"))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Write(s.st.Snapshot())
}

func (s *Server) removeMissing(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.RemoveMissing(who(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirectBack(w, r, "synced", "")
}
