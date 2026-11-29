package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxNotifyBodyBytes   = 64 << 10
	maxTelegramFileBytes = 50 << 20
)

// NewHandler creates the HTTP router for /healthz and /notify.
func NewHandler(d *Dispatcher, defaultChatID string, targets map[string]string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("POST /notify", func(w http.ResponseWriter, r *http.Request) {
		handleNotify(w, r, d, defaultChatID, targets)
	})
	return mux
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok\n")
}

func handleNotify(w http.ResponseWriter, r *http.Request, d *Dispatcher, defaultChatID string, targets map[string]string) {
	if d == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "dispatcher unavailable")
		return
	}

	ev, status, err := decodeNotifyEvent(w, r)
	if err != nil {
		writeJSONError(w, status, err.Error())
		return
	}

	chatID, err := resolveTargetChatID(ev.Target, defaultChatID, targets)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := validateNotifyFile(ev.File); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	msgs, err := BuildQueuedMessages(ev, chatID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := d.Enqueue(msgs); err != nil {
		writeEnqueueError(w, err)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":     true,
		"queued": len(msgs),
	})
}

func resolveTargetChatID(target, defaultChatID string, targets map[string]string) (string, error) {
	key := strings.TrimSpace(target)
	if key == "" {
		return defaultChatID, nil
	}
	chatID, ok := targets[key]
	if !ok {
		return "", fmt.Errorf("unknown target %q", key)
	}
	return chatID, nil
}

func validateNotifyFile(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil
	}
	info, err := os.Stat(trimmed)
	if err != nil {
		return fmt.Errorf("invalid file %q: %w", trimmed, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("file %q must be a regular file", trimmed)
	}
	if info.Size() > maxTelegramFileBytes {
		return fmt.Errorf("file %q exceeds %d MiB Telegram limit", trimmed, maxTelegramFileBytes>>20)
	}
	return nil
}

func decodeNotifyEvent(w http.ResponseWriter, r *http.Request) (Event, int, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxNotifyBodyBytes)
	dec := json.NewDecoder(r.Body)

	var ev Event
	if err := dec.Decode(&ev); err != nil {
		return Event{}, decodeErrorStatus(err), decodeErrorMessage(err)
	}

	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return ev, http.StatusOK, nil
	}
	if err != nil {
		return Event{}, decodeErrorStatus(err), decodeErrorMessage(err)
	}
	return Event{}, http.StatusBadRequest, errors.New("request body must contain a single JSON object")
}

func decodeErrorStatus(err error) int {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func decodeErrorMessage(err error) error {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return errors.New("request body too large")
	}
	return fmt.Errorf("invalid JSON payload: %w", err)
}

func writeEnqueueError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrQueueFull) {
		writeJSONError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	if errors.Is(err, ErrDispatcherClosed) {
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSONError(w, http.StatusInternalServerError, err.Error())
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ValidateLoopbackAddr ensures addr binds only to localhost, 127.0.0.0/8, or ::1.
func ValidateLoopbackAddr(addr string) error {
	if strings.TrimSpace(addr) == "" {
		return errors.New("http address is empty")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid http address %q: %w", addr, err)
	}
	if strings.TrimSpace(port) == "" {
		return fmt.Errorf("invalid http address %q: port is required", addr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("http address %q must bind to loopback (127.0.0.1, ::1, or localhost)", addr)
	}
	return nil
}

// ListenLoopback opens a TCP listener restricted to loopback addresses.
func ListenLoopback(addr string) (net.Listener, error) {
	if err := ValidateLoopbackAddr(addr); err != nil {
		return nil, err
	}
	return net.Listen("tcp", addr)
}

// ListenUnix removes a stale Unix socket safely via Lstat, then listens with perm.
func ListenUnix(path string, perm os.FileMode) (net.Listener, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("unix socket path is empty")
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen unix %q: %w", path, err)
	}
	if err := os.Chmod(path, perm); err != nil {
		_ = ln.Close()
		_ = removeStaleSocket(path)
		return nil, fmt.Errorf("chmod socket %q: %w", path, err)
	}
	return ln, nil
}

func removeStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat socket %q: %w", path, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to remove non-socket path %q (mode %s)", path, fi.Mode())
	}
	return os.Remove(path)
}

type serveConfig struct {
	Socket          string
	HTTPAddr        string
	EnvFile         string
	RateLimit       time.Duration
	QueueSize       int
	DryRun          bool
	TelegramBaseURL string
	OnReady         func(httpAddr string)
}

