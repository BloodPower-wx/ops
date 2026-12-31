package ops

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryMigratesAndLoadsEmptyInventory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "inventory.db")
	repository, err := OpenRepository(path)
	if err != nil {
		t.Fatalf("OpenRepository() error = %v", err)
	}
	defer repository.Close()

	inventory, err := repository.Inventory()
	if err != nil {
		t.Fatalf("Inventory() error = %v", err)
	}
	if len(inventory.Groups) != 0 || len(inventory.Services) != 0 {
		t.Fatalf("initial inventory = %#v, want empty", inventory)
	}
	var version int
	if err := repository.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 11 {
		t.Fatalf("schema version = %d, want 11", version)
	}
	var foreignKeys int
	if err := repository.db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if foreignKeys != 1 {
		t.Fatalf("foreign_keys pragma = %d, want 1", foreignKeys)
	}
}

func TestRepositoryUpdateServiceChangesFieldsAndGroup(t *testing.T) {
	repository, err := OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	base := t.TempDir()
	path := func(parts ...string) string {
		return filepath.Join(append([]string{base}, parts...)...)
	}
	for _, group := range []GroupInput{{ID: "g1", Name: "One"}, {ID: "g2", Name: "Two"}} {
		if err := repository.CreateGroup(group); err != nil {
			t.Fatal(err)
		}
	}
	for _, service := range []ServiceInput{
		{ID: "a", GroupID: "g1", Name: "A", AppDir: path("a"), Log: path("a", "app.log")},
		{ID: "c", GroupID: "g1", Name: "C", AppDir: path("c"), Log: path("c", "app.log")},
		{ID: "b", GroupID: "g1", Name: "B", Script: path("b", "app.sh"), Log: path("b", "app.log")},
	} {
		if err := repository.CreateService(service); err != nil {
			t.Fatal(err)
		}
	}
	if err := repository.UpdateService("a", ServiceUpdate{
		Name: "A2", GroupID: "g2", AppDir: path("a2"), Log: path("a2", "app.log"), RotationMarker: path("a2", "rotate.done"), Port: "9001", AccessURL: " https://ops.example/a2 ",
	}); err != nil {
		t.Fatalf("UpdateService() error = %v", err)
	}
	inventory, err := repository.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	services := make(map[string]Service, len(inventory.Services))
	for _, service := range inventory.Services {
		services[service.ID] = service
	}
	updated := services["a"]
	if updated.Name != "A2" || updated.GroupID != "g2" || updated.AppDir != path("a2") || updated.Log != path("a2", "app.log") ||
		updated.RotationMarker != path("a2", "rotate.done") || updated.Port != "9001" || updated.AccessURL != "https://ops.example/a2" || updated.Script != "" {
		t.Fatalf("updated service = %#v", updated)
	}
	if len(inventory.Groups[1].Services) != 1 || inventory.Groups[1].Services[0] != "a" {
		t.Fatalf("target group services = %#v", inventory.Groups[1].Services)
	}
	if err := repository.UpdateService("c", ServiceUpdate{Name: "C", GroupID: "g1", AppDir: path("a2"), Log: path("c", "app.log")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate directory error = %v, want ErrConflict", err)
	}
	if err := repository.UpdateService("b", ServiceUpdate{
		Name: "B2", GroupID: "g1", AppDir: path("ignored"), Log: path("b", "app.log"), Port: "9090",
	}); err != nil {
		t.Fatalf("script service update error = %v", err)
	}
	inventory, err = repository.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range inventory.Services {
		if service.ID == "b" && (service.Name != "B2" || service.AppDir != "" || service.Script != path("b", "app.sh") || service.Port != "9090") {
			t.Fatalf("script service after update = %#v", service)
		}
	}
	if err := repository.UpdateService("a", ServiceUpdate{Name: "A2", GroupID: "g2", AppDir: path("a2"), Log: path("a2", "app.log"), Port: "99999"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid port error = %v, want ErrInvalidInput", err)
	}
	if err := repository.UpdateService("a", ServiceUpdate{Name: "A2", GroupID: "g2", AppDir: path("a2"), Log: path("a2", "app.log"), AccessURL: "javascript:alert(1)"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid access URL error = %v, want ErrInvalidInput", err)
	}
	if err := repository.UpdateService("a", ServiceUpdate{Name: "A2", GroupID: "g2", AppDir: path("a2"), Log: path("a2", "app.log")}); err != nil {
		t.Fatalf("clear access URL error = %v", err)
	}
	inventoryAfterClear, err := repository.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range inventoryAfterClear.Services {
		if service.ID == "a" && service.AccessURL != "" {
			t.Fatalf("cleared access URL still persisted: %#v", service)
		}
	}
}

func TestRepositoryUpgradesV1WithoutLosingServices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE groups (id TEXT PRIMARY KEY, name TEXT NOT NULL, sort_order INTEGER NOT NULL);
		CREATE TABLE services (id TEXT PRIMARY KEY, group_id TEXT NOT NULL, name TEXT NOT NULL,
			script TEXT NOT NULL, log TEXT NOT NULL, rotation_marker TEXT NOT NULL, sort_order INTEGER NOT NULL);
		INSERT INTO groups VALUES ('g','Orders',0);
		INSERT INTO services VALUES ('b','g','Worker','/srv/worker/app.sh','/srv/worker/app.log','',1);
		INSERT INTO services VALUES ('a','g','API','/srv/api/app.sh','/srv/api/app.log','/srv/api/rotate',0);
		PRAGMA user_version = 1;`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	repository, err := OpenRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	var version int
	if err := repository.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 11 {
		t.Fatalf("schema version = %d, err = %v, want 11", version, err)
	}
	inventory, err := repository.Inventory()
	if err != nil || len(inventory.Services) != 2 {
		t.Fatalf("migrated inventory = %#v, err = %v", inventory, err)
	}
	first := inventory.Services[0]
	if first.ID != "a" || first.Script != "/srv/api/app.sh" || first.Log != "/srv/api/app.log" || first.RotationMarker != "/srv/api/rotate" {
		t.Fatalf("first migrated service = %#v", first)
	}
}

func TestRepositoryUpgradesV7AddsAccessURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.db")
	repository, err := OpenRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.CreateGroup(GroupInput{ID: "g", Name: "G"}); err != nil {
		t.Fatal(err)
	}
	if err := repository.CreateService(ServiceInput{ID: "s", GroupID: "g", Name: "S", AppDir: "/srv/s", Log: "/srv/s/app.log", Port: "8080"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.db.Exec(`ALTER TABLE services DROP COLUMN access_url; DROP TABLE frontend_targets; DROP TABLE frontend_service_settings; PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRepository(path)
	if err != nil {
		t.Fatalf("upgrade from v7 failed: %v", err)
	}
	defer reopened.Close()
	inventory, err := reopened.Inventory()
	if err != nil || len(inventory.Services) != 1 || inventory.Services[0].Port != "8080" || inventory.Services[0].AccessURL != "" {
		t.Fatalf("migrated v7 inventory = %#v, err = %v", inventory, err)
	}
	if err := reopened.UpdateService("s", ServiceUpdate{Name: "S", GroupID: "g", AppDir: "/srv/s", Log: "/srv/s/app.log", Port: "8080", AccessURL: "http://example.com:8080"}); err != nil {
		t.Fatalf("save access URL after v7 upgrade: %v", err)
	}
}

func TestRepositoryUpgradesV10AddsFrontendAccessURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.db")
	repository, err := OpenRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.CreateGroup(GroupInput{ID: "g", Name: "G"}); err != nil {
		t.Fatal(err)
	}
	if err := repository.CreateService(ServiceInput{ID: "s", GroupID: "g", Name: "S", AppDir: "/srv/s", Log: "/srv/s/app.log"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.UpsertFrontendServiceSetting("s", "", false); err != nil {
		t.Fatal(err)
	}
	// 还原为 v10 表结构（缺少 access_url 列），模拟旧版本升级场景。
	if _, err := repository.db.Exec(`ALTER TABLE frontend_targets DROP COLUMN access_url; ALTER TABLE frontend_service_settings DROP COLUMN access_url; PRAGMA user_version = 10`); err != nil {
		t.Fatal(err)
	}
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRepository(path)
	if err != nil {
		t.Fatalf("upgrade from v10 failed: %v", err)
	}
	defer reopened.Close()
	var version int
	if err := reopened.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 11 {
		t.Fatalf("schema version = %d, err = %v, want 11", version, err)
	}
	if _, err := reopened.ListFrontendServiceSettings(); err != nil {
		t.Fatalf("list settings after v10 upgrade: %v", err)
	}
	if _, err := reopened.ListFrontendTargets(); err != nil {
		t.Fatalf("list targets after v10 upgrade: %v", err)
	}
	if _, err := reopened.UpsertFrontendServiceSetting("s", "", false, "http://example.com:8080"); err != nil {
		t.Fatalf("save access URL after v10 upgrade: %v", err)
	}
}

func TestOpenRepositorySecuresDatabaseFileWithoutChangingExistingDirectory(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "inventory.db")
	repository, err := OpenRepository(path)
	if err != nil {
		t.Fatalf("OpenRepository() error = %v", err)
	}
	defer repository.Close()
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	databaseInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o755 {
		t.Fatalf("existing directory permissions changed to %o, want 755", directoryInfo.Mode().Perm())
	}
	if databaseInfo.Mode().Perm() != 0o600 {
		t.Fatalf("database permissions = %o, want 600", databaseInfo.Mode().Perm())
	}
}

func TestOpenRepositoryCreatesPrivateDirectory(t *testing.T) {
	databaseDirectory := filepath.Join(t.TempDir(), "data")
	repository, err := OpenRepository(filepath.Join(databaseDirectory, "inventory.db"))
	if err != nil {
		t.Fatalf("OpenRepository() error = %v", err)
	}
	defer repository.Close()
	directoryInfo, err := os.Stat(databaseDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o700 {
		t.Fatalf("new directory permissions = %o, want 700", directoryInfo.Mode().Perm())
	}
}

func TestOpenRepositoryRejectsGroupWritableDirectoryWithoutChangingIt(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRepository(filepath.Join(directory, "inventory.db")); err == nil {
		t.Fatal("OpenRepository() accepted a permissive database directory")
	}
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o770 {
		t.Fatalf("existing directory permissions changed to %o", directoryInfo.Mode().Perm())
	}
}

func TestOpenRepositoryRejectsDatabaseSymlinkWithoutChangingTarget(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target.db")
	path := filepath.Join(directory, "inventory.db")
	if err := os.WriteFile(target, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRepository(path); err == nil {
		t.Fatal("OpenRepository() accepted database symlink")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("symlink target permissions changed to %o", info.Mode().Perm())
	}
}

func TestRepositoryPersistsOrderedInventoryAndCRUD(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.db")
	repository, err := OpenRepository(path)
	if err != nil {
		t.Fatalf("OpenRepository() error = %v", err)
	}
	if err := repository.CreateGroup(GroupInput{ID: "orders", Name: "Orders"}); err != nil {
		t.Fatalf("CreateGroup() error = %v", err)
	}
	if err := repository.CreateGroup(GroupInput{ID: "billing", Name: "Billing"}); err != nil {
		t.Fatalf("CreateGroup() error = %v", err)
	}
	if err := repository.CreateService(ServiceInput{ID: "orders-worker", GroupID: "orders", Name: "Worker", Script: "/srv/orders/worker/app.sh", Log: "/srv/orders/worker/worker.log"}); err != nil {
		t.Fatalf("CreateService() error = %v", err)
	}
	if err := repository.CreateService(ServiceInput{ID: "orders-api", GroupID: "orders", Name: "API", Script: "/srv/orders/api/app.sh", Log: "/srv/orders/api/api.log", RotationMarker: "/srv/orders/api/run/logrotate.done", Port: "8080"}); err != nil {
		t.Fatalf("CreateService() error = %v", err)
	}
	if err := repository.CreateService(ServiceInput{ID: "orders-api", GroupID: "orders", Name: "Duplicate", Script: "/srv/orders/api/app.sh", Log: "/srv/orders/api/api.log"}); err != ErrAlreadyExists {
		t.Fatalf("duplicate CreateService() error = %v, want ErrAlreadyExists", err)
	}
	if err := repository.CreateService(ServiceInput{ID: "orders-bad", GroupID: "orders", Name: "Bad", Script: "/srv/orders/api/app.sh", Log: "/srv/orders/api/api.log", Port: "70000"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid port CreateService() error = %v, want ErrInvalidInput", err)
	}
	if err := repository.DeleteGroup("orders"); err != ErrGroupNotEmpty {
		t.Fatalf("DeleteGroup() error = %v, want ErrGroupNotEmpty", err)
	}
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}

	repository, err = OpenRepository(path)
	if err != nil {
		t.Fatalf("reopen repository: %v", err)
	}
	defer repository.Close()
	inventory, err := repository.Inventory()
	if err != nil {
		t.Fatalf("Inventory() error = %v", err)
	}
	if len(inventory.Groups) != 2 || inventory.Groups[0].ID != "orders" || inventory.Groups[1].ID != "billing" {
		t.Fatalf("group order = %#v", inventory.Groups)
	}
	if got := inventory.Groups[0].Services; len(got) != 2 || got[0] != "orders-worker" || got[1] != "orders-api" {
		t.Fatalf("service order = %#v", got)
	}
	if inventory.Services[1].RotationMarker != "/srv/orders/api/run/logrotate.done" {
		t.Fatalf("rotation marker = %q", inventory.Services[1].RotationMarker)
	}
	if inventory.Services[1].Port != "8080" {
		t.Fatalf("port = %q, want 8080", inventory.Services[1].Port)
	}
	if err := repository.DeleteService("orders-worker"); err != nil {
		t.Fatalf("DeleteService() error = %v", err)
	}
	if err := repository.DeleteService("orders-api"); err != nil {
		t.Fatalf("DeleteService() error = %v", err)
	}
	if err := repository.DeleteGroup("orders"); err != nil {
		t.Fatalf("DeleteGroup() error = %v", err)
	}
}
