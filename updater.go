package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var githubRepo = "pamungkasandono/toaster"

const (
	defaultGitHubAPIURL = "https://api.github.com"
	defaultGitHubWebURL = "https://github.com"
	defaultGitHubRawURL = "https://raw.githubusercontent.com"

	maxReleaseArchiveBytes  = 64 << 20
	maxExtractedBinaryBytes = 64 << 20
	maxChecksumsBytes       = 64 << 10
	maxChangelogBytes       = 1 << 20
)

var versionHeaderRe = regexp.MustCompile(`(?m)^##\s+\[([^\]]+)\](?:\s+-\s+(\d{4}-\d{2}-\d{2}))?`)

type releaseInfo struct {
	TagName string
	Body    string
	HTMLURL string
}

type updaterClient struct {
	Repo       string
	APIBaseURL string
	WebBaseURL string
	RawBaseURL string
	HTTPClient *http.Client
	GitTagsFn  func(context.Context, string) ([]string, error)
}

func (u *updaterClient) repo() string {
	if strings.TrimSpace(u.Repo) != "" {
		return strings.TrimSpace(u.Repo)
	}
	return githubRepo
}

func (u *updaterClient) apiBase() string {
	if strings.TrimSpace(u.APIBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(u.APIBaseURL), "/")
	}
	return defaultGitHubAPIURL
}

func (u *updaterClient) webBase() string {
	if strings.TrimSpace(u.WebBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(u.WebBaseURL), "/")
	}
	return defaultGitHubWebURL
}

func (u *updaterClient) rawBase() string {
	if strings.TrimSpace(u.RawBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(u.RawBaseURL), "/")
	}
	return defaultGitHubRawURL
}

func (u *updaterClient) client() *http.Client {
	if u.HTTPClient != nil {
		return u.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func parseSemver(ver string) ([3]int, bool) {
	var out [3]int
	cleaned := strings.TrimPrefix(strings.TrimSpace(ver), "v")
	cleaned, _, _ = strings.Cut(cleaned, "-")
	cleaned, _, _ = strings.Cut(cleaned, "+")
	if cleaned == "" {
		return out, false
	}

	parts := strings.Split(cleaned, ".")
	if len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compareSemver(a, b [3]int) int {
	for i := range 3 {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	return 0
}

func (u *updaterClient) fetchLatestRelease(ctx context.Context) (releaseInfo, error) {
	info, apiErr := u.fetchLatestViaAPI(ctx)
	if apiErr == nil {
		return info, nil
	}

	info, webErr := u.fetchLatestViaRedirect(ctx)
	if webErr == nil {
		return info, nil
	}

	info, gitErr := u.fetchLatestViaGit(ctx)
	if gitErr == nil {
		return info, nil
	}

	return releaseInfo{}, fmt.Errorf("check latest release failed: api=(%v); redirect=(%v); git=(%v)", apiErr, webErr, gitErr)
}

func (u *updaterClient) fetchLatestViaAPI(ctx context.Context) (releaseInfo, error) {
	url := fmt.Sprintf("%s/repos/%s/releases/latest", u.apiBase(), u.repo())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("User-Agent", "toaster-updater")
	if token := githubAuthToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := u.client().Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return releaseInfo{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return releaseInfo{}, fmt.Errorf("github API returned %s", resp.Status)
	}

	var payload struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return releaseInfo{}, fmt.Errorf("decode release JSON: %w", err)
	}
	if strings.TrimSpace(payload.TagName) == "" {
		return releaseInfo{}, errors.New("github release tag_name is empty")
	}
	return releaseInfo{
		TagName: strings.TrimSpace(payload.TagName),
		Body:    payload.Body,
		HTMLURL: payload.HTMLURL,
	}, nil
}

func githubAuthToken() string {
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
		return token
	}
	return strings.TrimSpace(os.Getenv("GH_TOKEN"))
}

func (u *updaterClient) fetchLatestViaRedirect(ctx context.Context) (releaseInfo, error) {
	url := fmt.Sprintf("%s/%s/releases/latest", u.webBase(), u.repo())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("User-Agent", "toaster-updater")

	resp, err := u.client().Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	finalURL := resp.Request.URL.String()
	_, tag, ok := strings.Cut(finalURL, "/tag/")
	tag = strings.TrimSpace(tag)
	if !ok || tag == "" {
		return releaseInfo{}, fmt.Errorf("could not extract tag from redirect URL %q", finalURL)
	}
	return releaseInfo{
		TagName: tag,
		HTMLURL: finalURL,
	}, nil
}

func (u *updaterClient) fetchLatestViaGit(ctx context.Context) (releaseInfo, error) {
	tagsFn := u.GitTagsFn
	if tagsFn == nil {
		tagsFn = defaultFetchGitTags(u.webBase())
	}

	tags, err := tagsFn(ctx, u.repo())
	if err != nil {
		return releaseInfo{}, err
	}

	var bestTag string
	var bestVer [3]int
	for _, tag := range tags {
		v, ok := parseSemver(tag)
		if !ok {
			continue
		}
		if bestTag != "" && compareSemver(v, bestVer) <= 0 {
			continue
		}
		bestTag = tag
		bestVer = v
	}
	if bestTag == "" {
		return releaseInfo{}, errors.New("no valid semver tags found")
	}
	return releaseInfo{
		TagName: bestTag,
		HTMLURL: fmt.Sprintf("%s/%s/releases/tag/%s", u.webBase(), u.repo(), bestTag),
	}, nil
}

func defaultFetchGitTags(webBase string) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, repo string) ([]string, error) {
		repoURL := fmt.Sprintf("%s/%s.git", webBase, repo)
		out, err := exec.CommandContext(ctx, "git", "ls-remote", "--tags", repoURL).Output()
		if err != nil {
			return nil, fmt.Errorf("git ls-remote failed: %w", err)
		}

		var tags []string
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || !strings.HasPrefix(fields[1], "refs/tags/") {
				continue
			}
			tag := strings.TrimPrefix(fields[1], "refs/tags/")
			tag = strings.TrimSuffix(tag, "^{}")
			if tag != "" {
				tags = append(tags, tag)
			}
		}
		return tags, nil
	}
}