func serveWithContext(ctx context.Context, cfg serveConfig, stdout, stderr io.Writer) error {
	if err := validateServeConfig(cfg); err != nil {
		return err
	}
	sendFn, defaultChatID, targets, err := buildSendConfig(cfg, stdout)
	if err != nil {
		return err
	}

	listeners, httpAddr, err := openServeListeners(cfg)
	if err != nil {
		return err
	}

	logErr := log.New(stderr, "", log.LstdFlags).Printf
	dispatcher := NewDispatcher(sendFn, cfg.QueueSize, cfg.RateLimit, logErr)
	srv := &http.Server{
		Handler:           NewHandler(dispatcher, defaultChatID, targets),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, len(listeners))
	var wg sync.WaitGroup
	for _, ln := range listeners {
		wg.Add(1)
		go serveListener(&wg, srv, ln, errCh)
	}

	if cfg.OnReady != nil {
		cfg.OnReady(httpAddr)
	}

	serveErr := waitForShutdownSignal(ctx, errCh)
	shutdownServerAndDrain(srv, &wg, dispatcher, cfg.Socket, logErr)
	return serveErr
}

func validateServeConfig(cfg serveConfig) error {
	if strings.TrimSpace(cfg.Socket) == "" && strings.TrimSpace(cfg.HTTPAddr) == "" {
		return errors.New("at least one of -socket or -http must be configured")
	}
	if cfg.QueueSize <= 0 {
		return errors.New("queue-size must be positive")
	}
	if cfg.RateLimit < 0 {
		return errors.New("rate-limit cannot be negative")
	}
	if strings.TrimSpace(cfg.HTTPAddr) != "" {
		return ValidateLoopbackAddr(cfg.HTTPAddr)
	}
	return nil
}

func buildSendConfig(cfg serveConfig, stdout io.Writer) (func(context.Context, queuedMessage) error, string, map[string]string, error) {
	if cfg.DryRun {
		targets, err := ParseChatTargets(os.Getenv("CHAT_TARGETS"))
		if err != nil {
			return nil, "", nil, err
		}
		return dryRunSend(stdout), "", targets, nil
	}
	token, chatID, err := ResolveTelegramConfig(cfg.EnvFile)
	if err != nil {
		return nil, "", nil, err
	}
	targets, err := ResolveChatTargets(cfg.EnvFile)
	if err != nil {
		return nil, "", nil, err
	}
	sender := &TelegramSender{
		BaseURL:  cfg.TelegramBaseURL,
		BotToken: token,
		ChatID:   chatID,
	}
	return sender.SendQueued, chatID, targets, nil
}

func openServeListeners(cfg serveConfig) ([]net.Listener, string, error) {
	var listeners []net.Listener
	if strings.TrimSpace(cfg.Socket) != "" {
		ln, err := ListenUnix(cfg.Socket, 0o660)
		if err != nil {
			return nil, "", err
		}
		listeners = append(listeners, ln)
	}

	httpAddr := ""
	if strings.TrimSpace(cfg.HTTPAddr) != "" {
		ln, err := ListenLoopback(cfg.HTTPAddr)
		if err != nil {
			closeListeners(listeners, cfg.Socket)
			return nil, "", err
		}
		httpAddr = ln.Addr().String()
		listeners = append(listeners, ln)
	}
	return listeners, httpAddr, nil
}

func closeListeners(listeners []net.Listener, socketPath string) {
	for _, ln := range listeners {
		_ = ln.Close()
	}
	if strings.TrimSpace(socketPath) != "" {
		_ = removeStaleSocket(socketPath)
	}
}

func serveListener(wg *sync.WaitGroup, srv *http.Server, ln net.Listener, errCh chan<- error) {
	defer wg.Done()
	err := srv.Serve(ln)
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return
	}
	errCh <- err
}

func waitForShutdownSignal(ctx context.Context, errCh <-chan error) error {
	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

func shutdownServerAndDrain(srv *http.Server, wg *sync.WaitGroup, dispatcher *Dispatcher, socketPath string, logErr func(string, ...any)) {
	shutCtx, cancelShut := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShut()
	if err := srv.Shutdown(shutCtx); err != nil {
		logErr("send-telemetry: http shutdown error: %v", err)
	}
	wg.Wait()

	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDrain()
	if err := dispatcher.Close(drainCtx); err != nil {
		logErr("send-telemetry: dispatcher drain error: %v", err)
	}

	if strings.TrimSpace(socketPath) != "" {
		_ = removeStaleSocket(socketPath)
	}
}
