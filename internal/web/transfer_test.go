package web

import (
	"encoding/json"
	"fmt"
	"jarops/internal/ops"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestInventoryExportAndPreviewRequireSession(t *testing.T) {
	handler := testHandler(t)
	for _, endpoint := range []struct{ method, path string }{{"GET", "/api/inventory/export"}, {"POST", "/api/inventory/import/preview"}, {"POST", "/api/inventory/import"}} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(endpoint.method, endpoint.path, nil))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", endpoint.path, response.Code)
		}
	}
}

func TestInventoryExportPreviewAndImportRoundTrip(t *testing.T) {
	handler := testHandler(t)
	cookie := loginForStream(t, handler)
	export := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/inventory/export")
	if export.Code != 200 {
		t.Fatalf("export %d %s", export.Code, export.Body.String())
	}
	var document map[string]any
	if err := json.Unmarshal(export.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	groups := document["groups"].([]any)
	if _, ok := groups[0].(map[string]any)["services"].([]any)[0].(map[string]any)["status"]; ok {
		t.Fatal("export includes runtime state")
	}
	preview := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/inventory/import/preview", export.Body.String())
	if preview.Code != 200 {
		t.Fatalf("preview %d %s", preview.Code, preview.Body.String())
	}
	if !json.Valid(preview.Body.Bytes()) {
		t.Fatal("invalid preview")
	}
	imported := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/inventory/import", export.Body.String())
	if imported.Code != 200 {
		t.Fatalf("import %d %s", imported.Code, imported.Body.String())
	}
	for _, bad := range []string{`{"format":"jar-ops-inventory","version":99,"groups":[]}`, `{"format":"jar-ops-inventory","version":1,"groups":[],"unknown":true}`} {
		response := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/inventory/import", bad)
		if response.Code != 400 {
			t.Fatalf("bad input status %d", response.Code)
		}
	}
}

func TestInventoryImportRejectsMissingTargetScript(t *testing.T) {
	handler := testHandler(t)
	cookie := loginForStream(t, handler)
	body := `{"format":"jar-ops-inventory","version":1,"groups":[{"id":"new","name":"New","services":[{"id":"missing","name":"Missing","script":"/nonexistent/jar-ops-test/app.sh","log":"/nonexistent/jar-ops-test/app.log"}]}]}`
	response := authenticatedJSONRequest(t, handler, cookie, "POST", "/api/inventory/import", body)
	if response.Code != 400 {
		t.Fatalf("response %d %s", response.Code, response.Body.String())
	}
	exported := authenticatedRequest(t, handler, cookie, "GET", "/api/inventory/export")
	if strings.Contains(exported.Body.String(), `"id":"new"`) {
		t.Fatal("invalid import left a group")
	}
}

func TestInventoryExportFiltersSelectedGroups(t *testing.T) {
	handler := testHandler(t)
	cookie := loginForStream(t, handler)
	authenticatedJSONRequest(t, handler, cookie, "POST", "/api/groups", `{"id":"other","name":"Other"}`)
	response := authenticatedRequest(t, handler, cookie, "GET", "/api/inventory/export?group=other")
	var doc ops.InventoryDocument
	if err := json.Unmarshal(response.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if response.Code != 200 || len(doc.Groups) != 1 || doc.Groups[0].ID != "other" {
		t.Fatalf("response %d %#v", response.Code, doc)
	}
	response = authenticatedRequest(t, handler, cookie, "GET", "/api/inventory/export?group=missing")
	if response.Code != 400 {
		t.Fatalf("unknown group status %d", response.Code)
	}
}

func TestInventoryExportRejectsOversizeBeforeDownload(t *testing.T) {
	repo, err := ops.OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	group := ops.TransferGroup{GroupInput: ops.GroupInput{ID: "g", Name: "Group", StartMode: ops.StartSequential}, Services: []ops.TransferService{}}
	for index := 0; index < 130; index++ {
		id := fmt.Sprintf("svc%d", index)
		group.Services = append(group.Services, ops.TransferService{ServiceInput: ops.ServiceInput{ID: id, Name: id, GroupID: "g", AppDir: "/srv/" + id, Log: "/srv/" + id + "/app.log"}, LaunchArgs: &ops.LaunchArgs{JVMArgs: []string{}, AppArgs: []string{strings.Repeat("x", 32700)}}})
	}
	if _, err := repo.ImportInventory(ops.InventoryDocument{Format: "jar-ops-inventory", Version: 1, Groups: []ops.TransferGroup{group}}, false); err != nil {
		t.Fatal(err)
	}
	h := &handler{repository: repo}
	response := httptest.NewRecorder()
	h.exportInventory(response, httptest.NewRequest("GET", "/api/inventory/export", nil))
	if response.Code != 413 || response.Header().Get("Content-Disposition") != "" {
		t.Fatalf("response %d headers %v", response.Code, response.Header())
	}
}

func TestInventoryConflictPreviewAndSkipPolicy(t *testing.T) {
	handler := testHandler(t)
	cookie := loginForStream(t, handler)
	body := `{"format":"jar-ops-inventory","version":1,"groups":[{"id":"g","name":"Changed","services":[]},{"id":"new","name":"New","services":[]}]}`
	preview := authenticatedJSONRequest(t, handler, cookie, "POST", "/api/inventory/import/preview", body)
	var result ops.ImportResult
	if err := json.Unmarshal(preview.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if preview.Code != 200 || len(result.Conflicts) != 1 || result.AddedGroups != 1 {
		t.Fatalf("preview %d %#v", preview.Code, result)
	}
	strict := authenticatedJSONRequest(t, handler, cookie, "POST", "/api/inventory/import", body)
	if strict.Code != 409 {
		t.Fatalf("strict status %d", strict.Code)
	}
	skipped := authenticatedJSONRequest(t, handler, cookie, "POST", "/api/inventory/import?onConflict=skip", body)
	if skipped.Code != 200 {
		t.Fatalf("skip %d %s", skipped.Code, skipped.Body.String())
	}
	exported := authenticatedRequest(t, handler, cookie, "GET", "/api/inventory/export")
	if !strings.Contains(exported.Body.String(), `"id":"new"`) || !strings.Contains(exported.Body.String(), `"name":"Group"`) {
		t.Fatalf("export %s", exported.Body.String())
	}
}

func TestInventoryPreviewClassifiesOwnedDirectoryBeforeTargetValidation(t *testing.T) {
	repo, err := ops.OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	repo.CreateGroup(ops.GroupInput{ID: "g", Name: "Group"})
	directory := filepath.Join(t.TempDir(), "missing-app")
	repo.CreateService(ops.ServiceInput{ID: "old", Name: "Old", GroupID: "g", AppDir: directory, Log: filepath.Join(directory, "app.log")})
	inventory, err := repo.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	h := &handler{repository: repo, manager: ops.NewManager(inventory, nil)}
	doc := ops.InventoryDocument{Format: "jar-ops-inventory", Version: 1, Groups: []ops.TransferGroup{{GroupInput: ops.GroupInput{ID: "g", Name: "Group", StartMode: ops.StartSequential}, Services: []ops.TransferService{{ServiceInput: ops.ServiceInput{ID: "new", Name: "New", GroupID: "g", AppDir: directory, Log: filepath.Join(directory, "app.log")}}}}}}
	encoded, _ := json.Marshal(doc)
	response := httptest.NewRecorder()
	h.importInventory(response, httptest.NewRequest("POST", "/api/inventory/import/preview", strings.NewReader(string(encoded))))
	var result ops.ImportResult
	json.Unmarshal(response.Body.Bytes(), &result)
	if response.Code != 200 || len(result.Conflicts) != 1 || result.AddedServices != 0 {
		t.Fatalf("response %d %s", response.Code, response.Body.String())
	}
}
