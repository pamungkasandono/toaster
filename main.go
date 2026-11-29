package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Event struct {
	Event     string          `json:"event"`
	Timestamp time.Time       `json:"timestamp"`
	Host      string          `json:"host,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

func send(ctx context.Context, client *http.Client, endpoint string, ev Event) error {
	if client == nil {
		client = http.DefaultClient
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid endpoint %q: must be an http(s) URL", endpoint)
	}
	if strings.TrimSpace(ev.Event) == "" {
		return errors.New("event name is required")
	}
	if len(ev.Payload) > 0 && !json.Valid(ev.Payload) {
		return errors.New("payload must be valid JSON")
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send telemetry: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("telemetry endpoint returned %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func main() {
	endpoint := flag.String("endpoint", os.Getenv("TELEMETRY_ENDPOINT"), "HTTP(S) telemetry endpoint (or TELEMETRY_ENDPOINT)")
	eventName := flag.String("event", "ping", "telemetry event name")
	payload := flag.String("payload", "", "optional JSON payload")
	timeout := flag.Duration("timeout", 5*time.Second, "HTTP request timeout")
	flag.Parse()

	if *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "error: timeout must be positive")
		os.Exit(2)
	}

	host, _ := os.Hostname()
	ev := Event{
		Event:     *eventName,
		Timestamp: time.Now().UTC(),
		Host:      host,
	}
	if trimmed := strings.TrimSpace(*payload); trimmed != "" {
		ev.Payload = json.RawMessage(trimmed)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	if err := send(ctx, &http.Client{}, *endpoint, ev); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
