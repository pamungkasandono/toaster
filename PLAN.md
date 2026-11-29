# Rencana Implementasi `send-telemetry`

Dokumen ini menjadi panduan implementasi **centralized event-driven Telegram notification daemon & CLI** untuk server `bekal.id` (`VM-41-38-ubuntu`).

---

## 1. Tujuan & Konteks Server

- **Tujuan:** Mengubah `send-telemetry` (Go `1.26.3`, stdlib-only, 1 static binary) menjadi satu pusat pengiriman notifikasi Telegram bagi seluruh service keamanan dan monitoring di server (`ssh-notify`, `auditd` alert, `fail2ban`, `Falco`, cron/backup).
- **Pemisahan Credential & Tanggung Jawab:**
  - Producer (script/daemon lain) **tidak** memanggil API Telegram langsung dan **tidak** menyimpan `BOT_TOKEN` atau `CHAT_ID`.
  - Hanya daemon `send-telemetry serve` yang membaca `/etc/ssh-telegram-alert.conf` (atau env var `BOT_TOKEN` & `CHAT_ID`).
- **Event-Driven & Reliabel:**
  - Semua event masuk melalui antrean (*in-memory bounded queue*) secara non-blocking (`202 Accepted`), lalu dikirim oleh worker dengan rate-limit pacing (default `1s` antar pesan) serta retry otomatis untuk error `429` (`retry_after`) dan `5xx`.

---

## 2. Prinsip & Standar Wajib (Tanpa Terkecuali)

1. **KISS (Keep It Simple, Stupid):**
   - Zero external dependencies — **hanya Go standard library** (`go.mod` tanpa `require`).
   - Gunakan flat `package main` tanpa layering/interface/abstraksi berlebihan atau fitur yang tidak diminta.
   - Fungsi dibuat pendek, jelas, dan fokus pada satu tanggung jawab.
2. **Guard Clauses (Early Return):**
   - Validasi input, error, permission, dan boundary condition di awal fungsi lalu langsung `return`.
   - Hindari `if/else` bertingkat (nested) di seluruh file produksi maupun test.
3. **Clean Git Commits & `CHANGELOG.md`:**
   - Setiap milestone selesai dan lolos seluruh verifikasi, buat **commit atomik yang rapi** menggunakan Conventional Commits (`feat:`, `test:`, `docs:`, `chore:`).
   - Wajib memperbarui `CHANGELOG.md` (format *Keep a Changelog*: `[Unreleased]` -> `Added` / `Changed` / `Fixed`) pada **setiap commit perubahan**.
4. **Dokumentasi Jelas:**
   - `README.md` wajib mendokumentasikan arsitektur, kontrak JSON, seluruh cara interaksi (`emit` CLI, `curl --unix-socket`, HTTP webhook localhost, integrasi 1 baris di `ssh-notify`), panduan trial & error lokal dengan `-dry-run`, serta deploy systemd.

---

## 3. Kontrak Interaksi (API & CLI)

Binary tunggal memiliki 2 subcommand: `serve` dan `emit` (plus usage help saat tanpa subcommand atau `-h`).

### A. Subcommand `send-telemetry serve` (Daemon)

- **Flags:**
  - `-socket` (default `/run/send-telemetry/notify.sock`, perm `0660`; boleh `""` jika `-http` diisi).
    - **Keamanan socket:** Sebelum membuat socket, cek path dengan `os.Lstat`. Hanya hapus jika path tersebut benar-benar `os.ModeSocket`. **Jangan pernah** menghapus regular file atau symlink biasa.
  - `-http` (default `""` / nonaktif; contoh `127.0.0.1:9911` untuk menerima webhook dari `Falco` / container). **Wajib bind loopback** (`127.0.0.1` / `::1`) karena listener tidak memakai auth — jangan bind `0.0.0.0`.
  - `-env-file` (default `/etc/ssh-telegram-alert.conf`, mendukung `KEY="VALUE"`, `KEY='VALUE'`, `KEY=VALUE`, `export `, komentar `#`, baris kosong). Env var `BOT_TOKEN` & `CHAT_ID` lebih diprioritaskan jika sudah diset.
  - `-rate-limit` (default `1s`) — jeda minimum antar pengiriman ke Telegram.
  - `-queue-size` (default `256`) — kapasitas queue pesan terformat.
  - `-dry-run` (default `false`) — mencetak pesan HTML hasil render ke `stdout` tanpa memanggil API Telegram dan **tidak** membutuhkan `BOT_TOKEN`/`CHAT_ID`.
- **HTTP Endpoints** (berlaku identik pada Unix socket maupun `-http`):
  - `GET /healthz` → `200 OK` (`ok\n`).
  - `POST /notify` →
    - Batasi ukuran body request maksimal `64 KiB` via `http.MaxBytesReader`.
    - Decode JSON `Event`, validasi & render dengan `FormatMessages`. Jika gagal → `400 Bad Request` (`{"error":"..."}`).
    - Masukkan ke queue secara non-blocking. Jika queue penuh → `429 Too Many Requests`; jika sedang shutdown → `503 Service Unavailable`.
    - Sukses → `202 Accepted` (`{"ok":true,"queued":N}`).
