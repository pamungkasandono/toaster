package main

import (
	"errors"
	"fmt"
	"html"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxSectionBytes  = 3000
	maxCombinedRunes = 3900
	maxMessageRunes  = 4000
	maxCaptionRunes  = 1024
)

// Event represents a telemetry notification payload accepted by /notify and emit.
type Event struct {
	Target    string    `json:"target,omitempty"`
	Source    string    `json:"source,omitempty"`
	Severity  string    `json:"severity,omitempty"`
	Icon      string    `json:"icon,omitempty"`
	Title     string    `json:"title,omitempty"`
	Meta      []string  `json:"meta,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Stats     string    `json:"stats,omitempty"`
	Sections  []Section `json:"sections,omitempty"`
	RawHTML   string    `json:"raw_html,omitempty"`
	File      string    `json:"file,omitempty"`
	MediaType string    `json:"media_type,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

// Section represents a collapsible detail block inside a structured Event.
type Section struct {
	Icon     string   `json:"icon,omitempty"`
	Title    string   `json:"title,omitempty"`
	Count    int      `json:"count,omitempty"`
	Lines    []string `json:"lines,omitempty"`
	RawLines bool     `json:"raw_lines,omitempty"`
}

// FormatMessages renders an Event into one or more Telegram HTML messages within length limits.
func FormatMessages(ev Event) ([]string, error) {
	if raw := strings.TrimSpace(ev.RawHTML); raw != "" {
		return splitText(raw, maxMessageRunes), nil
	}

	title := strings.TrimSpace(ev.Title)
	if title == "" {
		return nil, errors.New("event title, raw_html, or file is required")
	}

	top := formatTop(ev, title)
	parts := []string{top}
	for _, sec := range ev.Sections {
		formatted := formatSection(sec)
		if formatted == "" {
			continue
		}
		parts = append(parts, formatted)
	}

	full := strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(full) <= maxCombinedRunes {
		return []string{full}, nil
	}

	msgs := splitText(top, maxMessageRunes)
	for _, secText := range parts[1:] {
		msgs = append(msgs, splitText(secText, maxMessageRunes)...)
	}
	return msgs, nil
}

// ResolveMediaType determines the Telegram media type ("photo", "video", or "document") for filePath.
func ResolveMediaType(filePath, explicit string) (string, error) {
	mt := strings.ToLower(strings.TrimSpace(explicit))
	switch mt {
	case "", "auto":
		return detectMediaTypeByExt(filePath), nil
	case "photo", "video", "document":
		return mt, nil
	default:
		return "", fmt.Errorf("invalid media_type %q: must be auto, photo, video, or document", explicit)
	}
}

func detectMediaTypeByExt(filePath string) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filePath))) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return "photo"
	case ".mp4", ".mov", ".mkv":
		return "video"
	default:
		return "document"
	}
}

// BuildQueuedMessages renders ev into one or more queuedMessage items for chatID.
func BuildQueuedMessages(ev Event, chatID string) ([]queuedMessage, error) {
	file := strings.TrimSpace(ev.File)
	if file == "" {
		if strings.TrimSpace(ev.MediaType) != "" {
			return nil, errors.New("media_type requires file")
		}
		texts, err := FormatMessages(ev)
		if err != nil {
			return nil, err
		}
		return wrapTextMessages(chatID, texts), nil
	}

	mediaType, err := ResolveMediaType(file, ev.MediaType)
	if err != nil {
		return nil, err
	}

	hasText := strings.TrimSpace(ev.RawHTML) != "" || strings.TrimSpace(ev.Title) != ""
	if !hasText {
		return []queuedMessage{{ChatID: chatID, FilePath: file, MediaType: mediaType}}, nil
	}

	texts, err := FormatMessages(ev)
	if err != nil {
		return nil, err
	}
	if len(texts) == 1 && utf8.RuneCountInString(texts[0]) <= maxCaptionRunes {
		return []queuedMessage{{ChatID: chatID, Text: texts[0], FilePath: file, MediaType: mediaType}}, nil
	}
	if len(texts) > 1 && utf8.RuneCountInString(texts[0]) <= maxCaptionRunes {
		out := []queuedMessage{{ChatID: chatID, Text: texts[0], FilePath: file, MediaType: mediaType}}
		return append(out, wrapTextMessages(chatID, texts[1:])...), nil
	}

	out := []queuedMessage{{ChatID: chatID, FilePath: file, MediaType: mediaType}}
	return append(out, wrapTextMessages(chatID, texts)...), nil
}

func wrapTextMessages(chatID string, texts []string) []queuedMessage {
	out := make([]queuedMessage, 0, len(texts))
	for _, t := range texts {
		out = append(out, queuedMessage{ChatID: chatID, Text: t})
	}
	return out
}

func severityIcon(severity, customIcon string) string {
	if trimmed := strings.TrimSpace(customIcon); trimmed != "" {
		return html.EscapeString(trimmed)
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return "🚨"
	case "warn":
		return "⚠️"
	case "ok":
		return "✅"
	case "info":
		return "ℹ️"
	default:
		return "🔔"
	}
}

