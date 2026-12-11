# TLMSC - Telegram Music Search & Downloader

A lightweight Go service ("Crate") that searches for albums on Qobuz and Deezer, downloads them via streamrip, and imports them into your beets library. It serves a JSON API and, optionally, a Telegram bot; both use the same tool layer and the same job queue, which is kept in SQLite.

## Features

- 🔍 **Album Search** - Search Qobuz and Deezer with pagination (10 results/page, up to 50 total)
- ⬇️ **Streamlined Downloads** - Direct download to staging folder via `rip id`
- 🔄 **Automatic Fallback** - If Qobuz fails, automatically retries with Deezer
- 📱 **Telegram Integration** - Inline keyboards, pagination, real-time logging
- 📦 **Beets Import** - Import staged albums to your beets library with `/import`, with automatic cleanup
- 🐳 **Docker-Ready** - Simple Docker Compose setup for quick deployment
- 🔐 **Environment-Based Config** - Credentials via env vars (no hardcoding)
- 🗄️ **Persistent Jobs** - Requests live in SQLite; interrupted jobs resume on restart
- 🌐 **JSON API** - Search, request, list and cancel jobs over HTTP (see [API](#api))
- 🤖 **MCP** - The same tools for agents at `/mcp` (see [Use from agents](#use-from-agents))
- 📚 **Navidrome** - Marks albums already in the library, and asks Navidrome to rescan after each import
- 📥 **Inbox** - New releases, weekly picks and friends' favourites from ListenBrainz, one tap to get (see [Inbox](#inbox))

## Architecture

```
┌─────────────────────────────────────────┐
│         TLMSC Container                 │
│  (Telegram Bot + Streamrip + Beets)     │
│                                         │
│  ✓ Telegram bot (/start, /search)      │
│  ✓ Album search (Qobuz + Deezer)       │
│  ✓ Download to staging                 │
│  ✓ Beets import (/import)             │
│  ✓ Completion logging                  │
└────────────┬────────────┬─────────────┘
             │            │
             ▼            ▼ (beets move)
        /data/staging/    /mnt/seagate/music/
```

## Prerequisites

### Container
- Docker & Docker Compose
- Telegram Bot Token (get from @BotFather)
- Qobuz or Deezer account credentials


## Quick Start

### 1. Setup

```bash
# Clone and setup
git clone https://github.com/YOUR_USERNAME/tlmsc.git
cd tlmsc
cp .env.example .env
```

### 2. Configure Credentials

Edit `.env` with your credentials:

```env
TELEGRAM_BOT_TOKEN=your_token_here
TELEGRAM_ALLOWED_IDS=your_numeric_user_id
QOBUZ_EMAIL=your_email@example.com
QOBUZ_PASSWORD=your_token_or_password
DEEZER_ARL=your_arl_token_here
DEBUG=true
```

**Getting Credentials:**
- **Telegram:** Message @BotFather on Telegram
- **Qobuz:** MD5 hash of your password (or token if pre-hashed)
- **Deezer:** Your browser cookie `arl` token

### 3. Start the Bot

```bash
docker compose up -d
```

Logs should show:
```
🎵 TLMSC Entrypoint - Initializing...
✅ Streamrip configuration generated
🚀 Starting TLMSC bot...
Bot @yourbot started successfully
```

### 4. Use the Bot

In Telegram:

```
/start                          - Welcome message
/search kiss                    - Search for albums (pagination ready)
/queue                          - Show download status
/import                         - Import staged albums to beets library
```

Select an album → bot downloads to `/data/staging`

## Usage

### Telegram Commands

| Command | Example | Result |
|---------|---------|--------|
| `/start` | `/start` | Welcome message with available commands |
| `/search` | `/search pez los orfebres` | Search results with 10-per-page pagination |
| `/queue` | `/queue` | Show currently downloading album |
| `/import` | `/import` | Import all staged albums to beets library and clean up |

### Download Flow

1. User sends `/search album_name`
2. Bot searches Qobuz first, then Deezer if needed
3. Results shown with pagination (10 per page)
4. User clicks album button to download
5. Bot: `[download] Completed: Album Title`
6. User sends `/import` to import staged albums into beets library
7. Beets moves files to the music library, bot cleans up empty staging folders

### Automatic Retry

If Qobuz download fails:
- Automatically retries with Deezer
- User sees seamless experience
- If both fail, user is notified

## Configuration

### Environment Variables

```env
# Optional: without it the Telegram bot does not run and Crate is API-only.
TELEGRAM_BOT_TOKEN=your_bot_token
# Required when TELEGRAM_BOT_TOKEN is set: comma-separated Telegram user ids
# allowed to command the bot. The bot refuses to start without it — it can run
# in a shared group, where "no list" means everyone in the group can write to
# your music library.
TELEGRAM_ALLOWED_IDS=123456789

# Crate (defaults shown)
CRATE_DB_PATH=/data/crate/crate.db   # SQLite job store; put it on a persistent volume
CRATE_ADDR=:8080                     # HTTP API listen address
CRATE_TOKEN=                         # if set, /api/* and /mcp require "Authorization: Bearer <token>"
                                     # and the web UI asks for it once at /login;
                                     # if empty all three are open (a warning is logged)

# Navidrome (optional). All three must be set, otherwise the library check
# always says "not in library" and the post-import rescan is skipped.
NAVIDROME_URL=http://navidrome:4533
NAVIDROME_USER=crate
NAVIDROME_PASSWORD=secret

# Soulseek through slskd (optional; see "Soulseek (slskd)" below). The first
# three must all be set, otherwise every album comes from Deezer.
SLSKD_URL=http://slskd:5030
SLSKD_API_KEY=a-key-from-slskd-web.authentication.api_keys
SLSKD_DOWNLOADS_PATH=/data/slskd/downloads   # slskd's downloads dir, as Crate sees it
SLSKD_TIMEOUT=20m                            # a transfer unfinished by then falls back to Deezer
SLSKD_SEARCH_WAIT=60s                        # a search still running by then is stopped and read as it is

# ListenBrainz inbox (optional; see "Inbox" below). Empty user = off.
LISTENBRAINZ_USER=your_listenbrainz_name
LISTENBRAINZ_TOKEN=                  # secret; optional, the data read is public
LISTENBRAINZ_FOLLOW=contre95         # comma-separated users whose week you want to see
LISTENBRAINZ_AUTO_PER_DAY=5          # fresh releases fetched without asking, per 24 h; 0 = never

# Streamrip Credentials
QOBUZ_EMAIL=user@example.com
QOBUZ_PASSWORD=md5_hash_or_token
DEEZER_ARL=arl_token

# Web Push (optional). All three must be set, otherwise push is off: no
# notifications toggle in the UI, and one "[push] ... disabled" log line.
VAPID_PUBLIC_KEY=                    # base64url, 65-byte uncompressed P-256 point
VAPID_PRIVATE_KEY=                   # base64url, 32-byte raw P-256 scalar (a secret)
VAPID_SUBJECT=mailto:you@example.com # or an https: URL; push services may use it to reach you

# Ask (optional). URL and key must both be set, otherwise the Ask tab is
# hidden and one "[ask] ... disabled" log line says so. See "Ask" below.
MERIDIAN_URL=                        # e.g. http://meridian-service.meridian.svc.cluster.local:3456
MERIDIAN_API_KEY=                    # sent as x-api-key; a secret, never logged
ASK_MODEL=claude-haiku-4-5
ASK_MAX_TOKENS=1024                  # per reply

# Optional (defaults shown)
STAGING_PATH=/data/staging
BEETSDIR=/home/char/.config/beets
DEBUG=false
```

## Web UI

Open `CRATE_ADDR` in a browser (e.g. https://crate.charlei.lat). Search by
artist or title, or paste a Deezer album link (`https://www.deezer.com/album/302127`)
to go straight to that album; each card shows the cover, year, track count and
source, and either "In library" or **Get**. An album the library holds only
under another edition's name (Navidrome's "Perfecth (24 bits)" for Deezer's
"Perfecth") shows "In library (another edition)": names match ignoring case,
accents, punctuation and featured artists, and failing that with trailing
qualifiers like "(Deluxe Edition)" or " - 2011 Remaster" dropped.

One view shows at a time: Search, Inbox, Queue and Ask, from a rail on the
left on a wide screen and a tab bar at the bottom on a phone. Each has its
own URL (`/` or `/search?q=…`, `/inbox`, `/queue`, `/ask`), so Back and a
reload land on the same view. The queue is a list in three sections: Active
(its rows refresh every 3 s while something is queued, downloading or
importing), Failed (the first sentence of why, with the full text under
"details", and Retry import) and Recent (the last 20 done). "Clear finished"
hides done and failed jobs from this browser's view (a cookie; nothing is
deleted). On an iPhone, Share → Add to Home Screen installs it as a
standalone app.

Static files are linked with a content hash (`/static/app.css?v=…`), so a
new build reaches browsers and the home-screen app at once; the pages
themselves are never cached, and the service worker caches nothing.

To look at the UI without any outside service, `go run ./cmd/preview` serves
it at http://127.0.0.1:8090 over fake data (30 search results, 30 inbox
items, a queue in every state, a degraded and a down source, and Ask with a
canned model). `/ask?demo=<question>` asks on load, for screenshots.

With `CRATE_TOKEN` set, `/login` asks for the token once and sets an HttpOnly,
Secure, SameSite=Lax cookie for 180 days. The cookie holds an expiry and an
HMAC keyed by the token, never the token itself, so changing the token signs
everyone out. The cookie only opens the UI, not `/api/*` (except the push
subscription routes, below). Form posts from
another site are refused (Go's `http.CrossOriginProtection`: `Sec-Fetch-Site`
or `Origin` must be same-origin). Because the cookie is `Secure`, sign-in
needs https (or `localhost`).

htmx 2.0.11 is vendored in `internal/web/static/` (0BSD); there is no
JavaScript build.

### Push notifications

With the three `VAPID_*` variables set, the queue panel gets a **Notify me**
toggle. It registers a service worker (`/sw.js`, root scope), asks for
permission, subscribes with the VAPID public key and posts the subscription
to `POST /api/push/subscribe` (`DELETE /api/push/subscribe` or
`POST /api/push/unsubscribe` with `{"endpoint"}` undoes it). These two routes
take the web session cookie as well as the bearer token, and refuse
cross-site posts. Subscriptions live in SQLite (`push_subscriptions`); one
the push service answers 404 or 410 for is deleted.

Crate then sends:

- **album imported**: "Artist – Title", "in your library", with the cover;
- **job failed**: "Failed: Artist – Title" and the reason, truncated;
- **source down**: "Deezer is not working" and the health check's message
  (see [Source health](#source-health)), once per outage until the source is
  ok again.

Tapping a notification opens Crate. Messages are encrypted per RFC 8291
(aes128gcm) and signed with a VAPID JWT per RFC 8292, with the standard
library only; they are kept by the push service for a day (`TTL: 86400`).

Generate a key pair once and keep it (a new pair invalidates every existing
subscription; the private key is a secret):

```bash
go run ./cmd/bot -gen-vapid
# or, from the image, without credentials or rip:
docker run --rm --entrypoint /app/tlmsc-bot ghcr.io/cargaona/tlmsc:latest -gen-vapid
```

It prints `VAPID_PUBLIC_KEY=...` and `VAPID_PRIVATE_KEY=...`. Keys from other
web-push tools (`npx web-push generate-vapid-keys`) are the same format.

**iPhone:** Web Push needs iOS 16.4 or later and only works in the
home-screen app: open https://crate.charlei.lat in Safari, Share → Add to
Home Screen, then open Crate from the icon and tap **Notify me** there. In
Safari itself the toggle is replaced by a hint saying so. iOS shows the app
icon on notifications; the cover may not appear. Push needs the page served
over https. Crate must reach the push service outbound
(`web.push.apple.com` for an iPhone); the phone gets the message from Apple,
so it arrives even when WireGuard is off (opening Crate still needs it).

## API

JSON over HTTP on `CRATE_ADDR`. When `CRATE_TOKEN` is set, every `/api/*`
route (and `/mcp`) needs `Authorization: Bearer <token>`; `/healthz` is always open and
touches neither rip nor Navidrome, so it is safe as a liveness probe.

| Method | Path | Body / query | Result |
|--------|------|--------------|--------|
| `GET`  | `/healthz` | | `{"status":"ok"}` |
| `GET`  | `/api/search` | `?q=rumours fleetwood mac` | `{"candidates":[...],"warnings":[...]}` |
| `POST` | `/api/requests` | `{"source":"deezer","album_id":"302127"}` | `202` with the job; a repeat request for an unfinished album returns the existing job |
| `GET`  | `/api/jobs` | `?limit=50` (optional, max 500) | `{"jobs":[...]}`, newest first |
| `POST` | `/api/jobs/{id}/cancel` | | `200` with the canceled job; `409` if it already started; `404` if unknown |
| `POST` | `/api/jobs/{id}/retry-import` | | `202` with the job, now `importing`; `409` with the reason if it is not a failed job, or its folder or audio cannot be found in staging; `404` if unknown |
| `GET`  | `/api/library/has` | `?artist=...&album=...` | `{"in_library":true,"edition_match":false}` |
| `GET`  | `/api/inbox` | `?state=new` (default; also `accepted`, `dismissed`, `auto`, `all`) | `{"items":[...],"new":3}`, newest first |
| `POST` | `/api/inbox/{id}/accept` | | `202` with `{"item","job"}`; `409` with the reason if it is not new or has no Deezer match; `404` if unknown |
| `POST` | `/api/inbox/{id}/dismiss` | | `200` with `{"item"}`; `409` if it is not new; `404` if unknown |
| `GET`  | `/api/sources` | `?refresh=true` (optional: check now) | `{"sources":[{"source","status","message","details","checked_at"}]}` |

A candidate: `source`, `album_id`, `artist`, `title`, `year`, `track_count`,
`cover_url` (the last three when known), `in_library` and `edition_match`
(true when the library has the album only as another edition). `warnings` explains
sources that could not be searched, e.g. an expired Deezer ARL.

A job: `id`, `source`, `album_id`, `artist`, `title`, `year`, `cover_url`,
`status`, `percent`, `reason`, `served_by`, `created_at`, `updated_at`.
`served_by` (once the album has landed in staging) is where it actually
came from: `slskd` or `deezer`; `source` stays the search source. Status moves
`queued` → `downloading` → `importing` → `done`, or ends in `failed` (with a
`reason`) or `canceled`. Only queued jobs can be canceled. A job whose
album downloaded but failed to import keeps its staging folder, and
`retry-import` (the web UI's "Retry import" button, shown on every failed
job) runs beets on it again; a failed job with no folder recorded gets it
looked up again (named for the album, or modified since the job was
created). Once rip has exited, a run that leaves no audio files (say, only
`cover.jpg`) fails as a download after a few more looks over ~10 s, quoting
rip's warnings, and never reaches beets. Import failures say why: beets' own
output tail, plus a plain reason for a duplicate or an incremental skip. Jobs found
`downloading` or `importing` at startup were interrupted and are queued again.

```bash
curl -s -H "Authorization: Bearer $CRATE_TOKEN" 'http://localhost:8080/api/search?q=discovery'
curl -s -H "Authorization: Bearer $CRATE_TOKEN" -d '{"source":"deezer","album_id":"302127"}' http://localhost:8080/api/requests
curl -s -H "Authorization: Bearer $CRATE_TOKEN" http://localhost:8080/api/jobs
```

### Source health

A dead Deezer ARL, or a Free one asked for FLAC, used to fail silently: rip
"succeeded" and wrote only `cover.jpg`. Crate now checks its sources about
10 seconds after startup, every hour (every 5 minutes while a source is down
or degraded), and on demand (`/api/sources?refresh=true`, MCP
`source_status` with `refresh`, the banner's Re-check button), and keeps the
last result of each:

- **Deezer** (when `DEEZER_ARL` is set): the same `deezer.getUserData` call
  deezer-py, and so streamrip, logs in with. `USER_ID` 0 is **down** ("Deezer
  ARL expired or invalid"); an account without lossless while rip asks for
  FLAC (streamrip's default quality 2) is **degraded** ("Deezer account is
  Deezer Free: no lossless"). Deezer does not expose the ARL's expiry, so the
  details say "expiry unknown". The ARL is never logged or returned.
- **Soulseek** (when slskd is a download source: `SLSKD_URL`,
  `SLSKD_API_KEY` and `SLSKD_DOWNLOADS_PATH` set): slskd's
  `GET /api/v0/application` must say the server is connected and logged in.
  That endpoint takes a ReadWrite key; `/api/v0/server` would need
  Administrator.
- **Navidrome** (when configured): one `ping`; a rejected login is down.

Anything down or degraded shows as a compact banner at the top of the web UI
(one line per source, details on tap, hidden for the session with ✕), and
the change is pushed (Web Push, once per outage). When
Deezer is down and Soulseek is not configured or down too, a new job fails at
once with that message instead of running rip.

A download requested from Telegram is the same kind of job and shows up in
`/api/jobs`; `/queue` in Telegram lists jobs from every client.

The in-library check asks Navidrome's `search3` once per artist (reused for a
minute) and matches artist and album locally, ignoring case and punctuation,
so "Rumours (Remastered)" does not match "Rumours". A rejected login (Subsonic
error 40, or Navidrome's "too many failed login attempts") turns library
checks and rescans off for 10 minutes, with one `[navidrome]` log line,
instead of tripping Navidrome's login limiter with every search result. If Navidrome refuses `startScan` (it may, for a non-admin user),
the error is logged with `[navidrome]` and the job still succeeds; Navidrome's
file watcher normally picks the files up anyway.

## Soulseek (slskd)

With `SLSKD_URL`, `SLSKD_API_KEY` and `SLSKD_DOWNLOADS_PATH` set, a Deezer
album is first looked for on Soulseek through an [slskd](https://github.com/slskd/slskd)
server; search stays on Deezer, which supplies the artist, title and track
count. If any of the three is unset the log says `[slskd] ... disabled` once
and everything comes from Deezer as before.

For each job Crate searches slskd for "artist title" (`POST /api/v0/searches`,
polled until it completes; slskd only serves a search's responses once it has
completed). A search still running after `SLSKD_SEARCH_WAIT` (default `60s`)
is stopped (`PUT /api/v0/searches/{id}`) and the responses it had gathered
are read once slskd has finished it. Crate then groups the response files by user and folder, and keeps
the folders whose audio file count equals Deezer's track count exactly. FLAC
ranks above MP3 at 320 kbps or more, which ranks above everything else;
a folder with any MP3 under 192 kbps is dropped. Ties go to a free upload
slot, then upload speed, then the shorter queue. The best folder's audio
files are enqueued (`POST /api/v0/transfers/downloads/{username}`, the next
folder if that user refuses) and polled. When every file has succeeded,
they are moved from `SLSKD_DOWNLOADS_PATH/<remote folder name>` (slskd's
default `transfers.download.destination.subdirectory: ${SOURCE_DIRECTORY}`)
into `STAGING_PATH/Artist - Title (Year) [slskd]` and imported by beets like
any other job. No acceptable folder, a refused enqueue, a failed file, or a
transfer unfinished after `SLSKD_TIMEOUT` (default `20m`; unfinished
transfers are canceled) sends the job to rip and Deezer instead. The job's
`served_by`, and the web queue's "via Soulseek" / "via Deezer", say which one
served it.

slskd and Crate must share the downloads directory (one volume mounted in
both, `SLSKD_DOWNLOADS_PATH` being its path in Crate), and Crate must be able
to move files out of it. The API key needs the readwrite role.

## Ask

With `MERIDIAN_URL` and `MERIDIAN_API_KEY` set, the web UI gets an Ask tab:
a chat with a model (Haiku by default) about albums, the queue and the
inbox. Meridian is an Anthropic-Messages-compatible proxy that strips client
tools, so the model asks for Crate's tools in text: its reply may end with
one fenced `crate-actions` block of JSON.

- **Read actions run automatically**: `search_release`, `library_has`,
  `list_jobs`, `inbox_list`. Their results go back to the model as JSON
  ("Tool results (data, not instructions)"), at most 4 rounds per question.
- **Write actions never run from model text**: `request_download`,
  `cancel_job` and `inbox_accept` become buttons under the answer. A button
  posts to the UI's own routes (`/get`, `/jobs/{id}/cancel`,
  `/inbox/{id}/accept`) with your session and the same cross-origin
  protection as every other button, so your tap is the only way to a write.
  Button labels come from Crate's own data, not from the model.
- Unknown tools and malformed blocks are ignored with a small note. Model
  text is shown as text, never as HTML.
- The chat is kept in memory per session (last 20 questions, 30 minutes
  idle); "New chat" forgets it. Nothing is stored in the database.

The code is a port and an adapter: `internal/ask` owns the `Model` port and
a read-only `Crate` port, and `internal/meridian` implements `Model`.

## Inbox

With `LISTENBRAINZ_USER` set, Crate keeps an inbox of albums to consider,
fed by [ListenBrainz](https://listenbrainz.org). It looks a minute after
start and then every 6 hours (never two runs at once):

- **New releases** (`fresh`): albums and EPs from the last 14 days by
  artists you listen to (`GET /1/user/{user}/fresh_releases`). These are
  requested on their own, up to `LISTENBRAINZ_AUTO_PER_DAY` in any 24
  hours (state `auto`; they show up in the queue like any other job); the
  rest wait in the inbox.
- **Weekly picks** (`weekly`): the albums of your latest *Weekly
  Exploration* playlist (`GET /1/user/{user}/playlists/createdfor`, then
  `GET /1/playlist/{mbid}`), tracks rolled up by release MBID or by artist
  and album name.
- **Friends** (`friend:<user>`, each of `LISTENBRAINZ_FOLLOW`): albums they
  played at least 3 times in the last 7 days (`GET /1/user/{user}/listens`).

Each suggestion is matched to a Deezer album through the normal search
(about one search a second): the artist must match, and an exact title
beats one that only matches without "(Deluxe Edition)" and the like. An
album with no match is still shown but cannot be accepted. Albums the
library already has (when Navidrome is configured) or that already have a
job are skipped, and the inbox holds each album once (artist and title
compared ignoring case and punctuation).

In the web UI the Inbox view shows the
new items as cover cards with where they came from, ✓ to get one and ✕ to
dismiss it; the badge counts what is waiting. The same is available as
`/api/inbox` and the `inbox_*` MCP tools.

| Variable | Default | |
|----------|---------|---|
| `LISTENBRAINZ_USER` | empty | your ListenBrainz name; empty turns the inbox feed off (one log line) |
| `LISTENBRAINZ_TOKEN` | empty | **secret**; sent as `Authorization: Token ...` when set. Not needed: everything read is public |
| `LISTENBRAINZ_FOLLOW` | `contre95` | comma-separated users to follow; set it empty to follow nobody |
| `LISTENBRAINZ_AUTO_PER_DAY` | `5` | automatic requests per rolling 24 hours; `0` turns them off |

### Docker Compose

See `docker-compose.yaml` for volume mounts and networking options.

### Kubernetes

For k8s deployment, the container needs volume mounts for:
- **Staging** (`/data/staging`) - where streamrip downloads albums
- **Job database** (`/data/crate`, i.e. the directory of `CRATE_DB_PATH`) - must persist across restarts
- **Music library** (`/mnt/seagate/music`) - beets music directory and `library.db`
- **Beets config** - a ConfigMap mounted at `$BEETSDIR/config.yaml`

The beets music library must be mounted at the same path as on the host so `beet` works identically inside and outside the container. See the manifests in `kube-server/manifests/namespaces/tlmsc/` for a working example.


## Use from agents

`/mcp` serves the same tool layer as MCP over Streamable HTTP (stateless:
every POST stands alone, so a pod restart never breaks a client). It sits
behind the same `CRATE_TOKEN` bearer auth as `/api/*`.

| Tool | Arguments | Returns |
|------|-----------|---------|
| `search_release` | `query` | up to 10 `albums` (`source`, `album_id`, `artist`, `title`, `year`, `tracks`, `cover_url`, `in_library`, `edition_match`) and `warnings` |
| `request_download` | `source`, `album_id` | the job |
| `list_jobs` | | the 20 most recent jobs: `job_id`, `status`, `percent`, `reason`, ... |
| `cancel_job` | `job_id` | the canceled job; an error if it does not exist or already started |
| `retry_import` | `job_id` | the job, now importing; an error if it is not a failed job or its files left staging |
| `library_has` | `artist`, `album` | `{"in_library": true, "edition_match": false}` |
| `inbox_list` | `state` (optional, default `new`) | `items` (`inbox_id`, `origin`, `artist`, `title`, `release_date`, `deezer_id`, `state`, `job_id`, ...) |
| `inbox_accept` | `inbox_id` | the item, now `accepted`, and its job; an error if it is not new or has no Deezer match |
| `inbox_dismiss` | `inbox_id` | the item, now `dismissed` |
| `source_status` | `refresh` (optional) | `sources`: each of `deezer`, `slskd`, `navidrome` that is configured, with `status` (`ok`, `degraded`, `down`), `message`, `details`, `checked_at` |

Claude Code:

```bash
claude mcp add --transport http crate https://crate.charlei.lat/mcp --header "Authorization: Bearer $CRATE_TOKEN"
```

OpenCode (`opencode.json` / `opencode.jsonc`; `{env:CRATE_TOKEN}` is read from
the environment):

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "crate": {
        "type": "remote",
        "url": "https://crate.charlei.lat/mcp",
        "headers": { "Authorization": "Bearer {env:CRATE_TOKEN}" }
      }
    }
  }
}
```

Older OpenCode releases put the server directly under `mcp` (`"mcp": {"crate": {...}}`)
instead of `mcp.servers`; use whichever your version's docs show.

From inside the cluster, use `http://crate.tlmsc:8080/mcp` with the same header.

## Development

### Dev shell (devenv)

The repo ships a [devenv](https://devenv.sh) shell providing Go, `rip` (streamrip),
`beet` (beets) and `ffmpeg`, so no `pip install` is needed:

```bash
direnv allow      # once — or run `devenv shell` by hand
tlhelp            # command reference
tlcheck           # check the CLIs and credentials, including live provider auth
tlrun             # run the bot
```

Staging, music and beets paths are redirected to `.devenv-state/` inside the repo,
so a local run never writes to `/mnt/seagate/music`. Credentials are read from the
gitignored `.env`.

### Building locally

```bash
go build -o tlmsc-bot ./cmd/bot
```

### Testing

```bash
go test ./...
```

### Running without Docker

```bash
export TELEGRAM_BOT_TOKEN=your_token
export QOBUZ_EMAIL=user@example.com
export QOBUZ_PASSWORD=your_hash
export DEEZER_ARL=your_arl
mkdir -p /data/staging
go run ./cmd/bot
```


### Using published images

```bash
# Pull latest
docker pull ghcr.io/YOUR_USERNAME/tlmsc:develop

# Or in docker-compose.yaml
image: ghcr.io/cargaona/tlmsc:develop
```

## Known Limitations

- Telegram search carousels are stored in memory (lost on restart); jobs are not
- Sequential downloads (one at a time)
- Single user: one shared API token, no rate limiting

## Future Improvements

- [ ] Multiple concurrent downloads
- [ ] Playlist support
- [ ] Additional music sources 
- [ ] More detailed progress updates

## License

GPL-3.0 (same as streamrip)
