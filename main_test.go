package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSendSuccess(t *testing.T) {
	t.Run("with payload", func(t *testing.T) {
		var gotMethod, gotContentType string
		var gotBody []byte

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotContentType = r.Header.Get("Content-Type")
			var err error
			gotBody, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
			}
			w.WriteHeader(http.StatusAccepted)
		}))
		defer ts.Close()

		ev := Event{
			Event:   "deploy",
			Host:    "web-01",
			Payload: json.RawMessage(`{"version":"1.0.0"}`),
		}
		if err := send(context.Background(), ts.Client(), ts.URL, ev); err != nil {
			t.Fatalf("send returned unexpected error: %v", err)
		}

		if gotMethod != http.MethodPost {
			t.Errorf("method = %q, want %q", gotMethod, http.MethodPost)
		}
		if gotContentType != "application/json" {
			t.Errorf("Content-Type = %q, want %q", gotContentType, "application/json")
		}

		var decoded Event
		if err := json.Unmarshal(gotBody, &decoded); err != nil {
			t.Fatalf("unmarshal request body: %v", err)
		}
		if decoded.Event != "deploy" {
			t.Errorf("event = %q, want %q", decoded.Event, "deploy")
		}
		if decoded.Host != "web-01" {
			t.Errorf("host = %q, want %q", decoded.Host, "web-01")
		}
		if decoded.Timestamp.IsZero() {
			t.Error("expected non-zero timestamp")
		}
		if string(decoded.Payload) != `{"version":"1.0.0"}` {
			t.Errorf("payload = %s, want %s", decoded.Payload, `{"version":"1.0.0"}`)
		}
	})

	t.Run("without payload", func(t *testing.T) {
		var gotRaw map[string]any

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&gotRaw); err != nil {
				t.Errorf("decode request body: %v", err)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer ts.Close()

		ev := Event{
			Event:     "ping",
			Timestamp: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC),
			Host:      "web-02",
		}
		if err := send(context.Background(), ts.Client(), ts.URL, ev); err != nil {
			t.Fatalf("send returned unexpected error: %v", err)
		}

		if _, exists := gotRaw["payload"]; exists {
			t.Errorf("expected payload field to be omitted, got %v", gotRaw["payload"])
		}
		if gotRaw["event"] != "ping" {
			t.Errorf("event = %v, want %q", gotRaw["event"], "ping")
		}
		if gotRaw["host"] != "web-02" {
			t.Errorf("host = %v, want %q", gotRaw["host"], "web-02")
		}
	})
}

func TestSendNon2xx(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("collector busy"))
	}))
	defer ts.Close()

	err := send(context.Background(), ts.Client(), ts.URL, Event{Event: "ping"})
	if err == nil {
		t.Fatal("expected error for 503 response, got nil")
	}
	if !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "collector busy") {
		t.Errorf("error = %q, want it to contain %q and %q", err.Error(), "503", "collector busy")
	}
}

func TestSendValidation(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		event    Event
	}{
		{
			name:     "empty endpoint",
			endpoint: "",
			event:    Event{Event: "ping"},
		},
		{
			name:     "non-HTTP scheme",
			endpoint: "ftp://example.com/ingest",
			event:    Event{Event: "ping"},
		},
		{
			name:     "missing host",
			endpoint: "http://",
			event:    Event{Event: "ping"},
		},
		{
			name:     "blank event name",
			endpoint: "https://example.com/telemetry",
			event:    Event{Event: "   "},
		},
		{
			name:     "invalid JSON payload",
			endpoint: "https://example.com/telemetry",
			event:    Event{Event: "ping", Payload: json.RawMessage("{bad")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := send(context.Background(), &http.Client{}, tc.endpoint, tc.event)
			if err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestSendTimeout(t *testing.T) {
	done := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	defer ts.Close()
	defer close(done)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	err := send(ctx, ts.Client(), ts.URL, Event{Event: "ping"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}
}