func extractChangelogBetween(md, currentVer, targetVer string) string {
	curr, ok := parseSemver(currentVer)
	if !ok {
		return ""
	}
	target, ok := parseSemver(targetVer)
	if !ok {
		return ""
	}

	matches := versionHeaderRe.FindAllStringSubmatchIndex(md, -1)
	if len(matches) == 0 {
		return ""
	}

	var sections []string
	for i, m := range matches {
		verStr := strings.TrimSpace(md[m[2]:m[3]])
		if strings.EqualFold(verStr, "unreleased") {
			continue
		}
		v, ok := parseSemver(verStr)
		if !ok {
			continue
		}
		if compareSemver(v, curr) <= 0 || compareSemver(v, target) > 0 {
			continue
		}
		end := len(md)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		sections = append(sections, strings.TrimSpace(md[m[0]:end]))
	}
	return strings.Join(sections, "\n\n")
}

func (u *updaterClient) fetchMultiVersionChangelog(ctx context.Context, currentVer, targetVer, fallbackBody string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(targetVer), "v")
	candidates := []string{
		fmt.Sprintf("%s/%s/v%s/CHANGELOG.md", u.rawBase(), u.repo(), clean),
		fmt.Sprintf("%s/%s/%s/CHANGELOG.md", u.rawBase(), u.repo(), clean),
		fmt.Sprintf("%s/%s/main/CHANGELOG.md", u.rawBase(), u.repo()),
	}

	for _, url := range candidates {
		body, err := u.fetchTextURL(ctx, url, maxChangelogBytes)
		if err != nil {
			continue
		}
		extracted := extractChangelogBetween(body, currentVer, targetVer)
		if extracted != "" {
			return extracted
		}
	}
	return strings.TrimSpace(fallbackBody)
}

func (u *updaterClient) fetchTextURL(ctx context.Context, url string, maxBytes int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "toaster-updater")
	if token := githubAuthToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := u.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %s", resp.Status)
	}
	data, err := readBounded(resp.Body, maxBytes)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (u *updaterClient) downloadToFile(ctx context.Context, url, destPath string, maxBytes int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "toaster-updater")
	if token := githubAuthToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := u.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s returned %s", url, resp.Status)
	}
	return writeBoundedFile(destPath, resp.Body, maxBytes, 0o600)
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds %d bytes limit", maxBytes)
	}
	return data, nil
}

