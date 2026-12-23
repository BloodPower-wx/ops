package ops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLifecycleLockSurvivesMissingJarAndSelectionChange(t *testing.T) {
	appDir := t.TempDir()
	runner := &ScriptRunner{BuiltinScript: "../../app.sh"}
	service := Service{AppDir: appDir}
	ctx := context.Background()
	first, err := runner.lockJarLifecycle(ctx, service)
	if err != nil {
		t.Fatalf("lock while recovering missing JAR: %v", err)
	}
	defer first.close()
	if err := os.WriteFile(filepath.Join(appDir, "new.jar"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	second, err := runner.lockJarLifecycle(ctx, service)
	if err == nil {
		second.close()
		t.Fatal("the newly selected JAR escaped the held application lock")
	}
}

func TestLockedLifecycleRejectsChangedJarName(t *testing.T) {
	appDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(appDir, "actual.jar"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	runner := &ScriptRunner{BuiltinScript: "../../app.sh"}
	output, err := runner.command(context.Background(), Service{AppDir: appDir}, "stop",
		"--locked", "--lock-path", "run/previous.lock").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "应用锁已变化") {
		t.Fatalf("stale lifecycle lock: %v, %q", err, output)
	}
}
