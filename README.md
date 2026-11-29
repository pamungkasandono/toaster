# send-telemetry

Centralized event-driven Telegram notification daemon & CLI (Go `1.26.3`, stdlib-only, single static binary) untuk server `bekal.id`.

## Arsitektur & Alur Kerja

```text
Producers (ssh-notify, auditd, fail2ban, Falco, cron)
   │  emit CLI / curl --unix-socket / loopback HTTP POST /notify
   ▼
send-telemetry serve (single daemon)
   ├─ Validasi & render HTML (FormatMessages, parity ssh-notify)
   ├─ Bounded queue (default 256, non-blocking 202 Accepted)
   └─ Worker rate-limited (default 1s/pesan) + retry 429 (retry_after) & 5xx
         │
         ▼  BOT_TOKEN & CHAT_ID hanya dibaca oleh daemon
   Telegram Bot API (/sendMessage, parse_mode=HTML)
```

- **Pemisahan credential:** Producer tidak pernah menyimpan atau membaca `BOT_TOKEN` / `CHAT_ID` dan tidak memanggil API Telegram langsung.
- **Zero external dependencies:** Murni Go standard library (`package main` flat).
- **Keamanan listener:**
  - Unix socket dibuat dengan permission `0660`; stale socket lama dicek dengan `os.Lstat` dan hanya dihapus jika bertipe `os.ModeSocket`.
  - HTTP listener (`-http`) wajib bind ke loopback (`127.0.0.1`, `::1`, atau `localhost`) dan menolak address publik (`0.0.0.0`).
- **Graceful shutdown (`SIGINT` / `SIGTERM`):** Listener dihentikan (timeout `5s`), sisa queue di-drain oleh worker (timeout `10s`), lalu file Unix socket dihapus bersih.

---

## Trial & Error Lokal Tanpa Token (`-dry-run`)

Jalankan daemon dalam mode `-dry-run` (tidak membutuhkan `BOT_TOKEN`/`CHAT_ID`; hasil render HTML langsung dicetak ke `stdout`):

```bash
go run . serve -socket /tmp/notify.sock -http 127.0.0.1:9911 -dry-run
```

Di terminal lain, kirim event uji:

```bash
go run . emit -socket /tmp/notify.sock \
  -source auditd -severity warn \
  -title "Perubahan /etc/sudoers" \
  -meta "user: pamungkas" \
  -summary "File konfigurasi sensitif dimodifikasi" \
  -section-title "DETAIL" \
  -details $'path: /etc/sudoers\nuid: 0\ncomm: visudo\nsyscall: openat'
```

---

## Cara Interaksi

### 1. CLI `emit` Terstruktur

```bash
send-telemetry emit -socket /run/send-telemetry/notify.sock \
  -source fail2ban -severity critical \
  -title "IP diblokir" \
  -meta "host: VM-41-38-ubuntu" \
  -summary "5x gagal login SSH" \
  -section-icon "🚫" -section-title "DETAIL" \
  -details $'ip: 203.0.113.10\njail: sshd'
```

Untuk input detail yang panjang dari pipe, gunakan `-details-stdin`:

```bash
tail -n 20 /var/log/auth.log | send-telemetry emit \
  -source auditd -severity warn \
  -title "Aktivitas auth terbaru" \
  -section-title "LOG" -details-stdin
```

### 2. Integrasi 1 Baris di `ssh-notify`

Ganti pemanggilan `curl` di fungsi `send()` pada `/usr/local/bin/ssh-notify` menjadi passthrough `-raw-html`:

```bash
printf '%s' "$1" | /usr/local/bin/send-telemetry emit -raw-html
```

### 3. CLI `emit -json`

```bash
cat <<'EOF' | send-telemetry emit -json
{
  "source": "backup",
  "severity": "ok",
  "title": "Backup harian selesai",
  "summary": "Snapshot database terunggah",
  "sections": [
    {"icon": "📦", "title": "RINGKASAN", "count": 2, "lines": ["db: 120MB", "durasi: 8s"]}
  ]
}
EOF
```

### 4. `curl` ke Unix Socket

```bash
curl --unix-socket /run/send-telemetry/notify.sock -X POST http://localhost/notify \
  -H 'Content-Type: application/json' \
  -d '{"source":"fail2ban","severity":"critical","title":"IP diblokir","summary":"5x gagal login SSH","sections":[{"icon":"🚫","title":"DETAIL","lines":["ip: 203.0.113.10","jail: sshd"]}]}'
```

