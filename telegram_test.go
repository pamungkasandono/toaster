package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoadEnvFile(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "alert.conf")
	content := strings.Join([]string{
		"# Telegram configuration",
		"",
		`BOT_TOKEN="123:ABC=DEF"`,
		`export CHAT_ID='-100123456'`,
		`PLAIN=hello_world # inline comment`,
		`QUOTED_COMMENT="val=1" # keep comment outside`,
	}, "\n")
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	got, err := LoadEnvFile(envPath)
	if err != nil {
		t.Fatalf("LoadEnvFile unexpected error: %v", err)
	}

	expected := map[string]string{
		"BOT_TOKEN":      "123:ABC=DEF",
		"CHAT_ID":        "-100123456",
		"PLAIN":          "hello_world",
		"QUOTED_COMMENT": "val=1",
	}
	for k, want := range expected {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}

	badPath := filepath.Join(dir, "bad.conf")
	if err := os.WriteFile(badPath, []byte("NO_EQUALS_LINE\n"), 0o600); err != nil {
		t.Fatalf("write bad env file: %v", err)
	}
	if _, err := LoadEnvFile(badPath); err == nil {
		t.Fatal("expected error for malformed env line, got nil")
	}

	if _, err := LoadEnvFile(filepath.Join(dir, "missing.conf")); err == nil {
		t.Fatal("expected error for missing env file, got nil")
	}
}

