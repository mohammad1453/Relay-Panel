package bot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"relay/core"
	"relay/store"
)

// handle answers one update: a command or a button press.
func (b *Bot) handle(u update) {
	if u.Callback != nil {
		b.button(u)
		return
	}
	m := u.Message
	if m == nil || m.Chat.Type != "private" || !strings.HasPrefix(strings.TrimSpace(m.Text), "/") {
		return
	}
	chat := m.Chat.ID
	cmd, rest, _ := strings.Cut(strings.TrimSpace(m.Text), " ")
	cmd, _, _ = strings.Cut(strings.ToLower(cmd), "@")
	rest = strings.TrimSpace(rest)

	if cmd == "/start" && rest != "" {
		name := strings.TrimSpace(m.Chat.FirstName + " " + m.Chat.LastName)
		if name == "" {
			name = m.Chat.Username
		}
		user := b.link(chat, name, rest)
		if user == nil {
			b.reply(chat, "❌ This code is wrong or expired. Make a new one on the Account page in Relay.", nil)
			return
		}
		b.reply(chat, fmt.Sprintf("✅ Connected to Relay as <b>%s</b>.\n\n%s", esc(user.Username), help(user)), nil)
		return
	}
	user := b.chatUser(chat)
	if user == nil {
		b.reply(chat, "👋 This is the Relay bot. To connect, open Relay → <b>Account</b> → <b>Connect Telegram</b>, then press the link it shows.", nil)
		return
	}
	var err error
	switch {
	case cmd == "/help" || cmd == "/start":
		b.reply(chat, help(user), nil)
	case cmd == "/status":
		b.status(chat, user)
	case cmd == "/find":
		b.find(chat, user, rest)
	case cmd == "/requests":
		b.requests(chat, user)
	case cmd == "/report":
		b.reply(chat, b.report(user), nil)
	case cmd == "/sync":
		if err = b.svc.TrySync(); err == nil {
			b.reply(chat, "🔄 Synced with 3X-UI.", nil)
		}
	case cmd == "/attention" && user.IsAdmin():
		b.attention(chat)
	case cmd == "/resellers" && user.IsAdmin():
		b.resellers(chat)
	case cmd == "/backup" && user.IsAdmin():
		if err = b.SendBackup(); err == nil {
			return
		}
	case cmd == "/customers" && !user.IsAdmin():
		b.reply(chat, b.customerSummary(user), nil)
	case cmd == "/request" && !user.IsAdmin():
		err = b.request(chat, user, rest)
	default:
		b.reply(chat, "I don't know that command.\n\n"+help(user), nil)
	}
	if err != nil {
		b.reply(chat, "❌ "+esc(problem(err)), nil)
	}
}

// problem is the panel's sentence for an error.
func problem(err error) string {
	code := core.Code(err)
	if text, ok := sentences[code]; ok {
		return text
	}
	if code == "error" {
		return err.Error()
	}
	return strings.ReplaceAll(code, "_", " ")
}

var sentences = map[string]string{
	"remote_unavailable":  "Can't reach 3X-UI right now. Nothing was changed.",
	"insufficient_quota":  "Not enough data left in the plan.",
	"plan_expired":        "The plan has ended. Ask the admin to renew it.",
	"reconcile_required":  "This customer is still being updated. Try again in a minute.",
	"remote_changed":      "This customer was changed in 3X-UI; the admin needs to review it.",
	"request_pending":     "You already have a request waiting.",
	"request_decided":     "This request was already answered.",
	"invalid_volume":      "Write the amount in GB, e.g. /request 100",
	"not_found":           "Not found (maybe deleted).",
	"forbidden":           "You can't do that.",
	"sync_busy":           "A sync is already running.",
	"undo_unavailable":    "There is nothing to undo any more.",
	"telegram_not_linked": "Connect your Telegram first.",
}

