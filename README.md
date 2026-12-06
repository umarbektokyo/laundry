<p align="center"><img src="web/icons/apple-touch-icon.png" width="96" alt=""></p>

# Laundry bot

A small helper for the DUWO laundry site (duwo.multiposs.nl). It shows free washer and dryer slots on one simple page and books the slots you want the moment they open, before other people's bots get them.

It's a single Go program that uses only the standard library. It runs in a Docker image of about 10 MB.

- **Week grid:** every hour for washer or dryer on the days you can book. Click an hour to book it; click a booking to cancel it. A cancel can be undone from the status bar.
- **Auto-book rules:** for example, "washer every Sat and Sun, 10:00, else 11:00, else 12:00". The site lets you book at most 2 days ahead, so a new day opens at midnight. At 23:59 the bot logs in and warms up. It starts trying 2 s before midnight and retries every 150 ms until it has a slot.
- **Cancellations:** every 10 minutes it also checks days that are already open, and grabs a wanted slot if someone cancels it.
- **Balance and bookings:** it shows your credit and upcoming bookings. Booking and cancelling are free; you only pay when you start a machine.
- **Access code** (header button, or <kbd>Q</kbd>): the QR code that opens the laundry room and starts machines, drawn by this page. Your friend doesn't need the DUWO site at the machine, so the bot and their phone stop logging each other out. The bot reads the code from the site once and keeps it. **Reload from site** reads it again, for example after a new code was generated there.
- **Phone notifications** through [ntfy](https://ntfy.sh): when the bot books a slot, loses a race, or can't log in. Also a reminder 15 min before each booking, and a warning once when the balance drops under €4.
- **Preferences** (gear icon, or <kbd>,</kbd>): every setting can be changed in the page and takes effect immediately, without a restart.

## Quick start

```bash
cp .env.example .env              # optional: you can also fill everything in from the page
docker compose up -d --build
```

Open http://localhost:8080 (or the server's address). If `UI_PASSWORD` is set, log in with it. Then go to **Preferences › Laundry account**, enter the DUWO email and password, click **Test login**, and click **Save**.

The bot must be running at midnight to book the new day, so host it on something that is always on: a Raspberry Pi, a home server or a small VPS, not a laptop that sleeps.

## Logging in

There are two separate logins, and they work differently.

**1. This page (`UI_PASSWORD`).** You type the password once per device. Each device then stays logged in as long as it opens the page at least once every 90 days, because every visit renews the cookie (a "sliding" session). To add a phone without typing the password, go to **Preferences › This page › Log in another device** on a device that is already logged in. That makes a link that works once, within 10 minutes. Changing the page password logs every device out. Scripts can use basic auth: `curl -u x:<password> …/api/status`. With no page password set, anyone who can reach the page can use it.

**2. The laundry site (`LAUNDRY_EMAIL` / `LAUNDRY_PASSWORD`).** The site allows **one login at a time per account**, so when the bot logs in, any phone or browser using that account is logged out, and the other way round. To keep this rare, the bot logs in only when it has work to do:
- the midnight run,
- a cancellation check, and only while some rule is still unfulfilled (`WATCH_EVERY`, which can be turned off),
- or when someone uses this page.

The status card at the top of **Preferences › Laundry account** shows whether the bot is logged in right now and why the last login failed, if it did. Saved passwords are never sent back to the page: an empty password field means "keep the saved one".

## Settings

You can set these in **Preferences** (stored in `data/settings.json`) or in `.env`. A value saved in the page overrides `.env`, and **Reset** in Preferences goes back to the `.env` value or the default. Each row shows where its current value comes from. Changing a password or token in the page requires the current page password.

| key | default | what |
|---|---|---|
| `LAUNDRY_EMAIL`, `LAUNDRY_PASSWORD` | – | DUWO laundry account |
| `UI_PASSWORD` | – | password for this page |
| `OPEN_TIME` | `00:00:00` | when a new booking day opens (site time) |
| `DAYS_AHEAD` | `2` | how many days ahead the site allows booking |
| `TZ_SITE` | `Europe/Amsterdam` | the site's time zone |
| `PREWARM` | `60s` | log in and warm up this long before `OPEN_TIME` |
| `SNIPE_LEAD` | `2s` | start trying this long before `OPEN_TIME` |
| `SNIPE_WINDOW` | `90s` | keep trying this long after it |
| `SNIPE_POLL` | `150ms` | pause between tries |
| `WATCH_EVERY` | `10m` | how often to look for cancelled slots; `0` turns it off |
| `NTFY_URL`, `NTFY_TOKEN` | – | ntfy topic URL (empty = no notifications) and an optional access token |
| `REMIND_BEFORE` | `15m` | push this long before a booking starts; `0` = off |
| `LOW_BALANCE` | `4.00` | push once when the balance drops under this many euros; `0` = off |

`WIN_NOTES` lives only in `.env`, never in Preferences, so nobody can read it before winning the hidden fish game (tap the washer icon). Separate several notes with `|`, and one is picked at random. The page only receives a note at the moment of winning. Restart the container after changing it.

These can only be set in `.env` or docker-compose, because the program needs them at startup: `LISTEN` (`:8080`), `DATA_DIR` (`/data` in Docker), `LAUNDRY_URL`, `DEMO`, and `PORT` (the host port in docker-compose).

### Notifications

In **Preferences › Notifications**, click **New random topic**, then **Save**. Install the free ntfy app, tap **+**, and subscribe to the topic name shown. **Send test notification** checks that it works.

Reminders cover bookings the bot made and any it saw while this page was open. A booking cancelled on the DUWO site is only forgotten the next time the page loads the bookings, because checking on its own would log your phone out. The balance is checked whenever the bot sees it: when the page loads, and right after the bot books something. Anyone who knows a topic name on ntfy.sh can read it, which is why the topic is random. For privacy, use your own ntfy server with a token.

## Data and backups

Everything lives in the `laundry-data` volume (`./data` when run without Docker):
- `state.json`: rules, which days are already booked, the activity log, known bookings (for reminders), the machine access code, and simple visit counts per device type (shown under Preferences › This page on Apple devices only). Anyone with the code can open the laundry room as you.
- `settings.json`: settings changed in the page, including passwords in plain text, so keep the volume private.

`.env` and `data/` are git-ignored and docker-ignored.

## Development

```bash
DEMO=1 go run .          # built-in fake laundry site, no account needed → http://localhost:8080
go test ./...
go vet ./...
```

| file | what |
|---|---|
| `main.go` | wiring and startup |
| `client.go` | the one logged-in session on the laundry site: login, slots, book, cancel, account |
| `parse.go` | reads the site's HTML (regexes, tested against saved real responses) |
| `scheduler.go` | midnight run and cancellation watch |
| `store.go` | JSON state: rules, done days, activity log |
| `settings.go`, `settings_api.go` | settings with page › env › default precedence, validation, live apply |
| `auth.go` | page login: signed sliding cookie, one-time device links, lockout |
| `notify.go` | ntfy |
| `qr.go` | small QR code encoder (byte mode, level M, versions 1–10), checked against a real decoder |
| `demo.go` | fake site for `DEMO=1` |
| `web/` | the page (`index.html`), the login page and the icons, all embedded in the binary |

### How it talks to the site

| step | request |
|---|---|
| login | `POST /login/submit.php` (`UserInput`, `PwdInput`), follow the JS redirect to `/StartSite.php?ID=…`, then open `/findmachinetypes.php` (it puts the location in the session) |
| slots | `GET /FindAvailableFromMachineType.php?ObjectMachineTypeID=45` (washer) or `46` (dryer) `&Start_Date=dd-mm-yyyy` |
| book | `GET /AnnouncmentBooking.php?value=24\|YYYY-MM-DD\|HH:00:00\|HH:59`, then `/ConfirmCreateBooking.php?value=…`, then `/CreateBooking.php?value=…`; afterwards it re-reads the slots to check |
| cancel | `GET /AnnouncmentBooking.php?ResNr=<id>`, then `/DeleteBooking.php`; afterwards it re-reads the bookings to check |
| bookings | `GET /BookingOverview.php` |
| balance | `GET /main.php?page=home` (`#LblUserCredits`) |
| access code | `GET /GenUserQrcode.php` (`data-qrtext`). Never `?GenNew=TRUE`, which would replace the code |

The server keeps the selected machine and booking in the session, so each "select, then act" pair runs under one lock. If someone logs in elsewhere between the two steps, the pair is redone.
