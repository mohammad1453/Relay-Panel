# Changelog

All notable changes to Relay are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and Relay uses
[Semantic Versioning](https://semver.org/). To release, put the new version in `VERSION` and push to `main`.

## [Unreleased]

## [3.2.0] - 2026-12-17

### Changed
- **Event-based sync.** Relay no longer reads 3X-UI in the background. It reads only when something happens: Relay starts, someone opens a page with customers and the data is more than a minute old, someone presses **Sync now** or sends a Telegram command, and at the daily report and backup hour. Many pages opened at once share one read. A page waits up to 2 seconds for the read; if 3X-UI is slower it shows the last data and reloads itself once. When nobody uses Relay, nothing is sent to 3X-UI.
- **3X-UI 3.12 or newer is required.** Support for older versions (the classic API, one inbound per customer, and the fallbacks for missing endpoints) is removed. An older 3X-UI is refused with a clear message.
- A **Sync now** button on the customer list.

### Removed
- Pages no longer update their numbers every 10 seconds; press Sync now or reload.
- The Telegram alert "3X-UI unreachable and back again".

## [3.1.0] - 2026-12-06

### Changed
- Customer time is now **days and hours** instead of a date picker, with quick buttons from 1 day to 365 days and test buttons for 1, 3, 6 and 12 hours. A line under the fields shows exactly when the service will end.
- Editing a customer offers **Keep as it is** (the default), **Set new time** (from now) or **Add time** (to what is left). "Start at the first connection" on a customer who already connected now means "from now" instead of showing an error.
- More quick data amounts: a 500 MB test, and 1 to 200 GB.
- Customer and reseller lists have **action icons on every row**, like 3X-UI: links, edit, details and delete for customers; edit, customers, plan, activity and delete for resellers; and an on/off switch (for resellers it suspends them).
- **Change many**: tick exactly which customers are changed, with a search box and "select all shown". New action: **Add time**.
- Resellers may use **any password** and are no longer asked to change it at the first sign-in. The admin password still needs 12 characters.
- The dashboard shows short one-line activity; the full details stay on the Activity page.

- **QR codes** for the subscription link and every single config, and a QR icon on each customer row.
- **Copy the subscription link** straight from the customer row.
- **Reset usage** (row icon and customer page), like 3X-UI's "reset traffic". The data already used, at most the limit, is taken from the reseller's plan, because the customer can use the whole limit again. It is refused for customers whose time has ended (add time first).
- **Add data** in Change many, charged to each reseller's plan; the preview shows the total per reseller and warns when a plan is short.
- **Last online** on every customer ("Seen 25 minutes ago", "Never connected"), from 3X-UI and from Relay's own 10-second reads.

### Fixed
- On phones, a reseller's Plan and Activity tabs no longer scroll the whole page sideways; activity details no longer break into narrow columns; the filter tabs show that they scroll.
- At tablet width the customer list no longer runs off the screen.
- The subscription link box on a customer's page is no longer cut off.

## [3.0.0] - 2026-12-05

Relay is rebuilt around one rule: **3X-UI is the only source of truth for customers.**

### Changed
- Relay no longer keeps its own copy of each customer's settings. To change a customer it reads that one client from 3X-UI, changes only what the person changed, sends it, and reads it back. Edits can no longer be refused by Relay ("changed in 3X-UI", "still being updated"); whether a customer is online makes no difference. The only error is 3X-UI's own, shown word for word.
- Usage and online status are read from 3X-UI every 10 seconds in one small request (3X-UI's traffic snapshot, 3.12 and newer; older versions get the full read every 10 seconds). Limits, end dates and clients added or deleted are read every minute, or right away when 3X-UI reports a change. All of it is kept in memory only.
- Pages update by themselves every 10 seconds while open (usage, online, status, sync time), without reloading and without keeping a forgotten session alive. The data file holds accounts, plans, customer ownership and settings, and is written only when someone does something.
- Charges and refunds follow what 3X-UI really has after a change. If 3X-UI can't be reached, nothing is charged.
- Changes made directly in 3X-UI simply show up (free for the reseller) and are logged.
- 3X-UI 3.12 and newer: one client is read with one small request instead of the whole list.
- "Needs attention" is now **Requests**.

### Added
- **Detailed activity log** in its own file (`/var/lib/relay/activity.log`, kept 12 months by default, adjustable). Every line records who, when, the IP address, the customer, every field changed (before → after), the GB charged or given back, the plan's balance afterwards, and the result (done, refused with 3X-UI's reason, failed, partly done). It covers sign-ins and failed sign-ins, viewing a customer's links, and changes made in 3X-UI.
- Activity page filters: reseller, customer, kind, date range, text or IP, only problems. **CSV export.**
- A reseller's page shows week-by-week totals for the last 8 weeks (created, deleted, sold, returned, refused, sign-ins, failed sign-ins) and their full timeline.
- Telegram: a live feed of everything resellers do, a warning when a reseller deletes a customer within 24 hours of creating it, and alerts for refused changes and failed sign-ins. The daily report counts quick deletes and refused changes.
- Turn a customer on or off from its page.

### Removed
- "Ask me first" mode, Undo of changes made in 3X-UI, and the "Updating / Mark as done / Cancel" states.

## [2.1.0] - 2026-12-05

### Fixed
- Edits did not reach 3X-UI. 3X-UI's client list gives `allowedIPs` as text but wants a list when a client is changed; Relay sent the text back and 3X-UI refused every edit of a customer that had been synced once. Relay now sends only the fields 3X-UI accepts, with the right types. Customers stuck in "Updating" from 2.0.0 are sorted out by the first syncs after the update.
- When 3X-UI refuses a change, the page says so right away with 3X-UI's own reason, and nothing is charged, instead of "confirming…" and quietly going back later.
- A change 3X-UI stores a little differently than it was sent (it fills in fields) is now recorded, instead of staying "Updating" forever.
- Editing a customer that was just changed in 3X-UI: with "3X-UI wins", Relay takes those values and asks to save again, instead of an error.
- Saving a customer without changing the data limit no longer changes it slightly (the form shows it rounded).
- Pages were slow, up to 20 seconds, while 3X-UI was slow or down: Relay held a lock while waiting for 3X-UI. It no longer waits for 3X-UI on pages that only show data.
- In "Ask me first" mode, the Telegram bot would repeat the alert about a waiting customer every minute.
- A failed write of the data file was not tried again.
- "Sync now" while a sync was running showed an error; it now waits for that sync.

### Changed
- Faster panel: the data file is written outside the lock pages use, only when something changed, and usage and online status at most once a minute. Pages and files are sent compressed, and the browser keeps CSS and JavaScript cached. Classic 3X-UI panels are read once per sync instead of twice.
- Backups and Telegram uploads run apart from the sync.

### Removed
- The importer for the old Python version (1.x). Use 2.0.0 once to import old data, then update. The program is about 6 MB smaller.

## [2.0.0] - 2026-12-02

Relay is rewritten as one Go program with one JSON data file. Screens and rules stay the same unless listed here.

### Added
- Deleting a customer whose service is still running (by the reseller or the admin) returns the unused data to the reseller's plan. Expired customers return nothing; deleting a reseller returns nothing.
- `relay install --restore FILE` moves Relay to a new server: it takes a backup of this version, or the old version's `relay-….tar.gz` backup or `app.db`.
- The Telegram bot sends the admin a backup file every day at a chosen time (server time). *Settings → Download backup* and *Send backup to my Telegram now* too.
- `relay uninstall` removes everything: service, program, data, the `relay` user and the ufw rule (it offers to save a backup first). `relay uninstall-old` removes the old Python version.
- `relay update` downloads, checks and installs the newest release, and goes back to the old program if the new one does not start.
- Daily local backups in `/var/lib/relay/backups` (last 7 days).
- When most customers suddenly go missing in 3X-UI (usually: connected to the wrong 3X-UI after a move), Relay keeps them and asks the admin instead of removing them.
- New, calmer design; tables turn into cards on phones.

### Changed
- One plan per reseller: "Start a new plan" replaces it; refunds go to it.
- The panel serves `http(s)://IP:PORT/secret-path/` itself; HTTPS uses your certificate files. No Nginx setup.
- Sessions live in memory: a restart signs everyone out.
- Customers deleted in 3X-UI are removed from Relay (no "Removed" list); their history stays in the activity log.

### Removed
- Telegram proxy and custom API address (the server is outside Iran now).
- Python, pip, virtual environment, SQLite database and the Nginx helper.
- The old activity log is not imported; the old backup file still has it.

## [1.2.1] - 2026-11-19

### Fixed
- Show the confirmed expiration date immediately after editing a customer.
- Preserve the exact expiration when editing other fields, and explain when
  an active first-use package must be edited using its fixed expiration date.

## [1.2.0] - 2026-10-28

### Added
- **3X-UI wins** (new default, Settings → Changes made in 3X-UI). When you
  change a customer directly in 3X-UI, Relay copies the new values right away
  instead of pausing the customer. It is free for the reseller: extra data is
  a gift and is never refunded into their plan, even if they shrink the
  customer later. You see what changed on the customer page and in Telegram,
  with an **Undo** button for 7 days. The reseller gets a message too, with
  the new link when it changed. **Ask me first** keeps the old behaviour.
- **Unlock sales** button on Needs attention after a backup restore, a banner
  on every page while sales are paused, and a Telegram alert.

### Fixed
- An update that failed and rolled back by itself paused all sales ("Sales
  are paused after a backup restore") and only a command-line tool could
  unlock them. The rollback now restores a copy taken with Relay stopped, so
  nothing can be missing and sales stay open. The same applies when a
  restore fails and rolls back.

## [1.1.2] - 2026-10-28

### Fixed
- Updating failed on servers that cannot reach pypi.org (for example in Iran)
  with "Temporary failure in name resolution" for `files.pythonhosted.org`.
  Releases now include the Python packages Relay needs, and updates install
  them without internet when nothing compiled has changed.
- The health check after an update no longer goes through a download proxy
  set in the environment.

### Added
- `--proxy http://HOST:PORT` option for the online installer, to download
  through a 3X-UI `mixed`/`http` inbound. A clear hint is shown when packages
  cannot be downloaded.

## [1.1.1] - 2026-10-27

### Added
- **Telegram API address** setting for servers where Telegram is blocked:
  point the bot at your own relay, such as a Cloudflare Worker. The Worker
  code is in `deploy/telegram-worker.js`.
- Guide for servers in Iran and other blocked countries in
  `docs/TELEGRAM.md`: a private proxy inbound in 3X-UI routed through your
  foreign server, or a Cloudflare Worker, with test commands for each.

## [1.1.0] - 2026-10-26

Update in place with the online installer; the database is upgraded to schema 5
automatically. The bot is off until you turn it on in **Settings**.

### Added
- **Telegram bot.** Admins and resellers connect their own Telegram account
  from **Account → Connect Telegram** and choose which messages they get.
  - Admin alerts with buttons: customers changed in 3X-UI (**Accept 3X-UI
    values** / **Remove**), stuck or failed changes (**Check again**), requests
    for more data (**Approve** / **Decline**), 3X-UI unreachable and back,
    reseller plans at 90% or ending, customers and inbounds deleted in 3X-UI,
    bulk changes finished, optional sales and sign-in alerts, daily report.
  - Reseller alerts: plan almost used up, ending, renewed; answers to requests;
    customers deleted in 3X-UI; daily summary of customers expiring or out of data.
  - Commands: `/status`, `/attention`, `/requests`, `/find`, `/customers`,
    `/resellers`, `/request`, `/report`, `/sync`, `/help`. `/find` shows each
    customer with **Turn on/off**, **Links** and **Remove** (asks first) buttons.
  - Messages that fail to send are retried; repeated alerts are sent only once.
  - Optional proxy (`socks5://`, `http://`) for servers where Telegram is blocked.
- **Requests for more data.** Resellers press **Request more data** on their
  dashboard (or `/request 50 30` in the bot). The admin sees it under **Needs
  attention** and in Telegram, can change the amount and days, and approves or
  declines with an optional answer. Approving adds to the current plan, or
  starts a new one when the old plan has ended.

## [1.0.0] - 2026-10-26

First stable release. Update an existing 0.1.0 install in place with the online
installer or `update.sh`; data and settings are kept and the database is upgraded
to schema 3 automatically.

### Added
- Works with every 3X-UI version from 2.x to the newest 3.x instead of only
  3.8.5. Relay detects the panel's API: the client API on 3.1 and newer, the
  classic inbound API on 2.x and 3.0 (one inbound per customer there). Tested
  against real v2.9.4, v3.0.2, v3.1.0 and v3.11.0 panels. The dashboard and
  `status.sh` show the detected version and mode.
- The admin can create customers directly. They have no plan limit, can use
  every inbound, and appear in 3X-UI with the group `RelayPanel`.
- Change many customers at once: select customers on the list (or take
  every customer matching the filters) and add, remove or move inbounds, or
  turn them on or off. A preview shows who changes and who is skipped and
  why; the changes then run in the background with a progress page. The
  admin's Inbounds page has "Add to customers" / "Remove from customers"
  shortcuts. Available to the admin and to resellers (their own customers
  and permitted inbounds only).
- Settings page for the admin: set the subscription address (for example
  `https://sub.example.com/i/`, or with `{subId}` inside). Without it, no
  subscription link is shown.
- Connection links are titled "inbound name · customer name" (with the
  server address underneath) instead of the raw encoded remark, and the
  subscription link is always shown first.
- One-line online installer and updater (`install-online.sh`) that downloads a
  published GitHub release and checks its SHA-256.
- Version number shown in the panel, `/healthz` and `status.sh`; GitHub Actions
  build and publish releases from version tags.
- **Needs attention** page for the admin: plain explanations and safe actions
  (Check again, Send again, Mark as done, Accept 3X-UI values, Remove customer)
  with a field-by-field comparison of changes made directly in 3X-UI.
- Delete a reseller together with all of its customers.
- **Activity** page with readable sentences, filters and per-reseller view.
- **Sync now** button and a sync status indicator for admins and resellers.
- `XUI_SUB_URL` setting for the public subscription link.

### Changed
- New interface in the style of 3X-UI: dark and light themes, mobile layout,
  usage bars, filter chips and quick-pick buttons.
- English only; the Persian interface and language switch were removed.
- Errors are shown on the same page, next to the field that caused them, and
  forms keep what was typed. Inline "click again to confirm" replaces pop-ups.
- Sync with 3X-UI every 30 seconds (was 120), quick re-checks every 10 seconds
  for customers being set up, and back-off while 3X-UI is unreachable.
- The installer accepts the 3X-UI address as you open it in the browser. When
  3X-UI runs on the same VPS over plain HTTP, Relay automatically connects to it
  on `127.0.0.1` and keeps the public host for customer links.

### Fixed
- Inbounds deleted in 3X-UI were never removed from Relay.
- Customers showed as unavailable after one of their inbounds was deleted in 3X-UI,
  and then could not be edited or deleted.
- A customer deleted in 3X-UI while still being set up stayed in Relay forever.
- Changes waiting on a 3X-UI node could stay pending forever.
- Deleted customers blocked their name, subscription ID and UUID from reuse.
- Filter, paging and tab links broke when Relay runs under a web path.
- The background sync and a manual sync could run at the same time.

### Security
- Logout now ends the server session when a web path is configured.
- Login rate limits apply per visitor behind the Nginx proxy, and a few wrong
  passwords can no longer lock the admin out for everyone.
- Public HTTP mode keeps all production configuration checks.
- Anonymous requests can no longer grow the database without limit.
- Removed a hard-coded third-party subscription domain.

## [0.1.0] - 2026-10-14

Initial public version.

[Unreleased]: https://github.com/mohammad1453/Relay-Panel/compare/v1.2.1...HEAD
[1.2.1]: https://github.com/mohammad1453/Relay-Panel/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/mohammad1453/Relay-Panel/compare/v1.1.2...v1.2.0
[1.1.2]: https://github.com/mohammad1453/Relay-Panel/compare/v1.1.1...v1.1.2
[1.1.1]: https://github.com/mohammad1453/Relay-Panel/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/mohammad1453/Relay-Panel/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/mohammad1453/Relay-Panel/releases/tag/v1.0.0
[0.1.0]: https://github.com/mohammad1453/Relay-Panel/commit/3ce308d
