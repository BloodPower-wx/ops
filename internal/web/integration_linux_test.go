//go:build linux && integration

package web

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"jarops/internal/ops"
)

// TestRealJARWorkflow starts four JVMs and a panel built from the current source.
// See deploy/service-onboarding.md for the Linux prerequisites and command.
func TestRealJARWorkflow(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("integration test must run as a non-root user")
	}
	binary := os.Getenv("JAROPS_INTEGRATION_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("JAROPS_INTEGRATION_BINARY must be the absolute path to the Linux panel binary")
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("panel binary is not executable: %s (%v)", binary, err)
	}
	for _, command := range []string{"java", "javac", "jar", "bash", "flock", "ps", "pgrep", "curl", "logrotate", "gzip", "cp"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Fatalf("%s is required: %v", command, err)
		}
	}
	// Use the fixture's launch settings and the Java selected through PATH.
	for _, name := range []string{"APP_JAR", "APP_PORT", "APP_PROC_ROOT", "HEALTHCHECK_URL", "JAVA_HOME", "JAVA_OPTS", "SPRING_PROFILE"} {
		t.Setenv(name, "")
	}
	t.Setenv("no_proxy", "127.0.0.1")
	dir := t.TempDir()
	jarBytes := buildIntegrationJAR(t, dir, "healthy", http.StatusOK)
	unhealthyJar := buildIntegrationJAR(t, dir, "unhealthy", http.StatusServiceUnavailable)
	healthAddress := integrationLoopbackAddress(t)
	healthURL := "http://" + healthAddress.String() + "/health"
	script, err := os.ReadFile("../../app.sh")
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(dir, "data")
	if err = os.Mkdir(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	builtin, err := ops.InstallBuiltinScript(dataDir, script)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "inventory.db")
	repository, err := ops.OpenRepository(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	if err = repository.CreateGroup(ops.GroupInput{ID: "group", Name: "Fixture", StartMode: ops.StartSequential}); err != nil {
		t.Fatal(err)
	}
	ids := []string{"a", "b", "c", "d"}
	paths := map[string]string{}
	for _, id := range ids {
		appDir := filepath.Join(dir, id)
		if err = os.MkdirAll(filepath.Join(appDir, "config"), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(appDir, "fixture.jar"), jarBytes, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(appDir, "config", "application-prod.yml"), []byte("server:\n  port: 8080\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(appDir, "config", "application.yml"), []byte("server:\n  port: 8080\n"), 0600); err != nil {
			t.Fatal(err)
		}
		env := "STOP_WAIT_SECONDS=5\nENABLE_PORT_CHECK=false\nLOG_ROTATION_MODE=external\n"
		if id == "a" {
			env += "START_WAIT_SECONDS=5\nHEALTHCHECK_URL=" + healthURL + "\n"
		} else {
			env += "START_WAIT_SECONDS=2\n"
		}
		if err = os.WriteFile(filepath.Join(appDir, "config", ".env"), []byte(env), 0600); err != nil {
			t.Fatal(err)
		}
		paths[id] = appDir
		if err = repository.CreateService(ops.ServiceInput{ID: id, GroupID: "group", Name: id, AppDir: appDir, Log: filepath.Join(appDir, "logs", "fixture.log"), RotationMarker: filepath.Join(appDir, "run", "logrotate.done")}); err != nil {
			t.Fatal(err)
		}
	}
	inventory, err := repository.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	runner := &ops.ScriptRunner{BuiltinScript: builtin, Timeout: 30 * time.Second}
	manager, err := ops.NewPersistentManager(inventory, runner, repository)
	if err != nil {
		t.Fatal(err)
	}
	cfg := ops.Config{Server: ops.ServerConfig{DBPath: dbPath, PasswordHash: "pbkdf2-sha256$100000$00112233445566778899aabbccddeeff$349385d8369097aac69c91b9cf79c08cc236bd0eea62faca19643b117ca1f56e"}}
	handler := NewHandler(cfg, manager, repository)
	cookie := loginForStream(t, handler)
	defer func() {
		for _, id := range ids {
			if _, err := runner.Run(context.Background(), ops.Service{ID: id, AppDir: paths[id]}, "stop"); err != nil {
				t.Logf("cleanup %s: %v", id, err)
			}
		}
	}()
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		res := authenticatedJSONRequest(t, handler, cookie, method, path, body)
		if res.Code != want {
			t.Fatalf("%s %s = %d: %s", method, path, res.Code, res.Body.String())
		}
		return res
	}
	// Register and remove a stopped application through the same public API as the page.
	call("POST", "/api/groups", `{"id":"api-group","name":"API registration","startMode":"sequential"}`, http.StatusCreated)
	extraDir := filepath.Join(dir, "api-registered")
	if err := os.MkdirAll(filepath.Join(extraDir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extraDir, "fixture.jar"), jarBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extraDir, "config", "application.yml"), []byte("server:\n  port: 8080\n"), 0600); err != nil {
		t.Fatal(err)
	}
	registration, err := json.Marshal(map[string]string{"id": "api-app", "name": "API registered", "groupId": "api-group", "appDir": extraDir, "log": filepath.Join(extraDir, "fixture.log")})
	if err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/services", string(registration), http.StatusCreated)
	call("DELETE", "/api/services/api-app", "", http.StatusNoContent)
	call("DELETE", "/api/groups/api-group", "", http.StatusNoContent)
	args := fmt.Sprintf(`{"jvmArgs":["-Xms32m","-Xmx64m","-Dtest.value=hello world"],"appArgs":["--sample=hello world","--health-port=%d"]}`, healthAddress.Port)
	call("PUT", "/api/services/a/launch-args", args, http.StatusNoContent)
	waitJob := func(response *httptest.ResponseRecorder, wantStatus string) ops.Job {
		t.Helper()
		var submitted struct {
			JobID string `json:"jobId"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil || submitted.JobID == "" {
			t.Fatalf("job submission: %s (%v)", response.Body, err)
		}
		deadline := time.Now().Add(45 * time.Second)
		for time.Now().Before(deadline) {
			job, ok := manager.Job(submitted.JobID)
			if ok && (job.Status == "succeeded" || job.Status == "failed") {
				if job.Status != wantStatus {
					t.Fatalf("job %s = %s, want %s: %+v", job.ID, job.Status, wantStatus, job.Steps)
				}
				return job
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("job %s timed out", submitted.JobID)
		return ops.Job{}
	}
	groupAction := "/api/groups/group/actions"
	runAction := func(path, action string) {
		t.Helper()
		waitJob(call("POST", path, `{"action":"`+action+`"}`, http.StatusAccepted), "succeeded")
	}
	runningPIDs := func() map[string]int {
		t.Helper()
		pids := map[string]int{}
		for _, id := range ids {
			status := manager.Status(context.Background(), id)
			if status.Status != "running" || status.PID == nil {
				t.Fatalf("%s status %+v", id, status)
			}
			pids[id] = *status.PID
		}
		return pids
	}
	runAction(groupAction, "start")
	pidByID := runningPIDs()
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pidByID["a"]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cmdline), "-Xmx64m\x00") || !strings.Contains(string(cmdline), "-Dtest.value=hello world\x00") || !strings.Contains(string(cmdline), "--sample=hello world\x00") {
		t.Fatalf("unexpected argv: %q", cmdline)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	streamReq := httptest.NewRequest(http.MethodGet, "/api/logs/stream?app=a&app=b&app=c&app=d", nil).WithContext(ctx)
	streamReq.AddCookie(cookie)
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		defer writer.Close()
		handler.ServeHTTP(&pipeResponseWriter{header: make(http.Header), writer: writer}, streamReq)
	}()
	stream := bufio.NewReader(reader)
	for _, id := range ids {
		name, payload := readSSEEvent(t, stream)
		if name != "snapshot" || !strings.Contains(string(payload), `"serviceId":"`+id+`"`) || !strings.Contains(string(payload), "fixture-line-") {
			t.Fatalf("snapshot %s: %s %s", id, name, payload)
		}
	}
	seen := map[string]bool{}
	for len(seen) < 4 {
		name, payload := readSSEEvent(t, stream)
		if name == "line" {
			var event struct {
				ServiceID string `json:"serviceId"`
			}
			if json.Unmarshal(payload, &event) == nil {
				seen[event.ServiceID] = true
			}
		}
	}

	// An unreadable log must report its own failure while other panes continue.
	logC := filepath.Join(paths["c"], "logs", "fixture.log")
	if err := os.Chmod(logC, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(logC, 0600)
	missingPermission, otherLive := false, false
	for !missingPermission || !otherLive {
		name, payload := readSSEEvent(t, stream)
		var event struct {
			ServiceID string `json:"serviceId"`
			Problem   string `json:"problem"`
		}
		if json.Unmarshal(payload, &event) != nil {
			continue
		}
		if name == "file-status" && event.ServiceID == "c" && strings.Contains(event.Problem, "权限") {
			missingPermission = true
		}
		if name == "line" && event.ServiceID == "b" && missingPermission {
			otherLive = true
		}
	}
	if err := os.Chmod(logC, 0600); err != nil {
		t.Fatal(err)
	}
	for {
		name, payload := readSSEEvent(t, stream)
		if name == "file-status" && strings.Contains(string(payload), `"serviceId":"c"`) && strings.Contains(string(payload), `"problem":""`) {
			break
		}
	}

	// Run logrotate with isolated config and state against the live JVM log.
	logA := filepath.Join(paths["a"], "logs", "fixture.log")
	rotateIntegrationLog(t, dir, logA, filepath.Join(paths["a"], "run", "logrotate.done"))
	rotatedFile, err := os.OpenFile(logA, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rotatedFile.WriteString("ROTATION-MARKER-VALIDATION\n"); err != nil {
		t.Fatal(err)
	}
	rotatedFile.Close()
	rotationSeen := false
	for {
		name, payload := readSSEEvent(t, stream)
		if name != "line" || !strings.Contains(string(payload), `"serviceId":"a"`) {
			continue
		}
		if rotationSeen && strings.Contains(string(payload), "fixture-line-") {
			break
		}
		rotationSeen = rotationSeen || strings.Contains(string(payload), "ROTATION-MARKER-VALIDATION")
	}
	if status := manager.Status(context.Background(), "a"); status.PID == nil || *status.PID != pidByID["a"] {
		t.Fatalf("PID changed after rotation: %+v", status)
	}
	archiveList := call("GET", "/api/services/a/log-archives", "", http.StatusOK)
	var archiveDates struct{ Dates []string }
	if err := json.Unmarshal(archiveList.Body.Bytes(), &archiveDates); err != nil || len(archiveDates.Dates) != 1 {
		t.Fatalf("rotated archive list: %s (%v)", archiveList.Body, err)
	}
	archiveResponse := call("GET", "/api/services/a/log-archives/"+archiveDates.Dates[0], "", http.StatusOK)
	if !strings.Contains(archiveResponse.Body.String(), "fixture-line-") || strings.Contains(archiveResponse.Body.String(), "ROTATION-MARKER-VALIDATION") {
		t.Fatalf("unexpected rotated log content: %s", archiveResponse.Body)
	}
	cancel()
	reader.Close()
	path := "config/application-prod.yml"
	read := call("GET", "/api/services/a/files?path="+path, "", http.StatusOK)
	var current struct{ Version, Content string }
	if err = json.Unmarshal(read.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	updated := "server:\n  port: 8081\n"
	req := httptest.NewRequest("PUT", "/api/services/a/files?path="+path, strings.NewReader(`{"content":"server:\n  port: 8081\n"}`))
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", current.Version)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != 204 {
		t.Fatalf("save: %d %s", res.Code, res.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(paths["a"], path))
	if err != nil || string(data) != updated {
		t.Fatalf("saved config: %q %v", data, err)
	}
	sum := sha256.Sum256([]byte(current.Content))
	previous := call("GET", "/api/services/a/files/previous?path="+path, "", 200)
	if !strings.Contains(previous.Body.String(), "8080") || current.Version != hex.EncodeToString(sum[:]) {
		t.Fatal("previous version not preserved")
	}
	// Exercise single and group lifecycle actions against real processes.
	runAction("/api/services/a/actions", "restart")
	after := manager.Status(context.Background(), "a")
	if after.PID == nil || *after.PID == pidByID["a"] {
		t.Fatalf("single restart did not replace PID: %+v", after)
	}
	runAction("/api/services/b/actions", "stop")
	if status := manager.Status(context.Background(), "b"); status.Status != "stopped" {
		t.Fatalf("stop: %+v", status)
	}
	runAction("/api/services/b/actions", "start")
	runAction(groupAction, "restart")
	pidByID = runningPIDs()

	// Upload a version that runs but returns HTTP 503. The existing process
	// keeps serving until the explicit group stop/start.
	const jarURL = "/api/services/a/jar"
	healthyDigest := fmt.Sprintf("%x", sha256.Sum256(jarBytes))
	unhealthyDigest := fmt.Sprintf("%x", sha256.Sum256(unhealthyJar))
	verifyJarVersions := func(body []byte, activation, disk, backup string) {
		t.Helper()
		var metadata struct {
			Path       string
			Backup     *jarBackupRecord
			Disk       *ops.JarVersion
			LastLaunch *ops.JarLaunch
			Activation string
		}
		if err := json.Unmarshal(body, &metadata); err != nil || metadata.Path != "fixture.jar" ||
			metadata.Disk == nil || metadata.Disk.SHA256 != disk ||
			metadata.LastLaunch == nil || metadata.LastLaunch.SHA256 != healthyDigest ||
			metadata.Backup == nil || metadata.Backup.SHA256 != backup || metadata.Activation != activation {
			t.Fatalf("unexpected JAR versions: %s (%v)", body, err)
		}
	}
	upload := expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarURL, "", "fixture.jar", unhealthyJar), http.StatusOK)
	var uploaded jarUploadResult
	if err := json.Unmarshal(upload.Body.Bytes(), &uploaded); err != nil || uploaded.JobID == "" ||
		uploaded.SHA256 != unhealthyDigest || !uploaded.Replaced || !uploaded.Backup || !uploaded.RestartRequired || !uploaded.CanRestart {
		t.Fatalf("unexpected JAR upload: %s (%v)", upload.Body, err)
	}
	verifyJarVersions(call("GET", jarURL, "", http.StatusOK).Body.Bytes(), "pending", unhealthyDigest, healthyDigest)
	if status := manager.Status(t.Context(), "a"); status.PID == nil || *status.PID != pidByID["a"] {
		t.Fatalf("upload replaced the running process: %+v", status)
	}
	runAction(groupAction, "stop")
	for _, id := range ids {
		if status := manager.Status(t.Context(), id); status.Status != "stopped" {
			t.Fatalf("group stop %s: %+v", id, status)
		}
	}
	failedStart := waitJob(call("POST", groupAction, `{"action":"start"}`, http.StatusAccepted), "failed")
	if len(failedStart.Steps) != len(ids) || failedStart.Steps[0].ServiceID != "a" || failedStart.Steps[0].Status != "failed" {
		t.Fatalf("expected health check failure for a: %+v", failedStart.Steps)
	}
	healthClient := &http.Client{Timeout: 2 * time.Second}
	checkHealth := func(wantCode int) {
		t.Helper()
		defer healthClient.CloseIdleConnections()
		res, err := healthClient.Get(healthURL)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != wantCode {
			t.Fatalf("JAR health = %d, want %d", res.StatusCode, wantCode)
		}
	}
	waitReadiness := func(want string) {
		t.Helper()
		var status ops.ServiceStatus
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			status = manager.StatusForList(t.Context(), "a")
			if status.Status == "running" && status.Readiness != nil &&
				status.Readiness.Status == want && status.Readiness.CheckedAt != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("running JAR readiness did not become %q: %+v (readiness: %+v)", want, status, status.Readiness)
	}
	checkHealth(http.StatusServiceUnavailable)
	waitReadiness("not_ready")
	for _, step := range failedStart.Steps[1:] {
		if status := manager.Status(t.Context(), step.ServiceID); step.Status != "skipped" || status.Status != "stopped" {
			t.Fatalf("dependent service started: %+v, %+v", step, status)
		}
	}
	unhealthy := manager.Status(t.Context(), "a")
	if unhealthy.Status != "running" || unhealthy.PID == nil {
		t.Fatalf("unhealthy JAR process: %+v", unhealthy)
	}
	restoreBody := fmt.Sprintf(`{"path":"fixture.jar","sha256":%q}`, healthyDigest)
	restoreJob := waitJob(call("POST", jarURL+"/restore", restoreBody, http.StatusAccepted), "succeeded")
	checkHealth(http.StatusOK)
	waitReadiness("ready")
	if restored := manager.Status(t.Context(), "a"); restored.PID == nil || *restored.PID == *unhealthy.PID {
		t.Fatalf("restore did not restart the application: %+v", restored)
	}
	installed, err := os.ReadFile(filepath.Join(paths["a"], "fixture.jar"))
	if err != nil || sha256.Sum256(installed) != sha256.Sum256(jarBytes) {
		t.Fatalf("restore did not reinstall the original JAR: %v", err)
	}
	verifyJarVersions(call("GET", jarURL, "", http.StatusOK).Body.Bytes(), "current", healthyDigest, unhealthyDigest)
	runAction(groupAction, "start")
	pidByID = runningPIDs()

	// Exercise process handoff and an offline copy of the persisted panel state.
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}
	address := integrationLoopbackAddress(t).String()
	baseURL := "http://" + address
	readPanel := func(client *http.Client, path string) []byte {
		t.Helper()
		response, err := client.Get(baseURL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("panel %s = %d: %s (%v)", path, response.StatusCode, body, err)
		}
		return body
	}
	verifyPanel := func(client *http.Client) {
		t.Helper()
		var result struct {
			Groups []struct {
				Services []struct {
					ID     string `json:"id"`
					PID    *int   `json:"pid"`
					Status string `json:"status"`
				} `json:"services"`
			} `json:"groups"`
		}
		if err := json.Unmarshal(readPanel(client, "/api/groups"), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Groups) != 1 || len(result.Groups[0].Services) != 4 {
			t.Fatalf("unexpected inventory: %+v", result)
		}
		for _, service := range result.Groups[0].Services {
			if service.Status != "running" || service.PID == nil || *service.PID != pidByID[service.ID] {
				t.Fatalf("process changed: %+v", service)
			}
		}
	}
	client, stopPanel := startIntegrationPanel(t, binary, address, dbPath)
	verifyPanel(client)
	streamCtx, stopStream := context.WithTimeout(t.Context(), 20*time.Second)
	defer stopStream()
	liveReq, err := http.NewRequestWithContext(streamCtx, "GET", baseURL+"/api/logs/stream?app=a", nil)
	if err != nil {
		t.Fatal(err)
	}
	streamClient := &http.Client{Jar: client.Jar}
	live, err := streamClient.Do(liveReq)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Body.Close()
	name, _ := readSSEEvent(t, bufio.NewReader(live.Body))
	if name != "snapshot" {
		t.Fatalf("expected stream snapshot, got %s", name)
	}
	stopPanel()
	live.Body.Close()

	restoredDir := filepath.Join(dir, "restored-state")
	if err := os.Mkdir(restoredDir, 0700); err != nil {
		t.Fatal(err)
	}
	runIntegrationCommand(t, dir, "cp", "-pR", dbPath, filepath.Join(dataDir, "jar-backups"), filepath.Join(dataDir, "config-backups"), restoredDir)
	client, stopPanel = startIntegrationPanel(t, binary, address, filepath.Join(restoredDir, filepath.Base(dbPath)))
	verifyPanel(client)
	var persistedJob ops.Job
	if err := json.Unmarshal(readPanel(client, "/api/jobs/"+restoreJob.ID), &persistedJob); err != nil || persistedJob.Status != "succeeded" {
		t.Fatalf("restore job was not preserved in backup: %+v (%v)", persistedJob, err)
	}
	var uploadJob ops.Job
	if err := json.Unmarshal(readPanel(client, "/api/jobs/"+uploaded.JobID), &uploadJob); err != nil ||
		uploadJob.Status != "succeeded" || len(uploadJob.Steps) != 1 ||
		uploadJob.Steps[0].Action != "upload-jar" || uploadJob.Steps[0].Jar == nil || uploadJob.Steps[0].Jar.SHA256 != unhealthyDigest {
		t.Fatalf("upload job was not preserved in backup: %+v (%v)", uploadJob, err)
	}
	verifyJarVersions(readPanel(client, jarURL), "current", healthyDigest, unhealthyDigest)
	if !strings.Contains(string(readPanel(client, "/api/services/a/files/previous?path="+path)), "8080") {
		t.Fatal("previous config was not preserved in backup")
	}
	stopPanel()
}

func integrationLoopbackAddress(t *testing.T) *net.TCPAddr {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().(*net.TCPAddr)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func runIntegrationCommand(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), name, args...)
	command.Dir = dir
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v: %s", name, err, out)
	}
}

func buildIntegrationJAR(t *testing.T, dir, version string, healthStatus int) []byte {
	t.Helper()
	const code = `import com.sun.net.httpserver.HttpServer;
import java.net.InetSocketAddress;

public class Fixture {
    public static void main(String[] args) throws Exception {
        for (String arg : args) {
            if (arg.startsWith("--health-port=")) {
                int port = Integer.parseInt(arg.substring("--health-port=".length()));
                HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", port), 0);
                server.createContext("/health", exchange -> {
                    exchange.sendResponseHeaders(%d, -1);
                    exchange.close();
                });
                server.start();
            }
        }
        for (int i = 0; ; i++) {
            System.out.println("fixture-line-" + i);
            Thread.sleep(150);
        }
    }
}
`
	source := filepath.Join(dir, "Fixture.java")
	if err := os.WriteFile(source, fmt.Appendf(nil, code, healthStatus), 0600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, version+".jar")
	runIntegrationCommand(t, dir, "javac", "--release", "11", source)
	runIntegrationCommand(t, dir, "jar", "cfe", archive, "Fixture", "Fixture.class")
	jarBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	return jarBytes
}

func rotateIntegrationLog(t *testing.T, dir, logA, markerPath string) {
	t.Helper()
	rotationConfig := fmt.Sprintf(`%q {
    daily
    rotate 2
    dateext
    dateformat -%%Y-%%m-%%d
    dateyesterday
    compress
    copytruncate
    postrotate
        touch -- "${1%%/*}/../run/logrotate.done"
    endscript
}
`, logA)
	rotationPath := filepath.Join(dir, "logrotate.conf")
	if err := os.WriteFile(rotationPath, []byte(rotationConfig), 0600); err != nil {
		t.Fatal(err)
	}
	runIntegrationCommand(t, dir, "logrotate", "--force", "--state", filepath.Join(dir, "logrotate.state"), rotationPath)
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("postrotate did not write the marker: %v", err)
	}
}

func startIntegrationPanel(t *testing.T, binary, address, db string) (*http.Client, func()) {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "panel.yaml")
	baseURL := "http://" + address
	config := fmt.Appendf(nil, "server:\n  listen: %s\n  password: 'correct horse'\n  db_path: %q\n", address, db)
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		t.Fatal(err)
	}
	processContext, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	cmd := exec.CommandContext(processContext, binary, "-config", configPath)
	output := &strings.Builder{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 2 * time.Second}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(baseURL + "/api/session")
		if err == nil {
			response.Body.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	response, err := client.Post(baseURL+"/api/login", "application/json", strings.NewReader(`{"password":"correct horse"}`))
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("panel start: %v %s", err, output.String())
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("panel login: %d %s", response.StatusCode, output.String())
	}

	return client, func() {
		t.Helper()
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("stop panel: %v: %s", err, output.String())
		}
	}
}