### 5. HTTP Loopback Webhook (`Falco` / Container)

Jalankan `serve` dengan `-http 127.0.0.1:9911`, lalu kirim POST ke `/notify`:

```bash
curl -X POST http://127.0.0.1:9911/notify \
  -H 'Content-Type: application/json' \
  -d '{"source":"falco","severity":"critical","title":"Shell spawn di container","summary":"Container: api-prod"}'
```

CLI `emit` juga bisa diarahkan ke endpoint HTTP melalui flag `-endpoint` atau environment variable `NOTIFY_ENDPOINT`:

```bash
NOTIFY_ENDPOINT=http://127.0.0.1:9911 send-telemetry emit -source cron -severity ok -title "Job selesai"
```

### 6. Health Check

```bash
curl --unix-socket /run/send-telemetry/notify.sock http://localhost/healthz
# Output: ok
```

---

## Kontrak JSON & Format Pesan

### Schema `Event` & `Section`

| Field `Event` | Tipe | Keterangan |
|---|---|---|
| `target` | `string` | Alias target chat di `CHAT_TARGETS` (kosong = pakai `CHAT_ID` default) |
| `source` | `string` | Label sumber event (`ssh`, `auditd`, `fail2ban`, `falco`, dll.) |
| `severity` | `string` | `critical` (`🚨`), `warn` (`⚠️`), `ok` (`✅`), `info` (`ℹ️`), default (`🔔`) |
| `icon` | `string` | Menimpa ikon default `severity` |
| `title` | `string` | Wajib diisi (kecuali mode `raw_html`) |
| `meta` | `[]string` | Baris metadata di bawah header |
| `summary` | `string` | Ringkasan singkat |
| `stats` | `string` | Baris statistik opsional |
| `sections` | `[]Section` | Daftar blok detail |
| `raw_html` | `string` | Passthrough HTML Telegram langsung |
| `file` | `string` | Path file lokal untuk dikirim (`sendPhoto` / `sendVideo` / `sendDocument`, maks `50 MiB`) |
| `media_type` | `string` | `auto` (default), `photo`, `video`, atau `document` |
| `timestamp` | `RFC3339` | Opsional; default `time.Now()` |

| Field `Section` | Tipe | Keterangan |
|---|---|---|
| `icon` | `string` | Ikon heading section |
| `title` | `string` | Judul section |
| `count` | `int` | Jika `> 0`, tampil sebagai `({count})` |
| `lines` | `[]string` | Isi baris detail |
| `raw_lines` | `bool` | Jika `true`, baris tidak di-escape dengan `html.EscapeString` |

### Aturan Formatting (Parity `ssh-notify`)

- Semua teks terstruktur di-escape dengan `html.EscapeString` (kecuali `raw_html` atau `section.raw_lines: true`).
- Section dengan `> 3` baris memakai `<blockquote expandable>`, selainnya `<blockquote>`.
- Isi tiap section dibatasi maksimal `3000` byte (memotong aman pada batas UTF-8 rune/entitas HTML, ditambah `… +N lainnya (dipotong)` bila terpotong).
- Jika total gabungan `top` + semua section `<= 3900` rune, dikirim sebagai 1 pesan; jika `> 3900` rune, dipecah menjadi blok `top` lalu tiap section terpisah (`<= 4000` rune per pesan).
- Jika `file` diisi: `.jpg/.jpeg/.png/.webp` → `sendPhoto`, `.mp4/.mov/.mkv` → `sendVideo`, lainnya → `sendDocument` (bisa di-override lewat `media_type`). Jika caption `<= 1024` rune dikirim langsung bersama file; jika lebih panjang, file dikirim lebih dulu lalu sisa teks dikirim lewat `sendMessage`.

---

## Referensi Flags & Konfigurasi

> Semua flag memakai konvensi stdlib Go (`-flag`, dan `--flag` juga diterima saat dijalankan); jalankan `send-telemetry serve -h` atau `send-telemetry emit -h` untuk melihat contoh tiap flag.

### `send-telemetry serve`

