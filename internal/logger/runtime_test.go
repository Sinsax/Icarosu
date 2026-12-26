package logger_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"icarosu/internal/logger"
)

func TestNewRuntimeWritesTextAndStructuredEntries(t *testing.T) {
	var out bytes.Buffer
	log, buf := logger.NewRuntime("debug", &out, 100)
	log = log.With("module", "kernel")
	log.Info("hello world", "plugin_id", "persona.default", "duration_ms", 12)
	log.Debug("debug detail", "turn_id", "t1")
	log.Warn("careful", "error", "boom")

	text := out.String()
	for _, want := range []string{"msg=\"hello world\"", "module=kernel", "plugin_id=persona.default", "level=WARN", "msg=careful"} {
		if !strings.Contains(text, want) {
			t.Fatalf("stderr text missing %q:\n%s", want, text)
		}
	}
	entries := buf.RecentEntries(10, "", "", "")
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d: %+v", len(entries), entries)
	}
	first := entries[0]
	if first.Module != "kernel" || first.Message != "hello world" || first.Level != "info" {
		t.Fatalf("unexpected first entry: %+v", first)
	}
	if first.Fields["plugin_id"] != "persona.default" || first.Fields["duration_ms"] != int64(12) {
		t.Fatalf("unexpected fields: %+v", first.Fields)
	}
	if !strings.Contains(first.Line, "plugin_id=persona.default") {
		t.Fatalf("line should include fields: %q", first.Line)
	}
}

func TestNewRuntimeLevelFiltering(t *testing.T) {
	var out bytes.Buffer
	log, buf := logger.NewRuntime("warn", &out, 100)
	log.Info("ignored")
	log.Warn("kept")
	if buf.Count() != 1 {
		t.Fatalf("expected 1 entry, got %d", buf.Count())
	}
	if strings.Contains(out.String(), "ignored") {
		t.Fatalf("info should be filtered at warn level: %s", out.String())
	}
}

func TestBufferRecentEntriesFilters(t *testing.T) {
	buf := logger.NewBuffer(50)
	now := time.Now()
	buf.AppendEntry(logger.Entry{Time: now, Level: "debug", Module: "kernel", Message: "debug msg", Line: "debug msg"})
	buf.AppendEntry(logger.Entry{Time: now, Level: "info", Module: "kernel", Message: "kernel started", Line: "kernel started", Fields: map[string]any{"adapter": "onebot"}})
	buf.AppendEntry(logger.Entry{Time: now, Level: "warn", Module: "llm", Message: "retry", Line: "llm retry"})
	buf.AppendEntry(logger.Entry{Time: now, Level: "error", Module: "adapter", Message: "send failed", Line: "send failed", Fields: map[string]any{"error": "connection refused"}})

	if got := buf.RecentEntries(0, "", "", ""); len(got) != 4 {
		t.Fatalf("expected 4 entries, got %d", len(got))
	}
	if got := buf.RecentEntries(0, "warn", "", ""); len(got) != 2 || got[0].Level != "warn" || got[1].Level != "error" {
		t.Fatalf("unexpected level filter: %+v", got)
	}
	if got := buf.RecentEntries(0, "", "kernel", ""); len(got) != 2 {
		t.Fatalf("unexpected module filter: %+v", got)
	}
	if got := buf.RecentEntries(0, "", "", "ONEBOT"); len(got) != 1 || got[0].Module != "kernel" {
		t.Fatalf("search should match fields case-insensitively: %+v", got)
	}
	if got := buf.RecentEntries(0, "", "", "connection refused"); len(got) != 1 || got[0].Module != "adapter" {
		t.Fatalf("search should match field values: %+v", got)
	}
	if got := buf.RecentEntries(2, "", "", ""); len(got) != 2 || got[0].Level != "warn" {
		t.Fatalf("limit should keep newest: %+v", got)
	}
}

func TestRuntimeHandlerWithAttrsAndGroups(t *testing.T) {
	var out bytes.Buffer
	log, buf := logger.NewRuntime("info", &out, 10)
	child := log.With("module", "plugin", "plugin_id", "drive.attention")
	child.WithGroup("g").Info("grouped", slog.String("k", "v"))
	entries := buf.RecentEntries(1, "", "", "")
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if entries[0].Module != "plugin" || entries[0].Fields["plugin_id"] != "drive.attention" || entries[0].Fields["g.k"] != "v" {
		t.Fatalf("unexpected entry: %+v", entries[0])
	}
}

func TestNewRuntimeDiscardWriter(t *testing.T) {
	log, buf := logger.NewRuntime("info", nil, 10)
	log.InfoContext(context.Background(), "discarded text", "module", "x")
	if buf.Count() != 1 {
		t.Fatalf("expected buffered entry with nil writer")
	}
}
