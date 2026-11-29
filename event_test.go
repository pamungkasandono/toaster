package main

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFormatMessagesValidation(t *testing.T) {
	cases := []struct {
		name string
		ev   Event
	}{
		{
			name: "empty event",
			ev:   Event{},
		},
		{
			name: "whitespace raw_html without title",
			ev:   Event{RawHTML: "   \n\t  ", Title: "   "},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs, err := FormatMessages(tc.ev)
			if err == nil {
				t.Fatalf("expected error, got msgs=%v", msgs)
			}
		})
	}
}

func TestFormatMessagesSeverityIcons(t *testing.T) {
	ts := time.Date(2026, 11, 29, 8, 5, 0, 0, time.UTC)
	cases := []struct {
		name     string
		severity string
		icon     string
		want     string
	}{
		{name: "critical", severity: "critical", want: "🚨"},
		{name: "warn", severity: "WARN", want: "⚠️"},
		{name: "ok", severity: "ok", want: "✅"},
		{name: "info", severity: "info", want: "ℹ️"},
		{name: "default", severity: "other", want: "🔔"},
		{name: "custom icon escaped", severity: "critical", icon: "<X>", want: "&lt;X&gt;"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs, err := FormatMessages(Event{
				Severity:  tc.severity,
				Icon:      tc.icon,
				Title:     "Test",
				Timestamp: ts,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(msgs) != 1 {
				t.Fatalf("len(msgs) = %d, want 1", len(msgs))
			}
			if !strings.HasPrefix(msgs[0], tc.want+" Test · 08:05") {
				t.Errorf("got %q, want prefix %q", msgs[0], tc.want+" Test · 08:05")
			}
		})
	}
}

func TestFormatMessagesStructuredAndEscaping(t *testing.T) {
	ts := time.Date(2026, 11, 29, 14, 30, 0, 0, time.UTC)
	ev := Event{
		Source:    "auditd<1>",
		Severity:  "warn",
		Title:     `Perubahan <sudoers> & "config"`,
		Meta:      []string{"  ", "user: <root>", "ip: 10.0.0.1"},
		Summary:   "Ringkasan <script>alert(1)</script>",
		Stats:     "📊 24 JAM: 3 <event>",
		Timestamp: ts,
		Sections: []Section{
			{
				Icon:  "📋",
				Title: "DETAIL <A>",
				Count: 2,
				Lines: []string{"path: /etc/sudoers & more", "uid: <0>"},
			},
			{
				Icon:     "🔑",
				Title:    "PUBLIC KEY",
				Lines:    []string{`<a href="https://example.com">link</a>`},
				RawLines: true,
			},
			{
				Icon:  "⚪",
				Title: "EMPTY",
				Count: 0,
			},
		},
	}

	msgs, err := FormatMessages(ev)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("len(msgs) = %d, want 1", len(msgs))
	}

	got := msgs[0]
	checks := []string{
		`⚠️ Perubahan &lt;sudoers&gt; &amp; &#34;config&#34; · 14:30 <code>[auditd&lt;1&gt;]</code>`,
		"user: &lt;root&gt;\nip: 10.0.0.1",
		"Ringkasan &lt;script&gt;alert(1)&lt;/script&gt;",
		"📊 24 JAM: 3 &lt;event&gt;",
		"📋 DETAIL &lt;A&gt; (2)\n<blockquote>path: /etc/sudoers &amp; more\nuid: &lt;0&gt;</blockquote>",
		"🔑 PUBLIC KEY\n<blockquote><a href=\"https://example.com\">link</a></blockquote>",
		"\n\n⚪ EMPTY",
	}
	for _, want := range checks {
		if !strings.Contains(got, want) {
			t.Errorf("formatted message missing %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "EMPTY (0)") {
		t.Errorf("unexpected (0) suffix in heading:\n%s", got)
	}
}

func TestFormatMessagesBlockquoteExpandable(t *testing.T) {
	ts := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

	msgs3, err := FormatMessages(Event{
		Title:     "Three",
		Timestamp: ts,
		Sections:  []Section{{Title: "SEC", Lines: []string{"1", "2", "3"}}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(msgs3[0], "<blockquote>1\n2\n3</blockquote>") {
		t.Errorf("3 lines should use <blockquote>, got:\n%s", msgs3[0])
	}

	msgs4, err := FormatMessages(Event{
		Title:     "Four",
		Timestamp: ts,
		Sections:  []Section{{Title: "SEC", Lines: []string{"1", "2", "3", "4"}}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(msgs4[0], "<blockquote expandable>1\n2\n3\n4</blockquote>") {
		t.Errorf("4 lines should use <blockquote expandable>, got:\n%s", msgs4[0])
	}
}

func TestFormatMessagesSectionTruncation(t *testing.T) {
	ts := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	t.Run("many lines over 3000 bytes", func(t *testing.T) {
		lines := make([]string, 100)
		for i := range lines {
			lines[i] = strings.Repeat("x", 40)
		}
		msgs, err := FormatMessages(Event{
			Title:     "Many",
			Timestamp: ts,
			Sections:  []Section{{Title: "BIG", Count: 100, Lines: lines}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("len(msgs) = %d, want 1", len(msgs))
		}
		if !strings.Contains(msgs[0], "lainnya (dipotong)") {
			t.Errorf("expected truncation marker in:\n%s", msgs[0])
		}
		if !strings.Contains(msgs[0], "<blockquote expandable>") {
			t.Errorf("expected expandable blockquote for truncated section")
		}
	})

	t.Run("single long first line with multibyte utf8 and html entities", func(t *testing.T) {
		longLine := strings.Repeat("🚨<&", 600)
		msgs, err := FormatMessages(Event{
			Title:     "LongLine",
			Timestamp: ts,
			Sections: []Section{
				{Title: "ONE", Lines: []string{longLine, "second line"}},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("len(msgs) = %d, want 1", len(msgs))
		}
		msg := msgs[0]
		if !utf8.ValidString(msg) {
			t.Fatal("output is not valid UTF-8")
		}
		if !strings.Contains(msg, "…\n… +1 lainnya (dipotong)") {
			t.Errorf("expected ellipsis and skipped count, got tail: %q", msg[max(0, len(msg)-80):])
		}
		start := strings.Index(msg, "<blockquote>") + len("<blockquote>")
		end := strings.Index(msg, "\n… +1 lainnya")
		firstRendered := msg[start:end]
		if len(firstRendered) > maxSectionBytes {
			t.Errorf("truncated first line len = %d, want <= %d", len(firstRendered), maxSectionBytes)
		}
		// Ensure no broken HTML entity at the end before "…"
		withoutEllipsis := strings.TrimSuffix(firstRendered, "…")
		if strings.HasSuffix(withoutEllipsis, "&") || strings.HasSuffix(withoutEllipsis, "&a") || strings.HasSuffix(withoutEllipsis, "&am") || strings.HasSuffix(withoutEllipsis, "&l") {
			t.Errorf("split HTML entity before ellipsis: %q", withoutEllipsis[max(0, len(withoutEllipsis)-12):])
		}
	})
}

func TestFormatMessagesSplitOver3900Runes(t *testing.T) {
	ts := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	linesA := make([]string, 35)
	linesB := make([]string, 35)
	for i := range linesA {
		linesA[i] = strings.Repeat("a", 65)
		linesB[i] = strings.Repeat("b", 65)
	}

	msgs, err := FormatMessages(Event{
		Source:    "ssh",
		Severity:  "info",
		Title:     "Split Test",
		Summary:   "Rekap besar",
		Timestamp: ts,
		Sections: []Section{
			{Icon: "🔑", Title: "SEC A", Count: 35, Lines: linesA},
			{Icon: "🔓", Title: "SEC B", Count: 35, Lines: linesB},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("len(msgs) = %d, want 3 (top + 2 sections)", len(msgs))
	}
	if !strings.Contains(msgs[0], "Split Test") || !strings.Contains(msgs[0], "Rekap besar") {
		t.Errorf("first message should contain top block, got:\n%s", msgs[0])
	}
	if !strings.Contains(msgs[1], "SEC A") {
		t.Errorf("second message should contain SEC A, got:\n%s", msgs[1])
	}
	if !strings.Contains(msgs[2], "SEC B") {
		t.Errorf("third message should contain SEC B, got:\n%s", msgs[2])
	}
	for i, m := range msgs {
		if rc := utf8.RuneCountInString(m); rc > maxMessageRunes {
			t.Errorf("msg[%d] rune count = %d, want <= %d", i, rc, maxMessageRunes)
		}
	}
}

func TestFormatMessagesRawHTML(t *testing.T) {
	t.Run("short passthrough", func(t *testing.T) {
		raw := "<b>Alert</b>\n<a href=\"https://example.com\">detail</a>"
		msgs, err := FormatMessages(Event{RawHTML: raw})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(msgs) != 1 || msgs[0] != raw {
			t.Fatalf("got %q, want %q", msgs, []string{raw})
		}
	})

	t.Run("split over 4000 runes", func(t *testing.T) {
		p1 := strings.Repeat("A", 2500)
		p2 := strings.Repeat("B", 2500)
		p3 := strings.Repeat("🚨", 4500)
		raw := p1 + "\n\n" + p2 + "\n\n" + p3

		msgs, err := FormatMessages(Event{RawHTML: raw})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(msgs) < 4 {
			t.Fatalf("len(msgs) = %d, expected at least 4 chunks", len(msgs))
		}
		for i, m := range msgs {
			if m == "" {
				t.Errorf("msg[%d] is empty", i)
			}
			if !utf8.ValidString(m) {
				t.Errorf("msg[%d] is invalid UTF-8", i)
			}
			if rc := utf8.RuneCountInString(m); rc > maxMessageRunes {
				t.Errorf("msg[%d] rune count = %d, want <= %d", i, rc, maxMessageRunes)
			}
		}
	})
}

func TestResolveMediaTypeAndBuildQueuedMessages(t *testing.T) {
	t.Run("media type auto detection and override", func(t *testing.T) {
		cases := []struct {
			file     string
			explicit string
			want     string
		}{
			{file: "cam.JPG", want: "photo"},
			{file: "snap.png", want: "photo"},
			{file: "clip.mp4", want: "video"},
			{file: "report.pdf", want: "document"},
			{file: "cam.jpg", explicit: "document", want: "document"},
		}
		for _, tc := range cases {
			got, err := ResolveMediaType(tc.file, tc.explicit)
			if err != nil {
				t.Fatalf("ResolveMediaType(%q, %q) unexpected error: %v", tc.file, tc.explicit, err)
			}
			if got != tc.want {
				t.Errorf("ResolveMediaType(%q, %q) = %q, want %q", tc.file, tc.explicit, got, tc.want)
			}
		}

		if _, err := ResolveMediaType("a.jpg", "audio"); err == nil {
			t.Fatal("expected error for invalid media_type")
		}
	})

	t.Run("file without caption", func(t *testing.T) {
		msgs, err := BuildQueuedMessages(Event{File: "/tmp/a.png"}, "-1001")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(msgs) != 1 || msgs[0].FilePath != "/tmp/a.png" || msgs[0].MediaType != "photo" || msgs[0].Text != "" {
			t.Fatalf("unexpected msgs: %+v", msgs)
		}
	})

	t.Run("file with short caption fits in single message", func(t *testing.T) {
		msgs, err := BuildQueuedMessages(Event{File: "/tmp/a.mp4", Title: "CCTV", Summary: "Motion"}, "-1001")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(msgs) != 1 || msgs[0].MediaType != "video" || !strings.Contains(msgs[0].Text, "Motion") {
			t.Fatalf("unexpected msgs: %+v", msgs)
		}
	})

	t.Run("file with long single text falls back to file + sendMessage", func(t *testing.T) {
		longSummary := strings.Repeat("a", 1200)
		msgs, err := BuildQueuedMessages(Event{File: "/tmp/a.log", Title: "Log", Summary: longSummary}, "-1001")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(msgs) != 2 || msgs[0].Text != "" || msgs[0].FilePath != "/tmp/a.log" || msgs[1].FilePath != "" {
			t.Fatalf("expected file + follow-up text message, got: %+v", msgs)
		}
	})
}
