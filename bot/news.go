package bot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"relay/activity"
	"relay/store"
)

// event turns a new activity line into Telegram messages, as it happens.
func (b *Bot) event(e activity.Entry) {
	if !b.enabled() {
		return
	}
	key := "e:" + strconv.FormatInt(e.ID, 10)
	line := b.line(e)
	// The admin's live feed of what resellers do.
	if e.Role == "reseller" {
		b.notify(key, "reseller_actions", true, 0, "🧑‍💼 "+line, nil)
	}
	if e.Flag == "quick_delete" {
		b.notify(key+":q", "quick_delete", true, 0, "⚠️ <b>Quick delete.</b> "+line, b.openRows("/activity?customer="+e.Customer))
	}
	if (e.Result == "refused" || e.Result == "failed" || e.Result == "partly") && e.Kind != "login_failed" {
		b.notify(key+":r", "refused", true, 0, "❌ "+line, nil)
	}
	switch e.Kind {
	case "request_new":
		var id int64
		var text string
		b.st.Read(func(d *store.Data) {
			for i := len(d.Requests) - 1; i >= 0; i-- {
				if r := d.Requests[i]; r.UserID == e.ActorID && r.Status == "pending" {
					id, text = r.ID, requestText(d, r)
					break
				}
			}
		})
		if id != 0 {
			b.notify(key+":req", "requests", true, 0, text, b.requestButtons(id))
		}
	case "request_approved", "request_declined":
		b.notify(key, "requests", false, e.OwnerID, "📨 The admin "+boldHTML(e.Text)+"."+leftText(e), nil)
	case "plan_new", "plan_change", "reseller_create":
		b.notify(key, "plans", false, e.OwnerID, "📦 The admin "+boldHTML(e.Text)+".", nil)
	case "xui_change":
		b.notify(key, "changes", true, 0, "🔄 "+line, nil)
		b.notify(key, "changes", false, e.OwnerID, "🔄 "+line+"\nThis did not use any data from your plan.", nil)
	case "xui_delete":
		b.notify(key, "removals", true, 0, "🗑 "+line, nil)
		b.notify(key, "removals", false, e.OwnerID, "🗑 "+line, nil)
	case "inbound_removed":
		b.notify(key, "removals", true, 0, "🔌 "+line, nil)
	case "bulk_done":
		b.notify(key, "jobs", false, e.ActorID, "🧰 "+line, nil)
	case "login":
		if e.Role == "admin" {
			b.notify(key, "logins", true, 0, "🔐 "+line, nil)
		}
	case "login_failed":
		b.notify(key, "logins", true, 0, "🔒 "+line, nil)
	}
}

// line is one activity entry as a Telegram message.
func (b *Bot) line(e activity.Entry) string {
	var sb strings.Builder
	text := boldHTML(e.Text)
	if e.Actor != "" && e.Kind != "login_failed" {
		sb.WriteString("<b>" + esc(e.Actor) + "</b> " + text)
	} else {
		sb.WriteString(strings.ToUpper(text[:1]) + text[1:])
	}
	for _, c := range e.Changes {
		if c[1] == "" {
			sb.WriteString(fmt.Sprintf("\n• %s: <b>%s</b>", esc(c[0]), esc(c[2])))
		} else {
			sb.WriteString(fmt.Sprintf("\n• %s: %s → <b>%s</b>", esc(c[0]), esc(c[1]), esc(c[2])))
		}
	}
	if e.Charge > 0 {
		sb.WriteString("\n💾 Charged " + gb(e.Charge))
	}
	if e.Refund > 0 {
		sb.WriteString("\n↩️ Returned " + gb(e.Refund))
	}
	sb.WriteString(leftText(e))
	if e.Reason != "" {
		sb.WriteString("\n❗ " + esc(e.Reason))
	}
	if e.IP != "" && e.IP != "telegram" {
		sb.WriteString("\n🌐 " + esc(e.IP))
	}
	return sb.String()
}

func leftText(e activity.Entry) string {
	if e.Left == nil {
		return ""
	}
	return "\n📦 Plan left: " + gb(*e.Left)
}

func (b *Bot) openRows(path string) [][]Button {
	if o := b.open("Open in Relay", path); o != nil {
		return [][]Button{o}
	}
	return nil
}

// scan looks for things worth telling once a minute.
func (b *Bot) scan() {
	b.scanPlans()
	b.scanSync()
	b.scanDaily()
}

