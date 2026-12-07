// Package cpalogs reads retained CPA diagnostics from the deployment's
// fixed-service log reader. It does not persist log lines or credential names.
package cpalogs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Entry struct {
	Time   time.Time `json:"time"`
	Model  string    `json:"model,omitempty"`
	Status int       `json:"status,omitempty"`
	Reason string    `json:"reason"`
}

const (
	maxEntries   = 100
	streamHeader = "CPA-LOGS/1\n"
	streamEnd    = "CPA-LOGS/1 END\n"
)

// A socket request scans the retained logs. Bound parallel scans so dashboard
// refreshes cannot exhaust the host's log readers.
var scans = make(chan struct{}, 2)

// Read returns at most the latest 100 warnings attributable to this credential.
func Read(ctx context.Context, directory, provider, authFile string, since time.Time) ([]Entry, error) {
	switch provider {
	case "codex", "claude", "antigravity":
	default:
		return nil, errors.New("unsupported CPA provider")
	}
	if !ValidAuthFile(authFile) || since.IsZero() {
		return nil, errors.New("missing CPA log identity")
	}
	select {
	case scans <- struct{}{}:
		defer func() { <-scans }()
	default:
		return nil, errors.New("CPA log reader is busy")
	}
	ctx, cancel := context.WithTimeout(ctx, 32*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", filepath.Join(directory, "reader.sock"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	return readStream(conn, provider, authFile, since)
}

// ValidAuthFile accepts an unambiguous basename in a CPA log identity field.
func ValidAuthFile(name string) bool {
	if name == "" || len(name) > 255 || name == "." || name == ".." {
		return false
	}
	for _, ch := range name {
		if unicode.IsSpace(ch) || unicode.IsControl(ch) || strings.ContainsRune("/\\=", ch) {
			return false
		}
	}
	return true
}

// readStream accepts only the complete response. A reader that timed out or
// lost a container mid-scan cannot return a partial result as a valid history.
func readStream(src io.Reader, provider, authFile string, since time.Time) ([]Entry, error) {
	reader := bufio.NewReaderSize(src, 16*1024)
	header, err := reader.ReadSlice('\n')
	if err != nil || string(header) != streamHeader {
		return nil, errors.New("CPA log reader is unavailable")
	}
	entries := make([]Entry, 0, maxEntries)
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Unrelated container output can contain very long lines. The pinned
			// CPA logger bounds diagnostic lines well below our buffer.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = reader.ReadSlice('\n')
			}
			if err == nil {
				continue
			}
		}
		if err != nil {
			return nil, fmt.Errorf("incomplete CPA log stream: %w", err)
		}
		if string(line) == streamEnd {
			if _, err := reader.ReadByte(); errors.Is(err, io.EOF) {
				return entries, nil
			}
			return nil, errors.New("invalid end of CPA log stream")
		}
		entry, ok := parseLine(string(line[:len(line)-1]), provider, authFile, since)
		if !ok {
			continue
		}
		// Docker timestamps can arrive out of order across the two output
		// streams. For equal timestamps, prefer the later entry in the scan.
		at := sort.Search(len(entries), func(i int) bool { return !entries[i].Time.After(entry.Time) })
		if at == maxEntries {
			continue
		}
		if len(entries) < maxEntries {
			entries = append(entries, Entry{})
		}
		copy(entries[at+1:], entries[at:])
		entries[at] = entry
	}
}

var (
	// Match the logger envelope and caller before inspecting any free-form
	// error text. A mention of a different credential in err= isn't attribution.
	logPrefix = regexp.MustCompile(`^\[[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9:]{8}\] \[[A-Za-z0-9_-]{1,8}\] \[warn *\] \[(conductor_execution|conductor_refresh)\.go:[0-9]+\] `)
	execution = regexp.MustCompile(`^(?:([45][0-9]{2}) \| +[0-9.µa-z]+ \| )?upstream execution failed: provider=([a-z]+) model=([A-Za-z0-9_./:+()@-]{1,200}) auth=`)
)

func parseLine(line, provider, authFile string, since time.Time) (Entry, bool) {
	stamp, line, ok := strings.Cut(line, " ")
	if !ok || !strings.Contains(line, authFile) {
		return Entry{}, false
	}
	match := logPrefix.FindStringSubmatchIndex(line)
	if match == nil {
		return Entry{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || at.Before(since) {
		return Entry{}, false
	}
	// Docker can receive buffered output after an ownership change. Also
	// check CPA's UTC event time; its second-only precision means that a
	// boundary inside a second conservatively excludes that whole second.
	emitted, err := time.Parse(time.DateTime, line[1:1+len(time.DateTime)])
	if err != nil || emitted.Before(since) {
		return Entry{}, false
	}
	body := line[match[1]:]
	entry := Entry{Time: at.UTC()}
	var reason string
	if line[match[2]:match[3]] == "conductor_refresh" {
		reason, ok = strings.CutPrefix(body, "credential refresh failed for "+provider+" ("+authFile+"): ")
		if !ok {
			return Entry{}, false
		}
		// These suffixes describe the effect of the refresh failure. In
		// particular, "unexpired" is not the reason for the failure.
		reason, _, _ = strings.Cut(reason, "; ")
		entry.Reason = "凭据刷新失败"
	} else {
		fields := execution.FindStringSubmatch(body)
		if fields == nil || fields[2] != provider {
			return Entry{}, false
		}
		entry.Model = fields[3]
		identity, detail, found := strings.Cut(body[len(fields[0]):], " err=")
		if !found {
			return Entry{}, false
		}
		if fields[1] == "" {
			var duration string
			identity, duration, found = strings.Cut(identity, " duration=")
			if !found {
				return Entry{}, false
			}
			if _, err := time.ParseDuration(duration); err != nil {
				return Entry{}, false
			}
		} else {
			entry.Status, _ = strconv.Atoi(fields[1])
		}
		switch identity {
		case "provider=" + provider + " auth_file=" + authFile, "auth_file=" + authFile, "auth_id=" + authFile:
		default:
			return Entry{}, false
		}
		reason = detail
	}
	if detail := SafeReason(reason); detail != "" {
		if entry.Reason != "" {
			entry.Reason += " · "
		}
		entry.Reason += detail
	}
	if entry.Reason == "" {
		entry.Reason = "CPA 未提供可显示的错误说明"
	}
	return entry, true
}
