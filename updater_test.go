package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAndCompareSemver(t *testing.T) {
	a, ok := parseSemver("v0.1.2")
	if !ok || a != [3]int{0, 1, 2} {
		t.Fatalf("parseSemver(v0.1.2) = (%v, %v)", a, ok)
	}
	b, ok := parseSemver("0.1.10-rc1")
	if !ok || b != [3]int{0, 1, 10} {
		t.Fatalf("parseSemver(0.1.10-rc1) = (%v, %v)", b, ok)
	}
	if compareSemver(a, b) != -1 {
		t.Errorf("expected 0.1.2 < 0.1.10")
	}
	if compareSemver(b, b) != 0 {
		t.Errorf("expected 0.1.10 == 0.1.10")
	}

	for _, bad := range []string{"", "v", "1.2.3.4", "1.abc.3", "-1.0.0"} {
		if _, ok := parseSemver(bad); ok {
			t.Errorf("parseSemver(%q) expected false", bad)
		}
	}
}

func TestExtractChangelogBetween(t *testing.T) {
	md := `# Changelog

## [Unreleased]
- Work in progress

## [0.3.0] - 2026-12-05
### Added
- Feature three

## [0.2.0] - 2026-12-01
### Added
- Feature two

## [0.1.0] - 2026-11-30
### Added
- Initial release
`

	got := extractChangelogBetween(md, "0.1.0", "0.3.0")
	if !strings.Contains(got, "## [0.3.0]") || !strings.Contains(got, "## [0.2.0]") {
		t.Fatalf("expected 0.2.0 and 0.3.0 in extracted changelog:\n%s", got)
	}
	if strings.Contains(got, "## [0.1.0]") || strings.Contains(got, "Unreleased") {
		t.Fatalf("unexpected 0.1.0 or Unreleased in extracted changelog:\n%s", got)
	}
}

func TestFetchLatestReleaseFallback(t *testing.T) {
	t.Run("tier 1 github api", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"tag_name":"v0.2.0","body":"notes","html_url":"https://github.com/o/r/releases/tag/v0.2.0"}`))
		}))
		defer api.Close()

		u := &updaterClient{Repo: "o/r", APIBaseURL: api.URL, HTTPClient: api.Client()}
		info, err := u.fetchLatestRelease(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.TagName != "v0.2.0" || info.Body != "notes" {
			t.Fatalf("unexpected info: %+v", info)
		}
	})

	t.Run("tier 2 redirect fallback when api returns 403", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer api.Close()

		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/o/r/releases/latest" {
				http.Redirect(w, r, "/o/r/releases/tag/v0.2.5", http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer web.Close()

		u := &updaterClient{Repo: "o/r", APIBaseURL: api.URL, WebBaseURL: web.URL, HTTPClient: web.Client()}
		info, err := u.fetchLatestRelease(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.TagName != "v0.2.5" {
			t.Fatalf("TagName = %q, want v0.2.5", info.TagName)
		}
	})

	t.Run("tier 3 git tags fallback", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer api.Close()

		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer web.Close()

		u := &updaterClient{
			Repo:       "o/r",
			APIBaseURL: api.URL,
			WebBaseURL: web.URL,
			HTTPClient: api.Client(),
			GitTagsFn: func(context.Context, string) ([]string, error) {
				return []string{"v0.1.0", "v0.3.1", "v0.2.9", "not-semver"}, nil
			},
		}
		info, err := u.fetchLatestRelease(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.TagName != "v0.3.1" {
			t.Fatalf("TagName = %q, want v0.3.1", info.TagName)
		}
	})
}

func makeTestTarGz(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for name, data := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("WriteHeader(%s): %v", name, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("Write(%s): %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	return buf.Bytes()
}

func TestDownloadAndUpgradeAtomic(t *testing.T) {
	newBinary := []byte("#!/bin/sh\necho new-toaster-0.2.0\n")
	archiveBytes := makeTestTarGz(t, map[string][]byte{
		"toaster":                newBinary,
		"deploy/toaster.service": []byte("[Unit]\n"),
	})
	sum := sha256.Sum256(archiveBytes)
	validChecksums := fmt.Sprintf("%x  toaster-linux-amd64.tar.gz\n", sum)

	t.Run("verifies sha256 and replaces executable atomically", func(t *testing.T) {
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
				_, _ = w.Write([]byte(validChecksums))
				return
			}
			if strings.HasSuffix(r.URL.Path, "/toaster-linux-amd64.tar.gz") {
				_, _ = w.Write(archiveBytes)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer web.Close()

		targetExe := filepath.Join(t.TempDir(), "toaster")
		if err := os.WriteFile(targetExe, []byte("old-binary"), 0o755); err != nil {
			t.Fatalf("write targetExe: %v", err)
		}

		u := &updaterClient{Repo: "o/r", WebBaseURL: web.URL, HTTPClient: web.Client()}
		if err := downloadAndUpgradePlatform(context.Background(), u, "v0.2.0", targetExe, "linux", "amd64"); err != nil {
			t.Fatalf("downloadAndUpgradePlatform unexpected error: %v", err)
		}

		got, err := os.ReadFile(targetExe)
		if err != nil {
			t.Fatalf("read replaced exe: %v", err)
		}
		if !bytes.Equal(got, newBinary) {
			t.Errorf("replaced binary = %q, want %q", got, newBinary)
		}
		info, err := os.Stat(targetExe)
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("perm = %v (err=%v), want 0755", info.Mode().Perm(), err)
		}
	})

	t.Run("rejects checksum mismatch without touching existing binary", func(t *testing.T) {
		badChecksums := strings.Repeat("0", 64) + "  toaster-linux-amd64.tar.gz\n"
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
				_, _ = w.Write([]byte(badChecksums))
				return
			}
			_, _ = w.Write(archiveBytes)
		}))
		defer web.Close()

		targetExe := filepath.Join(t.TempDir(), "toaster")
		if err := os.WriteFile(targetExe, []byte("keep-old"), 0o755); err != nil {
			t.Fatalf("write targetExe: %v", err)
		}

		u := &updaterClient{Repo: "o/r", WebBaseURL: web.URL, HTTPClient: web.Client()}
		if err := downloadAndUpgradePlatform(context.Background(), u, "v0.2.0", targetExe, "linux", "amd64"); err == nil {
			t.Fatal("expected checksum mismatch error, got nil")
		}

		got, _ := os.ReadFile(targetExe)
		if string(got) != "keep-old" {
			t.Errorf("target binary was modified on checksum failure: %q", got)
		}
	})

	t.Run("rejects archive missing toaster binary", func(t *testing.T) {
		missingArchive := makeTestTarGz(t, map[string][]byte{"README.md": []byte("hello")})
		missingSum := sha256.Sum256(missingArchive)
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
				_, _ = fmt.Fprintf(w, "%x  toaster-linux-amd64.tar.gz\n", missingSum)
				return
			}
			_, _ = w.Write(missingArchive)
		}))
		defer web.Close()

		targetExe := filepath.Join(t.TempDir(), "toaster")
		if err := os.WriteFile(targetExe, []byte("keep-old"), 0o755); err != nil {
			t.Fatalf("write targetExe: %v", err)
		}

		u := &updaterClient{Repo: "o/r", WebBaseURL: web.URL, HTTPClient: web.Client()}
		if err := downloadAndUpgradePlatform(context.Background(), u, "v0.2.0", targetExe, "linux", "amd64"); err == nil {
			t.Fatal("expected missing binary error, got nil")
		}
	})
}
