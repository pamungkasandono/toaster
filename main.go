package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ", ")
}

func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "serve":
		if err := runServe(args[1:], stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "emit":
		if err := runEmit(args[1:], stdin, stderr); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: send-telemetry <serve|emit> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Subcommands:")
	fmt.Fprintln(w, "  serve    Run the Telegram notification daemon")
	fmt.Fprintln(w, "  emit     Send an event to the notification daemon")
}

func parseFlagSet(fs *flag.FlagSet, args []string) (bool, error) {
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return true, nil
	}
	return false, err
}

func runServe(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	socket := fs.String("socket", "/run/send-telemetry/notify.sock", "Unix socket path (empty to disable)")
	httpAddr := fs.String("http", "", "Optional loopback HTTP listen address (e.g. 127.0.0.1:9911)")
	envFile := fs.String("env-file", "/etc/ssh-telegram-alert.conf", "Path to env file containing BOT_TOKEN and CHAT_ID")
	rateLimit := fs.Duration("rate-limit", time.Second, "Minimum interval between Telegram messages")
	queueSize := fs.Int("queue-size", 256, "Bounded notification queue capacity")
	dryRun := fs.Bool("dry-run", false, "Print formatted HTML to stdout instead of calling Telegram API")

	if help, err := parseFlagSet(fs, args); err != nil || help {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	return serveWithContext(ctx, serveConfig{
		Socket:    *socket,
		HTTPAddr:  *httpAddr,
		EnvFile:   *envFile,
		RateLimit: *rateLimit,
		QueueSize: *queueSize,
		DryRun:    *dryRun,
	}, stdout, stderr)
}

func runEmit(args []string, stdin io.Reader, stderr io.Writer) error {
	fs := flag.NewFlagSet("emit", flag.ContinueOnError)
	fs.SetOutput(stderr)

	socket := fs.String("socket", "/run/send-telemetry/notify.sock", "Daemon Unix socket path")
	endpoint := fs.String("endpoint", os.Getenv("NOTIFY_ENDPOINT"), "HTTP(S) notify endpoint (overrides -socket)")
	timeout := fs.Duration("timeout", 5*time.Second, "Request timeout")
	source := fs.String("source", "", "Event source (e.g. ssh, auditd, fail2ban, falco)")
	severity := fs.String("severity", "info", "Event severity: info, warn, critical, ok")
	icon := fs.String("icon", "", "Optional icon overriding severity default")
	title := fs.String("title", "", "Event title")
	var meta stringSliceFlag
	fs.Var(&meta, "meta", "Metadata line under header (repeatable)")
	summary := fs.String("summary", "", "Short event summary")
	stats := fs.String("stats", "", "Optional stats line")
	sectionTitle := fs.String("section-title", "", "Optional detail section title")
	sectionIcon := fs.String("section-icon", "📋", "Detail section icon")
	details := fs.String("details", "", "Newline-separated detail lines")
	detailsStdin := fs.Bool("details-stdin", false, "Read detail section lines from stdin")
	rawHTML := fs.Bool("raw-html", false, "Read complete HTML message from stdin")
	jsonMode := fs.Bool("json", false, "Read complete Event JSON payload from stdin")

	if help, err := parseFlagSet(fs, args); err != nil || help {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if *timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	if countTrue(*rawHTML, *jsonMode, *detailsStdin) > 1 {
		return errors.New("-raw-html, -json, and -details-stdin are mutually exclusive")
	}

	payload, err := buildEmitPayload(stdin, emitOptions{
		source:       *source,
		severity:     *severity,
		icon:         *icon,
		title:        *title,
		meta:         meta,
		summary:      *summary,
		stats:        *stats,
		sectionTitle: *sectionTitle,
		sectionIcon:  *sectionIcon,
		details:      *details,
		detailsStdin: *detailsStdin,
		rawHTML:      *rawHTML,
		jsonMode:     *jsonMode,
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	return postNotify(ctx, *endpoint, *socket, *timeout, payload)
}

type emitOptions struct {
	source       string
	severity     string
	icon         string
	title        string
	meta         []string
	summary      string
	stats        string
	sectionTitle string
	sectionIcon  string
	details      string
	detailsStdin bool
	rawHTML      bool
	jsonMode     bool
}

func countTrue(flags ...bool) int {
	n := 0
	for _, b := range flags {
		if b {
			n++
		}
	}
	return n
}

func buildEmitPayload(stdin io.Reader, opts emitOptions) ([]byte, error) {
	if opts.jsonMode {
		data, err := readLimited(stdin, maxNotifyBodyBytes)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, errors.New("empty JSON payload on stdin")
		}
		if !json.Valid(data) {
			return nil, errors.New("stdin payload is not valid JSON")
		}
		return data, nil
	}

	if opts.rawHTML {
		data, err := readLimited(stdin, maxNotifyBodyBytes)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, errors.New("empty HTML input on stdin")
		}
		return json.Marshal(Event{RawHTML: string(data)})
	}

	lines, err := resolveEmitLines(stdin, opts.details, opts.detailsStdin)
	if err != nil {
		return nil, err
	}

	ev := Event{
		Source:   opts.source,
		Severity: opts.severity,
		Icon:     opts.icon,
		Title:    opts.title,
		Meta:     opts.meta,
		Summary:  opts.summary,
		Stats:    opts.stats,
	}
	if len(lines) > 0 || strings.TrimSpace(opts.sectionTitle) != "" {
		ev.Sections = []Section{{
			Icon:  opts.sectionIcon,
			Title: opts.sectionTitle,
			Lines: lines,
		}}
	}
	if _, err := FormatMessages(ev); err != nil {
		return nil, err
	}
	return json.Marshal(ev)
}

func resolveEmitLines(stdin io.Reader, details string, fromStdin bool) ([]string, error) {
	if fromStdin {
		data, err := readLimited(stdin, maxNotifyBodyBytes)
		if err != nil {
			return nil, err
		}
		return splitLines(string(data)), nil
	}
	return splitLines(details), nil
}

func splitLines(s string) []string {
	trimmed := strings.TrimRight(s, "\r\n")
	if trimmed == "" {
		return nil
	}
	normalized := strings.ReplaceAll(trimmed, "\r\n", "\n")
	return strings.Split(normalized, "\n")
}

func readLimited(r io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read stdin: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("stdin exceeds %d bytes limit", maxBytes)
	}
	return data, nil
}

func postNotify(ctx context.Context, endpoint, socketPath string, timeout time.Duration, payload []byte) error {
	client, targetURL, cleanup, err := buildNotifyClient(endpoint, socketPath, timeout)
	if err != nil {
		return err
	}
	defer cleanup()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build notify request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send notify request: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("notify endpoint returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

func buildNotifyClient(endpoint, socketPath string, timeout time.Duration) (*http.Client, string, func(), error) {
	if ep := strings.TrimSpace(endpoint); ep != "" {
		u, err := url.Parse(ep)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, "", nil, fmt.Errorf("invalid endpoint %q: must be an http(s) URL", ep)
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = "/notify"
		}
		return &http.Client{Timeout: timeout}, u.String(), func() {}, nil
	}

	if strings.TrimSpace(socketPath) == "" {
		return nil, "", nil, errors.New("socket path is required when -endpoint is empty")
	}
	tr := &http.Transport{
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(dctx, "unix", socketPath)
		},
	}
	return &http.Client{Transport: tr, Timeout: timeout}, "http://localhost/notify", tr.CloseIdleConnections, nil
}