// scanPlans warns about plans almost used up, ending soon, or ended.
func (b *Bot) scanPlans() {
	type warn struct {
		key, toReseller, toAdmin string
		uid                      int64
	}
	var warns []warn
	b.st.Read(func(d *store.Data) {
		now := time.Now().Unix()
		for _, u := range d.Resellers() {
			p := u.Plan
			if p == nil || p.Expires < now-86400 {
				continue
			}
			id := fmt.Sprintf("%d:%d", u.ID, p.Started)
			who := "<b>" + esc(u.Username) + "</b>"
			if p.Expires <= now {
				warns = append(warns, warn{"planend:" + id, fmt.Sprintf("⛔ Your plan ended on %s. New sales are paused. Use /request to ask for more.", dateText(p.Expires)),
					fmt.Sprintf("⛔ The plan of %s has ended.", who), u.ID})
				continue
			}
			if used := p.Sold + p.Held; p.Size > 0 && used*10 >= p.Size*9 {
				warns = append(warns, warn{fmt.Sprintf("plan90:%s:%d", id, p.Size), fmt.Sprintf("📉 Your plan is almost used up: <b>%s</b> left of %s.", gb(p.Left()), gb(p.Size)),
					fmt.Sprintf("📉 %s has used 90%% of their plan (%s left).", who, gb(p.Left())), u.ID})
			}
			if p.Expires <= now+3*86400 {
				warns = append(warns, warn{fmt.Sprintf("plan3d:%s:%d", id, p.Expires), fmt.Sprintf("⏳ Your plan ends %s (%s).", dateText(p.Expires), daysLeft(p.Expires)),
					fmt.Sprintf("⏳ The plan of %s ends %s.", who, dateText(p.Expires)), u.ID})
			}
		}
	})
	for _, w := range warns {
		b.notify(w.key, "plans", false, w.uid, w.toReseller, nil)
		b.notify(w.key, "plans", true, 0, w.toAdmin, nil)
	}
}

// scanSync tells the admin when 3X-UI has been unreachable for 5 minutes,
// when it is back, and when many customers are missing there.
func (b *Bot) scanSync() {
	st := b.svc.Live.Status()
	var since int64
	var missing int
	b.st.Read(func(d *store.Data) { since, missing = d.State.OutageSince, d.State.MissingHold })
	now := time.Now().Unix()
	switch {
	case st.Failing && since == 0:
		b.st.Update(func(d *store.Data) error { d.State.OutageSince = now; return nil })
	case st.Failing && now-since >= 300:
		b.notify(fmt.Sprintf("syncdown:%d", since), "sync", true, 0, fmt.Sprintf("🔴 Relay can't reach 3X-UI since %s (%s).", dateText(since), esc(strings.ReplaceAll(st.Code, "_", " "))), nil)
	case !st.Failing && since != 0:
		if now-since >= 300 {
			b.notify(fmt.Sprintf("syncup:%d", since), "sync", true, 0, fmt.Sprintf("🟢 3X-UI is reachable again (it was down for %d min).", (now-since)/60), nil)
		}
		b.st.Update(func(d *store.Data) error { d.State.OutageSince = 0; return nil })
	}
	if missing > 0 {
		b.notify(fmt.Sprintf("missing:%d:%s", missing, time.Now().Format("2006-01-02")), "removals", true, 0,
			fmt.Sprintf("⚠️ <b>%d customers are not in 3X-UI.</b> Relay kept them, because this usually means it is connected to the wrong 3X-UI. Check Settings in Relay; if they really were deleted, remove them there.", missing), nil)
	}
}

// scanDaily sends the daily report at the chosen hour (server time).
func (b *Bot) scanDaily() {
	var hour int
	var users []store.User
	b.st.Read(func(d *store.Data) {
		hour = d.Settings.ReportHour
		for _, u := range d.Users {
			if u.Telegram != nil && !u.Suspended && Wants(u, "daily") {
				users = append(users, *u)
			}
		}
	})
	now := time.Now()
	if now.Hour() < hour {
		return
	}
	day := now.Format("2006-01-02")
	for _, u := range users {
		u := u
		b.notify("daily:"+day, "daily", false, u.ID, b.report(&u), nil)
	}
}

