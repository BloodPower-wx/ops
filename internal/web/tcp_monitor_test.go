package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"jarops/internal/ops"
)

func TestTCPMonitorAPIValidatesAndPersistsConfiguration(t *testing.T) {
	const path = "/api/tcp-monitors"
	dbPath := filepath.Join(t.TempDir(), "ops.db")
	repository, err := ops.OpenRepository(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	monitor, err := ops.NewTCPMonitor(repository)
	if err != nil {
		t.Fatal(err)
	}
	config, err := ops.LoadConfig(strings.NewReader("server:\n  password: 'correct horse'\n  db_path: ./ops.db\n"))
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithTCPMonitor(config, nil, repository, monitor)
	unauthenticated := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, path, nil))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list = %d", unauthenticated.Code)
	}
	login := attemptLogin(handler, "192.0.2.20:40000", securityTestPassword)
	if login.Code != http.StatusOK {
		t.Fatalf("login = %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0]
	post := func(body string) *httptest.ResponseRecorder {
		return authenticatedJSONRequest(t, handler, cookie, http.MethodPost, path, body)
	}
	for _, body := range []string{
		`{"name":"Redis","address":"http://redis:6379"}`,
		`{"name":"Redis","address":"redis:6379","intervalSeconds":14}`,
		`{"name":"Redis","address":"redis:65536"}`,
	} {
		if response := post(body); response.Code != http.StatusBadRequest {
			t.Fatalf("create invalid monitor = %d %s", response.Code, response.Body.String())
		}
	}
	response := post(`{"name":"Redis","address":"REDIS.internal:6379"}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", response.Code, response.Body.String())
	}
	var created ops.TCPMonitorStatus
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Address != "redis.internal:6379" || created.IntervalSeconds != 60 || !created.Enabled || created.State != "pending" {
		t.Fatalf("created monitor = %+v", created)
	}
	if response := post(`{"name":"Duplicate","address":"redis.internal:06379"}`); response.Code != http.StatusConflict {
		t.Fatalf("create duplicate = %d %s", response.Code, response.Body.String())
	}
	itemPath := path + "/" + created.ID
	response = authenticatedJSONRequest(t, handler, cookie, http.MethodPut, itemPath, `{"name":"Redis cache","address":"[::1]:6379","intervalSeconds":120}`)
	if response.Code != http.StatusOK {
		t.Fatalf("edit = %d %s", response.Code, response.Body.String())
	}
	response = authenticatedJSONRequest(t, handler, cookie, http.MethodPatch, itemPath, `{"enabled":false}`)
	if response.Code != http.StatusOK {
		t.Fatalf("pause = %d %s", response.Code, response.Body.String())
	}
	response = authenticatedRequest(t, handler, cookie, http.MethodGet, path)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"paused"`) {
		t.Fatalf("list = %d %s", response.Code, response.Body.String())
	}
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := ops.OpenRepository(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	monitor, err = ops.NewTCPMonitor(reopened)
	if err != nil {
		t.Fatal(err)
	}
	statuses := monitor.List()
	if len(statuses) != 1 || statuses[0].ID != created.ID || statuses[0].Name != "Redis cache" || statuses[0].Address != "[::1]:6379" || statuses[0].IntervalSeconds != 120 || statuses[0].Enabled {
		t.Fatalf("monitors after reopen = %+v", statuses)
	}
	if err := monitor.Delete(created.ID); err != nil || len(monitor.List()) != 0 {
		t.Fatalf("delete err = %v, list = %+v", err, monitor.List())
	}
}
