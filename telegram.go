package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultTelegramBaseURL = "https://api.telegram.org"

var (
	// ErrQueueFull indicates the bounded notification queue cannot accept all messages.
	ErrQueueFull = errors.New("notification queue is full")
	// ErrDispatcherClosed indicates the dispatcher is shutting down or already closed.
	ErrDispatcherClosed = errors.New("dispatcher is closed")
)

// LoadEnvFile parses KEY=VALUE pairs from a shell-style environment file.
func LoadEnvFile(path string) (map[string]string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("env file path is empty")
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open env file %q: %w", path, err)
	}
	defer f.Close()

	vars := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for lineNum := 1; scanner.Scan(); lineNum++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = trimExportPrefix(line)
		key, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("invalid env line %d in %q: missing '='", lineNum, path)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("invalid env line %d in %q: empty key", lineNum, path)
		}
		vars[key] = parseEnvValue(rawVal)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read env file %q: %w", path, err)
	}
	return vars, nil
}

func trimExportPrefix(line string) string {
	if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
		return strings.TrimSpace(line[len("export"):])
	}
	return line
}

func parseEnvValue(raw string) string {
	val := strings.TrimSpace(raw)
	if unquoted, ok := unquoteEnv(val, '"'); ok {
		return unquoted
	}
	if unquoted, ok := unquoteEnv(val, '\''); ok {
		return unquoted
	}
	if idx := strings.Index(val, " #"); idx >= 0 {
		val = strings.TrimSpace(val[:idx])
	}
	if idx := strings.Index(val, "\t#"); idx >= 0 {
		val = strings.TrimSpace(val[:idx])
	}
	return val
}

func unquoteEnv(val string, quote byte) (string, bool) {
	if len(val) < 2 || val[0] != quote {
		return "", false
	}
	end := strings.IndexByte(val[1:], quote)
	if end < 0 {
		return "", false
	}
	rest := strings.TrimSpace(val[end+2:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return "", false
	}
	return val[1 : end+1], true
}

// ResolveTelegramConfig resolves BOT_TOKEN and CHAT_ID from env vars first, then envFile.
func ResolveTelegramConfig(envFile string) (token, chatID string, err error) {
	token = strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	chatID = strings.TrimSpace(os.Getenv("CHAT_ID"))
	if token != "" && chatID != "" {
		return token, chatID, nil
	}
	if strings.TrimSpace(envFile) == "" {
		return validateTelegramCreds(token, chatID)
	}

	vars, err := LoadEnvFile(envFile)
	if err != nil {
		return "", "", err
	}
	if token == "" {
		token = strings.TrimSpace(vars["BOT_TOKEN"])
	}
	if chatID == "" {
		chatID = strings.TrimSpace(vars["CHAT_ID"])
	}
	return validateTelegramCreds(token, chatID)
}

func validateTelegramCreds(token, chatID string) (string, string, error) {
	if token == "" {
		return "", "", errors.New("BOT_TOKEN is required (set BOT_TOKEN or configure -env-file)")
	}
	if chatID == "" {
		return "", "", errors.New("CHAT_ID is required (set CHAT_ID or configure -env-file)")
	}
	return token, chatID, nil
}

// ParseChatTargets parses "alias=chat_id,alias2=chat_id2" into a target map.
func ParseChatTargets(raw string) (map[string]string, error) {
	targets := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return targets, nil
	}

	for _, entry := range strings.Split(raw, ",") {
		item := strings.TrimSpace(entry)
		if item == "" {
			continue
		}
		alias, chatID, ok := strings.Cut(item, "=")
		if !ok {
			return nil, fmt.Errorf("invalid CHAT_TARGETS entry %q: missing '='", item)
		}
		alias = strings.TrimSpace(alias)
		chatID = strings.TrimSpace(chatID)
		if alias == "" || chatID == "" {
			return nil, fmt.Errorf("invalid CHAT_TARGETS entry %q: alias and chat_id are required", item)
		}
		targets[alias] = chatID
	}
	return targets, nil
}

