package bot

import (
	"crypto/sha1"
	"fmt"
	"strconv"
	"strings"
	"time"

	"relay/store"
)

// scan turns what happened since the last look into messages.
func (b *Bot) scan() {
	b.scanEvents()
	b.scanAttention()
	b.scanPlans()
	b.scanSync()
	b.scanDaily()
}

// scanEvents tells people about new activity lines.
func (b *Bot) scanEvents() {
	news := false
	b.st.Read(func(d *store.Data) {
		news = d.State.EventCursor == 0 || len(d.Events) > 0 && d.Events[len(d.Events)-1].ID > d.State.EventCursor
	})
	if !news {
		return
	}
	var list []store.Event
	b.st.Update(func(d *store.Data) error {
		cursor := d.State.EventCursor
		if cursor == 0 {
			// First run: start from now instead of replaying old history.
			// Every later event gets an ID of at least NextID.
			d.State.EventCursor = d.NextID - 1
			return nil
		}
		for _, e := range d.Events {
			if e.ID > cursor && len(list) < 200 {
				list = append(list, *e)
				d.State.EventCursor = e.ID
			}
		}
		return nil
	})
	for _, e := range list {
		b.event(e)
	}
}

func (b *Bot) event(e store.Event) {
	key := "event:" + strconv.FormatInt(e.ID, 10)
	text := boldHTML(e.Text)
	sentence := strings.ToUpper(text[:1]) + text[1:]
	var actorRole string
	b.st.Read(func(d *store.Data) {
		if u := d.User(e.ActorID); u != nil {
			actorRole = u.Role
		}
	})
	cid := strconv.FormatInt(e.CustomerID, 10)
	switch e.Kind {
	case "customer_missing", "customer_lost":
		b.notify(key, "removals", true, 0, "🗑 "+sentence+".", nil)
		if e.OwnerID != 0 {
			b.notify(key, "removals", false, e.OwnerID, "🗑 "+sentence+".", nil)
		}
	case "customer_changed":
		if e.ActorID != 0 {
			return // the admin accepted it by hand
		}
		var rows [][]Button
		row := []Button{{Text: "↩️ Undo", Data: "und:" + cid}}
		if o := b.open("Open", "/customers/"+cid); o != nil {
			row = append(row, o...)
		}
		rows = append(rows, row)
		b.notify(key, "changes", true, 0, "🔄 "+sentence+".", rows)
		if e.OwnerID != 0 {
			b.notify(key, "changes", false, e.OwnerID, "🔄 "+sentence+".\nThis did not use any data from your plan. If the link changed, send the customer the new one.",
				[][]Button{{{Text: "🔗 Links", Data: "lnk:" + cid}}})
		}
	case "customer_undo":
		if e.OwnerID != 0 {
			b.notify(key, "changes", false, e.OwnerID, "↩️ The admin "+text+".", nil)
		}
	case "inbound_removed":
		if e.OwnerID == 0 {
			b.notify(key, "removals", true, 0, "🔌 "+sentence+".", nil)
		} else {
			b.notify(key, "removals", false, e.OwnerID, "🔌 "+sentence+".", nil)
		}
	case "customer_create", "customer_delete":
		if actorRole == "reseller" {
			b.notify(key, "sales", true, 0, fmt.Sprintf("🛒 <b>%s</b> %s.", esc(e.ActorName), text), nil)
		}
	case "request_new":
		var reqID int64
		var msg string
		b.st.Read(func(d *store.Data) {
			for i := len(d.Requests) - 1; i >= 0; i-- {
				if r := d.Requests[i]; r.UserID == e.ActorID && r.Status == "pending" {
					reqID, msg = r.ID, requestText(d, r)
					break
				}
			}
		})
		if reqID != 0 {
			b.notify(key, "requests", true, 0, msg, b.requestButtons(reqID))
		}
	case "request_approved", "request_declined":
		var msg string
		b.st.Read(func(d *store.Data) {
			for i := len(d.Requests) - 1; i >= 0; i-- {
				r := d.Requests[i]
				if r.UserID != e.OwnerID || r.Status == "pending" {
					continue
				}
				if r.Status == "approved" {
					msg = fmt.Sprintf("✅ Your request was approved: <b>%s</b> added", gb(r.Volume))
					if r.Days > 0 {
						msg += fmt.Sprintf(" and %d more days", r.Days)
					}
					msg += "."
					if u := d.User(r.UserID); u != nil && u.Plan != nil {
						msg += fmt.Sprintf("\nLeft to sell now: %s, plan ends %s.", gb(u.Plan.Left()), dateText(u.Plan.Expires))
					}
				} else {
					msg = fmt.Sprintf("❌ Your request for %s was declined.", gb(r.Volume))
				}
				if r.Answer != "" {
					msg += "\n💬 " + esc(r.Answer)
				}
				break
			}
		})
		if msg != "" {
			b.notify(key, "requests", false, e.OwnerID, msg, nil)
		}
	case "plan_new", "plan_change", "reseller_create":
		var msg string
		b.st.Read(func(d *store.Data) {
			if u := d.User(e.OwnerID); u != nil && u.Plan != nil {
				verb := "New plan"
				if e.Kind == "plan_change" {
					verb = "Your plan was changed"
				}
				msg = fmt.Sprintf("📦 %s: <b>%s</b> until %s.", verb, gb(u.Plan.Size), dateText(u.Plan.Expires))
			}
		})
		if msg != "" {
			b.notify(key, "plans", false, e.OwnerID, msg, nil)
		}
	case "bulk":
		var rows [][]Button
		if o := b.open("Show details", e.Link); o != nil {
			rows = append(rows, o)
		}
		b.notify(key, "jobs", false, e.ActorID, "🧰 Bulk change finished: "+strings.TrimPrefix(text, "changed many customers: "), rows)
	case "login":
		if actorRole == "admin" {
			b.notify(key, "logins", true, 0, fmt.Sprintf("🔐 <b>%s</b> signed in to Relay (%s).", esc(e.ActorName), dateText(e.At)), nil)
		}
	}
}

