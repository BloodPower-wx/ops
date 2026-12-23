package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jarops/internal/ops"
)

func TestCreateBuiltinServiceChecksLayoutAndRejectsDirectoryAlias(t *testing.T) {
	legacy := filepath.Join(t.TempDir(), "app.sh")
	writeStatusScript(t, legacy, "stopped")
	shared, err := filepath.Abs("../../app.sh")
	if err != nil {
		t.Fatal(err)
	}
	handler := testHandlerWithRunner(t, legacy, filepath.Join(filepath.Dir(legacy), "legacy.log"), "", &ops.ScriptRunner{BuiltinScript: shared})
	cookie := loginForStream(t, handler)
	dir := filepath.Join(t.TempDir(), "orders worker")
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	create := func(id, appDir, script string, want int) {
		t.Helper()
		body, err := json.Marshal(ops.ServiceInput{ID: id, GroupID: "g", Name: id, AppDir: appDir, Script: script, Log: filepath.Join(dir, "logs", "app.log")})
		if err != nil {
			t.Fatal(err)
		}
		res := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services", string(body))
		if res.Code != want {
			t.Fatalf("create %q status = %d, want %d: %s", id, res.Code, want, res.Body.String())
		}
	}
	create("relative", "relative/path", "", http.StatusBadRequest)
	create("both", dir, legacy, http.StatusBadRequest)
	create("missing-jar", dir, "", http.StatusBadRequest)
	writeFixture(t, filepath.Join(dir, "app.jar"), "")
	create("missing-config", dir, "", http.StatusBadRequest)
	writeFixture(t, filepath.Join(dir, "config", "application.yml"), "")
	writeFixture(t, filepath.Join(dir, "other.jar"), "")
	create("ambiguous-jar", dir, "", http.StatusBadRequest)
	writeFixture(t, filepath.Join(dir, "config", ".env"), "APP_JAR=app.jar\n")
	create("builtin", dir, "", http.StatusCreated)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	create("alias", alias, "", http.StatusConflict)
	if _, err := os.Lstat(filepath.Join(dir, "app.sh")); !os.IsNotExist(err) {
		t.Fatalf("app directory should have no copy of the script: %v", err)
	}
	res := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/groups")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"managementMode":"builtin"`) {
		t.Fatalf("GET groups status = %d: %s", res.Code, res.Body.String())
	}
}

func TestBuiltinLogSettingsUseScriptDefaultForLibJar(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "app.sh")
	writeStatusScript(t, legacy, "stopped")
	shared, err := filepath.Abs("../../app.sh")
	if err != nil {
		t.Fatal(err)
	}
	handler := testHandlerWithRunner(t, legacy, filepath.Join(dir, "legacy.log"), "", &ops.ScriptRunner{BuiltinScript: shared})
	cookie := loginForStream(t, handler)
	appDir := filepath.Join(dir, "worker with spaces")
	for _, name := range []string{"config", "lib"} {
		if err := os.MkdirAll(filepath.Join(appDir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, filepath.Join(appDir, "lib", "worker.jar"), "")
	writeFixture(t, filepath.Join(appDir, "config", "application.yml"), "")
	body, err := json.Marshal(ops.ServiceInput{ID: "worker", GroupID: "g", Name: "Worker", AppDir: appDir})
	if err != nil {
		t.Fatal(err)
	}
	if res := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services", string(body)); res.Code != http.StatusCreated {
		t.Fatalf("registration without a log path = %d: %s", res.Code, res.Body.String())
	}
	path := "/api/services/worker/log-settings"
	for _, tc := range []struct{ input, want string }{
		{filepath.Join(appDir, "custom.log"), filepath.Join(appDir, "custom.log")},
		{"", filepath.Join(appDir, "logs", "worker.log")},
	} {
		res := authenticatedJSONRequest(t, handler, cookie, http.MethodPut, path, fmt.Sprintf(`{"log":%q}`, tc.input))
		if res.Code != http.StatusOK {
			t.Fatalf("log settings update = %d: %s", res.Code, res.Body.String())
		}
		var settings struct{ Log string }
		if err := json.Unmarshal(res.Body.Bytes(), &settings); err != nil || !strings.HasSuffix(settings.Log, tc.want) {
			t.Fatalf("saved log path = %s, err = %v, want %q", res.Body.String(), err, tc.want)
		}
	}
}

