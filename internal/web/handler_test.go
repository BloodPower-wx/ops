package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jarops/internal/ops"
)

func TestOperationsRequireAuthenticatedSession(t *testing.T) {
	handler := testHandler(t)
	for _, path := range []string{"/api/groups", "/api/services/svc/logs", "/api/services/svc/log-archives"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Errorf("GET %s status = %d, want %d", path, res.Code, http.StatusUnauthorized)
		}
	}
}

func TestLoginWithPlaintextConfig(t *testing.T) {
	config, err := ops.LoadConfig(strings.NewReader(`server:
  password: ' 测试 # 密码: ''quoted'' '
  db_path: ./data/jar-ops.db
`))
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(config, nil, nil)
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"password":"测试 # 密码: 'quoted'"}`, http.StatusUnauthorized},
		{`{"password":" 测试 # 密码: 'quoted' "}`, http.StatusOK},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(tc.body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Errorf("login status = %d, want %d", response.Code, tc.want)
		}
	}
}

func TestSessionEndpointReportsLoginAndLogoutState(t *testing.T) {
	handler := testHandler(t)
	unauthenticated := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, "/api/session", nil))
	if unauthenticated.Code != http.StatusOK || !strings.Contains(unauthenticated.Body.String(), `"authenticated":false`) {
		t.Fatalf("unauthenticated session response = %d %s", unauthenticated.Code, unauthenticated.Body.String())
	}
	cookie := loginForStream(t, handler)
	authenticated := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/session")
	if authenticated.Code != http.StatusOK || !strings.Contains(authenticated.Body.String(), `"authenticated":true`) {
		t.Fatalf("authenticated session response = %d %s", authenticated.Code, authenticated.Body.String())
	}
	logout := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/logout")
	if logout.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d", logout.Code)
	}
	invalidated := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/session")
	if invalidated.Code != http.StatusOK || !strings.Contains(invalidated.Body.String(), `"authenticated":false`) {
		t.Fatalf("logged-out session response = %d %s", invalidated.Code, invalidated.Body.String())
	}
}

func TestHTTPSProxySessionUsesConfiguredOrigin(t *testing.T) {
	config, err := ops.LoadConfig(strings.NewReader(`server:
  password: 'correct horse'
  db_path: ./data/jar-ops.db
  public_origin: https://ops.example
`))
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(config, nil, nil)
	cookie := loginForStream(t, handler)
	if !cookie.Secure {
		t.Error("proxied HTTPS login did not issue a secure session cookie")
	}
	logout := func(origin string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/logout", nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("X-Forwarded-Proto", "https")
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := logout("https://other.example"); response.Code != http.StatusForbidden {
		t.Fatalf("foreign origin logout = %d, want forbidden", response.Code)
	}
	response := logout("https://ops.example")
	if response.Code != http.StatusNoContent {
		t.Fatalf("configured HTTPS origin logout = %d: %s", response.Code, response.Body.String())
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || cookies[0].MaxAge >= 0 {
		t.Fatalf("logout did not expire the secure cookie: %#v", cookies)
	}
}

func TestUnconfiguredProxyCannotOverrideOrigin(t *testing.T) {
	handler := testHandler(t)
	cookie := loginForStream(t, handler)
	request := httptest.NewRequest(http.MethodPost, "http://ops.example/api/logout", nil)
	request.Header.Set("Origin", "https://ops.example")
	request.Header.Set("X-Forwarded-Proto", "https")
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("forwarded proto without configured origin = %d, want forbidden", response.Code)
	}
}

func TestLoginAndActionValidation(t *testing.T) {
	handler := testHandler(t)
	login := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"password":"correct horse"}`))
	login.Header.Set("Content-Type", "application/json")
	loginRes := httptest.NewRecorder()
	handler.ServeHTTP(loginRes, login)
	if loginRes.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", loginRes.Code, loginRes.Body.String())
	}
	var cookie *http.Cookie
	for _, candidate := range loginRes.Result().Cookies() {
		if candidate.Name == "jarops_session" {
			cookie = candidate
		}
	}
	if cookie == nil {
		t.Fatal("login did not set session cookie")
	}

	crossOrigin := httptest.NewRequest(http.MethodPost, "/api/services/svc/actions", strings.NewReader(`{"action":"start"}`))
	crossOrigin.AddCookie(cookie)
	crossOrigin.Header.Set("Origin", "https://attacker.invalid")
	crossOriginRes := httptest.NewRecorder()
	handler.ServeHTTP(crossOriginRes, crossOrigin)
	if crossOriginRes.Code != http.StatusForbidden {
		t.Fatalf("cross-origin action status = %d, want %d", crossOriginRes.Code, http.StatusForbidden)
	}

	badAction := httptest.NewRequest(http.MethodPost, "/api/services/svc/actions", strings.NewReader(`{"action":"shell"}`))
	badAction.AddCookie(cookie)
	badAction.Header.Set("Content-Type", "application/json")
	badRes := httptest.NewRecorder()
	handler.ServeHTTP(badRes, badAction)
	if badRes.Code != http.StatusBadRequest {
		t.Fatalf("invalid action status = %d, want %d; body = %s", badRes.Code, http.StatusBadRequest, badRes.Body.String())
	}

	goodAction := httptest.NewRequest(http.MethodPost, "/api/services/svc/actions", strings.NewReader(`{"action":"start"}`))
	goodAction.AddCookie(cookie)
	goodAction.Header.Set("Content-Type", "application/json")
	goodRes := httptest.NewRecorder()
	handler.ServeHTTP(goodRes, goodAction)
	if goodRes.Code != http.StatusAccepted {
		t.Fatalf("valid action status = %d, want %d; body = %s", goodRes.Code, http.StatusAccepted, goodRes.Body.String())
	}
	var result map[string]string
	if err := json.Unmarshal(goodRes.Body.Bytes(), &result); err != nil || result["jobId"] == "" {
		t.Fatalf("action response = %s, want jobId", goodRes.Body.String())
	}
}