// scanAttention tells the admin about customers that need them.
func (b *Bot) scanAttention() {
	type item struct {
		key, text string
		rows      [][]Button
	}
	var items []item
	b.st.Read(func(d *store.Data) {
		for _, c := range attention(d) {
			text, rows := b.attentionMessage(d, c)
			key := fmt.Sprintf("att:pending:%d:%d", c.ID, c.Pending.Since)
			if c.Issue != "" {
				key = fmt.Sprintf("att:changed:%d:%x", c.ID, sha1.Sum([]byte(fmt.Sprint(c.Remote))))
			}
			items = append(items, item{key, text, rows})
		}
	})
	for _, it := range items {
		b.notify(it.key, "attention", true, 0, it.text, it.rows)
	}
}

// scanPlans warns about plans almost used up, ending soon, or ended.
func (b *Bot) scanPlans() {
	type warn struct {
		key, pref, toReseller, toAdmin string
		uid                            int64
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
				warns = append(warns, warn{"planend:" + id, "plans", fmt.Sprintf("⛔ Your plan ended on %s. New sales are paused. Use /request to ask for more.", dateText(p.Expires)),
					fmt.Sprintf("⛔ The plan of %s has ended.", who), u.ID})
				continue
			}
			used := p.Sold + p.Held
			if p.Size > 0 && used*10 >= p.Size*9 {
				warns = append(warns, warn{fmt.Sprintf("plan90:%s:%d", id, p.Size), "plans", fmt.Sprintf("📉 Your plan is almost used up: <b>%s</b> left of %s.", gb(p.Left()), gb(p.Size)),
					fmt.Sprintf("📉 %s has used 90%% of their plan (%s left).", who, gb(p.Left())), u.ID})
			}
			if p.Expires <= now+3*86400 {
				warns = append(warns, warn{fmt.Sprintf("plan3d:%s:%d", id, p.Expires), "plans", fmt.Sprintf("⏳ Your plan ends %s (%s).", dateText(p.Expires), daysLeft(p.Expires)),
					fmt.Sprintf("⏳ The plan of %s ends %s.", who, dateText(p.Expires)), u.ID})
			}
		}
	})
	for _, w := range warns {
		b.notify(w.key, w.pref, false, w.uid, w.toReseller, nil)
		b.notify(w.key, w.pref, true, 0, w.toAdmin, nil)
	}
}

// scanSync tells the admin when 3X-UI has been unreachable for 5 minutes, and when it is back.
func (b *Bot) scanSync() {
	var failing bool
	var since int64
	var code string
	change := false
	b.st.Read(func(d *store.Data) {
		st := d.State
		f := st.SyncError != "" && st.SyncErrorAt >= st.SyncOK
		change = f != (st.OutageSince != 0)
		failing, since, code = f, st.OutageSince, st.SyncError
	})
	if change {
		b.st.Update(func(d *store.Data) error {
			st := &d.State
			failing = st.SyncError != "" && st.SyncErrorAt >= st.SyncOK
			code = st.SyncError
			switch {
			case failing && st.OutageSince == 0:
				st.OutageSince = time.Now().Unix()
			case !failing && st.OutageSince != 0:
				since = st.OutageSince
				st.OutageSince = 0
				return nil
			}
			since = st.OutageSince
			return nil
		})
	}
	var missing int
	b.st.Read(func(d *store.Data) { missing = d.State.MissingHold })
	if missing > 0 {
		b.notify(fmt.Sprintf("missing:%d:%s", missing, time.Now().Format("2006-01-02")), "attention", true, 0,
			fmt.Sprintf("⚠️ <b>%d customers are not in 3X-UI.</b> Relay kept them, because this usually means it is connected to the wrong 3X-UI. Check Settings in Relay; if they really were deleted, remove them there.", missing), nil)
	}
	now := time.Now().Unix()
	if failing && now-since >= 300 {
		b.notify(fmt.Sprintf("syncdown:%d", since), "sync", true, 0, fmt.Sprintf("🔴 Relay can't reach 3X-UI since %s (%s).", dateText(since), esc(strings.ReplaceAll(code, "_", " "))), nil)
	}
	if !failing && since != 0 && now-since >= 300 {
		b.notify(fmt.Sprintf("syncup:%d", since), "sync", true, 0, fmt.Sprintf("🟢 3X-UI is reachable again (it was down for %d min).", (now-since)/60), nil)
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
// (server time). The main loop calls it every minute; a failed send is tried
// again every 30 minutes that day.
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
