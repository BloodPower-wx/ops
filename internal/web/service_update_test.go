package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
)

func TestUpdateServiceChangesRegistration(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	handler := testHandlerWithPaths(t, script, filepath.Join(dir, "app.log"), "")
	cookie := loginForStream(t, handler)
	if res := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/groups", `{"id":"g2","name":"第二组"}`); res.Code != http.StatusCreated {
		t.Fatalf("create group status = %d: %s", res.Code, res.Body.String())
	}
	logPath := filepath.ToSlash(filepath.Join(dir, "renamed.log"))
	body := fmt.Sprintf(`{"name":"改名后的应用","groupId":"g2","appDir":"","log":"%s","rotationMarker":"","port":"9001","accessUrl":"http://127.0.0.1:9001/admin"}`, logPath)
	if res := authenticatedJSONRequest(t, handler, cookie, http.MethodPut, "/api/services/svc", body); res.Code != http.StatusNoContent {
		t.Fatalf("update status = %d: %s", res.Code, res.Body.String())
	}
	res := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/groups")
	var response struct {
		Groups []struct {
			ID       string `json:"id"`
			Services []struct {
				ID             string `json:"id"`
				Name           string `json:"name"`
				ManagementMode string `json:"managementMode"`
				AppDir         string `json:"appDir"`
				Port           string `json:"port"`
				ConfiguredPort string `json:"configuredPort"`
				AccessURL      string `json:"accessUrl"`
				Log            string `json:"log"`
			} `json:"services"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Groups) != 2 || response.Groups[1].ID != "g2" || len(response.Groups[1].Services) != 1 {
		t.Fatalf("groups response = %s", res.Body.String())
	}
	service := response.Groups[1].Services[0]
	if service.ID != "svc" || service.Name != "改名后的应用" || service.ManagementMode != "script" ||
		service.AppDir != dir || service.Port != "9001" || service.ConfiguredPort != "9001" || service.AccessURL != "http://127.0.0.1:9001/admin" || service.Log != logPath {
		t.Fatalf("updated service = %#v", service)
	}

	invalidBody := fmt.Sprintf(`{"name":"改名后的应用","groupId":"g2","appDir":"","log":"%s","rotationMarker":"","port":"99999"}`, logPath)
	if res := authenticatedJSONRequest(t, handler, cookie, http.MethodPut, "/api/services/svc", invalidBody); res.Code != http.StatusBadRequest {
		t.Fatalf("invalid port update status = %d: %s", res.Code, res.Body.String())
	}
	invalidURLBody := fmt.Sprintf(`{"name":"改名后的应用","groupId":"g2","appDir":"","log":"%s","rotationMarker":"","port":"9001","accessUrl":"javascript:alert(1)"}`, logPath)
	if res := authenticatedJSONRequest(t, handler, cookie, http.MethodPut, "/api/services/svc", invalidURLBody); res.Code != http.StatusBadRequest {
		t.Fatalf("invalid access URL update status = %d: %s", res.Code, res.Body.String())
	}
	if res := authenticatedJSONRequest(t, handler, cookie, http.MethodPut, "/api/services/missing", body); res.Code != http.StatusNotFound {
		t.Fatalf("missing service update status = %d: %s", res.Code, res.Body.String())
	}
}
