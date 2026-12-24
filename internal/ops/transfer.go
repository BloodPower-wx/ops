package ops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
)

type InventoryDocument struct {
	Format  string          `json:"format"`
	Version int             `json:"version"`
	Groups  []TransferGroup `json:"groups"`
}

type TransferGroup struct {
	GroupInput
	Services []TransferService `json:"services"`
}

type TransferService struct {
	ServiceInput
	LaunchArgs *LaunchArgs `json:"launchArgs,omitempty"`
}

type ImportConflict struct {
	Kind         string `json:"kind"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Reason       string `json:"reason"`
	ServiceCount int    `json:"serviceCount,omitempty"`
}

type ImportResult struct {
	Conflicts       []ImportConflict `json:"conflicts"`
	AddedGroups     int              `json:"addedGroups"`
	AddedServices   int              `json:"addedServices"`
	SkippedGroups   int              `json:"skippedGroups"`
	SkippedServices int              `json:"skippedServices"`
}

func (r *Repository) ExportInventory() (InventoryDocument, error) {
	inventory, err := r.Inventory()
	if err != nil {
		return InventoryDocument{}, err
	}
	doc := InventoryDocument{Format: "jar-ops-inventory", Version: 1, Groups: make([]TransferGroup, 0, len(inventory.Groups))}
	services := make(map[string]Service, len(inventory.Services))
	for _, service := range inventory.Services {
		services[service.ID] = service
	}
	for _, group := range inventory.Groups {
		exported := TransferGroup{GroupInput: GroupInput{ID: group.ID, Name: group.Name, StartMode: group.StartMode}, Services: make([]TransferService, 0, len(group.Services))}
		for _, id := range group.Services {
			service := services[id]
			exported.Services = append(exported.Services, TransferService{ServiceInput: ServiceInput{ID: service.ID, Name: service.Name, GroupID: group.ID, AppDir: service.AppDir, Script: service.Script, Log: service.Log, RotationMarker: service.RotationMarker, Port: service.Port, AccessURL: service.AccessURL}, LaunchArgs: service.LaunchArgs})
		}
		doc.Groups = append(doc.Groups, exported)
	}
	return doc, nil
}

func (doc *InventoryDocument) Validate() error {
	if doc.Format != "jar-ops-inventory" || doc.Version != 1 {
		return fmt.Errorf("%w: 不支持的 JSON 格式或版本", ErrInvalidInput)
	}
	if doc.Groups == nil {
		return fmt.Errorf("%w: 缺少 groups 数组", ErrInvalidInput)
	}
	groupIDs, serviceIDs := map[string]bool{}, map[string]bool{}
	for gi := range doc.Groups {
		group := &doc.Groups[gi]
		if groupIDs[group.ID] {
			return fmt.Errorf("%w: 业务组 ID %s 重复", ErrInvalidInput, group.ID)
		}
		groupIDs[group.ID] = true
		group.Name = strings.TrimSpace(group.Name)
		if group.StartMode == "" {
			group.StartMode = StartSequential
		}
		if err := validateGroupInput(group.GroupInput); err != nil {
			return fmt.Errorf("业务组 %s: %w", group.ID, err)
		}
		if group.Services == nil {
			return fmt.Errorf("%w: 业务组 %s 缺少 services 数组", ErrInvalidInput, group.ID)
		}
		for si := range group.Services {
			service := &group.Services[si]
			if serviceIDs[service.ID] {
				return fmt.Errorf("%w: 应用 ID %s 重复", ErrInvalidInput, service.ID)
			}
			serviceIDs[service.ID] = true
			if service.GroupID == "" {
				service.GroupID = group.ID
			}
			if service.GroupID != group.ID {
				return fmt.Errorf("%w: 应用 %s 所属业务组不一致", ErrInvalidInput, service.ID)
			}
			service.Name = strings.TrimSpace(service.Name)
			if err := validateServiceInput(service.ServiceInput); err != nil {
				return fmt.Errorf("应用 %s: %w", service.ID, err)
			}
			accessURL, err := cleanAccessURL(service.AccessURL)
			if err != nil {
				return fmt.Errorf("应用 %s: %w", service.ID, err)
			}
			service.AccessURL = accessURL
			if service.LaunchArgs != nil {
				if service.AppDir == "" {
					return fmt.Errorf("%w: 脚本管理应用 %s 不支持面板启动参数", ErrInvalidInput, service.ID)
				}
				if err := service.LaunchArgs.validate(); err != nil {
					return fmt.Errorf("应用 %s: %w", service.ID, err)
				}
			}
		}
	}
	return nil
}

// ImportInventory rechecks conflicts inside the same transaction as all inserts.
// Preview uses that transaction too and always rolls it back.
func (r *Repository) ImportInventory(doc InventoryDocument, preview bool) (ImportResult, error) {
	return r.ImportInventoryWithPolicy(doc, preview, false)
}

func (r *Repository) ImportInventoryWithPolicy(doc InventoryDocument, preview, skipConflicts bool) (ImportResult, error) {
	result := ImportResult{Conflicts: []ImportConflict{}}
	if err := doc.Validate(); err != nil {
		return result, err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	for _, group := range doc.Groups {
		var name, mode string
		err := tx.QueryRow("SELECT name,start_mode FROM groups WHERE id=?", group.ID).Scan(&name, &mode)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.Exec(`INSERT INTO groups(id,name,start_mode,sort_order) VALUES(?,?,?,(SELECT COALESCE(MAX(sort_order),-1)+1 FROM groups))`, group.ID, group.Name, group.StartMode); err != nil {
				return result, err
			}
			result.AddedGroups++
		case err != nil:
			return result, err
		case name != group.Name || mode != group.StartMode:
			result.Conflicts = append(result.Conflicts, ImportConflict{Kind: "group", ID: group.ID, Name: group.Name, Reason: "业务组名称或启动方式与已有登记不同，将跳过整组", ServiceCount: len(group.Services)})
			continue
		default:
			result.SkippedGroups++
		}
		for _, service := range group.Services {
			existing := TransferService{}
			var encoded string
			err := tx.QueryRow(`SELECT id,name,group_id,script,app_dir,log,rotation_marker,port,access_url,launch_args FROM services WHERE id=?`, service.ID).Scan(&existing.ID, &existing.Name, &existing.GroupID, &existing.Script, &existing.AppDir, &existing.Log, &existing.RotationMarker, &existing.Port, &existing.AccessURL, &encoded)
			if err == nil {
				if encoded != "" {
					if err := json.Unmarshal([]byte(encoded), &existing.LaunchArgs); err != nil {
						return result, err
					}
				}
				if !reflect.DeepEqual(existing, service) {
					result.Conflicts = append(result.Conflicts, ImportConflict{Kind: "service", ID: service.ID, Name: service.Name, Reason: "同 ID 应用的配置与已有登记不同"})
					continue
				}
				result.SkippedServices++
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return result, err
			}
			directory := service.AppDir
			if directory == "" {
				directory, _ = canonicalAppDir(filepath.Dir(service.Script))
			}
			if directory != "" {
				if err := checkDirectoryAvailable(tx, service.ID, directory, service.AppDir != ""); err != nil {
					if !errors.Is(err, ErrConflict) {
						return result, fmt.Errorf("应用 %s: %w", service.ID, err)
					}
					result.Conflicts = append(result.Conflicts, ImportConflict{Kind: "service", ID: service.ID, Name: service.Name, Reason: "应用目录已被其他应用登记"})
					continue
				}
			}
			encoded = ""
			if service.LaunchArgs != nil {
				data, err := json.Marshal(service.LaunchArgs)
				if err != nil {
					return result, err
				}
				encoded = string(data)
			}
			if _, err := tx.Exec(`INSERT INTO services(id,name,group_id,script,app_dir,log,rotation_marker,port,access_url,launch_args,sort_order) VALUES(?,?,?,?,?,?,?,?,?,?,(SELECT COALESCE(MAX(sort_order),-1)+1 FROM services WHERE group_id=?))`, service.ID, service.Name, group.ID, service.Script, service.AppDir, service.Log, service.RotationMarker, service.Port, service.AccessURL, encoded, group.ID); err != nil {
				return result, err
			}
			result.AddedServices++
		}
	}
	if preview {
		return result, nil
	}
	if len(result.Conflicts) > 0 && !skipConflicts {
		return result, fmt.Errorf("%w: 发现 %d 个冲突项，请查看预览并选择处理方式", ErrConflict, len(result.Conflicts))
	}
	return result, tx.Commit()
}
