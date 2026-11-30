<p align="center">
  <img src="assets/banner.jpg" alt="toaster banner" width="600" />
</p>

# toaster

A lightweight, event-driven notification daemon and CLI for Linux servers. Built with pure Go (`1.26.3`, zero external dependencies) as a single static binary.

## How It Works

```text
Producers (ssh-notify, auditd, fail2ban, Falco, cron, scripts)
   │  toaster emit / curl --unix-socket / loopback HTTP POST /notify
   ▼
toaster serve (single daemon)
   ├─ Validates and renders HTML messages (or streams media files)
   ├─ Bounded in-memory queue (default 256, non-blocking 202 Accepted)
   └─ Rate-limited worker (default 1s/msg) with 429 retry_after & 5xx backoff
         │
         ▼  Only the daemon reads BOT_TOKEN & CHAT_ID
   Telegram Bot API (sendMessage, sendPhoto, sendVideo, sendDocument)
```

- **Credential isolation:** Producers never touch `BOT_TOKEN` or call the Telegram API directly.
- **Safe listeners:**
  - Unix socket is created with `0660` permissions; stale sockets are checked with `os.Lstat` and only removed if they are actual sockets.
  - Optional HTTP listener (`-http`) strictly binds to loopback (`127.0.0.1`, `::1`, or `localhost`) and rejects public addresses like `0.0.0.0`.
- **Graceful shutdown (`SIGINT` / `SIGTERM`):** Stops accepting requests, drains queued messages (up to 10s), and removes the Unix socket file.

---

## Install from GitHub Releases

### One-line install (Linux `amd64` / `arm64`)

```bash
curl -fsSL https://raw.githubusercontent.com/pamungkasandono/toaster/main/deploy/install.sh | sudo bash
```

What `install.sh` does:
1. Downloads the latest release tarball and verifies its SHA-256 checksum.
2. Creates the `toaster` system group (if missing).
3. Installs the binary atomically to `/usr/local/bin/toaster`.
4. Installs `/etc/systemd/system/toaster.service` if not present (existing units are preserved unless `--force-unit` is passed).
5. Enables and starts `toaster.service` if `/etc/ssh-telegram-alert.conf` exists.

### Offline / tarball install