func TestUseBuiltinRequiresMatchingStatusAndPID(t *testing.T) {
	for _, tc := range []struct {
		name, old, builtin string
		want               int
	}{
		{"same running PID", `{"status":"running","pid":42}`, `{"status":"running","pid":42}`, http.StatusNoContent},
		{"both stopped", `{"status":"stopped","pid":null}`, `{"status":"stopped","pid":null}`, http.StatusNoContent},
		{"different PID", `{"status":"running","pid":42}`, `{"status":"running","pid":43}`, http.StatusConflict},
		{"missing PID", `{"status":"running","pid":null}`, `{"status":"running","pid":null}`, http.StatusConflict},
		{"unknown status", `{"status":"unknown","pid":null}`, `{"status":"stopped","pid":null}`, http.StatusConflict},
		{"different status", `{"status":"running","pid":42}`, `{"status":"stopped","pid":null}`, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			legacy := filepath.Join(dir, "app.sh")
			shared := filepath.Join(t.TempDir(), "builtin.sh")
			writeFixture(t, legacy, fmt.Sprintf("test \"$1\" = status || exit 1\nprintf '%%s\\n' '%s'\n", tc.old))
			writeFixture(t, shared, fmt.Sprintf("test \"$1\" = --app-dir || exit 1\ntest \"$2/app.sh\" -ef %q || exit 1\nif [ \"$3\" = status ]; then printf '%%s\\n' '%s'; else test \"$3\" = check; fi\n", legacy, tc.builtin))
			handler := testHandlerWithRunner(t, legacy, filepath.Join(dir, "app.log"), "", &ops.ScriptRunner{BuiltinScript: shared})
			cookie := loginForStream(t, handler)
			res := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/services/svc/use-builtin")
			if res.Code != tc.want {
				t.Fatalf("switch status = %d, want %d: %s", res.Code, tc.want, res.Body.String())
			}
			mode := "script"
			if tc.want == http.StatusNoContent {
				mode = "builtin"
				retry := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/services/svc/use-builtin")
				if retry.Code != http.StatusNoContent {
					t.Fatalf("retry status = %d: %s", retry.Code, retry.Body.String())
				}
			}
			groups := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/groups")
			if !strings.Contains(groups.Body.String(), `"managementMode":"`+mode+`"`) {
				t.Fatalf("unexpected management mode: %s", groups.Body.String())
			}
		})
	}
}

func TestLaunchArgsShowScriptDefaultsSaveOverridesAndRestore(t *testing.T) {
	legacy := filepath.Join(t.TempDir(), "app.sh")
	writeStatusScript(t, legacy, "stopped")
	shared, err := filepath.Abs("../../app.sh")
	if err != nil {
		t.Fatal(err)
	}
	handler := testHandlerWithRunner(t, legacy, filepath.Join(filepath.Dir(legacy), "legacy.log"), "", &ops.ScriptRunner{BuiltinScript: shared})
	cookie := loginForStream(t, handler)
	dir := t.TempDir()
	for _, name := range []string{"config", "lib"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, filepath.Join(dir, "lib", "app.jar"), "")
	writeFixture(t, filepath.Join(dir, "config", "application.yml"), "")
	writeFixture(t, filepath.Join(dir, "config", ".env"), "JAVA_OPTS=-Xmx256m\nSPRING_PROFILE=prod\n")
	body, err := json.Marshal(ops.ServiceInput{ID: "builtin", GroupID: "g", Name: "Built-in", AppDir: dir, Log: filepath.Join(dir, "app.log")})
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, want int) string {
		t.Helper()
		res := authenticatedJSONRequest(t, handler, cookie, method, path, body)
		if res.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, want, res.Body.String())
		}
		return res.Body.String()
	}
	request(http.MethodPost, "/api/services", string(body), http.StatusCreated)
	const path = "/api/services/builtin/launch-args"
	defaults := request(http.MethodGet, path, "", http.StatusOK)
	for _, value := range []string{`"jar":"lib/app.jar"`, `"customized":false`, "-Xmx256m", "--spring.profiles.active=prod"} {
		if !strings.Contains(defaults, value) {
			t.Fatalf("default launch settings missing %q: %s", value, defaults)
		}
	}
	request(http.MethodPut, path, `{"jvmArgs":["-jar"],"appArgs":[]}`, http.StatusBadRequest)
	request(http.MethodPut, path, `{"jvmArgs":["-Dlabel=订单 系统"],"appArgs":[]}`, http.StatusNoContent)
	updated := request(http.MethodGet, path, "", http.StatusOK)
	if !strings.Contains(updated, `"args":{"jvmArgs":["-Dlabel=订单 系统"],"appArgs":[]}`) || !strings.Contains(updated, `"customized":true`) {
		t.Fatalf("updated launch settings: %s", updated)
	}
	request(http.MethodDelete, path, "", http.StatusNoContent)
	if restored := request(http.MethodGet, path, "", http.StatusOK); restored != defaults {
		t.Fatalf("restored launch settings: %s, want %s", restored, defaults)
	}
	request(http.MethodGet, "/api/services/svc/launch-args", "", http.StatusConflict)
}

func writeFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
