# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- **Uninstall Script (`deploy/uninstall.sh`)**: Added standalone `uninstall.sh` to stop/disable `toaster.service`, remove the binary and unit file cleanly, and optionally remove the `toaster` group (`--purge`) while keeping `/etc/ssh-telegram-alert.conf` intact.

## [0.1.0] - 2026-11-30

### Added
- **GitHub Release Packaging & Installer**: Added `deploy/install.sh` (supports both offline tarballs and one-line GitHub Release installs with SHA-256 verification and safe systemd unit preservation), `just package` / `just release` tasks, and `.github/workflows/release.yml` for `linux/amd64` and `linux/arm64`.
- **Self-Updater (`toaster update`)**: Added `update` command with 3-tier GitHub release lookup (API, web redirect, and `git ls-remote` fallback), multi-version changelog display, SHA-256 verification, atomic binary replacement, and optional `systemd` service restart.

### Changed
- **Renamed Project to `toaster`**: Renamed the Go module, binary (`toaster`), default Unix socket (`/run/toaster/notify.sock`), systemd unit (`deploy/toaster.service`), and system group (`toaster`) from `send-telemetry`.
- **Simple English Localization**: Localized CLI messages, help output, section truncation notices, and documentation to simple, natural English.

## [0.0.1] - 2026-11-30

### Added
- **Centralized Notification Daemon (`serve`)**: Added zero-dependency Go daemon listening on Unix socket (`0660`, safe `os.Lstat` cleanup) and optional loopback-only HTTP (`-http`), with bounded queuing, rate-limited delivery, automatic retries on `429` (`retry_after`) and `5xx`, `-dry-run` mode, and graceful shutdown.
- **Producer CLI (`emit`)**: Added structured event flags (`-source`, `-severity`, `-title`, `-meta`, `-summary`, `-stats`, `-details`, `-details-stdin`), `-raw-html` passthrough for `ssh-notify`, `-json` stdin input, and HTTP `-endpoint` / `NOTIFY_ENDPOINT` support.
- **HTML Message Formatter**: Added `ssh-notify`-compatible rendering with HTML escaping, `<blockquote>` vs `<blockquote expandable>`, UTF-8/entity-safe 3000-byte section truncation, and automatic splitting over 3900 runes.
- **Multi-Chat Routing (`-target`)**: Added optional `CHAT_TARGETS` alias mapping so producers can target specific chats without holding credentials.
- **Local File Attachments (`-file`)**: Added streaming `multipart/form-data` uploads to `sendPhoto`, `sendVideo`, and `sendDocument` with automatic extension detection, `-media-type` overrides, and 1024-rune caption splitting.
- **Version Command (`-v`)**: Added `-v`, `--version`, and `version` backed by a single `VERSION` file.
- **Systemd Unit & Task Runner**: Added `deploy/toaster.service` with `Group=toaster` and `justfile` recipes for local checks and builds.
