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