func TestAuthenticatedGroupAndServiceCRUD(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	logPath := filepath.Join(dir, "app.log")
	markerPath := filepath.Join(dir, "rotate.done")
	writeStatusScript(t, script, "stopped")
	handler := testHandlerWithPaths(t, script, logPath, markerPath)
	cookie := loginForStream(t, handler)

	newGroup := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/groups", `{"id":"empty","name":"Empty"}`)
	if newGroup.Code != http.StatusCreated {
		t.Fatalf("create group status = %d, body = %s", newGroup.Code, newGroup.Body.String())
	}
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/groups/empty"); got.Code != http.StatusNoContent {
		t.Fatalf("delete empty group status = %d, body = %s", got.Code, got.Body.String())
	}

	serviceBody := `{"id":"new-svc","groupId":"g","name":"New Service","script":"` + script + `","log":"` + filepath.Join(dir, "new.log") + `","rotationMarker":"","port":"8080"}`
	newService := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services", serviceBody)
	if newService.Code != http.StatusCreated {
		t.Fatalf("create service status = %d, body = %s", newService.Code, newService.Body.String())
	}
	invalidPort := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services", `{"id":"bad-port","groupId":"g","name":"Bad Port","script":"`+script+`","log":"`+filepath.Join(dir, "bad.log")+`","port":"abc"}`)
	if invalidPort.Code != http.StatusBadRequest {
		t.Fatalf("create service with invalid port status = %d, body = %s", invalidPort.Code, invalidPort.Body.String())
	}
	listed := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/groups")
	var listing struct {
		Groups []struct {
			Services []struct {
				ID   string `json:"id"`
				Port string `json:"port"`
			} `json:"services"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	var listedPort string
	for _, group := range listing.Groups {
		for _, service := range group.Services {
			if service.ID == "new-svc" {
				listedPort = service.Port
			}
		}
	}
	if listedPort != "8080" {
		t.Fatalf("registered service port = %q, want 8080", listedPort)
	}
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/groups/g"); got.Code != http.StatusConflict {
		t.Fatalf("delete nonempty group status = %d, want %d", got.Code, http.StatusConflict)
	}

	writeActionSleepScript(t, script)
	start := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services/new-svc/actions", `{"action":"start"}`)
	if start.Code != http.StatusAccepted {
		t.Fatalf("start service status = %d, body = %s", start.Code, start.Body.String())
	}
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/services/new-svc"); got.Code != http.StatusConflict {
		t.Fatalf("delete active service status = %d, want %d", got.Code, http.StatusConflict)
	}
	waitForServiceJob(t, handler, cookie, start.Body.String())

	writeStatusScript(t, script, "running")
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/services/new-svc"); got.Code != http.StatusNoContent {
		t.Fatalf("delete running service status = %d, want %d: %s", got.Code, http.StatusNoContent, got.Body.String())
	}

	// Broken registrations (e.g. wrong directory or invalid status script output) can
	// still be deleted without probing their status again.
	if created := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services", serviceBody); created.Code != http.StatusCreated {
		t.Fatalf("recreate service status = %d, body = %s", created.Code, created.Body.String())
	}
	if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\necho not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/services/new-svc"); got.Code != http.StatusNoContent {
		t.Fatalf("delete unknown-status service status = %d, want %d: %s", got.Code, http.StatusNoContent, got.Body.String())
	}
	writeStatusScript(t, script, "stopped")
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/services/new-svc"); got.Code != http.StatusNoContent {
		t.Fatalf("delete stopped service status = %d, body = %s", got.Code, got.Body.String())
	}
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/services/svc"); got.Code != http.StatusNoContent {
		t.Fatalf("delete base service status = %d, body = %s", got.Code, got.Body.String())
	}
	if got := authenticatedRequest(t, handler, cookie, http.MethodDelete, "/api/groups/g"); got.Code != http.StatusNoContent {
		t.Fatalf("delete now-empty group status = %d, body = %s", got.Code, got.Body.String())
	}
}

func TestInventoryMutationsRequireSession(t *testing.T) {
	handler := testHandler(t)
	for _, request := range []struct {
		method string
		path   string
		body   string
	}{
		{method: http.MethodPost, path: "/api/groups", body: `{"id":"g2","name":"Group 2"}`},
		{method: http.MethodPut, path: "/api/groups/g/settings", body: `{"startMode":"parallel","serviceIds":["svc"]}`},
		{method: http.MethodPost, path: "/api/services", body: `{"id":"svc2","groupId":"g","name":"Service 2","script":"/srv/app.sh","log":"/srv/app.log"}`},
		{method: http.MethodDelete, path: "/api/services/svc"},
		{method: http.MethodPost, path: "/api/services/svc/use-builtin"},
		{method: http.MethodDelete, path: "/api/groups/g"},
	} {
		res := httptest.NewRecorder()
		req := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Errorf("%s %s status = %d, want %d", request.method, request.path, res.Code, http.StatusUnauthorized)
		}
	}
}

func TestGroupSettingsPersistModeAndOrder(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	handler := testHandlerWithPaths(t, script, filepath.Join(dir, "app.log"), "")
	cookie := loginForStream(t, handler)
	request := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		res := authenticatedJSONRequest(t, handler, cookie, method, path, body)
		if res.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, want, res.Body.String())
		}
		return res
	}
	request(http.MethodPost, "/api/groups", `{"id":"independent","name":"Independent","startMode":"parallel"}`, http.StatusCreated)
	request(http.MethodPost, "/api/groups", `{"id":"invalid","name":"Invalid","startMode":"other"}`, http.StatusBadRequest)
	otherScript := filepath.Join(dir, "worker", "app.sh")
	if err := os.MkdirAll(filepath.Dir(otherScript), 0o700); err != nil {
		t.Fatal(err)
	}
	writeStatusScript(t, otherScript, "stopped")
	request(http.MethodPost, "/api/services", `{"id":"worker","groupId":"g","name":"Worker","script":"`+otherScript+`","log":"`+filepath.Join(dir, "worker.log")+`"}`, http.StatusCreated)
	request(http.MethodPut, "/api/groups/g/settings", `{"startMode":"parallel","serviceIds":["worker","svc"]}`, http.StatusNoContent)
	request(http.MethodPut, "/api/groups/g/settings", `{"startMode":"sequential","serviceIds":["svc","svc"]}`, http.StatusConflict)
	request(http.MethodPut, "/api/groups/g/settings", `{"startMode":"sequential","serviceIds":["svc"]}`, http.StatusConflict)
	request(http.MethodPut, "/api/groups/g/settings", `{"startMode":"other","serviceIds":["svc","worker"]}`, http.StatusBadRequest)
	var result struct {
		Groups []struct {
			StartMode string `json:"startMode"`
			Services  []struct{ ID string }
		}
	}
	res := request(http.MethodGet, "/api/groups", "", http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != 2 || result.Groups[0].StartMode != "parallel" || result.Groups[1].StartMode != "parallel" {
		t.Fatalf("group modes not saved: %s", res.Body.String())
	}
	services := result.Groups[0].Services
	if len(services) != 2 || services[0].ID != "worker" || services[1].ID != "svc" {
		t.Fatalf("group order not saved: %s", res.Body.String())
	}
}

func TestCreateServiceRequiresReadableRegularAppScript(t *testing.T) {
	dir := t.TempDir()
	baseScript := filepath.Join(dir, "base", "app.sh")
	if err := os.MkdirAll(filepath.Dir(baseScript), 0o700); err != nil {
		t.Fatal(err)
	}
	writeStatusScript(t, baseScript, "stopped")
	handler := testHandlerWithPaths(t, baseScript, filepath.Join(dir, "base.log"), "")
	cookie := loginForStream(t, handler)

	missing := filepath.Join(dir, "missing", "app.sh")
	directory := filepath.Join(dir, "directory", "app.sh")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(dir, "unreadable", "app.sh")
	if err := os.MkdirAll(filepath.Dir(unreadable), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unreadable, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })

	for i, script := range []string{missing, directory, unreadable} {
		body := `{"id":"bad-` + string(rune('a'+i)) + `","groupId":"g","name":"Bad Script","script":"` + script + `","log":"` + filepath.Join(dir, "bad.log") + `"}`
		response := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services", body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("script %q create status = %d, want %d", script, response.Code, http.StatusBadRequest)
		}
	}
}

func TestStaticFilesServeIndexAndDeepLinkFallback(t *testing.T) {
	handler := testHandler(t)
	for _, path := range []string{"/", "/services/svc", "/groups/orders"} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `id="app"`) {
			t.Errorf("GET %s status = %d, app mount present = %v", path, res.Code, strings.Contains(res.Body.String(), `id="app"`))
		}
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/unknown", nil))
	if res.Code != http.StatusNotFound || !strings.Contains(res.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("unknown API status = %d, content-type = %q", res.Code, res.Header().Get("Content-Type"))
	}
}

func testHandler(t *testing.T) http.Handler {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	return testHandlerWithPaths(t, script, filepath.Join(dir, "app.log"), filepath.Join(dir, "rotate"))
}

func testHandlerWithPaths(t *testing.T, script, logPath, markerPath string) http.Handler {
	t.Helper()
	return testHandlerWithRunner(t, script, logPath, markerPath, &ops.ScriptRunner{})
}

func testHandlerWithRunner(t *testing.T, script, logPath, markerPath string, runner ops.Runner) http.Handler {
	t.Helper()
	repository, err := ops.OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repository.Close() })
	if err := repository.CreateGroup(ops.GroupInput{ID: "g", Name: "Group"}); err != nil {
		t.Fatal(err)
	}
	if err := repository.CreateService(ops.ServiceInput{ID: "svc", GroupID: "g", Name: "Service", Script: script, Log: logPath, RotationMarker: markerPath}); err != nil {
		t.Fatal(err)
	}
	inventory, err := repository.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	config := ops.Config{Server: ops.ServerConfig{DBPath: filepath.Join(t.TempDir(), "inventory.db"), Listen: "127.0.0.1:8080", PasswordHash: "pbkdf2-sha256$100000$00112233445566778899aabbccddeeff$349385d8369097aac69c91b9cf79c08cc236bd0eea62faca19643b117ca1f56e"}}
	return NewHandler(config, ops.NewManager(inventory, runner), repository)
}

func writeStatusScript(t *testing.T, path, status string) {
	t.Helper()
	body := "#!/usr/bin/env bash\nif [[ \"$1\" == status ]]; then printf '{\"status\":\"" + status + "\",\"pid\":null}\\n'; fi\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeActionSleepScript(t *testing.T, path string) {
	t.Helper()
	body := "#!/usr/bin/env bash\nif [[ \"$1\" == status ]]; then printf '{\"status\":\"stopped\",\"pid\":null}\\n'; elif [[ \"$1\" == start ]]; then sleep 1; fi\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func authenticatedJSONRequest(t *testing.T, handler http.Handler, cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.AddCookie(cookie)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func authenticatedRequest(t *testing.T, handler http.Handler, cookie *http.Cookie, method, path string) *httptest.ResponseRecorder {
	return authenticatedJSONRequest(t, handler, cookie, method, path, "")
}

func waitForServiceJob(t *testing.T, handler http.Handler, cookie *http.Cookie, body string) {
	t.Helper()
	var result struct {
		JobID string `json:"jobId"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil || result.JobID == "" {
		t.Fatalf("job response = %s, error = %v", body, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/jobs/"+result.JobID)
		var job struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(res.Body.Bytes(), &job)
		if job.Status == "succeeded" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not finish")
}
