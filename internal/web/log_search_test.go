package web

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSearchFileMultilineAndContext(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "app.log")
		text := "2026-11-20 13:59:59 INFO before\n2026-11-20 14:00:00 ERROR failure\njava.lang.RuntimeException: test\n at example.Main.run(Main.java:1)\nCaused by: failure\n2026-11-20 14:00:01 INFO after\n"
		if compressed {
			path += ".gz"
			f, _ := os.Create(path)
			gz := gzip.NewWriter(f)
			gz.Write([]byte(text))
			gz.Close()
			f.Close()
		} else {
			os.WriteFile(path, []byte(text), 0600)
		}
		result := logSearchResult{}
		var entries []*logSearchEntry
		err := scanSearchFile(context.Background(), path, time.UTC, &result, func(e *logSearchEntry) { entries = append(entries, e) })
		if err != nil || len(entries) != 3 {
			t.Fatalf("entries=%d err=%v", len(entries), err)
		}
		e := entries[1]
		if !strings.Contains(e.Text, "Caused by") || e.Line != 2 || len(e.Before) != 1 || len(e.After) != 1 {
			t.Fatalf("bad event: %+v", e)
		}
	}
}
func TestSearchLogsFiltersAndBoundaries(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	path := filepath.Join(dir, "app.log")
	writeStatusScript(t, script, "stopped")
	os.WriteFile(path, []byte("2026-11-20T14:00:00Z INFO ERROR in message\n2026-11-20T14:00:01Z ERROR real failure\n at example.Main.run(Main.java:1)\n2026-11-20T14:00:02Z WARN outside\n"), 0600)
	h := testHandlerWithPaths(t, script, path, "")
	cookie := loginForStream(t, h)
	r := httptest.NewRequest("GET", "/api/services/svc/log-search?from=2026-11-20T14:00:00Z&to=2026-11-20T14:00:02Z&mode=levels", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var result logSearchResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || len(result.Entries) != 1 || result.Entries[0].Level != "ERROR" || !result.Complete {
		t.Fatalf("%d %s err=%v", w.Code, w.Body, err)
	}
	r = httptest.NewRequest("GET", "/api/services/svc/log-search?from=bad", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	r = httptest.NewRequest("GET", "/api/services/svc/log-search", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}
func TestSearchCancellationAndSymlink(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "log")
	os.WriteFile(p, []byte("test\n"), 0600)
	link := filepath.Join(dir, "link")
	os.Symlink(p, link)
	if err := scanSearchFile(context.Background(), link, time.UTC, &logSearchResult{}, func(*logSearchEntry) {}); err == nil {
		t.Fatal("followed symlink")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := scanSearchFile(ctx, p, time.UTC, &logSearchResult{}, func(*logSearchEntry) {}); err == nil {
		t.Fatal("ignored cancel")
	}
}

func TestSearchArchiveContentTimeAndCorruption(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	path := filepath.Join(dir, "app.log")
	writeStatusScript(t, script, "stopped")
	os.WriteFile(path, []byte("orphan line without time\n"), 0600)
	archive := path + "-2026-11-21.gz"
	f, _ := os.Create(archive)
	gz := gzip.NewWriter(f)
	gz.Write([]byte("2026-11-20T00:00:00Z ERROR archived failure\n"))
	gz.Close()
	f.Close()
	h := testHandlerWithPaths(t, script, path, "")
	cookie := loginForStream(t, h)
	query := func() logSearchResult {
		r := httptest.NewRequest("GET", "/api/services/svc/log-search?from=2026-11-20T00:00:00Z&to=2026-11-20T01:00:00Z&mode=levels", nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var result logSearchResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := query()
	if !result.Complete || len(result.Entries) != 1 || result.Unknown != 1 {
		t.Fatalf("unexpected coverage: %+v", result)
	}
	os.WriteFile(archive, []byte("invalid gzip"), 0600)
	result = query()
	if result.Complete || len(result.Warnings) == 0 {
		t.Fatal("corrupt gzip reported complete")
	}
}