func help(u *store.User) string {
	if u.IsAdmin() {
		return "<b>Commands</b>\n/status – panel and 3X-UI at a glance\n/attention – what needs you now\n/requests – reseller requests\n" +
			"/find <i>name</i> – find a customer\n/resellers – plans of all resellers\n/report – today's report\n/backup – send the backup file now\n/sync – sync with 3X-UI now"
	}
	return "<b>Commands</b>\n/status – your plan\n/customers – customers ending or out of data\n/find <i>name</i> – find a customer and get their link\n" +
		"/request <i>GB</i> [<i>days</i>] [<i>note</i>] – ask the admin for more data\n/requests – your requests\n/report – your summary"
}

// link connects a chat to the user who made the code.
func (b *Bot) link(chat int64, name, c string) *store.User {
	c = strings.ToUpper(strings.TrimSpace(c))
	b.mu.Lock()
	entry, ok := b.codes[c]
	if ok {
		delete(b.codes, c)
	}
	b.mu.Unlock()
	if !ok || time.Now().After(entry.expires) {
		return nil
	}
	var linked store.User
	b.st.Update(func(d *store.Data) error {
		for _, u := range d.Users {
			if u.Telegram != nil && u.Telegram.ChatID == chat {
				u.Telegram = nil // one chat belongs to one person
			}
		}
		u := d.User(entry.userID)
		if u == nil {
			return nil
		}
		if len(name) > 100 {
			name = name[:100]
		}
		u.Telegram = &store.TGLink{ChatID: chat, Name: name, Prefs: map[string]bool{}, Linked: time.Now().Unix()}
		linked = *u
		return nil
	})
	if linked.ID == 0 {
		return nil
	}
	return &linked
}

func (b *Bot) chatUser(chat int64) *store.User {
	var out *store.User
	b.st.Read(func(d *store.Data) {
		for _, u := range d.Users {
			if u.Telegram != nil && u.Telegram.ChatID == chat && !u.Suspended {
				copy := *u
				out = &copy
			}
		}
	})
	return out
}

func (b *Bot) status(chat int64, u *store.User) {
	var text string
	b.st.Read(func(d *store.Data) {
		now := time.Now().Unix()
		if u.IsAdmin() {
			online, requests := 0, 0
			for _, c := range d.Customers {
				if c.Online && c.Seen > now-120 {
					online++
				}
			}
			for _, r := range d.Requests {
				if r.Status == "pending" {
					requests++
				}
			}
			conn := "🟢 3X-UI connected"
			if d.State.SyncError != "" && d.State.SyncErrorAt >= d.State.SyncOK {
				conn = "🔴 3X-UI unreachable"
			}
			if d.State.XUIVersion != "" {
				conn += " · v" + esc(d.State.XUIVersion)
			}
			text = fmt.Sprintf("%s\n👥 %d resellers · %d customers (%d online)\n⚠️ Needs attention: %d\n📨 Requests waiting: %d",
				conn, len(d.Resellers()), len(d.Customers), online, len(attention(d)), requests)
			return
		}
		me := d.User(u.ID)
		count, online := 0, 0
		for _, c := range d.Customers {
			if c.OwnerID == u.ID {
				count++
				if c.Online && c.Seen > now-120 {
					online++
				}
			}
		}
		if me.Plan.Active(now) {
			text = fmt.Sprintf("📦 <b>Your plan</b>\nLeft to sell: <b>%s</b> of %s\nEnds: %s (%s)", gb(me.Plan.Left()), gb(me.Plan.Size), dateText(me.Plan.Expires), daysLeft(me.Plan.Expires))
		} else {
			text = "📦 You have no active plan. Use /request to ask the admin for one."
		}
		text += fmt.Sprintf("\n👥 Customers: %d (%d online)", count, online)
	})
	var buttons [][]Button
	if o := b.open("Open Relay", "/"); o != nil {
		buttons = [][]Button{o}
	}
	b.reply(chat, text, buttons)
}

// ----- Customers -----------------------------------------------------------------------------

