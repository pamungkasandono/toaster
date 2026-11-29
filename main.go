package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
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
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

//go:embed VERSION
var embeddedVersion string

var version string

func getVersion() string {
	if v := strings.TrimSpace(version); v != "" {
		return v
	}
	return strings.TrimSpace(embeddedVersion)
}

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
	case "update":
		if err := runUpdate(args[1:], stdin, stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "-v", "--version", "version":
		fmt.Fprintf(stdout, "toaster %s\n", getVersion())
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
	fmt.Fprintln(w, "Usage: toaster <serve|emit|update|version> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Subcommands:")
	fmt.Fprintln(w, "  serve    Run the Telegram notification daemon (Unix socket and/or loopback HTTP)")
	fmt.Fprintln(w, "  emit     Send an event to a running 'serve' daemon")
	fmt.Fprintln(w, "  update   Check GitHub Releases and upgrade toaster")
	fmt.Fprintln(w, "  version  Print version information (-v, --version)")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'toaster <subcommand> -h' for all flags and examples.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Quick start (local -dry-run without Telegram token):")
	fmt.Fprintln(w, "  toaster serve -socket /tmp/notify.sock -http 127.0.0.1:9911 -dry-run")
	fmt.Fprintln(w, "  toaster emit -socket /tmp/notify.sock -source test -severity ok -title \"Hello\"")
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

	socket := fs.String("socket", "/run/toaster/notify.sock", "Unix socket path; \"\" to disable, must match emit -socket (e.g. /tmp/notify.sock)")
	httpAddr := fs.String("http", "", "Loopback HTTP listen address, loopback only (e.g. 127.0.0.1:9911 or [::1]:9911)")
	envFile := fs.String("env-file", "/etc/ssh-telegram-alert.conf", "Env file with BOT_TOKEN & CHAT_ID; env vars take precedence (e.g. ./.env)")
	rateLimit := fs.Duration("rate-limit", time.Second, "Minimum interval between Telegram API messages (e.g. 500ms, 2s)")
	queueSize := fs.Int("queue-size", 256, "Bounded in-memory queue capacity (e.g. 512)")
	dryRun := fs.Bool("dry-run", false, "Print rendered HTML to stdout instead of calling Telegram API, no token needed (e.g. -dry-run)")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: toaster serve [flags]")
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Starts the centralized Telegram notification daemon.")
		fmt.Fprintln(stderr, "Listens on -socket and/or -http, then delivers queued events with rate limiting.")
		fmt.Fprintln(stderr, "Optional CHAT_TARGETS env maps target aliases to chat IDs (e.g. CHAT_TARGETS=\"group-cctv=-100222,chatbot-bekal=-100333\").")
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Examples:")
		fmt.Fprintln(stderr, "  toaster serve -socket /tmp/notify.sock -dry-run")
		fmt.Fprintln(stderr, "  toaster serve -http 127.0.0.1:9911")
		fmt.Fprintln(stderr, "  sudo toaster serve")
	}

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

	socket := fs.String("socket", "/run/toaster/notify.sock", "Daemon Unix socket path; must match serve -socket (e.g. /tmp/notify.sock)")
	endpoint := fs.String("endpoint", os.Getenv("NOTIFY_ENDPOINT"), "HTTP(S) notify URL, overrides -socket (e.g. http://127.0.0.1:9911)")
	timeout := fs.Duration("timeout", 5*time.Second, "HTTP request timeout (e.g. 10s)")
	target := fs.String("target", "", "Target chat alias configured in serve CHAT_TARGETS; empty uses default CHAT_ID (e.g. group-cctv)")
	source := fs.String("source", "", "Event source label shown as [source] (e.g. ssh, auditd, fail2ban, falco, cron)")
	severity := fs.String("severity", "info", "Event severity: info (ℹ️), warn (⚠️), critical (🚨), ok (✅) (e.g. critical)")
	icon := fs.String("icon", "", "Custom emoji/icon overriding -severity default (e.g. 🔐, 🛡️)")
	title := fs.String("title", "", "Event title, required unless -raw-html or -json (e.g. \"Perubahan /etc/sudoers\")")
	var meta stringSliceFlag
	fs.Var(&meta, "meta", "Metadata line under header, repeatable (e.g. -meta \"user: root\" -meta \"ip: 10.0.0.1\")")
	summary := fs.String("summary", "", "Short event summary below header (e.g. \"5x gagal login SSH dalam 1 menit\")")
	stats := fs.String("stats", "", "Optional summary metrics line (e.g. \"📊 24 JAM: 12 login · 🚫 3 gagal\")")
	sectionTitle := fs.String("section-title", "", "Optional detail section heading (e.g. \"DETAIL\")")
	sectionIcon := fs.String("section-icon", "📋", "Detail section icon (e.g. \"🚫\", \"🔑\")")
	details := fs.String("details", "", "Newline-separated detail lines; >3 lines uses expandable quote (e.g. $'ip: 1.2.3.4\\njail: sshd')")
	filePath := fs.String("file", "", "Optional local file path to attach via sendPhoto/sendVideo/sendDocument (e.g. /tmp/snap.jpg)")
	mediaType := fs.String("media-type", "", "Media type override: auto, photo, video, document (e.g. document)")
	detailsStdin := fs.Bool("details-stdin", false, "Read detail section lines from stdin, exclusive with -raw-html/-json (e.g. cat log.txt | ... -details-stdin)")
	rawHTML := fs.Bool("raw-html", false, "Read raw Telegram HTML message from stdin, exclusive with -json/-details-stdin (e.g. printf '<b>Alert</b>' | ... -raw-html)")
	jsonMode := fs.Bool("json", false, "Read full Event JSON payload from stdin, exclusive with -raw-html/-details-stdin (e.g. echo '{\"title\":\"OK\"}' | ... -json)")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: toaster emit [flags]")
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Sends an event to a running 'serve' daemon via Unix socket (-socket) or HTTP (-endpoint).")
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Examples:")
		fmt.Fprintln(stderr, "  toaster emit -socket /tmp/notify.sock -source cron -severity ok -title \"Backup OK\"")
		fmt.Fprintln(stderr, "  toaster emit -target group-cctv -source cctv -severity warn -title \"Motion detected\"")
		fmt.Fprintln(stderr, "  toaster emit -file /tmp/snap.jpg -target group-cctv -title \"Snapshot CCTV\"")
		fmt.Fprintln(stderr, "  toaster emit -endpoint http://127.0.0.1:9911 -source falco -severity critical -title \"Alert\"")
		fmt.Fprintln(stderr, "  printf '<b>Raw HTML</b>' | toaster emit -socket /tmp/notify.sock -raw-html")
		fmt.Fprintln(stderr, "  echo '{\"title\":\"JSON Event\",\"severity\":\"warn\"}' | toaster emit -socket /tmp/notify.sock -json")
	}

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
		target:       *target,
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
		file:         *filePath,
		mediaType:    *mediaType,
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
	target       string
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
	file         string
	mediaType    string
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

	resolvedFile, err := resolveEmitFile(opts.file)
	if err != nil {
		return nil, err
	}

	if opts.rawHTML {
		data, err := readLimited(stdin, maxNotifyBodyBytes)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, errors.New("empty HTML input on stdin")
		}
		ev := Event{Target: opts.target, File: resolvedFile, MediaType: opts.mediaType, RawHTML: string(data)}
		if _, err := BuildQueuedMessages(ev, "dry"); err != nil {
			return nil, err
		}
		return json.Marshal(ev)
	}

	lines, err := resolveEmitLines(stdin, opts.details, opts.detailsStdin)
	if err != nil {
		return nil, err
	}

	ev := Event{
		Target:    opts.target,
		Source:    opts.source,
		Severity:  opts.severity,
		Icon:      opts.icon,
		Title:     opts.title,
		Meta:      opts.meta,
		Summary:   opts.summary,
		Stats:     opts.stats,
		File:      resolvedFile,
		MediaType: opts.mediaType,
	}
	if len(lines) > 0 || strings.TrimSpace(opts.sectionTitle) != "" {
		ev.Sections = []Section{{
			Icon:  opts.sectionIcon,
			Title: opts.sectionTitle,
			Lines: lines,
		}}
	}
	if _, err := BuildQueuedMessages(ev, "dry"); err != nil {
		return nil, err
	}
	return json.Marshal(ev)
}