func formatTop(ev Event, title string) string {
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	hhmm := ts.Format("15:04")
	icon := severityIcon(ev.Severity, ev.Icon)

	head := fmt.Sprintf("%s %s · %s", icon, html.EscapeString(title), hhmm)
	if src := strings.TrimSpace(ev.Source); src != "" {
		head += fmt.Sprintf(" <code>[%s]</code>", html.EscapeString(src))
	}
	for _, m := range ev.Meta {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" {
			continue
		}
		head += "\n" + html.EscapeString(trimmed)
	}

	parts := []string{head}
	if summary := strings.TrimSpace(ev.Summary); summary != "" {
		parts = append(parts, html.EscapeString(summary))
	}
	if stats := strings.TrimSpace(ev.Stats); stats != "" {
		parts = append(parts, html.EscapeString(stats))
	}
	return strings.Join(parts, "\n\n")
}

func sectionHeading(sec Section) string {
	var parts []string
	if icon := strings.TrimSpace(sec.Icon); icon != "" {
		parts = append(parts, html.EscapeString(icon))
	}
	if title := strings.TrimSpace(sec.Title); title != "" {
		parts = append(parts, html.EscapeString(title))
	}
	heading := strings.Join(parts, " ")
	if sec.Count <= 0 {
		return heading
	}
	if heading == "" {
		return fmt.Sprintf("(%d)", sec.Count)
	}
	return fmt.Sprintf("%s (%d)", heading, sec.Count)
}

func formatSection(sec Section) string {
	heading := sectionHeading(sec)
	if len(sec.Lines) == 0 {
		return heading
	}

	body := fitSectionLines(sec.Lines, sec.RawLines, maxSectionBytes)
	tag := "blockquote"
	if strings.Count(body, "\n")+1 > 3 {
		tag = "blockquote expandable"
	}
	quote := fmt.Sprintf("<%s>%s</blockquote>", tag, body)
	if heading == "" {
		return quote
	}
	return heading + "\n" + quote
}

func prepareLine(raw string, rawLines bool) string {
	if rawLines {
		return raw
	}
	return html.EscapeString(raw)
}

func fitSectionLines(lines []string, rawLines bool, maxBytes int) string {
	var kept []string
	totalBytes := 0
	skipped := 0

	for i, raw := range lines {
		line := prepareLine(raw, rawLines)
		lineLen := len(line) + 1
		if len(kept) == 0 && lineLen > maxBytes {
			kept = append(kept, truncateSafeLine(raw, rawLines, maxBytes-1))
			skipped = len(lines) - i - 1
			break
		}
		if totalBytes+lineLen > maxBytes {
			skipped = len(lines) - i
			break
		}
		kept = append(kept, line)
		totalBytes += lineLen
	}

	if skipped > 0 {
		kept = append(kept, fmt.Sprintf("… +%d lainnya (dipotong)", skipped))
	}
	return strings.Join(kept, "\n")
}

func truncateSafeLine(raw string, rawLines bool, maxLineBytes int) string {
	const ellipsis = "…"
	budget := maxLineBytes - len(ellipsis)
	if budget <= 0 {
		return ellipsis
	}

	var b strings.Builder
	for _, r := range raw {
		piece := prepareLine(string(r), rawLines)
		if b.Len()+len(piece) > budget {
			break
		}
		b.WriteString(piece)
	}
	b.WriteString(ellipsis)
	return b.String()
}

func splitText(text string, limit int) []string {
	if text == "" || limit <= 0 {
		return nil
	}
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	return splitParts(text, "\n\n", limit, splitByLines)
}

func splitByLines(text string, limit int) []string {
	return splitParts(text, "\n", limit, splitByRunes)
}

func flushChunk(chunks []string, cur string) []string {
	if cur == "" {
		return chunks
	}
	return append(chunks, cur)
}

func splitParts(text, sep string, limit int, overflow func(string, int) []string) []string {
	parts := strings.Split(text, sep)
	var chunks []string
	cur := ""

	for _, p := range parts {
		if p == "" {
			continue
		}
		if utf8.RuneCountInString(p) > limit {
			chunks = flushChunk(chunks, cur)
			cur = ""
			chunks = append(chunks, overflow(p, limit)...)
			continue
		}
		if cur == "" {
			cur = p
			continue
		}
		candidate := cur + sep + p
		if utf8.RuneCountInString(candidate) <= limit {
			cur = candidate
			continue
		}
		chunks = append(chunks, cur)
		cur = p
	}

	return flushChunk(chunks, cur)
}

func splitByRunes(text string, limit int) []string {
	runes := []rune(text)
	if len(runes) == 0 {
		return nil
	}
	var chunks []string
	for i := 0; i < len(runes); i += limit {
		end := min(i+limit, len(runes))
		chunks = append(chunks, string(runes[i:end]))
	}
	return chunks
}