- **Graceful Shutdown (`SIGINT` / `SIGTERM`):**
  1. Hentikan listener HTTP/Unix socket terlebih dulu (timeout 5 detik) agar tidak ada request baru masuk.
  2. Tutup queue & drain sisa pesan di `Dispatcher` (timeout 10 detik).
  3. Hapus file Unix socket saat keluar.

### B. Subcommand `send-telemetry emit` (CLI Producer)

- **Flags:**
  - `-socket` (default `/run/send-telemetry/notify.sock`)
  - `-endpoint` (default `os.Getenv("NOTIFY_ENDPOINT")` — jika diset ke URL `http(s)://...`, kirim via HTTP alih-alih Unix socket)
  - `-timeout` (default `5s`)
  - `-source` (contoh: `ssh`, `auditd`, `fail2ban`, `falco`)
  - `-severity` (default `info`; pilihan: `info`, `warn`, `critical`, `ok`)
  - `-icon` (opsional, menimpa ikon default severity)
  - `-title` (judul event)
  - `-meta` (repeatable flag, baris metadata di bawah judul)
  - `-summary` (ringkasan singkat)
  - `-stats` (baris statistik opsional)
  - `-section-title` (judul section saat mengirim detail)
  - `-section-icon` (default `📋`)
  - `-details` (baris detail dipisah `\n`)
  - `-details-stdin` (bool: baca baris detail section dari `stdin`)
  - `-raw-html` (bool: baca pesan HTML utuh langsung dari `stdin`, untuk drop-in replacement di `ssh-notify`)
  - `-json` (bool: baca payload JSON `Event` lengkap dari `stdin`)

### C. Contoh Interaksi Langsung

1. **Trial & error lokal tanpa token (`-dry-run`):**
   ```bash
   go run . serve -socket /tmp/notify.sock -http 127.0.0.1:9911 -dry-run
   ```
2. **Kirim event terstruktur via CLI (`emit`):**
   ```bash
   go run . emit -socket /tmp/notify.sock \
     -source auditd -severity warn \
     -title "Perubahan /etc/sudoers" \
     -meta "user: pamungkas" \
     -summary "File konfigurasi sensitif dimodifikasi" \
     -section-title "DETAIL" \
     -details $'path: /etc/sudoers\nuid: 0\ncomm: visudo\nsyscall: openat'
   ```
3. **Integrasi passthrough 1 baris di `ssh-notify`:**
   ```bash
   printf '%s' "$1" | /usr/local/bin/send-telemetry emit -raw-html
   ```
4. **Kirim langsung via `curl` ke Unix socket:**
   ```bash
   curl --unix-socket /tmp/notify.sock -X POST http://localhost/notify \
     -H 'Content-Type: application/json' \
     -d '{"source":"fail2ban","severity":"critical","title":"IP diblokir","summary":"5x gagal login SSH","sections":[{"icon":"🚫","title":"DETAIL","lines":["ip: 203.0.113.10","jail: sshd"]}]}'
   ```
5. **Kirim via HTTP localhost webhook (untuk `Falco` / container):**
   ```bash
   curl -X POST http://127.0.0.1:9911/notify \
     -H 'Content-Type: application/json' \
     -d '{"source":"falco","severity":"critical","title":"Shell spawn di container","summary":"Container: api-prod"}'
   ```

---

## 4. Spesifikasi Format Pesan (Mengacu ke `ssh-notify`)

Referensi format asli ada di:
`/home/pamungkas/Dev/Server/backup-bekal-id-20261126/etc_and_bin/bin/ssh-notify`
(baca file tersebut sebelum menulis formatter agar perilakunya konsisten 100%).

- **API Telegram:** `POST {BaseURL}/bot{BotToken}/sendMessage` (`application/x-www-form-urlencoded`) dengan `chat_id`, `parse_mode=HTML`, `disable_web_page_preview=true`, `text`.
- **Kontrak JSON `Event` & `Section`:**
  - `Event`: `source`, `severity`, `icon`, `title`, `meta` (`[]string`), `summary`, `stats`, `sections` (`[]Section`), `raw_html`, `timestamp`.
  - `Section`: `icon`, `title`, `count`, `lines` (`[]string`), `raw_lines` (`bool`).