func TestResolveTelegramConfig(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "alert.conf")
	if err := os.WriteFile(envPath, []byte("BOT_TOKEN=file-token\nCHAT_ID=file-chat\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	t.Run("env vars take precedence without needing file", func(t *testing.T) {
		t.Setenv("BOT_TOKEN", "env-token")
		t.Setenv("CHAT_ID", "env-chat")

		token, chatID, err := ResolveTelegramConfig(filepath.Join(dir, "nonexistent.conf"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if token != "env-token" || chatID != "env-chat" {
			t.Errorf("got (%q, %q), want (%q, %q)", token, chatID, "env-token", "env-chat")
		}
	})

	t.Run("fallback to file when env unset", func(t *testing.T) {
		t.Setenv("BOT_TOKEN", "")
		t.Setenv("CHAT_ID", "")

		token, chatID, err := ResolveTelegramConfig(envPath)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if token != "file-token" || chatID != "file-chat" {
			t.Errorf("got (%q, %q), want (%q, %q)", token, chatID, "file-token", "file-chat")
		}
	})

	t.Run("error when missing chat_id", func(t *testing.T) {
		t.Setenv("BOT_TOKEN", "only-token")
		t.Setenv("CHAT_ID", "")

		if _, _, err := ResolveTelegramConfig(""); err == nil {
			t.Fatal("expected error when CHAT_ID is missing")
		}
	})
}

func TestParseAndResolveChatTargets(t *testing.T) {
	t.Run("valid multi target", func(t *testing.T) {
		got, err := ParseChatTargets(" group-cctv = -100111 , chatbot-bekal=-100222 , ")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got["group-cctv"] != "-100111" || got["chatbot-bekal"] != "-100222" {
			t.Fatalf("unexpected targets: %v", got)
		}
	})

	t.Run("invalid entries", func(t *testing.T) {
		for _, bad := range []string{"noequals", "empty_id=", "=123"} {
			if _, err := ParseChatTargets(bad); err == nil {
				t.Errorf("ParseChatTargets(%q) expected error, got nil", bad)
			}
		}
	})

	t.Run("env takes precedence over env-file", func(t *testing.T) {
		dir := t.TempDir()
		envPath := filepath.Join(dir, "alert.conf")
		if err := os.WriteFile(envPath, []byte(`CHAT_TARGETS="from-file=-1001"`+"\n"), 0o600); err != nil {
			t.Fatalf("write env file: %v", err)
		}

		t.Setenv("CHAT_TARGETS", "from-env=-1002")
		got, err := ResolveChatTargets(envPath)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got["from-env"] != "-1002" {
			t.Errorf("expected from-env target, got %v", got)
		}

		t.Setenv("CHAT_TARGETS", "")
		got, err = ResolveChatTargets(envPath)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got["from-file"] != "-1001" {
			t.Errorf("expected from-file target, got %v", got)
		}
	})
}

func TestTelegramSenderSuccess(t *testing.T) {
	var gotPath, gotContentType, gotChatID, gotParseMode, gotPreview, gotText string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		gotChatID = r.Form.Get("chat_id")
		gotParseMode = r.Form.Get("parse_mode")
		gotPreview = r.Form.Get("disable_web_page_preview")
		gotText = r.Form.Get("text")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer ts.Close()

	sender := &TelegramSender{
		BaseURL:  ts.URL,
		BotToken: "12345:SECRET",
		ChatID:   "-100999",
		Client:   ts.Client(),
	}
	if err := sender.Send(context.Background(), "<b>hello</b>"); err != nil {
		t.Fatalf("Send unexpected error: %v", err)
	}

	if gotPath != "/bot12345:SECRET/sendMessage" {
		t.Errorf("path = %q, want %q", gotPath, "/bot12345:SECRET/sendMessage")
	}
	if !strings.HasPrefix(gotContentType, "application/x-www-form-urlencoded") {
		t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", gotContentType)
	}
	if gotChatID != "-100999" || gotParseMode != "HTML" || gotPreview != "true" || gotText != "<b>hello</b>" {
		t.Errorf("unexpected form fields: chat_id=%q parse_mode=%q preview=%q text=%q", gotChatID, gotParseMode, gotPreview, gotText)
	}

	if err := sender.SendTo(context.Background(), "-100777", "<b>custom</b>"); err != nil {
		t.Fatalf("SendTo unexpected error: %v", err)
	}
	if gotChatID != "-100777" || gotText != "<b>custom</b>" {
		t.Errorf("SendTo got chat_id=%q text=%q, want -100777 / <b>custom</b>", gotChatID, gotText)
	}
}

func TestTelegramSenderSendMedia(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "snap.png")
	if err := os.WriteFile(imgPath, []byte("PNGDATA"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}

	var gotPath, gotChatID, gotParseMode, gotCaption, gotFilename, gotFileBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
		}
		gotChatID = r.FormValue("chat_id")
		gotParseMode = r.FormValue("parse_mode")
		gotCaption = r.FormValue("caption")

		file, hdr, err := r.FormFile("photo")
		if err != nil {
			t.Errorf("FormFile(photo): %v", err)
		}
		if err == nil {
			gotFilename = hdr.Filename
			buf := make([]byte, 64)
			n, _ := file.Read(buf)
			gotFileBody = string(buf[:n])
			_ = file.Close()
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	sender := &TelegramSender{
		BaseURL:  ts.URL,
		BotToken: "123:ABC",
		Client:   ts.Client(),
	}
	err := sender.SendMedia(context.Background(), "-100555", imgPath, "photo", "<b>CCTV</b>")
	if err != nil {
		t.Fatalf("SendMedia unexpected error: %v", err)
	}
	if gotPath != "/bot123:ABC/sendPhoto" {
		t.Errorf("path = %q, want /bot123:ABC/sendPhoto", gotPath)
	}
	if gotChatID != "-100555" || gotParseMode != "HTML" || gotCaption != "<b>CCTV</b>" {
		t.Errorf("unexpected fields: chat_id=%q parse_mode=%q caption=%q", gotChatID, gotParseMode, gotCaption)
	}
	if gotFilename != "snap.png" || gotFileBody != "PNGDATA" {
		t.Errorf("file = (%q, %q), want (snap.png, PNGDATA)", gotFilename, gotFileBody)
	}
}

func TestTelegramSenderRetry429(t *testing.T) {
	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":1}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	sender := &TelegramSender{
		BaseURL:    ts.URL,
		BotToken:   "tok",
		ChatID:     "chat",
		Client:     ts.Client(),
		MaxRetries: 2,
		RetryDelay: 10 * time.Millisecond,
	}

	start := time.Now()
	if err := sender.Send(context.Background(), "msg"); err != nil {
		t.Fatalf("Send unexpected error: %v", err)
	}
	elapsed := time.Since(start)
	if attempts.Load() != 2 {
		t.Errorf("attempts = %d, want 2", attempts.Load())
	}
	if elapsed < 900*time.Millisecond {
		t.Errorf("elapsed = %v, expected retry_after wait >= 900ms", elapsed)
	}
}