func (b *Bot) card(d *store.Data, c *store.Customer, viewer *store.User) (string, [][]Button) {
	exp := c.Expiry
	if exp == 0 {
		exp = store.Int(c.Client, "expiryTime")
	}
	ends := "never"
	switch {
	case exp > 0 && exp/1000 > time.Now().Unix():
		ends = fmt.Sprintf("%s (%s)", dateText(exp/1000), daysLeft(exp/1000))
	case exp > 0:
		ends = "expired"
	case exp < 0:
		ends = fmt.Sprintf("%d days after first use", -exp/86400000)
	}
	var names []string
	for _, id := range c.Inbound {
		if ib := d.Inbound(id); ib != nil {
			names = append(names, ib.Name)
		}
	}
	on := store.Bool(c.Client, "enable", true)
	state := "on"
	if !on {
		state = "off"
	}
	lines := []string{
		fmt.Sprintf("👤 <b>%s</b> · %s", esc(c.Email), state),
		fmt.Sprintf("📊 %s used of %s", gb(c.Used), gb(c.Limit)),
		"⏳ Ends: " + ends,
		"🔌 " + esc(strings.Join(names, ", ")),
	}
	if viewer.IsAdmin() {
		if o := d.User(c.OwnerID); o != nil {
			lines = append(lines, "🧑‍💼 "+esc(o.Username))
		}
	}
	if note := store.Str(c.Client, "comment"); note != "" {
		lines = append(lines, "📝 "+esc(note))
	}
	if sub := core.SubscriptionLink(d.Settings.SubURL, store.Str(c.Client, "subId")); sub != "" {
		lines = append(lines, "🔗 <code>"+esc(sub)+"</code>")
	}
	id := strconv.FormatInt(c.ID, 10)
	var rows [][]Button
	if c.Pending == nil {
		toggle := Button{Text: "⏸ Turn off", Data: "off:" + id}
		if !on {
			toggle = Button{Text: "▶️ Turn on", Data: "on:" + id}
		}
		rows = append(rows, []Button{{Text: "🔗 Links", Data: "lnk:" + id}, toggle})
	}
	if viewer.IsAdmin() && c.Issue != "" {
		rows = append(rows, []Button{{Text: "✅ Accept 3X-UI values", Data: "acc:" + id}, {Text: "🗑 Delete", Data: "rm:" + id}})
	}
	if o := b.open("Open in Relay", "/customers/"+id); o != nil {
		rows = append(rows, o)
	}
	return strings.Join(lines, "\n"), rows
}

func (b *Bot) find(chat int64, u *store.User, q string) {
	if q == "" {
		b.reply(chat, "Write a name after /find, for example <code>/find ali</code>.", nil)
		return
	}
	q = strings.ToLower(q)
	type out struct {
		text    string
		buttons [][]Button
	}
	var found []out
	more := false
	b.st.Read(func(d *store.Data) {
		for i := len(d.Customers) - 1; i >= 0; i-- {
			c := d.Customers[i]
			if !u.IsAdmin() && c.OwnerID != u.ID {
				continue
			}
			if !strings.Contains(c.Email, q) && !strings.Contains(strings.ToLower(store.Str(c.Client, "comment")), q) {
				continue
			}
			if len(found) == 5 {
				more = true
				break
			}
			text, buttons := b.card(d, c, u)
			found = append(found, out{text, buttons})
		}
	})
	if len(found) == 0 {
		b.reply(chat, fmt.Sprintf("No customer matches “%s”.", esc(q)), nil)
		return
	}
	for _, f := range found {
		b.reply(chat, f.text, f.buttons)
	}
	if more {
		b.reply(chat, "More customers match; type more of the name.", nil)
	}
}

func (b *Bot) customerSummary(u *store.User) string {
	var soon, empty []string
	count := 0
	b.st.Read(func(d *store.Data) {
		soon, empty, count = endingAndEmpty(d, u.ID)
	})
	return fmt.Sprintf("👥 <b>%d customers</b>\n\n⏳ <b>Ending within 3 days</b>\n%s\n\n📭 <b>Out of data</b>\n%s",
		count, orNone(soon, "\n"), orNone(empty, "\n"))
}

