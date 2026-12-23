package ops

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestInventoryTransferRoundTripAndIdempotence(t *testing.T) {
	source, err := OpenRepository(filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.CreateGroup(GroupInput{ID: "g", Name: "Group", StartMode: StartParallel})
	for _, id := range []string{"second", "first"} {
		if err := source.CreateService(ServiceInput{ID: id, Name: id, GroupID: "g", AppDir: "/srv/" + id, Log: "/srv/" + id + "/app.log"}); err != nil {
			t.Fatal(err)
		}
	}
	source.SetLaunchArgs("second", &LaunchArgs{JVMArgs: []string{"-Xmx512m"}, AppArgs: []string{"--label=two words"}})
	doc, err := source.ExportInventory()
	if err != nil {
		t.Fatal(err)
	}
	dest, err := OpenRepository(filepath.Join(t.TempDir(), "dest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	result, err := dest.ImportInventory(doc, true)
	if err != nil || result.AddedServices != 2 {
		t.Fatalf("preview %#v %v", result, err)
	}
	before, _ := dest.Inventory()
	if len(before.Groups) != 0 {
		t.Fatal("preview wrote inventory")
	}
	if _, err := dest.ImportInventory(doc, false); err != nil {
		t.Fatal(err)
	}
	exported, err := dest.ExportInventory()
	if err != nil || !reflect.DeepEqual(doc, exported) {
		t.Fatalf("round trip %#v %v", exported, err)
	}
	result, err = dest.ImportInventory(doc, false)
	if err != nil || result.SkippedServices != 2 || result.AddedServices != 0 {
		t.Fatalf("repeat %#v %v", result, err)
	}
}

func TestInventoryImportRollsBackWhenLaterEntryConflicts(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	repo.CreateGroup(GroupInput{ID: "g", Name: "Original"})
	doc := InventoryDocument{Format: "jar-ops-inventory", Version: 1, Groups: []TransferGroup{
		{GroupInput: GroupInput{ID: "new", Name: "New", StartMode: StartSequential}, Services: []TransferService{}},
		{GroupInput: GroupInput{ID: "g", Name: "Changed", StartMode: StartSequential}, Services: []TransferService{}},
	}}
	if _, err := repo.ImportInventory(doc, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("error %v", err)
	}
	inventory, _ := repo.Inventory()
	if len(inventory.Groups) != 1 {
		t.Fatal("partial import")
	}
}

func TestInventoryImportRejectsDuplicateIDsAndUnknownVersion(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	doc := InventoryDocument{Format: "jar-ops-inventory", Version: 99, Groups: []TransferGroup{}}
	if _, err := repo.ImportInventory(doc, false); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("version error %v", err)
	}
	doc.Version = 1
	group := TransferGroup{GroupInput: GroupInput{ID: "g", Name: "Group", StartMode: StartSequential}, Services: []TransferService{}}
	doc.Groups = []TransferGroup{group, group}
	if _, err := repo.ImportInventory(doc, false); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("duplicate error %v", err)
	}
}

func TestInventoryImportRechecksAfterPreviewAndRollsBackServices(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	service := TransferService{ServiceInput: ServiceInput{ID: "svc", Name: "Service", GroupID: "g", AppDir: "/srv/service", Log: "/srv/service/app.log"}}
	doc := InventoryDocument{Format: "jar-ops-inventory", Version: 1, Groups: []TransferGroup{{GroupInput: GroupInput{ID: "g", Name: "Group", StartMode: StartSequential}, Services: []TransferService{service}}}}
	if _, err := repo.ImportInventory(doc, true); err != nil {
		t.Fatal(err)
	}
	repo.CreateGroup(GroupInput{ID: "g", Name: "Changed"})
	if _, err := repo.ImportInventory(doc, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale preview error %v", err)
	}
	doc.Groups[0].Name = "Changed"
	duplicate := service
	duplicate.ID = "other"
	doc.Groups[0].Services = append(doc.Groups[0].Services, duplicate)
	if _, err := repo.ImportInventory(doc, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("directory conflict %v", err)
	}
	inventory, _ := repo.Inventory()
	if len(inventory.Services) != 0 {
		t.Fatal("earlier service was partially imported")
	}
	doc.Groups[0].Services = []TransferService{service}
	repo.CreateService(ServiceInput{ID: "existing", GroupID: "g", Name: "Existing", AppDir: "/srv/existing", Log: "/srv/existing/app.log"})
	if _, err := repo.ImportInventory(doc, false); err != nil {
		t.Fatal(err)
	}
	inventory, _ = repo.Inventory()
	if !reflect.DeepEqual(inventory.Groups[0].Services, []string{"existing", "svc"}) {
		t.Fatalf("append order %v", inventory.Groups[0].Services)
	}
}

func TestInventoryImportListsConflictsAndOptionallySkipsThem(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	repo.CreateGroup(GroupInput{ID: "g", Name: "Original"})
	doc := InventoryDocument{Format: "jar-ops-inventory", Version: 1, Groups: []TransferGroup{
		{GroupInput: GroupInput{ID: "g", Name: "Changed", StartMode: StartSequential}, Services: []TransferService{}},
		{GroupInput: GroupInput{ID: "new", Name: "New", StartMode: StartSequential}, Services: []TransferService{}},
	}}
	preview, err := repo.ImportInventory(doc, true)
	if err != nil || len(preview.Conflicts) != 1 || preview.AddedGroups != 1 {
		t.Fatalf("preview %#v %v", preview, err)
	}
	if _, err := repo.ImportInventory(doc, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("strict error %v", err)
	}
	result, err := repo.ImportInventoryWithPolicy(doc, false, true)
	if err != nil || len(result.Conflicts) != 1 || result.AddedGroups != 1 {
		t.Fatalf("skip %#v %v", result, err)
	}
	inventory, _ := repo.Inventory()
	if len(inventory.Groups) != 2 || inventory.Groups[0].Name != "Original" {
		t.Fatalf("inventory %#v", inventory)
	}
}

func TestInventoryImportSkipsOnlyConflictingService(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	repo.CreateGroup(GroupInput{ID: "g", Name: "Group"})
	repo.CreateService(ServiceInput{ID: "old", GroupID: "g", Name: "Original", AppDir: "/srv/old", Log: "/srv/old/app.log"})
	doc, err := repo.ExportInventory()
	if err != nil {
		t.Fatal(err)
	}
	doc.Groups[0].Services[0].Name = "Changed"
	doc.Groups[0].Services = append(doc.Groups[0].Services, TransferService{ServiceInput: ServiceInput{ID: "new", GroupID: "g", Name: "New", AppDir: "/srv/new", Log: "/srv/new/app.log"}})
	preview, err := repo.ImportInventory(doc, true)
	if err != nil || len(preview.Conflicts) != 1 || preview.AddedServices != 1 {
		t.Fatalf("preview %#v %v", preview, err)
	}
	if _, err := repo.ImportInventory(doc, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("strict error %v", err)
	}
	result, err := repo.ImportInventoryWithPolicy(doc, false, true)
	if err != nil || result.AddedServices != 1 {
		t.Fatalf("skip %#v %v", result, err)
	}
	inventory, _ := repo.Inventory()
	if len(inventory.Services) != 2 || inventory.Services[0].Name != "Original" {
		t.Fatalf("inventory %#v", inventory)
	}
}
