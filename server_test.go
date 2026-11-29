package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHandlerHealthz(t *testing.T) {
	d := NewDispatcher(nil, 4, 0, func(string, ...any) {})
	defer func() { _ = d.Close(context.Background()) }()

	h := NewHandler(d, "", nil)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "ok\n" {
		t.Errorf("body = %q, want %q", rec.Body.String(), "ok\n")
	}
}

func TestHandlerNotifyResponses(t *testing.T) {
	t.Run("202 accepted", func(t *testing.T) {
		d := NewDispatcher(nil, 8, 0, func(string, ...any) {})
		defer func() { _ = d.Close(context.Background()) }()
		h := NewHandler(d, "", nil)

		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"title":"Deploy ok","severity":"ok"}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body=%s)", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if resp["ok"] != true || resp["queued"] != float64(1) {
			t.Errorf("unexpected response: %v", resp)
		}
	})

	t.Run("400 invalid JSON or missing title", func(t *testing.T) {
		d := NewDispatcher(nil, 8, 0, func(string, ...any) {})
		defer func() { _ = d.Close(context.Background()) }()
		h := NewHandler(d, "", nil)

		for _, body := range []string{`{invalid`, `{}`, `{"title":"a"}{"title":"b"}`} {
			req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(body))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("body %q: status = %d, want 400", body, rec.Code)
			}
		}
	})

	t.Run("413 body exceeds 64 KiB", func(t *testing.T) {
		d := NewDispatcher(nil, 8, 0, func(string, ...any) {})
		defer func() { _ = d.Close(context.Background()) }()
		h := NewHandler(d, "", nil)

		huge := `{"title":"` + strings.Repeat("a", maxNotifyBodyBytes+100) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(huge))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", rec.Code)
		}
	})

	t.Run("429 queue full and 503 closed", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		d := NewDispatcher(func(ctx context.Context, _ queuedMessage) error {
			select {
			case <-started:
			default:
				close(started)
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		}, 1, 0, func(string, ...any) {})
		h := NewHandler(d, "", nil)

		// First message gets picked up by worker; second fills the 1-slot queue
		for range 2 {
			req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"title":"msg"}`))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("warmup status = %d, want 202", rec.Code)
			}
			<-started
		}

		// Third hits full queue -> 429
		req429 := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"title":"overflow"}`))
		rec429 := httptest.NewRecorder()
		h.ServeHTTP(rec429, req429)
		if rec429.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec429.Code)
		}

		close(release)
		_ = d.Close(context.Background())

		// Closed dispatcher -> 503
		req503 := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"title":"after-close"}`))
		rec503 := httptest.NewRecorder()
		h.ServeHTTP(rec503, req503)
		if rec503.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec503.Code)
		}
	})

	t.Run("400 unknown target", func(t *testing.T) {
		d := NewDispatcher(nil, 4, 0, func(string, ...any) {})
		defer func() { _ = d.Close(context.Background()) }()
		h := NewHandler(d, "-1001", map[string]string{"group-cctv": "-1002"})

		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"target":"unknown-group","title":"Test"}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("400 missing or directory file", func(t *testing.T) {
		d := NewDispatcher(nil, 4, 0, func(string, ...any) {})
		defer func() { _ = d.Close(context.Background()) }()
		h := NewHandler(d, "-1001", nil)

		dir := t.TempDir()
		for _, payload := range []string{
			fmt.Sprintf(`{"file":%q}`, filepath.Join(dir, "missing.jpg")),
			fmt.Sprintf(`{"file":%q}`, dir),
		} {
			req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(payload))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("payload %s: status = %d, want 400", payload, rec.Code)
			}
		}
	})
}

func TestValidateLoopbackAddr(t *testing.T) {
	valid := []string{"127.0.0.1:9911", "127.0.0.1:0", "[::1]:9911", "localhost:9911"}
	for _, addr := range valid {
		if err := ValidateLoopbackAddr(addr); err != nil {
			t.Errorf("ValidateLoopbackAddr(%q) unexpected error: %v", addr, err)
		}
	}

	invalid := []string{"", "0.0.0.0:9911", ":9911", "[::]:9911", "192.168.1.5:9911", "example.com:9911", "127.0.0.1:"}
	for _, addr := range invalid {
		if err := ValidateLoopbackAddr(addr); err == nil {
			t.Errorf("ValidateLoopbackAddr(%q) expected error, got nil", addr)
		}
	}
}

func TestListenUnixProtection(t *testing.T) {
	dir := t.TempDir()

	t.Run("creates socket with 0660 and replaces stale socket", func(t *testing.T) {
		sockPath := filepath.Join(dir, "ok.sock")
		ln1, err := ListenUnix(sockPath, 0o660)
		if err != nil {
			t.Fatalf("first ListenUnix failed: %v", err)
		}
		info, err := os.Lstat(sockPath)
		if err != nil {
			t.Fatalf("stat socket: %v", err)
		}
		if info.Mode().Perm() != 0o660 {
			t.Errorf("perm = %o, want 0660", info.Mode().Perm())
		}
		_ = ln1.Close()

		// Simulate stale socket left behind on disk
		ln2, err := ListenUnix(sockPath, 0o660)
		if err != nil {
			t.Fatalf("second ListenUnix over stale socket failed: %v", err)
		}
		_ = ln2.Close()
		_ = os.Remove(sockPath)
	})

	t.Run("refuses to remove regular file", func(t *testing.T) {
		regPath := filepath.Join(dir, "important.txt")
		if err := os.WriteFile(regPath, []byte("keep-me"), 0o600); err != nil {
			t.Fatalf("write regular file: %v", err)
		}
		if _, err := ListenUnix(regPath, 0o660); err == nil {
			t.Fatal("expected ListenUnix to refuse overwriting regular file")
		}
		got, err := os.ReadFile(regPath)
		if err != nil || string(got) != "keep-me" {
			t.Fatalf("regular file was modified or removed: content=%q err=%v", string(got), err)
		}
	})

	t.Run("refuses to remove symlink", func(t *testing.T) {
		targetPath := filepath.Join(dir, "target.txt")
		if err := os.WriteFile(targetPath, []byte("safe"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		symPath := filepath.Join(dir, "link.sock")
		if err := os.Symlink(targetPath, symPath); err != nil {
			t.Fatalf("create symlink: %v", err)
		}
		if _, err := ListenUnix(symPath, 0o660); err == nil {
			t.Fatal("expected ListenUnix to refuse removing symlink")
		}
		if _, err := os.Lstat(symPath); err != nil {
			t.Fatalf("symlink should still exist: %v", err)
		}
	})
}

func TestEndToEndUnixAndLoopbackToMockTelegram(t *testing.T) {
	var tgMu sync.Mutex
	var delivered []string
	var chatIDs []string
	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		tgMu.Lock()
		chatIDs = append(chatIDs, r.Form.Get("chat_id"))
		delivered = append(delivered, r.Form.Get("text"))
		tgMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgServer.Close()

	t.Setenv("BOT_TOKEN", "e2e-token")
	t.Setenv("CHAT_ID", "-10042")
	t.Setenv("CHAT_TARGETS", "group-cctv=-10099")

	sockPath := filepath.Join(t.TempDir(), "n.sock")
	httpAddrCh := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr bytes.Buffer
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveWithContext(ctx, serveConfig{
			Socket:          sockPath,
			HTTPAddr:        "127.0.0.1:0",
			RateLimit:       10 * time.Millisecond,
			QueueSize:       16,
			TelegramBaseURL: tgServer.URL,
			OnReady: func(addr string) {
				httpAddrCh <- addr
			},
		}, &stdout, &stderr)
	}()

	httpAddr := <-httpAddrCh

	// 1. Send via Unix socket
	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(dctx, "unix", sockPath)
			},
		},
		Timeout: 2 * time.Second,
	}
	defer unixClient.CloseIdleConnections()

	resp1, err := unixClient.Post("http://localhost/notify", "application/json", strings.NewReader(`{"source":"ssh","severity":"ok","title":"Unix Login"}`))
	if err != nil {
		t.Fatalf("POST unix /notify failed: %v", err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusAccepted {
		t.Fatalf("unix /notify status = %d, want 202", resp1.StatusCode)
	}

	// 2. Send via loopback HTTP to named target group-cctv
	resp2, err := http.Post(fmt.Sprintf("http://%s/notify", httpAddr), "application/json", strings.NewReader(`{"target":"group-cctv","source":"falco","severity":"critical","title":"Loopback Alert"}`))
	if err != nil {
		t.Fatalf("POST http /notify failed: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusAccepted {
		t.Fatalf("http /notify status = %d, want 202", resp2.StatusCode)
	}

	// 3. Trigger graceful shutdown and verify drain + socket removal
	cancel()
	if err := <-serveDone; err != nil {
		t.Fatalf("serveWithContext returned error: %v (stderr=%s)", err, stderr.String())
	}

	if _, err := os.Lstat(sockPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected socket %q to be removed on shutdown, stat err=%v", sockPath, err)
	}

	tgMu.Lock()
	defer tgMu.Unlock()
	if len(delivered) != 2 {
		t.Fatalf("delivered = %d messages, want 2 (%v)", len(delivered), delivered)
	}
	if chatIDs[0] != "-10042" || chatIDs[1] != "-10099" {
		t.Errorf("chatIDs = %v, want [-10042 -10099]", chatIDs)
	}
	joined := strings.Join(delivered, "\n")
	if !strings.Contains(joined, "Unix Login") || !strings.Contains(joined, "Loopback Alert") {
		t.Errorf("unexpected delivered messages:\n%s", joined)
	}
}