func endingAndEmpty(d *store.Data, owner int64) (soon, empty []string, count int) {
	now := time.Now().Unix()
	for _, c := range d.Customers {
		if c.OwnerID != owner {
			continue
		}
		count++
		exp := c.Expiry
		if exp == 0 {
			exp = store.Int(c.Client, "expiryTime")
		}
		if exp > 0 && exp <= (now+3*86400)*1000 {
			when := "expired"
			if exp > now*1000 {
				when = daysLeft(exp / 1000)
			}
			soon = append(soon, fmt.Sprintf("• %s – %s", esc(c.Email), when))
		}
		if c.Limit > 0 && c.Used >= c.Limit {
			empty = append(empty, "• "+esc(c.Email))
		}
	}
	return
}

func orNone(list []string, sep string) string {
	if len(list) == 0 {
		return "none"
	}
	if len(list) > 15 {
		list = append(list[:15], fmt.Sprintf("… and %d more", len(list)-15))
	}
	return strings.Join(list, sep)
}

func (b *Bot) sendLinks(chat int64, u *store.User, cid int64) error {
	c, links, err := b.svc.CustomerLinks(u.ID, cid)
	if c == nil {
		return err
	}
	var sub string
	b.st.Read(func(d *store.Data) { sub = core.SubscriptionLink(d.Settings.SubURL, store.Str(c.Client, "subId")) })
	parts := []string{"🔗 <b>" + esc(c.Email) + "</b>"}
	if sub != "" {
		parts = append(parts, "Subscription:\n<code>"+esc(sub)+"</code>")
	}
	for _, l := range links {
		parts = append(parts, "<b>"+esc(l.Title)+"</b>\n<code>"+esc(l.URI)+"</code>")
	}
	if len(parts) == 1 {
		parts = append(parts, "No links yet.")
	}
	chunk := ""
	for _, p := range parts {
		if len(chunk)+len(p) > 3800 {
			b.reply(chat, chunk, nil)
			chunk = ""
		}
		chunk += p + "\n\n"
	}
	b.reply(chat, chunk, nil)
	return nil
}

// ----- Requests ----------------------------------------------------------------------------------

func requestText(d *store.Data, r *store.Request) string {
	name := "?"
	var plan *store.Plan
	if u := d.User(r.UserID); u != nil {
		name, plan = u.Username, u.Plan
	}
	text := fmt.Sprintf("📨 <b>%s</b> asks for <b>%s</b>", esc(name), gb(r.Volume))
	if r.Days > 0 {
		text += fmt.Sprintf(" and <b>%d more days</b>", r.Days)
	}
	text += "."
	if r.Note != "" {
		text += "\n📝 " + esc(r.Note)
	}
	if plan.Active(time.Now().Unix()) {
		text += fmt.Sprintf("\nPlan now: %s sold of %s, ends %s.", gb(plan.Sold+plan.Held), gb(plan.Size), dateText(plan.Expires))
	} else {
		text += "\nNo active plan; approving starts a new one."
	}
	return text
}

func (b *Bot) requestButtons(id int64) [][]Button {
	s := strconv.FormatInt(id, 10)
	rows := [][]Button{{{Text: "✅ Approve", Data: "rqy:" + s}, {Text: "❌ Decline", Data: "rqn:" + s}}}
	if o := b.open("Change the amount in Relay", "/attention"); o != nil {
		rows = append(rows, o)
	}
	return rows
}

