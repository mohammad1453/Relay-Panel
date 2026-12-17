# Relay — reseller panel for 3X-UI

[![Tests](https://github.com/mohammad1453/Relay-Panel/actions/workflows/ci.yml/badge.svg)](https://github.com/mohammad1453/Relay-Panel/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/mohammad1453/Relay-Panel?label=release)](https://github.com/mohammad1453/Relay-Panel/releases)

Relay lets you sell VPN service through **resellers** on top of a [3X-UI](https://github.com/MHSanaei/3x-ui) panel.

You give each reseller a **plan**: an amount of data to sell, an end date, and the inbounds they may use. Resellers sign in to their own panel and create, edit and delete customers. Every sale comes out of their plan, and unused data comes back when a customer whose time hasn't ended is deleted. You see everything they do in a detailed activity log, and the Telegram bot tells you as it happens.

Relay is **one program**, about 10 MB, that keeps its own data in **one small file**. It needs no database server, no Python and no web server.

![Admin dashboard](docs/screenshots/admin-dashboard.png)

---

## Contents

- [What it does](#what-it-does)
- [How it works](#how-it-works)
- [Install](#install)
- [Move to another server](#move-to-another-server)
- [Everyday use](#everyday-use)
- [The activity log](#the-activity-log)
- [Telegram bot and daily backup](#telegram-bot-and-daily-backup)
- [Plans, charges and refunds](#plans-charges-and-refunds)
- [What Relay puts on a server](#what-relay-puts-on-a-server)
- [Security](#security)
- [Limits worth knowing](#limits-worth-knowing)
- [Development](#development)

---

## What it does

**For you, the admin**
- Create resellers with a plan (data, end date, allowed inbounds). Change the plan, start a new one, suspend or delete a reseller.
- See every customer, change or delete any of them, or create your own customers that use no plan.
- Approve or decline resellers' **requests for more data** with one click, in the panel or in Telegram.
- Follow **everything resellers do** in the [activity log](#the-activity-log): who, when, from which IP address, what changed, what it cost.
- Week-by-week totals per reseller: customers created and deleted, data sold and returned, refused changes, sign-ins and failed sign-ins.
- A **Telegram bot** with a live feed of reseller actions, warnings, a daily report and a **daily backup file**.

**For resellers**
- Create customers with a data limit, a time in **days and hours** (from now, or from the first connection; "1 hour" and "500 MB" test configs are one tap), a note, and one or more inbounds. A live line shows exactly when the service will end.
- Edit customers: keep the time as it is, set a new time from now, or add time to what is left.
- Each row of the customer list has action icons like 3X-UI (links, edit, details, delete) and an on/off switch. The resellers list has the same: edit, their customers, plan, activity, delete, and a switch to suspend.
- Each customer has a **QR code** for its subscription link and single configs, a one-tap copy of the subscription link, **Reset usage** (the used data is taken from the plan) and a **last online** time.
- Change many customers at once: tick exactly which customers, then add, remove or move inbounds, add time, add data, or turn them on or off, with a preview first.
- Copy the subscription link or per-inbound config links.
- See their plan, what's left to sell, customers ending soon or out of data, and their own activity.
- Ask the admin for more data.

**For everyone:** light and dark theme, works on phones, English interface.

<p align="center"><img src="docs/screenshots/customers-phone.png" width="300" alt="Customers on a phone"></p>

## How it works

```
     reads only on events: a page opened, Sync, a Telegram command, the daily hour
   ┌────────┐      ───────────────────────────────────▶   ┌──────────┐
   │ Relay  │                                              │  3X-UI   │
   │        │      ◀───────────────────────────────────    │          │
   └────────┘        sends only the change someone made     └──────────┘
      │  │
      │  └── data.json      accounts, plans, who owns which customer, what they paid
      └───── activity.log   one line per action, kept 12 months
```

- **3X-UI is the only source of truth for customers.** Relay never keeps its own copy of a customer's settings, so the two can't disagree. Everything Relay shows about a customer is read from 3X-UI and kept in memory only. 3X-UI does the real work itself (counting usage, turning customers off when their data or time runs out), so Relay is a middle man that reads it **only when something happens**, never in the background:
  - when Relay starts;
  - when someone opens a page with customers (dashboard, customer list or page, edit form, Change many, resellers) **and the data is more than a minute old**. Many pages opened at once share one read. The page waits up to 2 seconds; if 3X-UI is slower it shows the last data, says "Syncing…", and reloads itself once when the read is done;
  - when someone presses **Sync now** (customer list, or ↻ in the top bar) or sends a Telegram command;
  - at the daily report and backup hour.

  A read is one small request with usage and online status. When 3X-UI reports that something else changed (a limit, an end date, a client added or deleted), or the last full read is older than 10 minutes, Relay reads the full client list instead. When nobody uses Relay, it sends nothing to 3X-UI.
- **A change works like 3X-UI's own panel.** Relay:
  1. reads that one client from 3X-UI,
  2. changes only what the person changed,
  3. sends it,
  4. reads it back.

  Charges and refunds follow what 3X-UI really has afterwards. Whether a customer is online makes no difference.
- **If 3X-UI says no,** the person sees 3X-UI's own reason and nothing is charged.
- **Changes made directly in 3X-UI just show up.** They are free for the reseller, and the activity log records them (data limit, end date, on or off).
- **The data file is small** (kilobytes) and is written only when someone does something.

## Install

You need a Linux server with systemd (Debian or Ubuntu, x86_64 or arm64) and **3X-UI 3.12 or newer**. Relay refuses older versions with a clear message.

On the server, as root:

```bash
bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh)
```

The installer asks:

| Question | Example |
|---|---|
| Panel port | `2096` (a free one is suggested) |
| Secret web path | `/k3j9X2p` (keeps the panel hidden; a random one is suggested) |
| Server IP or domain | `203.0.113.5` |
| HTTPS with your own certificate files? | `n`, or the paths to `fullchain.pem` and `privkey.pem` |
| 3X-UI address with its web path | `http://203.0.113.5:2053/abc/` (Relay uses 127.0.0.1 by itself when 3X-UI is on the same server) |
| 3X-UI API token, or username and password | |
| Subscription address | `https://sub.example.com/sub/` (optional) |
| Admin username and password | |

It checks the 3X-UI connection, starts Relay as a service, opens the port in ufw (if ufw is on), and prints the address to open, for example `http://203.0.113.5:2096/k3j9X2p/`.

You can also download `relay-linux-amd64` (or `-arm64`) from the [releases](https://github.com/mohammad1453/Relay-Panel/releases), copy it to the server and run `./relay-linux-amd64 install`.

## Move to another server

All of Relay's data is one file.

1. **On the old server:** run `relay backup`, or use *Settings → Download backup*, or the daily file the Telegram bot sends you.
2. **Copy that file and the `relay` program to the new server.** To keep the activity history too, also copy `/var/lib/relay/activity.log`.
3. **On the new server:**

   ```bash
   ./relay install --restore relay-backup-2026-12-05-1004.json
   ```

   A `.json.gz` file from Telegram works too. If you copied `activity.log`, put it in `/var/lib/relay/` and run `systemctl restart relay`.
4. **Remove Relay from the old server:** `relay uninstall`.

Resellers, plans, customers, requests, Telegram links and passwords all come along. The installer asks for the 3X-UI address again, since it usually changes with the server.

If Relay finds that most customers are missing in 3X-UI, which usually means it is connected to the wrong 3X-UI, it **keeps them** and asks you, instead of forgetting them.

**Coming from the old Python Relay (1.x)?** Import its backup once with version 2.0.0, which still has the importer, then update:

```bash
RELAY_VERSION=v2.0.0 bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh) --restore /root/relay-….tar.gz
relay update
```

Then remove the old version from its server with `relay uninstall-old`.

## Everyday use

```bash
relay status                 # running? where to open it? 3X-UI connection
relay update                 # download and install the newest release (goes back if it fails)
relay backup [FILE]          # save all data to one file (default /root/relay-backup-<date>.json)
relay restore FILE           # put a backup back
relay reset-password [USER]  # forgotten password
relay uninstall              # remove Relay completely (offers to save a backup first)
journalctl -u relay -n 100   # the service's own log
```

Running a newer `relay` program with `./relay install` also updates an existing installation. Your data stays.

## The activity log

Every action is one line in `/var/lib/relay/activity.log`, kept for 12 months by default (*Settings → Activity log*). Each line records:

| | |
|---|---|
| **Who and when** | the reseller or admin, the time, and the **IP address**. Actions made through Telegram show "telegram". |
| **What** | sign-ins (and failed attempts, with the reason), creating, editing, turning on or off, and deleting customers, viewing a customer's links, bulk changes, requests, plan and reseller changes, settings |
| **Which customer** | the customer's name, linked to its page |
| **Before → after** | every field that changed: data limit, end date, note, on/off, inbounds, subscription ID, UUID, password ("changed") |
| **Money side** | GB taken from the plan, GB given back, and the plan's balance afterwards |
| **Result** | done, refused (with 3X-UI's exact reason), failed, or partly done |
| **Flags** | "quick delete": a reseller deleted a customer within 24 hours of creating it |

Changes made directly in 3X-UI (data limit, end date, on/off) and customers deleted there are logged too.

Where to look:
- **Activity page:** filter by reseller, customer, kind of action, date range, text (including IP address), or "only problems". **Export CSV** gives the same filtered list as a spreadsheet for Excel.
- **A reseller's page → Activity:** week-by-week totals for the last 8 weeks, and their full timeline.
- **A customer's page:** its whole history.
- **Telegram:** the live feed (see below).

Resellers see only their own activity and what happened to their own customers.

![Activity log](docs/screenshots/activity.png)

## Telegram bot and daily backup

1. Create a bot with **@BotFather** and paste its token in *Settings → Telegram bot*. Turn the bot on.
2. Each person connects their own Telegram on the *Account* page, and picks what they want to hear about.
3. Choose the hour of the daily report and the time of the **daily backup** (server time). The backup file goes to the admin only.

**The admin can get:**
- a live feed of everything resellers do
- quick-delete warnings
- refused or failed changes
- requests with Approve and Decline buttons
- plans almost used up or ending
- customers or inbounds deleted in 3X-UI
- admin sign-ins and failed sign-ins
- the daily report
- the daily backup file

**Resellers can get:** news about their plan, answers to their requests, changes to their customers made in 3X-UI, finished bulk changes, and a daily summary.

**Commands:** `/status`, `/find name` (with Links, Turn on/off and Delete buttons), `/requests`, `/report`, `/sync`. The admin also has `/resellers` and `/backup`; resellers have `/customers` and `/request GB [days] [note]`.

## Plans, charges and refunds

- **Creating** a customer takes its data limit from the reseller's plan.
- **Raising** a limit takes the difference. **Lowering** it gives back the part not used yet.
- **Deleting** a customer whose time hasn't ended gives back its unused data. A customer whose time has ended, or that used all its data, gives back nothing. This applies to the reseller's own deletes and to the admin's.
- Only data the reseller **paid for** comes back. Data you added for free in 3X-UI is given up first.
- **Deleting a reseller** deletes their customers in 3X-UI too. No data goes anywhere, because the plan goes away with the reseller.
- A reseller has **one plan**. "Change this plan" adjusts its size or end date. "Start a new plan" replaces it, with nothing sold yet.
- When a plan ends, sales and changes stop until it is renewed. Customers keep working.
- **Suspending** a reseller signs them out and turns their customers off in 3X-UI. Lifting the suspension turns them back on.

## What Relay puts on a server

| Path | What it is |
|---|---|
| `/usr/local/bin/relay` | the program |
| `/var/lib/relay/data.json` | accounts, plans, customer ownership, settings |
| `/var/lib/relay/activity.log` | the activity log |
| `/var/lib/relay/backups/` | daily compressed copies of `data.json`, the last 7 days |
| `/etc/systemd/system/relay.service` | the service |
| user `relay` | the service runs as this user, not as root |
| one ufw rule | only if ufw was on during install |

`relay uninstall` removes all of it and checks that nothing is left. 3X-UI is never touched.

## Security

- The service runs as its own unprivileged user, under a strict systemd sandbox. It can only write to `/var/lib/relay`.
- Passwords are stored as Argon2id hashes. Sign-in is rate-limited per IP address and per account, and failed sign-ins are logged with their IP.
- Resellers may choose any password (even a short one) and are not forced to change it; the admin password needs at least 12 characters. Short reseller passwords are easier to guess, so the sign-in rate limits and the failed sign-in alerts matter.
- Sessions are random tokens that are never stored in plain form; they expire after 12 hours, or 1 hour of inactivity.
- Every form is protected against cross-site requests. Pages send strict security headers (Content Security Policy, no framing, no sniffing).
- The panel is invisible without the secret path. **Use HTTPS** (your certificate files) for public access: without it, passwords cross the internet unencrypted.
- `data.json`, its backups and the Telegram backup file contain password hashes, customer keys, and the 3X-UI and bot tokens. Keep them private.

## Limits worth knowing

- Relay shows customers from what it last read from 3X-UI, at most about a minute old while someone is using it. While 3X-UI is unreachable, pages show the last values, marked as such, and changes wait until it answers.
- Changes made directly in 3X-UI are noticed at the next read, and logged at that time. Relay doesn't watch 3X-UI in the background, so there is no "3X-UI is down" alert.
- If a change's answer is lost on the way back from 3X-UI, Relay reads 3X-UI again to see whether it happened. If 3X-UI can't be reached at all, nothing is charged; a change that still lands later shows up as "changed directly in 3X-UI".
- Changes made directly in 3X-UI are logged for data limit, end date and on/off, and only while Relay is running.
- A restart signs everyone out.

## Development

You need Go 1.24 or newer.

```bash
go test ./...        # all tests; a fake 3X-UI built from the 3X-UI 3.12 source is included
go run . demo        # demo panel with sample data on http://127.0.0.1:8095
```

Demo sign-ins: `admin` and `ali-shop`, password `A-long-test-password!`.

| Folder | What it is |
|---|---|
| `store/` | the data file: types, safe atomic saving |
| `activity/` | the activity log: writing, filtering, trimming |
| `xui/` | talking to 3X-UI's client API (3.12 and newer) |
| `core/` | the rules: plans, customers, charges and refunds, reading 3X-UI |
| `web/` | the panel: pages, sign-in, templates, CSS |
| `bot/` | the Telegram bot |
| `ops/` | install, update, backup, uninstall |
| `main.go` | the commands |

To release, put the new version in `VERSION` and push to `main`. GitHub Actions runs the tests, builds `relay-linux-amd64` and `relay-linux-arm64`, and publishes them.
