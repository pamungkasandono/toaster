# Changelog

Semua perubahan penting pada project ini dicatat di file ini.

Format mengikuti [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) dan project ini mengikuti [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed
- **Renamed to `toaster`**: Renamed Go module, CLI binary (`toaster`), default Unix socket (`/run/toaster/notify.sock`), systemd unit (`deploy/toaster.service`), and system group (`toaster`) from `send-telemetry`.

## [0.0.1] - 2026-11-30

### Added
- Baseline project Go stdlib-only (`go 1.26.3`), rencana implementasi di `PLAN.md`, dan `CHANGELOG.md`.
- Menambahkan pola `*.sock` pada `.gitignore`.
- Kontrak `Event` & `Section` serta `FormatMessages` di `event.go` dengan paritas format `ssh-notify` (severity icons, HTML escaping, `<blockquote>` vs `<blockquote expandable>`, pemotongan 3000 byte aman UTF-8/HTML entity, pemecahan pesan >3900 rune, dan mode passthrough `raw_html`), lengkap dengan unit test di `event_test.go`.
- Loader konfigurasi env file (`LoadEnvFile`, `ResolveTelegramConfig`), `TelegramSender` (retry `429` dengan `retry_after`, backoff `5xx`/network error, fail-fast `4xx`, redaksi token di error), serta `Dispatcher` (bounded queue, rate-limit pacing, dan drain saat shutdown) di `telegram.go`, lengkap dengan unit test di `telegram_test.go`.
- HTTP/Unix socket server (`NewHandler`, `ListenUnix` dengan proteksi `os.Lstat`, `ListenLoopback`, `serveWithContext` dengan graceful shutdown) di `server.go` beserta integration test di `server_test.go`.
- CLI subcommand `serve` dan `emit` (terstruktur via flag, `-details-stdin`, `-raw-html`, `-json`, Unix socket atau `-endpoint` HTTP/HTTPS) di `main.go` beserta unit/integration test di `main_test.go`.
- Template systemd unit di `deploy/send-telemetry.service` dengan `RuntimeDirectory=send-telemetry`, `Restart=always`, dan konfigurasi `/etc/ssh-telegram-alert.conf`.
- Mengabaikan direktori editor `.vscode/` pada `.gitignore`.
- Menambahkan `justfile` untuk task runner lokal (`fmt`, `fmt-check`, `vet`, `test`, `check`, `build`, `dry-run`, `emit-test`, `clean`).
- Routing multi-chat via `Event.Target` / flag `emit -target` dan konfigurasi `CHAT_TARGETS` (`ParseChatTargets`, `ResolveChatTargets`, `TelegramSender.SendTo`) beserta unit/integration test.
- Dukungan lampiran file lokal (`Event.File`, `Event.MediaType`, flag `emit -file` & `-media-type`, upload streaming `multipart/form-data` ke `sendPhoto`/`sendVideo`/`sendDocument`, dan fallback caption >1024 rune) beserta unit/integration test.
- Flag versi `-v` / `--version` / `version` dengan single source of truth dari file `VERSION` (`//go:embed VERSION`).

### Changed
- Mereset `main.go` placeholder untuk persiapan arsitektur subcommand `serve` dan `emit`.
- Mengimplementasikan entrypoint CLI `main.go` dengan dispatch subcommand `serve` dan `emit`.
- Melengkapi `README.md` dengan dokumentasi arsitektur, kontrak JSON, seluruh cara interaksi, integrasi 1 baris `ssh-notify`, panduan trial & error `-dry-run`, serta panduan deploy systemd.
- Memperjelas output bantuan `-h` pada root command, `serve`, dan `emit` di `main.go` beserta contoh pemakaian pada setiap opsi flag.
- Mengaktifkan `Group=telemetry` pada `deploy/send-telemetry.service` dan melengkapi panduan setup group `telemetry` non-root di `README.md`.
