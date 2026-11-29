package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestRunEmitModes(t *testing.T) {
	t.Setenv("NOTIFY_ENDPOINT", "")
	t.Setenv("CHAT_TARGETS", "group-cctv=-100777")

	sockPath := filepath.Join(t.TempDir(), "s.sock")
	httpAddrCh := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr syncBuffer
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveWithContext(ctx, serveConfig{
			Socket:    sockPath,
			HTTPAddr:  "127.0.0.1:0",
			RateLimit: 5 * time.Millisecond,
			QueueSize: 16,
			DryRun:    true,
			OnReady: func(addr string) {
				httpAddrCh <- addr
			},
		}, &stdout, &stderr)
	}()

	httpAddr := <-httpAddrCh

	// 1. Structured flags with repeatable -meta and -details (>3 lines -> expandable)
	code := run([]string{
		"emit",
		"-socket", sockPath,
		"-source", "auditd",
		"-severity", "warn",
		"-title", "Perubahan /etc/sudoers",
		"-meta", "user: pamungkas",
		"-meta", "tty: pts/0",
		"-summary", "File sensitif dimodifikasi",
		"-section-title", "DETAIL",
		"-details", "path: /etc/sudoers\nuid: 0\ncomm: visudo\nsyscall: openat",
	}, strings.NewReader(""), &bytes.Buffer{}, &stderr)
	if code != 0 {
		t.Fatalf("structured emit exit = %d (stderr=%s)", code, stderr.String())
	}

	// 2. -details-stdin mode
	code = run([]string{
		"emit",
		"-socket", sockPath,
		"-source", "cron",
		"-severity", "ok",
		"-title", "Backup selesai",
		"-section-title", "HASIL",
		"-details-stdin",
	}, strings.NewReader("db: ok\nassets: ok\n"), &bytes.Buffer{}, &stderr)
	if code != 0 {
		t.Fatalf("-details-stdin emit exit = %d (stderr=%s)", code, stderr.String())
	}

	// 3. -raw-html mode
	code = run([]string{
		"emit",
		"-socket", sockPath,
		"-raw-html",
	}, strings.NewReader("<b>ssh-notify passthrough</b>"), &bytes.Buffer{}, &stderr)
	if code != 0 {
		t.Fatalf("-raw-html emit exit = %d (stderr=%s)", code, stderr.String())
	}

	// 4. -json mode over HTTP -endpoint
	code = run([]string{
		"emit",
		"-endpoint", "http://" + httpAddr,
		"-json",
	}, strings.NewReader(`{"source":"falco","severity":"critical","title":"Shell spawn"}`), &bytes.Buffer{}, &stderr)
	if code != 0 {
		t.Fatalf("-json emit exit = %d (stderr=%s)", code, stderr.String())
	}

	// 5. -target mode
	code = run([]string{
		"emit",
		"-socket", sockPath,
		"-target", "group-cctv",
		"-source", "cctv",
		"-severity", "warn",
		"-title", "Motion detected",
	}, strings.NewReader(""), &bytes.Buffer{}, &stderr)
	if code != 0 {
		t.Fatalf("-target emit exit = %d (stderr=%s)", code, stderr.String())
	}

	// 6. -file attachment mode (file-only and file + caption)
	imgPath := filepath.Join(t.TempDir(), "snap.png")
	if err := os.WriteFile(imgPath, []byte("PNG"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	code = run([]string{
		"emit",
		"-socket", sockPath,
		"-target", "group-cctv",
		"-file", imgPath,
		"-title", "Snapshot CCTV",
	}, strings.NewReader(""), &bytes.Buffer{}, &stderr)
	if code != 0 {
		t.Fatalf("-file emit exit = %d (stderr=%s)", code, stderr.String())
	}

	cancel()
	if err := <-serveDone; err != nil {
		t.Fatalf("serveWithContext failed: %v", err)
	}

	out := stdout.String()
	wants := []string{
		"Perubahan /etc/sudoers",
		"<code>[auditd]</code>",
		"user: pamungkas\ntty: pts/0",
		"<blockquote expandable>path: /etc/sudoers",
		"Backup selesai",
		"<blockquote>db: ok\nassets: ok</blockquote>",
		"<b>ssh-notify passthrough</b>",
		"🚨 Shell spawn",
		"[chat_id=-100777]",
		"Motion detected",
		"type=photo",
		"Snapshot CCTV",
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("dry-run output missing %q\ngot:\n%s", w, out)
		}
	}
}

