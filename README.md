# Relay — reseller panel for 3X-UI

[![Tests](https://github.com/mohammad1453/Relay-Panel/actions/workflows/ci.yml/badge.svg)](https://github.com/mohammad1453/Relay-Panel/actions/workflows/ci.yml)

Relay adds **resellers** to [3X-UI](https://github.com/MHSanaei/3x-ui). You give each reseller a plan (for example 500 GB until the end of the month) and the inbounds they may use. They sign in to their own panel and create, edit and delete customers; every sale comes out of their plan. 3X-UI keeps doing the VPN work.

Relay is **one program** and keeps everything in **one data file**. No Python, no database server, no web server to set up.

![Admin dashboard](docs/screenshots/admin-dashboard.png)

## Features

- **Resellers with one plan each:** data to sell, end date, allowed inbounds. Renew, change, suspend.
- **Customers:** data limit, fixed end date or "days from the first connection", note, one or more inbounds. Subscription link and per-inbound links with copy buttons.
- **Fair refunds:** when a customer whose service is still running is deleted (by the reseller or the admin), the data it did not use goes back to the reseller's plan. Expired customers give nothing back. Lowering a customer's limit gives back the unused part too.
- **Stays in step with 3X-UI** every 30 seconds: usage, online status, end dates. Customers or inbounds deleted in 3X-UI disappear from Relay too.
- **3X-UI wins** (or **Ask me first**): change a customer directly in 3X-UI and Relay copies it, free for the reseller, with Undo for 7 days.
- **Change many customers at once:** add, remove or move inbounds, or turn customers on or off, with a preview first.
- **Requests for more data** from resellers, approved with one click.
- **Telegram bot** for the admin and resellers: alerts with buttons, commands, a daily report, and a **daily backup file** sent to the admin.
- **Needs attention** page, readable **activity log**, light and dark theme, works on phones.

<p align="center"><img src="docs/screenshots/customers-phone.png" width="300" alt="Customers on a phone"></p>

## Install

On the server, as root:

```bash
bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh)
```

Or copy the `relay` program to the server yourself and run it:

```bash
chmod +x relay && ./relay install
```

The installer asks a few questions: the panel port, a secret web path, the server's IP, optional HTTPS certificate files, the 3X-UI address with its API token (or username and password), the subscription address, and the admin account. It tests the 3X-UI connection, opens the port in ufw if ufw is on, and prints the address to open, for example `http://203.0.113.5:2096/k3j9X2p/`.

Requirements: a Linux server with systemd (Debian or Ubuntu), x86_64 or arm64, and 3X-UI 2.x or newer. On 3X-UI 3.1 and newer every feature works; on 2.x and 3.0 each customer gets one inbound.

## Move to another server

All of Relay is one file. To move it:

1. On the old server make a backup: `relay backup` (or *Settings → Download backup*, or the daily file the Telegram bot sends you).
2. Copy that file and the `relay` program to the new server.
3. On the new server: `./relay install --restore relay-backup-….json` (a `.json.gz` from Telegram works too).

Resellers, plans, customers, requests, Telegram links and passwords come along. The installer asks for the 3X-UI address again, since it usually changes with the server. Then remove Relay from the old server with `relay uninstall`.

If Relay finds that most customers are missing in 3X-UI (usually because it is connected to the wrong 3X-UI), it keeps them and asks you instead of removing them.

**Coming from the old Python Relay (1.x)?** Import its backup once with version 2.0.0, which still has the importer, then update:

```bash
RELAY_VERSION=v2.0.0 bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh) --restore /root/relay-….tar.gz
relay update
```

Remove the old version from its server with `relay uninstall-old`.

## Everyday commands

```bash
relay status                 # running? where to open it? last sync
relay update                 # download and install the newest version (rolls back if it fails)
relay backup                 # save all data to /root/relay-backup-<date>.json
relay restore FILE           # put a backup back
relay reset-password [USER]  # forgotten password
relay uninstall              # remove Relay completely (asks to save a backup first)
journalctl -u relay -n 100   # logs
```

Running a newer `relay` program with `./relay install` also updates an existing installation.

## What Relay puts on a server

| Path | What it is |
|---|---|
| `/usr/local/bin/relay` | the program |
| `/var/lib/relay/data.json` | all data and settings |
| `/var/lib/relay/backups/` | daily backups, the last 7 days |
| `/etc/systemd/system/relay.service` | the service |
| user `relay` | the service runs as this user, not root |
| one ufw rule | only if ufw was on during install |

`relay uninstall` removes all of it. 3X-UI is never touched.

## Telegram bot and daily backup

1. Create a bot with **@BotFather** and paste its token in *Settings → Telegram bot*. Turn the bot on.
2. Each person connects their own Telegram on the *Account* page.
3. Choose the time of the daily report and of the **daily backup** (server time). The backup file goes to the admin only.

The backup file contains password hashes, customer keys and the 3X-UI and bot tokens. Keep your Telegram account safe.

## Development

Go 1.24 or newer.

```bash
go test ./...                 # all tests (a fake 3X-UI is built in)
go run . demo                 # demo panel with sample data on http://127.0.0.1:8095
```

Demo sign-ins: `admin` and `ali-shop`, password `A-long-test-password!`.

| Folder | What it is |
|---|---|
| `store/` | the data file: types, safe saving |
| `xui/` | talking to 3X-UI (client API and classic API) |
| `core/` | the rules: plans, customers, refunds, sync with 3X-UI |
| `web/` | the panel: pages, sign-in, templates, CSS |
| `bot/` | the Telegram bot |
| `ops/` | install, update, backup, uninstall |
| `main.go` | the commands |

Releases: put the new version in `VERSION` and push to `main`; GitHub Actions tests, builds `relay-linux-amd64` and `relay-linux-arm64`, and publishes them.
