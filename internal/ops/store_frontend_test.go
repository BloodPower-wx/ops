package ops

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestRepositoryFrontendTargetCRUD(t *testing.T) {
	repository, err := OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()

	target, err := repository.CreateFrontendTarget(FrontendTargetInput{Name: " 独立前端 ", Dir: "/data/www/admin/dist"})
	if err != nil {
		t.Fatalf("CreateFrontendTarget() error = %v", err)
	}
	if target.ID == "" || target.Name != "独立前端" || target.Dir != "/data/www/admin/dist" || target.CreatedAt.IsZero() {
		t.Fatalf("created target = %#v", target)
	}
	if _, err := repository.CreateFrontendTarget(FrontendTargetInput{Name: "重复", Dir: "/data/www/admin/dist"}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("duplicate dir error = %v, want ErrAlreadyExists", err)
	}
	if _, err := repository.CreateFrontendTarget(FrontendTargetInput{Name: "", Dir: "/data/www/other"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("blank name error = %v, want ErrInvalidInput", err)
	}
	if _, err := repository.CreateFrontendTarget(FrontendTargetInput{Name: "相对路径", Dir: "www/dist"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("relative dir error = %v, want ErrInvalidInput", err)
	}
	list, err := repository.ListFrontendTargets()
	if err != nil || len(list) != 1 || list[0].ID != target.ID {
		t.Fatalf("ListFrontendTargets() = %#v, %v", list, err)
	}
	found, err := repository.FrontendTarget(target.ID)
	if err != nil || found.Dir != target.Dir {
		t.Fatalf("FrontendTarget() = %#v, %v", found, err)
	}
	if err := repository.DeleteFrontendTarget(target.ID); err != nil {
		t.Fatalf("DeleteFrontendTarget() error = %v", err)
	}
	if err := repository.DeleteFrontendTarget(target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete error = %v, want ErrNotFound", err)
	}
	if _, err := repository.FrontendTarget(target.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read deleted target error = %v, want ErrNotFound", err)
	}
}

func TestRepositoryUpdateFrontendTargetAndServiceSettings(t *testing.T) {
	repository, err := OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()

	first, err := repository.CreateFrontendTarget(FrontendTargetInput{Name: "第一", Dir: "/data/www/first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := repository.CreateFrontendTarget(FrontendTargetInput{Name: "第二", Dir: "/data/www/second"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := repository.UpdateFrontendTarget(second.ID, FrontendTargetInput{Name: "第二改名", Dir: "/data/www/second-new"})
	if err != nil || updated.Name != "第二改名" || updated.Dir != "/data/www/second-new" || updated.CreatedAt != second.CreatedAt {
		t.Fatalf("UpdateFrontendTarget() = %#v, %v", updated, err)
	}
	if _, err := repository.UpdateFrontendTarget(second.ID, FrontendTargetInput{Name: "冲突", Dir: "/data/www/first"}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("update duplicate dir error = %v, want ErrAlreadyExists", err)
	}
	if _, err := repository.UpdateFrontendTarget("missing-id", FrontendTargetInput{Name: "无", Dir: "/data/www/none"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing target error = %v, want ErrNotFound", err)
	}
	// Updating name only without changing own dir must succeed.
	if _, err := repository.UpdateFrontendTarget(first.ID, FrontendTargetInput{Name: "第一改名", Dir: first.Dir}); err != nil {
		t.Fatalf("update own unchanged dir must not conflict: %v", err)
	}

	// Service settings upsert, reset, cascade delete on service removal and list.
	if err := repository.CreateGroup(GroupInput{ID: "g", Name: "G"}); err != nil {
		t.Fatal(err)
	}
	if err := repository.CreateService(ServiceInput{ID: "svc-1", GroupID: "g", Name: "S", AppDir: "/srv/s", Log: "/srv/s/app.log", Port: "8080"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.UpsertFrontendServiceSetting("", "/data/www/x", true); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty service id error = %v, want ErrInvalidInput", err)
	}
	saved, err := repository.UpsertFrontendServiceSetting("svc-1", "/data/www/custom-dist", true)
	if err != nil || saved.Dir != "/data/www/custom-dist" || !saved.Hidden {
		t.Fatalf("UpsertFrontendServiceSetting() = %#v, %v", saved, err)
	}
	// Partial hidden-only update preserved in handler via merge; store upsert replaces full pair.
	if _, err := repository.UpsertFrontendServiceSetting("svc-1", saved.Dir, false); err != nil {
		t.Fatal(err)
	}
	settings, err := repository.ListFrontendServiceSettings()
	if err != nil || settings["svc-1"].Hidden || settings["svc-1"].Dir != "/data/www/custom-dist" {
		t.Fatalf("settings after unhide = %#v, %v", settings, err)
	}
	// Reset to default dir and visible removes row.
	if _, err := repository.UpsertFrontendServiceSetting("svc-1", "", false); err != nil {
		t.Fatal(err)
	}
	settings, err = repository.ListFrontendServiceSettings()
	if err != nil || len(settings) != 0 {
		t.Fatalf("settings after reset = %#v, want empty (%v)", settings, err)
	}
	if _, err := repository.UpsertFrontendServiceSetting("svc-1", "", true); err != nil {
		t.Fatal(err)
	}
	// DeleteService should cascade settings via FK ON DELETE CASCADE.
	if err := repository.DeleteService("svc-1"); err != nil {
		t.Fatal(err)
	}
	settings, err = repository.ListFrontendServiceSettings()
	if err != nil || len(settings) != 0 {
		t.Fatalf("settings after service delete = %#v, want cascade empty (%v)", settings, err)
	}
}

func TestRepositoryFrontendAccessUrl(t *testing.T) {
	repository, err := OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()

	if _, err := repository.CreateFrontendTarget(FrontendTargetInput{
		Name: "非法地址", Dir: "/data/www/bad", AccessURL: "javascript:alert(1)",
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid access URL error = %v, want ErrInvalidInput", err)
	}
	target, err := repository.CreateFrontendTarget(FrontendTargetInput{
		Name: " 站点 ", Dir: "/data/www/site", AccessURL: " http://192.168.1.10:8080/admin ",
	})
	if err != nil || target.AccessURL != "http://192.168.1.10:8080/admin" {
		t.Fatalf("CreateFrontendTarget() = %#v, %v", target, err)
	}
	list, err := repository.ListFrontendTargets()
	if err != nil || len(list) != 1 || list[0].AccessURL != target.AccessURL {
		t.Fatalf("ListFrontendTargets() = %#v, %v", list, err)
	}
	updated, err := repository.UpdateFrontendTarget(target.ID, FrontendTargetInput{Name: target.Name, Dir: target.Dir, AccessURL: ""})
	if err != nil || updated.AccessURL != "" {
		t.Fatalf("clear access URL = %#v, %v", updated, err)
	}

	if err := repository.CreateGroup(GroupInput{ID: "g", Name: "G"}); err != nil {
		t.Fatal(err)
	}
	if err := repository.CreateService(ServiceInput{ID: "svc-1", GroupID: "g", Name: "S", AppDir: "/srv/s", Log: "/srv/s/app.log"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.UpsertFrontendServiceSetting("svc-1", "", false, "https://front.example.com"); err != nil {
		t.Fatal(err)
	}
	settings, err := repository.ListFrontendServiceSettings()
	if err != nil || settings["svc-1"].AccessURL != "https://front.example.com" || settings["svc-1"].Dir != "" {
		t.Fatalf("settings with access URL = %#v, %v", settings, err)
	}
	if _, err := repository.UpsertFrontendServiceSetting("svc-1", "", false); err != nil {
		t.Fatal(err)
	}
	settings, err = repository.ListFrontendServiceSettings()
	if err != nil || len(settings) != 0 {
		t.Fatalf("settings after clearing access URL = %#v, %v", settings, err)
	}
	if _, err := repository.UpsertFrontendServiceSetting("svc-1", "", false, "ftp://bad.example.com"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid service access URL error = %v, want ErrInvalidInput", err)
	}
}