func TestTelegramSenderRetry5xx(t *testing.T) {
	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("bad gateway"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	sender := &TelegramSender{
		BaseURL:    ts.URL,
		BotToken:   "tok",
		ChatID:     "chat",
		Client:     ts.Client(),
		MaxRetries: 3,
		RetryDelay: 10 * time.Millisecond,
	}

	if err := sender.Send(context.Background(), "msg"); err != nil {
		t.Fatalf("Send unexpected error: %v", err)
	}
	if attempts.Load() != 3 {
		t.Errorf("attempts = %d, want 3", attempts.Load())
	}
}

func TestTelegramSenderNoRetry4xx(t *testing.T) {
	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: can't parse entities"}`))
	}))
	defer ts.Close()

	sender := &TelegramSender{
		BaseURL:    ts.URL,
		BotToken:   "tok",
		ChatID:     "chat",
		Client:     ts.Client(),
		MaxRetries: 3,
		RetryDelay: 10 * time.Millisecond,
	}

	err := sender.Send(context.Background(), "<b>broken")
	if err == nil {
		t.Fatal("expected error for 400 response, got nil")
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1 (no retry on 400)", attempts.Load())
	}
	if !strings.Contains(err.Error(), "can't parse entities") {
		t.Errorf("error = %q, expected description", err.Error())
	}
}

func TestTelegramSenderTokenRedaction(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	baseURL := ts.URL
	ts.Close()

	secret := "999999:SUPER_SECRET_BOT_TOKEN"
	sender := &TelegramSender{
		BaseURL:    baseURL,
		BotToken:   secret,
		ChatID:     "chat",
		Client:     &http.Client{Timeout: 500 * time.Millisecond},
		MaxRetries: 1,
		RetryDelay: time.Millisecond,
	}

	err := sender.Send(context.Background(), "msg")
	if err == nil {
		t.Fatal("expected connection error, got nil")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked bot token: %v", err)
	}
}

func TestDispatcherEnqueueDrainAndRateLimit(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	var times []time.Time

	d := NewDispatcher(func(_ context.Context, msg queuedMessage) error {
		mu.Lock()
		sent = append(sent, msg.Text)
		times = append(times, time.Now())
		mu.Unlock()
		return nil
	}, 32, 25*time.Millisecond, nil)

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if err := d.Enqueue([]queuedMessage{{Text: "a"}, {Text: "b"}}); err != nil {
				t.Errorf("goroutine %d Enqueue error: %v", id, err)
			}
		}(g)
	}
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := d.Close(ctx); err != nil {
		t.Fatalf("Close unexpected error: %v", err)
	}
	// Idempotent second Close
	if err := d.Close(ctx); err != nil {
		t.Fatalf("second Close unexpected error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 8 {
		t.Fatalf("len(sent) = %d, want 8", len(sent))
	}
	totalSpan := times[len(times)-1].Sub(times[0])
	if totalSpan < 140*time.Millisecond {
		t.Errorf("total pacing span = %v, expected >= 140ms for 7 intervals of 25ms", totalSpan)
	}
}

func TestDispatcherQueueFullAndClosed(t *testing.T) {
	block := make(chan struct{})
	started := make(chan struct{})
	d := NewDispatcher(func(ctx context.Context, _ queuedMessage) error {
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}, 2, 0, func(string, ...any) {})

	if err := d.Enqueue([]queuedMessage{{Text: "first"}}); err != nil {
		t.Fatalf("first Enqueue failed: %v", err)
	}
	<-started

	// Fill remaining capacity of 2
	if err := d.Enqueue([]queuedMessage{{Text: "second"}, {Text: "third"}}); err != nil {
		t.Fatalf("filling queue failed: %v", err)
	}

	// Queue has 2 items; batch of 2 must fail atomically
	if err := d.Enqueue([]queuedMessage{{Text: "x"}, {Text: "y"}}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("error = %v, want ErrQueueFull", err)
	}

	close(block)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := d.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	if err := d.Enqueue([]queuedMessage{{Text: "after-close"}}); !errors.Is(err, ErrDispatcherClosed) {
		t.Fatalf("error = %v, want ErrDispatcherClosed", err)
	}
}

func TestDispatcherCloseTimeout(t *testing.T) {
	started := make(chan struct{})
	d := NewDispatcher(func(ctx context.Context, _ queuedMessage) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, 4, 0, func(string, ...any) {})

	if err := d.Enqueue([]queuedMessage{{Text: "hang"}}); err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := d.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close error = %v, want context.DeadlineExceeded", err)
	}
}