| Flag | Default | Keterangan |
|---|---|---|
| `-socket` | `/run/send-telemetry/notify.sock` | Path Unix socket (kosongkan jika hanya memakai `-http`) |
| `-http` | `""` | Loopback HTTP listen address (contoh `127.0.0.1:9911`) |
| `-env-file` | `/etc/ssh-telegram-alert.conf` | File env berisi `BOT_TOKEN` dan `CHAT_ID` |
| `-rate-limit` | `1s` | Jeda minimum antar pengiriman ke Telegram |
| `-queue-size` | `256` | Kapasitas antrean bounded |
| `-dry-run` | `false` | Cetak HTML ke `stdout` tanpa memanggil API Telegram |

**Prioritas credential & multi-target:** Environment variable `BOT_TOKEN`, `CHAT_ID`, dan `CHAT_TARGETS` diprioritaskan di atas `-env-file`. Untuk routing ke beberapa grup/bot chat tanpa menyentuh `/etc/ssh-telegram-alert.conf`, set `CHAT_TARGETS="group-cctv=-1002222222,chatbot-bekal=-1003333333"` (bisa di `Environment=` pada [send-telemetry.service](deploy/send-telemetry.service) atau langsung sebagai env var saat menjalankan `serve`).

### `send-telemetry emit`

| Flag | Default | Keterangan |
|---|---|---|
| `-socket` | `/run/send-telemetry/notify.sock` | Path Unix socket daemon |
| `-endpoint` | `NOTIFY_ENDPOINT` | URL HTTP(S) `/notify` (menggantikan `-socket` jika diisi) |
| `-timeout` | `5s` | Timeout request HTTP |
| `-target` | `""` | Alias target chat dari `CHAT_TARGETS` (contoh `group-cctv`) |
| `-source`, `-severity`, `-icon`, `-title` | `""`, `"info"`, `""`, `""` | Metadata utama event |
| `-meta` | `[]` | Repeatable flag baris metadata |
| `-summary`, `-stats` | `""` | Ringkasan dan baris statistik |
| `-section-title`, `-section-icon`, `-details` | `""`, `"📋"`, `""` | Section detail (baris dipisah `\n`) |
| `-file`, `-media-type` | `""`, `""` | Lampiran file lokal & override tipe (`auto`/`photo`/`video`/`document`) |
| `-details-stdin`, `-raw-html`, `-json` | `false` | Baca input dari `stdin` (saling eksklusif) |

### HTTP Response `/notify`

- Body maksimal `64 KiB` (`413` jika melebihi).
- `202 Accepted`: `{"ok":true,"queued":N}`
- `400 Bad Request`: JSON tidak valid atau `title`/`raw_html` kosong
- `429 Too Many Requests`: antrean penuh
- `503 Service Unavailable`: daemon sedang shutdown

---

## Build, Test & Deploy

### Build & Verifikasi Lokal

```bash
just check   # atau: gofmt -l . && go vet ./... && go test -v -race ./...
just build   # atau: CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o send-telemetry .
```

Untuk melihat daftar recipe `just` lainnya (`dry-run`, `emit-test`, `clean`), jalankan `just --list`.

### Deploy Systemd (`bekal.id`)

1. Buat group khusus `telemetry` agar producer non-root bisa menulis ke `/run/send-telemetry/notify.sock` (`0660`) **tanpa `sudo`** dan tanpa mengakses `/etc/ssh-telegram-alert.conf` (tetap `root`-only):

```bash
sudo groupadd --system telemetry
sudo usermod -aG telemetry "$USER"   # ganti/ulangi untuk user/service lain yang diizinkan emit
```

> Logout lalu login ulang (atau jalankan `newgrp telemetry` di sesi aktif) agar keanggotaan group terbaca oleh shell. Service yang berjalan sebagai `root` (`ssh-notify`, `auditd`, `fail2ban`) otomatis tetap bisa mengakses socket tanpa perlu masuk ke group ini.

2. Install binary dan aktifkan unit systemd ([deploy/send-telemetry.service](deploy/send-telemetry.service) sudah memakai `Group=telemetry`):

```bash
sudo install -m 0755 send-telemetry /usr/local/bin/send-telemetry
sudo cp deploy/send-telemetry.service /etc/systemd/system/send-telemetry.service
sudo systemctl daemon-reload
sudo systemctl enable --now send-telemetry
sudo systemctl status send-telemetry
```
