package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jarops/internal/ops"
)

func TestJarRestartChecksPublishedIdentityBeforeStopping(t *testing.T) {
	handler, manager, cookie, appDir, dataDir := jarTestHandler(t)
	writeFixture(t, filepath.Join(dataDir, "builtin.sh"), `#!/bin/bash
root="$2"
case "$3" in
  describe-launch)
    if [[ -f "$root/selected" ]]; then selected="$(cat "$root/selected")"; else selected=lib/app.jar; fi
    printf '%s\0' 1 java -jar "$selected" ;;
  lock-path) printf 'run/app.lock\0' ;;
  status)
    if [[ -f "$root/stopped" ]]; then printf '{"status":"stopped","pid":null}'
    else printf '{"status":"running","pid":123}'; fi ;;
  restart|stop|start)
    printf '%s\n' "$3" >> "$root/actions"
    if [[ "$3" == stop ]]; then
      touch "$root/stopped"
      if [[ -f "$root/change-on-stop" ]]; then printf 'changed' > "$root/lib/app.jar"; fi
    fi ;;
esac
`)
	first := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n")
	second := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 2.0\r\n")
	upload := func(data []byte) jarUploadResult {
		t.Helper()
		req := jarUploadRequest(t, cookie, jarTestURL, "lib/app.jar", "app.jar", data)
		response := expectJarResponse(t, handler, req, http.StatusOK)
		var result jarUploadResult
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	published, latest := upload(first), upload(second)
	request := func(path, digest string) ops.Job {
		t.Helper()
		body := fmt.Sprintf(`{"action":"restart","jar":{"path":%q,"sha256":%q}}`, path, digest)
		response := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services/app/actions", body)
		if response.Code != http.StatusAccepted {
			t.Fatalf("restart request: %d %s", response.Code, response.Body)
		}
		var result struct{ JobID string }
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.JobID == "" {
			t.Fatalf("restart job ID: %s (%v)", response.Body, err)
		}
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			job, _ := manager.Job(result.JobID)
			if job.Status == "failed" || job.Status == "succeeded" {
				return job
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("restart job did not finish")
		return ops.Job{}
	}
	expectNoAction := func() {
		t.Helper()
		if actions, err := os.ReadFile(filepath.Join(appDir, "actions")); !os.IsNotExist(err) {
			t.Fatalf("lifecycle actions executed: %s (%v)", actions, err)
		}
	}
	if job := request(published.Path, published.SHA256); job.Status != "failed" || !strings.Contains(job.Steps[0].Error, "SHA-256") {
		t.Fatalf("restart after newer upload: %+v", job)
	}
	expectNoAction()
	selection := filepath.Join(appDir, "selected")
	writeFixture(t, selection, "different.jar")
	if job := request(latest.Path, latest.SHA256); job.Status != "failed" || !strings.Contains(job.Steps[0].Error, "路径") {
		t.Fatalf("restart after selection changed: %+v", job)
	}
	expectNoAction()
	if err := os.Remove(selection); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReplaceInventory(ops.Config{Services: []ops.Service{
		{ID: "app", AppDir: appDir},
		{ID: "nested", AppDir: filepath.Join(appDir, "lib")},
	}}); err != nil {
		t.Fatal(err)
	}
	unlock := lockJarTestLifecycle(t, filepath.Join(appDir, "lib"))
	job := request(latest.Path, latest.SHA256)
	unlock()
	if job.Status != "failed" || !strings.Contains(job.Steps[0].Error, "应用启停") {
		t.Fatalf("restart during nested lifecycle: %+v", job)
	}
	expectNoAction()
	if job := request(latest.Path, latest.SHA256); job.Status != "succeeded" {
		t.Fatalf("restart matching visible version: %+v", job)
	}
	actionsPath := filepath.Join(appDir, "actions")
	if actions, err := os.ReadFile(actionsPath); err != nil || string(actions) != "stop\nstart\n" {
		t.Fatalf("matching restart actions: %s (%v)", actions, err)
	}
	for _, name := range []string{"stopped", "actions"} {
		if err := os.Remove(filepath.Join(appDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, filepath.Join(appDir, "change-on-stop"), "")
	if job := request(latest.Path, latest.SHA256); job.Status != "failed" {
		t.Fatalf("restart after bytes changed during stop: %+v", job)
	}
	if actions, err := os.ReadFile(actionsPath); err != nil || string(actions) != "stop\n" {
		t.Fatalf("restart launched changed bytes: %s (%v)", actions, err)
	}
}