// DailyBackup sends the backup file to the admin once a day at the chosen time
// (server time). It is called every minute; a failed send is tried again every
// 30 minutes that day.
func (b *Bot) DailyBackup(now time.Time) {
	var due, wanted bool
	day := now.Format("2006-01-02")
	b.st.Read(func(d *store.Data) {
		at := d.Settings.BackupTime
		if at == "" || !d.Settings.TelegramOn || d.Settings.TelegramToken == "" {
			return
		}
		admin := d.Admin()
		wanted = admin != nil && Wants(admin, "backup")
		due = now.Format("15:04") >= at && d.State.BackupDoneDay != day
	})
	if !due || !wanted || now.Sub(b.lastBackupTry) < 30*time.Minute {
		return
	}
	b.lastBackupTry = now
	if b.SendBackup() == nil {
		b.st.Update(func(d *store.Data) error { d.State.BackupDoneDay = day; return nil })
	}
}

// report is the daily report (admin) or summary (reseller).
func (b *Bot) report(u *store.User) string {
	now := time.Now()
	day := now.Format("2006-01-02")
	if u.IsAdmin() {
		from := now.Add(-24 * time.Hour).Unix()
		list, _ := b.svc.Log.Query(activity.Filter{From: from}, 0, 1<<30)
		var created, deleted, refused, quick int
		var sold, returned int64
		for _, e := range list {
			sold += e.Charge
			returned += e.Refund
			switch {
			case e.Result == "refused" || e.Result == "failed":
				if e.Kind != "login_failed" {
					refused++
				}
			case e.Kind == "customer_create":
				created++
			case e.Kind == "customer_delete":
				deleted++
			}
			if e.Flag == "quick_delete" {
				quick++
			}
		}
		var customers, requests, ending int
		b.st.Read(func(d *store.Data) {
			customers = len(d.Customers)
			for _, r := range d.Requests {
				if r.Status == "pending" {
					requests++
				}
			}
			for _, x := range d.Resellers() {
				if x.Plan != nil && x.Plan.Expires > now.Unix() && x.Plan.Expires < now.Unix()+3*86400 {
					ending++
				}
			}
		})
		return fmt.Sprintf("📊 <b>Relay report</b> · %s\n👥 Customers: %d (+%d created, −%d deleted in 24 h)\n💾 Sold in 24 h: %s · returned %s\n"+
			"❌ Refused or failed changes: %d\n⚠️ Quick deletes: %d\n📨 Requests waiting: %d\n⏳ Reseller plans ending within 3 days: %d",
			day, customers, created, deleted, gb(sold), gb(returned), refused, quick, requests, ending)
	}
	soon, empty, count := b.endingAndEmpty(u.ID)
	text := fmt.Sprintf("📊 <b>Your summary</b> · %s\n", day)
	b.st.Read(func(d *store.Data) {
		if me := d.User(u.ID); me != nil && me.Plan.Active(now.Unix()) {
			text += fmt.Sprintf("📦 Left to sell: %s, plan ends %s\n", gb(me.Plan.Left()), dateText(me.Plan.Expires))
		} else {
			text += "📦 No active plan.\n"
		}
	})
	return text + fmt.Sprintf("👥 Customers: %d\n⏳ Ending within 3 days:\n%s\n📭 Out of data:\n%s", count, orNone(soon), orNone(empty))
}

func (b *Bot) endingAndEmpty(owner int64) (soon, empty []string, count int) {
	now := time.Now().Unix()
	b.st.Read(func(d *store.Data) {
		for _, c := range d.Customers {
			if c.OwnerID != owner {
				continue
			}
			count++
			rec := b.svc.Live.Client(c.Email)
			if rec == nil {
				continue
			}
			if rec.Expiry > 0 && rec.Expiry <= (now+3*86400)*1000 {
				when := "ended"
				if rec.Expiry > now*1000 {
					when = daysLeft(rec.Expiry / 1000)
				}
				soon = append(soon, fmt.Sprintf("• %s – %s", esc(c.Email), when))
			}
			if limit := num(rec.Raw["totalGB"]); limit > 0 && rec.Up+rec.Down >= limit {
				empty = append(empty, "• "+esc(c.Email))
			}
		}
	})
	return
}

func num(v any) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	if len(list) > 15 {
		list = append(list[:15], fmt.Sprintf("… and %d more", len(list)-15))
	}
	return strings.Join(list, "\n")
}