func resolveEmitFile(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", nil
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("resolve file path %q: %w", trimmed, err)
	}
	if err := validateNotifyFile(absPath); err != nil {
		return "", err
	}
	return absPath, nil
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

func runUpdate(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(stderr)

	checkOnly := fs.Bool("check", false, "Check for updates and print changelog without installing (e.g. -check)")
	yes := fs.Bool("y", false, "Upgrade immediately without confirmation prompt (e.g. -y)")
	noRestart := fs.Bool("no-restart", false, "Skip automatic systemctl restart toaster after upgrading (e.g. -no-restart)")
	repo := fs.String("repo", githubRepo, "GitHub owner/repo to check for releases (e.g. pamungkasandono/toaster)")
	timeout := fs.Duration("timeout", 30*time.Second, "Network request timeout (e.g. 60s)")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: toaster update [flags]")
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Checks GitHub Releases for a newer version, displays release notes, and upgrades the binary safely.")
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(stderr, "")
		fmt.Fprintln(stderr, "Examples:")
		fmt.Fprintln(stderr, "  toaster update -check")
		fmt.Fprintln(stderr, "  sudo toaster update")
		fmt.Fprintln(stderr, "  sudo toaster update -y")
		fmt.Fprintln(stderr, "  sudo toaster update -y -no-restart")
	}

	if help, err := parseFlagSet(fs, args); err != nil || help {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if *timeout <= 0 {
		return errors.New("timeout must be positive")
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	client := &updaterClient{
		Repo:       *repo,
		HTTPClient: &http.Client{Timeout: *timeout},
	}

	fmt.Fprintln(stdout, "Checking GitHub Releases for updates...")
	info, err := client.fetchLatestRelease(ctx)
	if err != nil {
		return err
	}

	currRaw := getVersion()
	latestClean := strings.TrimPrefix(strings.TrimSpace(info.TagName), "v")
	if !isNewerVersion(currRaw, latestClean) {
		fmt.Fprintf(stdout, "✓ toaster is up to date (version %s)\n", currRaw)
		return nil
	}

	fmt.Fprintf(stdout, "\nUpdate available: %s -> %s\n", currRaw, latestClean)
	if notes := client.fetchMultiVersionChangelog(ctx, currRaw, latestClean, info.Body); notes != "" {
		fmt.Fprintf(stdout, "\nChangelog:\n%s\n", notes)
	}
	if info.HTMLURL != "" {
		fmt.Fprintf(stdout, "\nRelease page: %s\n", info.HTMLURL)
	}
	if *checkOnly {
		return nil
	}
	if !*yes && !promptYesNo(stdin, stdout, "\nUpgrade now? [y/N]: ") {
		fmt.Fprintln(stdout, "Upgrade canceled.")
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate current executable: %w", err)
	}
	if err := downloadAndUpgrade(ctx, client, info.TagName, exePath); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "✓ Upgraded toaster to %s\n", latestClean)

	if *noRestart {
		return nil
	}
	return restartSystemdIfActive(ctx, stdout)
}

func isNewerVersion(currRaw, latestRaw string) bool {
	currVer, okCurr := parseSemver(currRaw)
	latestVer, okLatest := parseSemver(latestRaw)
	if !okCurr || !okLatest {
		return strings.TrimPrefix(latestRaw, "v") != strings.TrimPrefix(currRaw, "v")
	}
	return compareSemver(latestVer, currVer) > 0
}

func promptYesNo(stdin io.Reader, stdout io.Writer, prompt string) bool {
	fmt.Fprint(stdout, prompt)
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}
