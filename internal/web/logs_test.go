package web

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"jarops/internal/ops"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogStreamReportsMissingFileAndRecoversWhenItAppears(t *testing.T) {
	dir := t.TempDir()
	script, logPath := filepath.Join(dir, "app.sh"), filepath.Join(dir, "app.log")
	writeStatusScript(t, script, "stopped")
	handler := testHandlerWithPaths(t, script, logPath, "")
	cookie := loginForStream(t, handler)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/api/services/svc/logs", nil).WithContext(ctx)
	request.AddCookie(cookie)
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		defer writer.Close()
		handler.ServeHTTP(&pipeResponseWriter{header: make(http.Header), writer: writer}, request)
	}()
	stream := bufio.NewReader(reader)
	name, data := readSSEEvent(t, stream)
	var snapshot struct{ Path, Problem string }
	if err := json.Unmarshal(data, &snapshot); err != nil || name != "snapshot" || snapshot.Path != logPath || snapshot.Problem == "" {
		t.Fatalf("missing file snapshot = %s %s, err = %v", name, data, err)
	}
	writeFixture(t, logPath, "arrived after start\n")
	if name, data := readSSEEvent(t, stream); name != "file-status" || string(data) != `{"problem":""}` {
		t.Fatalf("recovery status = %s %s", name, data)
	}
	if name, data := readSSEEvent(t, stream); name != "line" || !strings.Contains(string(data), "arrived after start") {
		t.Fatalf("first recovered line = %s %s", name, data)
	}
}