func writeBoundedFile(destPath string, r io.Reader, maxBytes int64, perm os.FileMode) error {
	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(destPath)
		return copyErr
	}
	if n > maxBytes {
		_ = os.Remove(destPath)
		return fmt.Errorf("file exceeds %d bytes limit", maxBytes)
	}
	if closeErr != nil {
		_ = os.Remove(destPath)
		return closeErr
	}
	return nil
}

func verifyFileSHA256(filePath, assetName, checksums string) error {
	expectedHex, err := findChecksumHex(checksums, assetName)
	if err != nil {
		return err
	}
	expectedBytes, err := hex.DecodeString(expectedHex)
	if err != nil || len(expectedBytes) != sha256.Size {
		return fmt.Errorf("invalid sha256 hex for %q", assetName)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), expectedBytes) != 1 {
		return fmt.Errorf("sha256 checksum mismatch for %q", assetName)
	}
	return nil
}

func findChecksumHex(checksums, assetName string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(checksums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[len(fields)-1], "*")
		if name == assetName {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("checksum entry for %q not found", assetName)
}

func extractBinaryFromTarGz(archivePath, binaryName, destPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip archive: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if path.Base(hdr.Name) != binaryName {
			continue
		}
		return writeBoundedFile(destPath, tr, maxExtractedBinaryBytes, 0o755)
	}
	return fmt.Errorf("binary %q not found in archive", binaryName)
}

func replaceExecutableAtomic(srcBinPath, targetExePath string) error {
	resolved, err := filepath.EvalSymlinks(targetExePath)
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}

	src, err := os.Open(srcBinPath)
	if err != nil {
		return err
	}
	defer src.Close()

	tmpFile, err := os.CreateTemp(filepath.Dir(resolved), ".toaster-update-*")
	if err != nil {
		return wrapPermissionError(err)
	}
	tmpPath := tmpFile.Name()

	if err := copyAndSyncTemp(tmpFile, src); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, resolved); err != nil {
		_ = os.Remove(tmpPath)
		return wrapPermissionError(err)
	}
	return nil
}

func copyAndSyncTemp(dst *os.File, src io.Reader) error {
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Chmod(0o755); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

func wrapPermissionError(err error) error {
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w (try: sudo toaster update -y)", err)
	}
	return err
}

func downloadAndUpgrade(ctx context.Context, u *updaterClient, tag, targetExe string) error {
	return downloadAndUpgradePlatform(ctx, u, tag, targetExe, runtime.GOOS, runtime.GOARCH)
}

func downloadAndUpgradePlatform(ctx context.Context, u *updaterClient, tag, targetExe, goos, goarch string) error {
	if goos != "linux" {
		return fmt.Errorf("self-update is only supported on Linux (current OS: %s)", goos)
	}
	if goarch != "amd64" && goarch != "arm64" {
		return fmt.Errorf("unsupported CPU architecture %q (supported: amd64, arm64)", goarch)
	}

	cleanTag := strings.TrimSpace(tag)
	if !strings.HasPrefix(cleanTag, "v") {
		cleanTag = "v" + cleanTag
	}

	asset := fmt.Sprintf("toaster-linux-%s.tar.gz", goarch)
	baseURL := fmt.Sprintf("%s/%s/releases/download/%s", u.webBase(), u.repo(), cleanTag)

	tmpDir, err := os.MkdirTemp("", "toaster-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	checksums, err := u.fetchTextURL(ctx, baseURL+"/checksums.txt", maxChecksumsBytes)
	if err != nil {
		return fmt.Errorf("fetch checksums.txt: %w", err)
	}

	archivePath := filepath.Join(tmpDir, asset)
	if err := u.downloadToFile(ctx, baseURL+"/"+asset, archivePath, maxReleaseArchiveBytes); err != nil {
		return err
	}
	if err := verifyFileSHA256(archivePath, asset, checksums); err != nil {
		return err
	}

	extractedPath := filepath.Join(tmpDir, "toaster")
	if err := extractBinaryFromTarGz(archivePath, "toaster", extractedPath); err != nil {
		return err
	}
	return replaceExecutableAtomic(extractedPath, targetExe)
}

func restartSystemdIfActive(ctx context.Context, stdout io.Writer) error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return nil
	}
	if err := exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", "toaster").Run(); err != nil {
		return nil
	}
	out, err := exec.CommandContext(ctx, "systemctl", "restart", "toaster").CombinedOutput()
	if err != nil {
		return fmt.Errorf("restart toaster.service failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	fmt.Fprintln(stdout, "✓ Restarted toaster.service")
	return nil
}
