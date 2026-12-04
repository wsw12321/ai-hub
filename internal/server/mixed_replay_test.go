package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const mixedReplayPayload = `{"model":"gpt-5.6-sol","input":"hello"}`

func spooledMixedBody(t *testing.T, server *Server) (*countingBody, string) {
	t.Helper()
	request := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(mixedReplayPayload))
	_, body, err := server.prepareModelBody(httptest.NewRecorder(), request, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = body.Close() })
	return body, body.closer.(*temporaryRequestFile).path
}

func requireSpoolReleased(t *testing.T, server *Server, path string) {
	t.Helper()
	if held := len(server.spoolSlots); held != 0 {
		t.Fatalf("spool permits held: %d", held)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("spool file remains: %v", err)
	}
}

func TestMixedReplayReleasesSpoolWhenResponseStartsAfterBodyIsSent(t *testing.T) {
	server := &Server{}
	body, path := spooledMixedBody(t, server)
	replay := newMixedReplay(body)
	reader := replay.reader()
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != mixedReplayPayload {
		t.Fatalf("replay=%q err=%v", data, err)
	}
	// The body is sent, but a failed attempt may still be retried with it.
	if held := len(server.spoolSlots); held != 1 {
		t.Fatalf("permit released before the response started: %d", held)
	}
	// The recorder treats any status as final, so check 1xx on its own writer.
	informational := replay.writer(httptest.NewRecorder())
	informational.WriteHeader(http.StatusEarlyHints)
	if informational.responseStarted() || len(server.spoolSlots) != 1 {
		t.Fatal("an informational header started the response")
	}
	writer := replay.writer(httptest.NewRecorder())
	if _, err := writer.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if !writer.responseStarted() {
		t.Fatal("body write did not start the response")
	}
	requireSpoolReleased(t, server, path)
	// The handler still closes the body and the loop still finishes: neither
	// may return a second permit.
	replay.finish()
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if held := len(server.spoolSlots); held != 0 {
		t.Fatalf("spool permits after repeated close: %d", held)
	}
}

func TestMixedReplayWaitsForTheAttemptStillReadingTheBody(t *testing.T) {
	server := &Server{}
	body, path := spooledMixedBody(t, server)
	replay := newMixedReplay(body)
	reader := replay.reader()
	recorder := httptest.NewRecorder()
	writer := replay.writer(recorder)
	if err := http.NewResponseController(writer).Flush(); err != nil || !recorder.Flushed {
		t.Fatalf("flush through the wrapper: flushed=%v err=%v", recorder.Flushed, err)
	}
	if !writer.responseStarted() {
		t.Fatal("flush did not start the response")
	}
	part := make([]byte, 8)
	if n, err := reader.Read(part); err != nil || string(part[:n]) != mixedReplayPayload[:n] {
		t.Fatalf("an attempt still sending lost its body: %q %v", part[:n], err)
	}
	if held := len(server.spoolSlots); held != 1 {
		t.Fatalf("permit released while the body was being sent: %d", held)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	requireSpoolReleased(t, server, path)
}

func TestMixedReplayReleasesSpoolWhenRoutingEndsWithoutResponse(t *testing.T) {
	server := &Server{}
	body, path := spooledMixedBody(t, server)
	replay := newMixedReplay(body)
	// A refused attempt that never sent its body still ends with its attempt.
	_ = replay.reader().Close()
	second := replay.reader()
	if _, err := io.ReadAll(second); err != nil {
		t.Fatal(err)
	}
	if held := len(server.spoolSlots); held != 1 {
		t.Fatalf("permit released while another attempt could start: %d", held)
	}
	replay.finish()
	requireSpoolReleased(t, server, path)
}

func TestMixedReplayReleasesSpoolWhileUpstreamStreams(t *testing.T) {
	server := &Server{}
	body, path := spooledMixedBody(t, server)
	replay := newMixedReplay(body)
	received := make(chan string, 1)
	finish := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		received <- string(data)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-finish
	}))
	defer upstream.Close()
	defer close(finish)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL, replay.reader())
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = body.replayBytes
	response, err := upstream.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if got := <-received; got != mixedReplayPayload {
		t.Fatalf("upstream received %q", got)
	}
	replay.writer(httptest.NewRecorder()).WriteHeader(response.StatusCode)
	// The transport closes a sent request body, possibly just after Do returns.
	deadline := time.Now().Add(5 * time.Second)
	for len(server.spoolSlots) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	requireSpoolReleased(t, server, path)
}