func (b *Bot) requests(chat int64, u *store.User) {
	type item struct {
		text string
		id   int64
	}
	var items []item
	var lines []string
	b.st.Read(func(d *store.Data) {
		if u.IsAdmin() {
			for _, r := range d.Requests {
				if r.Status == "pending" && len(items) < 10 {
					items = append(items, item{requestText(d, r), r.ID})
				}
			}
			return
		}
		icons := map[string]string{"pending": "⏳", "approved": "✅", "declined": "❌"}
		for i := len(d.Requests) - 1; i >= 0 && len(lines) < 5; i-- {
			r := d.Requests[i]
			if r.UserID != u.ID {
				continue
			}
			line := fmt.Sprintf("%s %s", icons[r.Status], gb(r.Volume))
			if r.Days > 0 {
				line += fmt.Sprintf(" +%d days", r.Days)
			}
			line += " – " + r.Status
			if r.Answer != "" {
				line += " (" + esc(r.Answer) + ")"
			}
			lines = append(lines, line)
		}
	})
	if u.IsAdmin() {
		if len(items) == 0 {
			b.reply(chat, "📭 No requests are waiting.", nil)
		}
		for _, it := range items {
			b.reply(chat, it.text, b.requestButtons(it.id))
		}
		return
	}
	if len(lines) == 0 {
		b.reply(chat, "You have no requests. Ask with <code>/request 100 30</code> (100 GB, 30 more days).", nil)
		return
	}
	b.reply(chat, strings.Join(lines, "\n"), nil)
}

func (b *Bot) request(chat int64, u *store.User, rest string) error {
	parts := strings.Fields(rest)
	if len(parts) == 0 {
		b.reply(chat, "Write the amount: <code>/request 100</code> for 100 GB, or <code>/request 100 30 busy month</code> for 100 GB and 30 more days.", nil)
		return nil
	}
	days := 0
	note := parts[1:]
	if len(note) > 0 {
		if n, err := strconv.Atoi(note[0]); err == nil {
			days, note = n, note[1:]
		}
	}
	if err := b.svc.CreateRequest(u.ID, parts[0], days, strings.Join(note, " ")); err != nil {
		return err
	}
	b.reply(chat, "✅ Request sent. You'll get a message when the admin answers.", nil)
	return nil
}

// ----- Admin overviews ---------------------------------------------------------------------------

func attention(d *store.Data) []*store.Customer {
	var out []*store.Customer
	now := time.Now().Unix()
	for _, c := range d.Customers {
		if c.Issue != "" || c.Pending != nil && c.Pending.Since < now-180 {
			out = append(out, c)
		}
	}
	return out
}

func (b *Bot) attentionMessage(d *store.Data, c *store.Customer) (string, [][]Button) {
	owner := "admin"
	if o := d.User(c.OwnerID); o != nil {
		owner = o.Username
	}
	id := strconv.FormatInt(c.ID, 10)
	var text string
	var rows [][]Button
	if c.Issue != "" {
		text = fmt.Sprintf("⚠️ <b>%s</b> (%s) was changed directly in 3X-UI.", esc(c.Email), esc(owner))
		for _, r := range core.RemoteDiff(d, c) {
			text += fmt.Sprintf("\n• %s: %s → <b>%s</b>", esc(r[0]), esc(r[1]), esc(r[2]))
		}
		text += "\nRelay paused it until you decide."
		rows = [][]Button{{{Text: "✅ Accept 3X-UI values", Data: "acc:" + id}, {Text: "🗑 Delete", Data: "rm:" + id}}}
	} else {
		text = fmt.Sprintf("⏳ A change to <b>%s</b> (%s) isn't confirmed by 3X-UI after %d min. Relay keeps checking.",
			esc(c.Email), esc(owner), max(1, (time.Now().Unix()-c.Pending.Since)/60))
		rows = [][]Button{{{Text: "🔄 Check again", Data: "chk:" + id}}}
	}
	if o := b.open("Open in Relay", "/customers/"+id); o != nil {
		rows = append(rows, o)
	}
	return text, rows
}

func (b *Bot) attention(chat int64) {
	type msg struct {
		text    string
		buttons [][]Button
	}
	var msgs []msg
	var reqs []int64
	var reqTexts []string
	b.st.Read(func(d *store.Data) {
		for _, c := range attention(d) {
			if len(msgs) < 10 {
				t, bt := b.attentionMessage(d, c)
				msgs = append(msgs, msg{t, bt})
			}
		}
		for _, r := range d.Requests {
			if r.Status == "pending" && len(reqs) < 5 {
				reqs = append(reqs, r.ID)
				reqTexts = append(reqTexts, requestText(d, r))
			}
		}
	})
	if len(msgs) == 0 && len(reqs) == 0 {
		b.reply(chat, "✅ All clear. Nothing needs you.", nil)
		return
	}
	for _, m := range msgs {
		b.reply(chat, m.text, m.buttons)
	}
	for i, id := range reqs {
		b.reply(chat, reqTexts[i], b.requestButtons(id))
	}
}