func TestLogStreamSendsSnapshotOnceAndDetectsMarkerRotation(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	logPath := filepath.Join(dir, "app.log")
	markerPath := filepath.Join(dir, "rotate.done")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("old-entry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := testHandlerWithPaths(t, script, logPath, markerPath)
	cookie := loginForStream(t, handler)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/api/services/svc/logs?lines=200", nil).WithContext(ctx)
	request.AddCookie(cookie)
	pipeReader, pipeWriter := io.Pipe()
	writerDone := make(chan struct{})
	streamWriter := &pipeResponseWriter{
		header: make(http.Header),
		writer: pipeWriter,
		onSnapshot: func() {
			if err := os.WriteFile(logPath, []byte("old-entry\nsnapshot-gap\n"), 0o600); err != nil {
				t.Errorf("append during snapshot write: %v", err)
			}
		},
	}
	go func() {
		defer close(writerDone)
		defer pipeWriter.Close()
		handler.ServeHTTP(streamWriter, request)
	}()
	reader := bufio.NewReader(pipeReader)
	eventName, payload := readSSEEvent(t, reader)
	if eventName != "snapshot" {
		t.Fatalf("first event = %q, want snapshot", eventName)
	}
	var snapshot struct {
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal(payload, &snapshot); err != nil || len(snapshot.Lines) != 1 || snapshot.Lines[0] != "old-entry" {
		t.Fatalf("snapshot = %s, error = %v", payload, err)
	}

	next := make(chan streamEvent, 1)
	go func() {
		name, data, err := readSSEEventResult(reader)
		next <- streamEvent{name: name, data: data, err: err}
	}()
	select {
	case got := <-next:
		if got.err != nil || got.name != "line" || !strings.Contains(string(got.data), "snapshot-gap") {
			t.Fatalf("event after snapshot = %#v, want appended line", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("line appended after snapshot was skipped")
	}

	// Simulate copytruncate that quickly regrows to the old size. The marker
	// change tells the stream to restart from byte zero even though size == offset.
	newContent := strings.Repeat("n", 22) + "\n"
	if err := os.WriteFile(logPath, []byte(newContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		name, data, err := readSSEEventResult(reader)
		next <- streamEvent{name: name, data: data, err: err}
	}()
	select {
	case got := <-next:
		if got.err != nil {
			t.Fatalf("read stream event: %v", got.err)
		}
		if got.name != "line" || !strings.Contains(string(got.data), "nnn") {
			t.Fatalf("event = %#v, want new log content", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not receive line after rotation marker changed")
	}
	cancel()
	_ = pipeReader.Close()
	select {
	case <-writerDone:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not stop after request cancellation")
	}
}

func TestLogStreamStopsAfterLogout(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	logPath := filepath.Join(dir, "app.log")
	writeStatusScript(t, script, "stopped")
	if err := os.WriteFile(logPath, []byte("old-entry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := testHandlerWithPaths(t, script, logPath, "")
	cookie := loginForStream(t, handler)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/api/services/svc/logs", nil).WithContext(ctx)
	request.AddCookie(cookie)
	pipeReader, pipeWriter := io.Pipe()
	defer pipeReader.Close()
	streamWriter := &pipeResponseWriter{header: make(http.Header), writer: pipeWriter}
	go func() {
		defer pipeWriter.Close()
		handler.ServeHTTP(streamWriter, request)
	}()
	reader := bufio.NewReader(pipeReader)
	if name, _ := readSSEEvent(t, reader); name != "snapshot" {
		t.Fatalf("first event = %q, want snapshot", name)
	}

	if response := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/logout"); response.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want %d", response.Code, http.StatusNoContent)
	}
	if err := os.WriteFile(logPath, []byte("old-entry\nafter-logout\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if name, data, err := readSSEEventResult(reader); err != io.EOF || ctx.Err() != nil {
		t.Fatalf("stream should close after logout, got event %q with data %q and error %v (context error %v)", name, data, err, ctx.Err())
	}
}

type pipeResponseWriter struct {
	header     http.Header
	writer     *io.PipeWriter
	status     int
	onSnapshot func()
}

func (w *pipeResponseWriter) Header() http.Header    { return w.header }
func (w *pipeResponseWriter) WriteHeader(status int) { w.status = status }
func (w *pipeResponseWriter) Write(data []byte) (int, error) {
	if w.onSnapshot != nil && strings.HasPrefix(string(data), "event: snapshot") {
		callback := w.onSnapshot
		w.onSnapshot = nil
		callback()
	}
	return w.writer.Write(data)
}
func (w *pipeResponseWriter) Flush() {}

type streamEvent struct {
	name string
	data []byte
	err  error
}

func loginForStream(t *testing.T, handler http.Handler) *http.Cookie {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"password":"correct horse"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("login status = %d", response.Code)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == sessionCookieName {
			return cookie
		}
	}
	t.Fatal("login returned no session cookie")
	return nil
}

func readSSEEvent(t *testing.T, reader *bufio.Reader) (string, []byte) {
	t.Helper()
	name, data, err := readSSEEventResult(reader)
	if err != nil {
		t.Fatal(err)
	}
	return name, data
}

func readSSEEventResult(reader *bufio.Reader) (string, []byte, error) {
	var name string
	var data []byte
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", nil, err
		}
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			if name != "" || data != nil {
				return name, data, nil
			}
			continue
		}
		if strings.HasPrefix(line, "event: ") {
			name = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			data = []byte(strings.TrimPrefix(line, "data: "))
		}
	}
}

func TestMultiLogStreamIncludesServiceID(t *testing.T) {
	dir := t.TempDir()
	script, logPath := filepath.Join(dir, "app.sh"), filepath.Join(dir, "app.log")
	writeStatusScript(t, script, "stopped")
	writeFixture(t, logPath, "hello\n")
	handler := testHandlerWithPaths(t, script, logPath, "")
	cookie := loginForStream(t, handler)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/logs/stream?app=svc", nil).WithContext(ctx)
	req.AddCookie(cookie)
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		defer writer.Close()
		handler.ServeHTTP(&pipeResponseWriter{header: make(http.Header), writer: writer}, req)
	}()
	name, data := readSSEEvent(t, bufio.NewReader(reader))
	if name != "snapshot" || !strings.Contains(string(data), `"serviceId":"svc"`) || !strings.Contains(string(data), "hello") {
		t.Fatalf("event = %s %s", name, data)
	}
}

func TestMultiLogStreamKeepsOtherServicesWhenOneFileIsMissing(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "good.log")
	writeFixture(t, logPath, "good-line\n")
	config := ops.Config{Server: ops.ServerConfig{PasswordHash: "pbkdf2-sha256$100000$00112233445566778899aabbccddeeff$349385d8369097aac69c91b9cf79c08cc236bd0eea62faca19643b117ca1f56e"}, Services: []ops.Service{{ID: "good", Log: logPath}, {ID: "missing", Log: filepath.Join(dir, "missing.log")}}}
	handler := NewHandler(config, ops.NewManager(config, nil), nil)
	cookie := loginForStream(t, handler)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/logs/stream?app=missing&app=good", nil).WithContext(ctx)
	req.AddCookie(cookie)
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		defer writer.Close()
		handler.ServeHTTP(&pipeResponseWriter{header: make(http.Header), writer: writer}, req)
	}()
	stream := bufio.NewReader(reader)
	name, data := readSSEEvent(t, stream)
	if name != "snapshot" || !strings.Contains(string(data), `"serviceId":"missing"`) || !strings.Contains(string(data), "problem") {
		t.Fatalf("first event %s %s", name, data)
	}
	name, data = readSSEEvent(t, stream)
	if name != "snapshot" || !strings.Contains(string(data), `"serviceId":"good"`) || !strings.Contains(string(data), "good-line") {
		t.Fatalf("second event %s %s", name, data)
	}
}

func TestMultiLogStreamFollowsFourFilesIndependently(t *testing.T) {
	dir := t.TempDir()
	config := ops.Config{Server: ops.ServerConfig{PasswordHash: "pbkdf2-sha256$100000$00112233445566778899aabbccddeeff$349385d8369097aac69c91b9cf79c08cc236bd0eea62faca19643b117ca1f56e"}}
	for _, id := range []string{"a", "b", "c", "d"} {
		path := filepath.Join(dir, id+".log")
		writeFixture(t, path, id+" initial\n")
		config.Services = append(config.Services, ops.Service{ID: id, Log: path})
	}
	handler := NewHandler(config, ops.NewManager(config, nil), nil)
	cookie := loginForStream(t, handler)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/logs/stream?app=a&app=b&app=c&app=d", nil).WithContext(ctx)
	req.AddCookie(cookie)
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		defer writer.Close()
		handler.ServeHTTP(&pipeResponseWriter{header: make(http.Header), writer: writer}, req)
	}()
	stream := bufio.NewReader(reader)
	for _, id := range []string{"a", "b", "c", "d"} {
		name, data := readSSEEvent(t, stream)
		if name != "snapshot" || !strings.Contains(string(data), `"serviceId":"`+id+`"`) {
			t.Fatalf("snapshot %s %s", name, data)
		}
	}
	file, err := os.OpenFile(filepath.Join(dir, "c.log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteString("fresh line\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()
	name, data := readSSEEvent(t, stream)
	if name != "line" || !strings.Contains(string(data), `"serviceId":"c"`) || !strings.Contains(string(data), "fresh line") {
		t.Fatalf("live %s %s", name, data)
	}
}

func TestLogStreamsJoinSnapshotPartialLineWithLaterOutput(t *testing.T) {
	for _, endpoint := range []string{"/api/services/svc/logs", "/api/logs/stream?app=svc"} {
		t.Run(endpoint, func(t *testing.T) {
			dir := t.TempDir()
			script := filepath.Join(dir, "app.sh")
			logPath := filepath.Join(dir, "app.log")
			writeStatusScript(t, script, "stopped")
			writeFixture(t, logPath, "complete\npartial")
			handler := testHandlerWithPaths(t, script, logPath, "")
			cookie := loginForStream(t, handler)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			req := httptest.NewRequest(http.MethodGet, endpoint, nil).WithContext(ctx)
			req.AddCookie(cookie)
			reader, writer := io.Pipe()
			defer reader.Close()
			go func() {
				defer writer.Close()
				handler.ServeHTTP(&pipeResponseWriter{header: make(http.Header), writer: writer}, req)
			}()
			stream := bufio.NewReader(reader)
			name, data := readSSEEvent(t, stream)
			if name != "snapshot" || strings.Contains(string(data), "partial") || !strings.Contains(string(data), "complete") {
				t.Fatalf("snapshot = %s %s", name, data)
			}
			file, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.WriteString(" finished\n"); err != nil {
				t.Fatal(err)
			}
			file.Close()
			name, data = readSSEEvent(t, stream)
			if name != "line" || !strings.Contains(string(data), "partial finished") {
				t.Fatalf("line = %s %s", name, data)
			}
		})
	}
}