func TestRunEmitValidation(t *testing.T) {
	t.Setenv("NOTIFY_ENDPOINT", "")

	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{
			name: "conflicting stdin flags",
			args: []string{"emit", "-raw-html", "-json"},
		},
		{
			name: "non-positive timeout",
			args: []string{"emit", "-timeout", "0s", "-title", "x"},
		},
		{
			name:  "empty raw-html",
			args:  []string{"emit", "-raw-html"},
			stdin: "   \n",
		},
		{
			name:  "invalid json",
			args:  []string{"emit", "-json"},
			stdin: "{bad",
		},
		{
			name: "missing title",
			args: []string{"emit", "-socket", "/tmp/unused.sock"},
		},
		{
			name: "invalid endpoint scheme",
			args: []string{"emit", "-endpoint", "ftp://localhost/notify", "-title", "x"},
		},
		{
			name: "missing attachment file",
			args: []string{"emit", "-file", "/nonexistent/path/to/file.jpg"},
		},
		{
			name: "media-type without file",
			args: []string{"emit", "-media-type", "photo", "-title", "x"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errBuf bytes.Buffer
			code := run(tc.args, strings.NewReader(tc.stdin), &bytes.Buffer{}, &errBuf)
			if code == 0 {
				t.Fatalf("expected non-zero exit for %s", tc.name)
			}
		})
	}
}

func TestRunServeValidation(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{
			name: "both socket and http empty",
			args: []string{"serve", "-socket", "", "-http", ""},
		},
		{
			name: "non-loopback http address",
			args: []string{"serve", "-socket", "", "-http", "0.0.0.0:9911", "-dry-run"},
		},
		{
			name: "non-positive queue size",
			args: []string{"serve", "-socket", "", "-http", "127.0.0.1:9911", "-queue-size", "0", "-dry-run"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errBuf bytes.Buffer
			code := run(tc.args, strings.NewReader(""), &bytes.Buffer{}, &errBuf)
			if code == 0 {
				t.Fatalf("expected non-zero exit for %s", tc.name)
			}
		})
	}
}

func TestRunHelpOutput(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		useStdout bool
		want      string
	}{
		{name: "top-level -h", args: []string{"-h"}, useStdout: true, want: "Quick start"},
		{name: "serve -h", args: []string{"serve", "-h"}, want: "Examples:"},
		{name: "emit -h", args: []string{"emit", "-h"}, want: "Examples:"},
		{name: "update -h", args: []string{"update", "-h"}, want: "Examples:"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			code := run(tc.args, strings.NewReader(""), &outBuf, &errBuf)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
			got := errBuf.String()
			if tc.useStdout {
				got = outBuf.String()
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("help output missing %q:\n%s", tc.want, got)
			}
		})
	}
}

func TestRunVersionOutput(t *testing.T) {
	rawVer, err := os.ReadFile("VERSION")
	if err != nil {
		t.Fatalf("read VERSION: %v", err)
	}
	wantVer := strings.TrimSpace(string(rawVer))
	if wantVer == "" {
		t.Fatal("VERSION file is empty")
	}

	for _, arg := range []string{"-v", "--version", "version"} {
		var outBuf, errBuf bytes.Buffer
		code := run([]string{arg}, strings.NewReader(""), &outBuf, &errBuf)
		if code != 0 {
			t.Fatalf("%s exit code = %d, want 0", arg, code)
		}
		want := "toaster " + wantVer + "\n"
		if outBuf.String() != want {
			t.Errorf("%s output = %q, want %q", arg, outBuf.String(), want)
		}
	}
}