func (b *Bot) resellers(chat int64) {
	var lines []string
	b.st.Read(func(d *store.Data) {
		now := time.Now().Unix()
		for _, u := range d.Resellers() {
			count := 0
			for _, c := range d.Customers {
				if c.OwnerID == u.ID {
					count++
				}
			}
			plan := "no active plan"
			switch {
			case u.Suspended:
				plan = "suspended"
			case u.Plan.Active(now):
				used := u.Plan.Sold + u.Plan.Held
				plan = fmt.Sprintf("%s/%s (%d%%), %s left", core.GBText(used), gb(u.Plan.Size), used*100/max(1, u.Plan.Size), daysLeft(u.Plan.Expires))
			}
			lines = append(lines, fmt.Sprintf("• <b>%s</b> – %s · %d customers", esc(u.Username), plan, count))
		}
	})
	if len(lines) == 0 {
		b.reply(chat, "No resellers yet.", nil)
		return
	}
	b.reply(chat, "🧑‍💼 <b>Resellers</b>\n"+strings.Join(lines, "\n"), nil)
}

// report is the daily report (admin) or summary (reseller).
func (b *Bot) report(u *store.User) string {
	var text string
	b.st.Read(func(d *store.Data) {
		now := time.Now().Unix()
		day := time.Now().Format("2006-01-02")
		if u.IsAdmin() {
			newCustomers, ending, requests := 0, 0, 0
			var sold int64
			for _, c := range d.Customers {
				if c.Created > now-86400 {
					newCustomers++
				}
			}
			for _, m := range d.Moves {
				if m.Kind == "sale" && m.At > now-86400 {
					sold += m.Amount
				}
			}
			for _, x := range d.Resellers() {
				if x.Plan != nil && x.Plan.Expires > now && x.Plan.Expires < now+3*86400 {
					ending++
				}
			}
			for _, r := range d.Requests {
				if r.Status == "pending" {
					requests++
				}
			}
			text = fmt.Sprintf("📊 <b>Relay report</b> · %s\n👥 Customers: %d (+%d in 24 h)\n💾 Sold in 24 h: %s\n⚠️ Needs attention: %d\n📨 Requests waiting: %d\n⏳ Reseller plans ending within 3 days: %d",
				day, len(d.Customers), newCustomers, gb(sold), len(attention(d)), requests, ending)
			return
		}
		me := d.User(u.ID)
		soon, empty, count := endingAndEmpty(d, u.ID)
		text = fmt.Sprintf("📊 <b>Your summary</b> · %s\n", day)
		if me.Plan.Active(now) {
			text += fmt.Sprintf("📦 Left to sell: %s, plan ends %s\n", gb(me.Plan.Left()), dateText(me.Plan.Expires))
		} else {
			text += "📦 No active plan.\n"
		}
		text += fmt.Sprintf("👥 Customers: %d\n⏳ Ending within 3 days:\n%s\n📭 Out of data:\n%s", count, orNone(soon, "\n"), orNone(empty, "\n"))
	})
	return text
}

// ----- Buttons ----------------------------------------------------------------------------------

func (b *Bot) button(u update) {
	q := u.Callback
	a := b.client()
	if a == nil || q.Message == nil {
		return
	}
	chat, msgID := q.Message.Chat.ID, q.Message.MessageID
	user := b.chatUser(chat)
	answer := func(text string, alert bool) {
		if len(text) > 180 {
			text = text[:180]
		}
		a.call("answerCallbackQuery", map[string]any{"callback_query_id": q.ID, "text": text, "show_alert": alert}, nil)
	}
	if user == nil {
		answer("Connect this chat to Relay first.", true)
		return
	}
	action, arg, _ := strings.Cut(q.Data, ":")
	id, _ := strconv.ParseInt(arg, 10, 64)
	note, err := b.runButton(chat, msgID, user, action, id)
	if err != nil {
		answer("❌ "+problem(err), true)
		return
	}
	if note == "" {
		note = "Done"
	}
	answer(note, false)
}

