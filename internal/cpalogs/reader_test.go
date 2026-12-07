package cpalogs

import (
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sampleFile = "codex-import-example.json"

func logged(at time.Time, file, detail string) string {
	return fmt.Sprintf("%s [%s] [aaaaaaaa] [warn ] [conductor_execution.go:4240] 429 |          83ms | upstream execution failed: provider=codex model=gpt-5 auth=provider=codex auth_file=%s err=%s\n", at.Format(time.RFC3339Nano), at.UTC().Format(time.DateTime), file, detail)
}

func TestReadStreamRecentAccountErrors(t *testing.T) {
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var wire strings.Builder
	wire.WriteString(streamHeader)
	wire.WriteString(logged(start.Add(-time.Second), sampleFile, "before transfer"))
	wire.WriteString(strings.Repeat("x", 100000) + "\n")
	for i := 135; i >= 0; i-- { // intentionally out of order
		at := start.Add(time.Duration(i) * time.Second)
		wire.WriteString(logged(at, sampleFile, "usage_limit_reached"))
		wire.WriteString(logged(at, "someone-else.json", "auth_file="+sampleFile))
	}
	wire.WriteString(streamEnd)
	rows, err := readStream(strings.NewReader(wire.String()), "codex", sampleFile, start)
	if err != nil || len(rows) != 100 {
		t.Fatalf("rows=%d error=%v", len(rows), err)
	}
	for i, item := range rows {
		if !item.Time.Equal(start.Add(time.Duration(135-i)*time.Second)) || item.Status != 429 || item.Model != "gpt-5" || item.Reason == "" {
			t.Fatalf("unexpected row %d: %+v", i, item)
		}
	}
}

func TestLogIdentityAndTimestamp(t *testing.T) {
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	line := strings.TrimSuffix(logged(start, sampleFile, "upstream timeout"), "\n")
	testCases := []struct {
		name string
		line string
		ok   bool
	}{
		{"exact match", line, true},
		{"before custody", strings.TrimSuffix(logged(start.Add(-time.Nanosecond), sampleFile, "upstream timeout"), "\n"), false},
		{"buffered before transfer", strings.Replace(line, "[2026-12-07 12:00:00]", "[2026-12-07 11:59:59]", 1), false},
		{"other file", strings.Replace(line, "auth_file="+sampleFile, "auth_file=previous-"+sampleFile, 1), false},
		{"other provider", strings.Replace(line, "provider=codex", "provider=claude", 1), false},
		{"unattributed reason", strings.Replace(line, "provider=codex auth_file="+sampleFile+" err=", "unknown err="+sampleFile+" ", 1), false},
		{"unrelated logger", strings.Replace(line, "conductor_execution.go", "requests.go", 1), false},
		{"unknown status", strings.Replace(strings.Replace(line, "429 |          83ms | ", "", 1), " err=", " duration=83ms err=", 1), true},
		{"refresh", "2026-12-07T12:00:01.000000123Z [2026-12-07 12:00:01] [--------] [warn ] [conductor_refresh.go:2739] credential refresh failed for codex (" + sampleFile + "): invalid_grant; disabling restricted credential", true},
	}
	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			_, ok := parseLine(test.line, "codex", sampleFile, start)
			if ok != test.ok {
				t.Fatalf("got matched=%t", ok)
			}
		})
	}
}

func TestLogReaderSocketProtocol(t *testing.T) {
	since := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, bad := range []string{"", streamHeader, streamEnd, streamHeader + logged(since, sampleFile, "timeout"), streamHeader + streamEnd + "late"} {
		if rows, err := readStream(strings.NewReader(bad), "codex", sampleFile, since); err == nil || rows != nil {
			t.Errorf("accepted incomplete or malformed response: %q", bad)
		}
	}
	directory := t.TempDir()
	listener, err := net.Listen("unix", filepath.Join(directory, "reader.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		if conn, err := listener.Accept(); err == nil {
			defer conn.Close()
			_, _ = io.WriteString(conn, streamHeader+logged(since, sampleFile, "timeout")+streamEnd)
		}
	}()
	rows, err := Read(t.Context(), directory, "codex", sampleFile, since)
	if err != nil || len(rows) != 1 {
		t.Fatalf("socket read returned %v, %v", rows, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Read(ctx, directory, "codex", sampleFile, since); err == nil {
		t.Fatal("canceled read succeeded")
	}
}