// ResolveChatTargets resolves CHAT_TARGETS from env var first, then envFile if provided.
func ResolveChatTargets(envFile string) (map[string]string, error) {
	if raw := strings.TrimSpace(os.Getenv("CHAT_TARGETS")); raw != "" {
		return ParseChatTargets(raw)
	}
	if strings.TrimSpace(envFile) == "" {
		return map[string]string{}, nil
	}
	vars, err := LoadEnvFile(envFile)
	if err != nil {
		return nil, err
	}
	return ParseChatTargets(vars["CHAT_TARGETS"])
}

// TelegramSender sends formatted HTML messages to the Telegram Bot API with retry support.
type TelegramSender struct {
	BaseURL    string
	BotToken   string
	ChatID     string
	Client     *http.Client
	MaxRetries int
	RetryDelay time.Duration
}

type telegramAPIResponse struct {
	OK          bool   `json:"ok"`
	Description string `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

type redactedErr struct {
	msg   string
	cause error
}

func (e redactedErr) Error() string { return e.msg }
func (e redactedErr) Unwrap() error { return e.cause }

// Send posts an HTML message to the configured default ChatID.
func (s *TelegramSender) Send(ctx context.Context, htmlText string) error {
	return s.SendTo(ctx, s.ChatID, htmlText)
}

// SendTo posts an HTML message to chatID, retrying on 429 and 5xx/network failures.
func (s *TelegramSender) SendTo(ctx context.Context, chatID, htmlText string) error {
	if htmlText == "" {
		return errors.New("telegram message text is required")
	}
	return s.sendWithRetry(ctx, chatID, "sendMessage", func() (io.ReadCloser, string, <-chan struct{}, error) {
		form := url.Values{
			"chat_id":                  {chatID},
			"parse_mode":               {"HTML"},
			"disable_web_page_preview": {"true"},
			"text":                     {htmlText},
		}.Encode()
		done := make(chan struct{})
		close(done)
		return io.NopCloser(strings.NewReader(form)), "application/x-www-form-urlencoded", done, nil
	})
}

// SendMedia uploads a local file via sendPhoto, sendVideo, or sendDocument with optional HTML caption.
func (s *TelegramSender) SendMedia(ctx context.Context, chatID, filePath, mediaType, caption string) error {
	if strings.TrimSpace(filePath) == "" {
		return errors.New("telegram media file path is required")
	}
	method, fieldName, err := mediaEndpointAndField(mediaType)
	if err != nil {
		return err
	}

	return s.sendWithRetry(ctx, chatID, method, func() (io.ReadCloser, string, <-chan struct{}, error) {
		return openMultipartMediaBody(filePath, fieldName, chatID, caption)
	})
}

// SendQueued delivers either a text message or a media attachment from q.
func (s *TelegramSender) SendQueued(ctx context.Context, q queuedMessage) error {
	if q.FilePath != "" {
		return s.SendMedia(ctx, q.ChatID, q.FilePath, q.MediaType, q.Text)
	}
	return s.SendTo(ctx, q.ChatID, q.Text)
}

func mediaEndpointAndField(mediaType string) (string, string, error) {
	switch mediaType {
	case "photo":
		return "sendPhoto", "photo", nil
	case "video":
		return "sendVideo", "video", nil
	case "document":
		return "sendDocument", "document", nil
	default:
		return "", "", fmt.Errorf("unsupported media type %q", mediaType)
	}
}

func openMultipartMediaBody(filePath, fieldName, chatID, caption string) (io.ReadCloser, string, <-chan struct{}, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, "", nil, fmt.Errorf("open media file %q: %w", filePath, err)
	}

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()
	done := make(chan struct{})

	go func() {
		defer close(done)
		defer f.Close()
		writeErr := writeMediaMultipart(mw, f, filePath, fieldName, chatID, caption)
		_ = pw.CloseWithError(writeErr)
	}()

	return pr, contentType, done, nil
}

func writeMediaMultipart(mw *multipart.Writer, f *os.File, filePath, fieldName, chatID, caption string) error {
	if err := mw.WriteField("chat_id", chatID); err != nil {
		return err
	}
	if caption != "" {
		if err := mw.WriteField("parse_mode", "HTML"); err != nil {
			return err
		}
		if err := mw.WriteField("caption", caption); err != nil {
			return err
		}
	}
	part, err := mw.CreateFormFile(fieldName, filepath.Base(filePath))
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, f); err != nil {
		return err
	}
	return mw.Close()
}

type bodyBuilder func() (body io.ReadCloser, contentType string, done <-chan struct{}, err error)

func (s *TelegramSender) sendWithRetry(ctx context.Context, chatID, method string, buildBody bodyBuilder) error {
	if strings.TrimSpace(s.BotToken) == "" {
		return errors.New("telegram bot token is required")
	}
	if strings.TrimSpace(chatID) == "" {
		return errors.New("telegram chat_id is required")
	}

	baseURL := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultTelegramBaseURL
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	maxRetries := s.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 3
	}
	retryDelay := s.RetryDelay
	if retryDelay <= 0 {
		retryDelay = time.Second
	}

	endpoint := fmt.Sprintf("%s/bot%s/%s", baseURL, s.BotToken, method)

	for attempt := 0; attempt <= maxRetries; attempt++ {
		err, retryAfter, retryable := s.sendOnce(ctx, client, endpoint, buildBody)
		if err == nil {
			return nil
		}
		if !retryable || attempt == maxRetries {
			return s.redactError(err)
		}
		wait := retryDelay << attempt
		if retryAfter > 0 {
			wait = retryAfter
		}
		if sleepErr := sleepCtx(ctx, wait); sleepErr != nil {
			return s.redactError(sleepErr)
		}
	}
	return nil
}

func (s *TelegramSender) sendOnce(ctx context.Context, client *http.Client, endpoint string, buildBody bodyBuilder) (error, time.Duration, bool) {
	bodyReader, contentType, bodyDone, err := buildBody()
	if err != nil {
		return err, 0, false
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bodyReader)
	if err != nil {
		_ = bodyReader.Close()
		<-bodyDone
		return fmt.Errorf("build telegram request: %w", err), 0, false
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := client.Do(req)
	_ = bodyReader.Close()
	<-bodyDone
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err, 0, false
	}
	if err != nil {
		return fmt.Errorf("telegram request failed: %w", err), 0, true
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var apiResp telegramAPIResponse
	hasJSON := json.Unmarshal(body, &apiResp) == nil

	if resp.StatusCode == http.StatusTooManyRequests {
		wait := parseRetryAfter(apiResp, resp.Header.Get("Retry-After"))
		return fmt.Errorf("telegram rate limited (429): %s", describeAPIError(apiResp, body)), wait, true
	}
	if resp.StatusCode >= 500 {
		return fmt.Errorf("telegram server error (%s): %s", resp.Status, describeAPIError(apiResp, body)), 0, true
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram client error (%s): %s", resp.Status, describeAPIError(apiResp, body)), 0, false
	}
	if hasJSON && !apiResp.OK {
		return fmt.Errorf("telegram rejected message: %s", describeAPIError(apiResp, body)), 0, false
	}
	if readErr != nil {
		return fmt.Errorf("read telegram response: %w", readErr), 0, false
	}
	return nil, 0, false
}

func (s *TelegramSender) redactError(err error) error {
	if err == nil || s.BotToken == "" {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, s.BotToken) {
		return err
	}
	return redactedErr{
		msg:   strings.ReplaceAll(msg, s.BotToken, "[REDACTED]"),
		cause: err,
	}
}

func parseRetryAfter(apiResp telegramAPIResponse, header string) time.Duration {
	if apiResp.Parameters.RetryAfter > 0 {
		return time.Duration(apiResp.Parameters.RetryAfter) * time.Second
	}
	if sec, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && sec > 0 {
		return time.Duration(sec) * time.Second
	}
	return 0
}

func describeAPIError(apiResp telegramAPIResponse, body []byte) string {
	if strings.TrimSpace(apiResp.Description) != "" {
		return strings.TrimSpace(apiResp.Description)
	}
	return strings.TrimSpace(string(body))
}

func dryRunSend(w io.Writer) func(context.Context, queuedMessage) error {
	return func(_ context.Context, q queuedMessage) error {
		var meta []string
		if q.ChatID != "" {
			meta = append(meta, fmt.Sprintf("chat_id=%s", q.ChatID))
		}
		if q.FilePath != "" {
			meta = append(meta, fmt.Sprintf("file=%s", q.FilePath), fmt.Sprintf("type=%s", q.MediaType))
		}
		if len(meta) > 0 {
			if _, err := fmt.Fprintf(w, "[%s]\n", strings.Join(meta, " ")); err != nil {
				return err
			}
		}
		if q.Text != "" {
			if _, err := fmt.Fprintf(w, "%s\n", q.Text); err != nil {
				return err
			}
		}
		_, err := fmt.Fprint(w, "\n-----\n")
		return err
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type queuedMessage struct {
	ChatID    string
	Text      string
	FilePath  string
	MediaType string
}

// Dispatcher queues formatted messages and delivers them asynchronously with rate-limit pacing.
type Dispatcher struct {
	mu           sync.Mutex
	closed       bool
	queue        chan queuedMessage
	rateLimit    time.Duration
	sendFn       func(context.Context, queuedMessage) error
	logErr       func(string, ...any)
	workerCtx    context.Context
	workerCancel context.CancelFunc
	done         chan struct{}
}

// NewDispatcher creates a bounded queue Dispatcher and starts its background worker.
func NewDispatcher(sendFn func(context.Context, queuedMessage) error, queueSize int, rateLimit time.Duration, logErr func(string, ...any)) *Dispatcher {
	if queueSize <= 0 {
		queueSize = 256
	}
	if rateLimit < 0 {
		rateLimit = 0
	}
	if logErr == nil {
		logErr = log.Printf
	}
	if sendFn == nil {
		sendFn = func(context.Context, queuedMessage) error { return nil }
	}

	workerCtx, workerCancel := context.WithCancel(context.Background())
	d := &Dispatcher{
		queue:        make(chan queuedMessage, queueSize),
		rateLimit:    rateLimit,
		sendFn:       sendFn,
		logErr:       logErr,
		workerCtx:    workerCtx,
		workerCancel: workerCancel,
		done:         make(chan struct{}),
	}
	go d.run()
	return d
}

// Enqueue adds all messages atomically into the queue without blocking.
func (d *Dispatcher) Enqueue(msgs []queuedMessage) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrDispatcherClosed
	}
	if len(msgs) == 0 {
		return nil
	}
	if len(d.queue)+len(msgs) > cap(d.queue) {
		return ErrQueueFull
	}
	for _, msg := range msgs {
		d.queue <- msg
	}
	return nil
}

func (d *Dispatcher) run() {
	defer close(d.done)

	var lastSent time.Time
	for msg := range d.queue {
		if d.workerCtx.Err() != nil {
			return
		}
		if err := d.waitRateLimit(lastSent); err != nil {
			d.logErr("send-telemetry: worker stopped while pacing: %v", err)
			return
		}
		if err := d.sendFn(d.workerCtx, msg); err != nil {
			d.logErr("send-telemetry: send failed: %v", err)
		}
		lastSent = time.Now()
	}
}

func (d *Dispatcher) waitRateLimit(lastSent time.Time) error {
	if d.rateLimit <= 0 || lastSent.IsZero() {
		return nil
	}
	wait := d.rateLimit - time.Since(lastSent)
	if wait <= 0 {
		return nil
	}
	return sleepCtx(d.workerCtx, wait)
}

// Close closes the queue and waits for queued messages to drain until ctx expires.
func (d *Dispatcher) Close(ctx context.Context) error {
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		close(d.queue)
	}
	d.mu.Unlock()

	select {
	case <-d.done:
		d.workerCancel()
		return nil
	default:
	}

	select {
	case <-d.done:
		d.workerCancel()
		return nil
	case <-ctx.Done():
		d.workerCancel()
		<-d.done
		return ctx.Err()
	}
}