// done replaces the buttons under a handled message with the outcome, so nobody presses twice.
func (b *Bot) done(chat, msgID int64, note string) {
	if a := b.client(); a != nil && msgID != 0 {
		a.call("editMessageReplyMarkup", map[string]any{"chat_id": chat, "message_id": msgID,
			"reply_markup": markup([][]Button{{{Text: note, Data: "noop:"}}})}, nil)
	}
}

func (b *Bot) runButton(chat, msgID int64, u *store.User, action string, id int64) (string, error) {
	admin := u.IsAdmin()
	if action == "noop" {
		return "", nil
	}
	if id <= 0 {
		return "", core.Err("invalid_input")
	}
	needAdmin := func() error {
		if !admin {
			return core.ErrStatus("forbidden", 403)
		}
		return nil
	}
	switch action {
	case "acc":
		if err := needAdmin(); err != nil {
			return "", err
		}
		if err := b.svc.AcceptRemote(u.ID, id); err != nil {
			return "", err
		}
		b.done(chat, msgID, "✅ Accepted")
		return "Relay now uses the 3X-UI values.", nil
	case "rm":
		if a := b.client(); a != nil {
			s := strconv.FormatInt(id, 10)
			a.call("editMessageReplyMarkup", map[string]any{"chat_id": chat, "message_id": msgID,
				"reply_markup": markup([][]Button{{{Text: "⚠️ Yes, delete it", Data: "rmy:" + s}, {Text: "Cancel", Data: "rmn:" + s}}})}, nil)
		}
		return "Press “Yes, delete it” to confirm.", nil
	case "rmn":
		b.done(chat, msgID, "Kept")
		return "Nothing was deleted.", nil
	case "rmy":
		result, err := b.svc.DeleteCustomer(u.ID, id)
		if err != nil {
			return "", err
		}
		b.done(chat, msgID, "🗑 Deleted")
		if result == core.Waiting {
			return "Sent to 3X-UI; Relay is confirming it.", nil
		}
		return "Customer deleted.", nil
	case "on", "off":
		if _, err := b.svc.SetEnabled(u.ID, id, action == "on"); err != nil {
			return "", err
		}
		if action == "on" {
			b.done(chat, msgID, "▶️ Turned on")
			return "Turned on.", nil
		}
		b.done(chat, msgID, "⏸ Turned off")
		return "Turned off.", nil
	case "lnk":
		return "", b.sendLinks(chat, u, id)
	case "und":
		if err := needAdmin(); err != nil {
			return "", err
		}
		if err := b.svc.UndoRemote(u.ID, id); err != nil {
			return "", err
		}
		b.done(chat, msgID, "↩️ Undone")
		return "The old values are back in 3X-UI.", nil
	case "rqy", "rqn":
		if err := needAdmin(); err != nil {
			return "", err
		}
		if err := b.svc.DecideRequest(u.ID, id, action == "rqy", "", "", ""); err != nil {
			return "", err
		}
		if action == "rqy" {
			b.done(chat, msgID, "✅ Approved")
			return "Approved; the plan was topped up.", nil
		}
		b.done(chat, msgID, "❌ Declined")
		return "Declined.", nil
	case "chk":
		if err := needAdmin(); err != nil {
			return "", err
		}
		ok, err := b.svc.CheckPending(u.ID, id, false)
		if err != nil {
			return "", err
		}
		if ok {
			b.done(chat, msgID, "✅ Confirmed")
			return "Confirmed by 3X-UI.", nil
		}
		return "Still not confirmed. Relay keeps checking.", nil
	}
	return "", core.Err("invalid_input")
}