Download `toaster-linux-amd64.tar.gz` (or `arm64`) from [GitHub Releases](https://github.com/pamungkasandono/toaster/releases), extract it, and run:

```bash
tar -xzf toaster-linux-amd64.tar.gz
sudo ./deploy/install.sh
```

Create `/etc/ssh-telegram-alert.conf` (root-only, mode `0600`) with your bot credentials:

```ini
BOT_TOKEN="123456:ABC..."
CHAT_ID="-1001234567890"
```

Then start the service:

```bash
sudo systemctl enable --now toaster
```

### Uninstall

```bash
curl -fsSL https://raw.githubusercontent.com/pamungkasandono/toaster/main/deploy/uninstall.sh | sudo bash
```

Or from an extracted tarball: `sudo ./deploy/uninstall.sh` (pass `--purge` to also remove the `toaster` system group; `/etc/ssh-telegram-alert.conf` is always kept intact).

---

## Try It Locally Without a Token (`-dry-run`)

Run `serve` in `-dry-run` mode to print rendered HTML to `stdout` instead of calling Telegram:

```bash
go run . serve -socket /tmp/notify.sock -http 127.0.0.1:9911 -dry-run
```

In another terminal, send a test event:

```bash
go run . emit -socket /tmp/notify.sock \
  -source auditd -severity warn \
  -title "Modified /etc/sudoers" \
  -meta "user: ops" \
  -summary "Sensitive config file changed" \
  -section-title "DETAILS" \
  -details $'path: /etc/sudoers\nuid: 0\ncomm: visudo\nsyscall: openat'
```

---

## Usage Examples

### 1. Structured CLI (`emit`)

```bash
toaster emit \
  -source fail2ban -severity critical \
  -title "IP banned" \
  -meta "host: web-01" \
  -summary "5 failed SSH logins in 1 min" \
  -section-icon "🚫" -section-title "DETAILS" \
  -details $'ip: 203.0.113.10\njail: sshd'
```

Pipe long details from `stdin` with `-details-stdin`:

```bash
tail -n 20 /var/log/auth.log | toaster emit \
  -source auditd -severity warn \
  -title "Recent auth logs" \
  -section-title "LOG" -details-stdin
```

### 2. Multi-chat routing (`-target` + `CHAT_TARGETS`)

Keep your default `CHAT_ID` in `/etc/ssh-telegram-alert.conf`, and map extra targets on the daemon via `CHAT_TARGETS`:

```bash
CHAT_TARGETS="cctv=-1002222222,ops=-1003333333" toaster serve -socket /tmp/notify.sock -dry-run
```

Then pick a target when emitting (omit `-target` to use the default `CHAT_ID`):

```bash
toaster emit -socket /tmp/notify.sock -target cctv -source cctv -severity warn -title "Motion detected"
```

### 3. File attachments (`-file` & `-media-type`)

Attach a local photo, video, or document (up to 50 MiB):

```bash
# Auto-detects type from extension (.jpg/.png/.webp -> photo, .mp4/.mov/.mkv -> video, else -> document)
toaster emit -target cctv -file /tmp/snap.jpg -title "Front gate snapshot"

# Force sending an image uncompressed as a document
toaster emit -file /tmp/report.png -media-type document -title "Raw PNG report"
```

### 4. Raw HTML passthrough (`ssh-notify` one-liner)

Replace the direct `curl` call in `/usr/local/bin/ssh-notify` with:

```bash
printf '%s' "$1" | /usr/local/bin/toaster emit -raw-html
```

### 5. Full JSON payload via `stdin` (`-json`)

```bash
cat <<'EOF' | toaster emit -json
{
  "source": "backup",
  "severity": "ok",
  "title": "Daily backup complete",
  "summary": "Database snapshot uploaded",
  "sections": [
    {"icon": "📦", "title": "SUMMARY", "count": 2, "lines": ["db: 120MB", "duration: 8s"]}
  ]
}
EOF
```

### 6. Direct `curl` over Unix socket

```bash
curl --unix-socket /run/toaster/notify.sock -X POST http://localhost/notify \
  -H 'Content-Type: application/json' \
  -d '{"source":"fail2ban","severity":"critical","title":"IP banned","summary":"5 failed SSH logins","sections":[{"icon":"🚫","title":"DETAILS","lines":["ip: 203.0.113.10","jail: sshd"]}]}'
```

### 7. Loopback HTTP webhook (for containers / Falco)

Start `serve` with `-http 127.0.0.1:9911`, then POST to `/notify`:

```bash
curl -X POST http://127.0.0.1:9911/notify \
  -H 'Content-Type: application/json' \
  -d '{"source":"falco","severity":"critical","title":"Shell spawned in container","summary":"Container: api-prod"}'
```

You can also point `emit` at the HTTP listener with `-endpoint` or `NOTIFY_ENDPOINT`:

```bash
NOTIFY_ENDPOINT=http://127.0.0.1:9911 toaster emit -source cron -severity ok -title "Job complete"
```

### 8. Health check

```bash
curl --unix-socket /run/toaster/notify.sock http://localhost/healthz
# Output: ok
```

---

## Updating (`toaster update`)

Check for new releases on GitHub, view the changelog across skipped versions, verify the SHA-256 checksum, and atomically replace the binary:

```bash
toaster update -check        # check version & changelog only
sudo toaster update          # check and prompt before upgrading
sudo toaster update -y       # upgrade without prompting and restart toaster.service
sudo toaster update -y -no-restart
```

---

## JSON Schema & Formatting Rules

### `Event` & `Section`

| `Event` field | Type | Description |
|---|---|---|
| `target` | `string` | Alias from `CHAT_TARGETS` (empty uses default `CHAT_ID`) |
| `source` | `string` | Source badge shown as `[source]` (`ssh`, `auditd`, `fail2ban`, `falco`, etc.) |
| `severity` | `string` | `critical` (`🚨`), `warn` (`⚠️`), `ok` (`✅`), `info` (`ℹ️`), default (`🔔`) |
| `icon` | `string` | Custom emoji/icon overriding `severity` |
| `title` | `string` | Event title (required unless `raw_html` or `file` is set) |
| `meta` | `[]string` | Metadata lines shown right under the header |
| `summary` | `string` | Short summary text |
| `stats` | `string` | Optional metrics line |
| `sections` | `[]Section` | Detail blocks |
| `raw_html` | `string` | Send raw Telegram HTML without escaping |
| `file` | `string` | Local file path to upload (`sendPhoto` / `sendVideo` / `sendDocument`, max 50 MiB) |
| `media_type` | `string` | `auto` (default), `photo`, `video`, or `document` |
| `timestamp` | `RFC3339` | Optional timestamp (defaults to `time.Now()`) |

| `Section` field | Type | Description |
|---|---|---|
| `icon` | `string` | Section heading icon |
| `title` | `string` | Section heading title |
| `count` | `int` | Appends `({count})` when `> 0` |
| `lines` | `[]string` | Detail lines |
| `raw_lines` | `bool` | Skip HTML escaping on lines when `true` |

### Formatting details

- Structured fields are escaped with `html.EscapeString` (unless `raw_html` or `section.raw_lines: true`).
- Sections with `> 3` lines render inside `<blockquote expandable>`; shorter ones use `<blockquote>`.
- Each section body is capped at `3000` bytes on clean UTF-8 / HTML-entity boundaries, appending `… +N more (truncated)` when trimmed.
- Combined messages `<= 3900` runes send as 1 message; longer events split into the top header block followed by each section (`<= 4000` runes per message).
- Media captions `<= 1024` runes are attached directly to the file upload; longer text follows as `sendMessage` messages.

---

## Flags & Configuration

> All flags follow standard Go `flag` syntax (`-flag`, and `--flag` is also accepted). Run `toaster <subcommand> -h` for defaults and examples.

### `toaster serve`

| Flag | Default | Description |
|---|---|---|
| `-socket` | `/run/toaster/notify.sock` | Unix socket path (`""` to disable) |
| `-http` | `""` | Loopback HTTP listen address (e.g. `127.0.0.1:9911`) |
| `-env-file` | `/etc/ssh-telegram-alert.conf` | Env file with `BOT_TOKEN` and `CHAT_ID` |
| `-rate-limit` | `1s` | Minimum delay between Telegram requests |
| `-queue-size` | `256` | Bounded queue capacity |
| `-dry-run` | `false` | Print rendered HTML to `stdout` without calling Telegram |

**Environment priority:** `BOT_TOKEN`, `CHAT_ID`, and `CHAT_TARGETS` env vars take precedence over `-env-file`. In systemd, you can put non-secret `Environment="CHAT_TARGETS=..."` directly in [deploy/toaster.service](deploy/toaster.service) while keeping `BOT_TOKEN` in `/etc/ssh-telegram-alert.conf`.

### `toaster emit`

| Flag | Default | Description |
|---|---|---|
| `-socket` | `/run/toaster/notify.sock` | Daemon Unix socket path |
| `-endpoint` | `NOTIFY_ENDPOINT` | HTTP(S) `/notify` URL (overrides `-socket`) |
| `-timeout` | `5s` | HTTP request timeout |
| `-target` | `""` | Target alias from `CHAT_TARGETS` |
| `-source`, `-severity`, `-icon`, `-title` | `""`, `"info"`, `""`, `""` | Core event fields |
| `-meta` | `[]` | Repeatable metadata line |
| `-summary`, `-stats` | `""` | Summary and metrics line |
| `-section-title`, `-section-icon`, `-details` | `""`, `"📋"`, `""` | Detail section (`\n`-separated lines) |
| `-file`, `-media-type` | `""`, `""` | Local file attachment & media type override |
| `-details-stdin`, `-raw-html`, `-json` | `false` | Read input from `stdin` (mutually exclusive) |

### `toaster update`

| Flag | Default | Description |
|---|---|---|
| `-check` | `false` | Check for updates and print changelog only |
| `-y` | `false` | Upgrade without confirmation prompt |
| `-no-restart` | `false` | Skip restarting `toaster.service` after upgrade |
| `-repo` | `pamungkasandono/toaster` | GitHub `owner/repo` |
| `-timeout` | `30s` | Network timeout |

### `/notify` responses

- Max body size: `64 KiB` (`413` if exceeded)
- `202 Accepted`: `{"ok":true,"queued":N}`
- `400 Bad Request`: invalid JSON, missing title/file, invalid file, or unknown target
- `429 Too Many Requests`: queue full
- `503 Service Unavailable`: daemon shutting down

---

## Systemd & Non-Root Producers

[deploy/toaster.service](deploy/toaster.service) runs the daemon with `RuntimeDirectory=toaster`, `RuntimeDirectoryMode=0750`, and `Group=toaster`.

- Root services (`ssh-notify`, `auditd`, `fail2ban`) can write to `/run/toaster/notify.sock` out of the box.
- To let a non-root user emit without `sudo` (and without access to `BOT_TOKEN`), add them to the `toaster` group:

```bash
sudo usermod -aG toaster "$USER"
```

Log out and back in (or run `newgrp toaster`) for the group change to take effect in your shell.

---

## Build, Package & Release

```bash
just check          # run gofmt check, go vet, and go test -v -race ./...
just build          # build static binary ./toaster
just package        # build linux/amd64 & linux/arm64 tarballs + checksums.txt into dist/
just release 0.1.0  # verify tree + tests + CHANGELOG.md, update VERSION, commit & tag v0.1.0
```

Push a release tag to trigger `.github/workflows/release.yml` and publish assets to GitHub Releases:

```bash
git push -u origin main --tags
```