- **Mode `raw_html`:** passthrough HTML apa adanya; jika melebihi `4000` rune, pecah aman berdasarkan `\n\n` atau batas rune `<= 4000`.
- **Mode terstruktur:**
  - Escape semua teks input dengan `html.EscapeString` (kecuali `raw_html` atau `section.raw_lines == true`).
  - Ikon default severity: `critical` → `🚨`, `warn` → `⚠️`, `ok` → `✅`, `info` → `ℹ️`, default → `🔔`.
  - Baris header: `{icon} {title} · {HH:MM}` + ` <code>[{source}]</code>` (jika `source` ada), diikuti baris `meta` non-kosong.
  - Gabungkan `header`, `summary`, dan `stats` menjadi blok `top` dipisah `\n\n`.
  - Setiap `section`:
    - Heading: `{icon} {title}` (tambah ` ({count})` bila `count > 0`).
    - Gunakan `<blockquote expandable>` bila jumlah baris `> 3`, selainnya `<blockquote>`.
    - Potong isi section maksimal `3000` byte; jika ada baris terpotong, tambahkan `… +N lainnya (dipotong)` (meniru fungsi `fit()` di `ssh-notify`). Jika baris pertama sendiri sudah melebihi `3000` byte, potong aman di batas UTF-8 rune dengan akhiran `…`.
  - Jika total gabungan `top` + semua section `<= 3900` rune, kirim sebagai **1 pesan**. Jika `> 3900` rune, pecah seperti `ssh-notify`: kirim `top` terlebih dahulu, lalu tiap section sebagai pesan terpisah (masing-masing aman `<= 4000` rune).

---

## 5. Tahapan Kerja & Rencana Commit

Setiap selesai 1 milestone, jalankan test terkait, perbarui `CHANGELOG.md`, lalu buat commit atomik:

1. **Milestone 1 — Baseline & `CHANGELOG.md`**
   - Rapikan baseline scaffold awal + buat `CHANGELOG.md` (`[Unreleased]`).
   - Commit: `chore: initialize project baseline and changelog`
2. **Milestone 2 — Formatter & Kontrak Event (`event.go` + unit test)**
   - Implementasikan struct `Event`/`Section` dan `FormatMessages` dengan guard clauses ketat.
   - Tulis unit test parity `ssh-notify` (`<blockquote>` vs `<blockquote expandable>`, HTML escaping, timestamp `HH:MM`, truncation `3000` byte, split `> 3900` rune, `raw_html`).
   - Update `CHANGELOG.md` + commit: `feat: add ssh-notify compatible event HTML formatter`
3. **Milestone 3 — Telegram Sender, Env Loader & Queue Dispatcher (`telegram.go` + unit test)**
   - Implementasikan `LoadEnvFile`, `TelegramSender` (retry `429` `retry_after` & `5xx`, gagal langsung pada `4xx`), dan `Dispatcher` (bounded queue, rate-limit pacing, mutex-guarded close + drain).
   - Tulis unit test mock `httptest.NewServer` untuk semua jalur error & concurrency.
   - Update `CHANGELOG.md` + commit: `feat: add rate-limited telegram sender and queue dispatcher`
4. **Milestone 4 — HTTP/Unix Socket Server & CLI (`server.go` + `main.go` + E2E test)**
   - Implementasikan `NewHandler` (`/healthz`, `/notify`), `ListenUnix` (aman via `os.Lstat`), subcommand `serve` & `emit`, serta graceful shutdown.
   - Tulis integration test end-to-end (Unix socket -> `Dispatcher` -> mock Telegram) + test proteksi `ListenUnix` terhadap regular file.
   - Update `CHANGELOG.md` + commit: `feat: add serve daemon and emit CLI over unix socket and loopback http`
5. **Milestone 5 — Systemd Template & Dokumentasi Lengkap**
   - Buat `deploy/send-telemetry.service` (`RuntimeDirectory=send-telemetry`, `Restart=always`, memakai `/etc/ssh-telegram-alert.conf`).
   - Tulis `README.md` lengkap (arsitektur, semua cara interaksi, trial & error `-dry-run`, integrasi `ssh-notify`, build & deploy).
   - Update `CHANGELOG.md` + commit: `docs: add systemd unit template and usage documentation`

---

## 6. Checklist Verifikasi Wajib

Sebelum menyatakan implementasi selesai:

- [ ] `gofmt -l .` tidak mencetak output apa pun (exit `0`).
- [ ] `go vet ./...` lulus tanpa error/warning (exit `0`).
- [ ] `go test -v -race ./...` seluruh test `PASS` tanpa race condition.
- [ ] Smoke test lokal end-to-end dengan `-dry-run`:
  - Jalankan `serve -socket /tmp/st-smoke.sock -http 127.0.0.1:19911 -dry-run`
  - Uji `emit` terstruktur (>3 baris → `<blockquote expandable>`)
  - Uji `emit -raw-html` via stdin
  - Uji `curl --unix-socket /tmp/st-smoke.sock` dan `curl http://127.0.0.1:19911/notify`
  - Kirim `SIGTERM` dan pastikan file `/tmp/st-smoke.sock` terhapus bersih.
- [ ] `git status --short` bersih (tidak ada binary atau file sementara tertinggal), `git log --oneline` rapi per milestone, dan `CHANGELOG.md` sinkron.
