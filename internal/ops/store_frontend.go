package ops

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// FrontendTarget 是手动登记的前端发布目录，独立于内置管理应用。
type FrontendTarget struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Dir       string    `json:"dir"`
	CreatedAt time.Time `json:"createdAt"`
}

type FrontendTargetInput struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
}

func validateFrontendTargetInput(input FrontendTargetInput) (FrontendTargetInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 64 {
		return input, fmt.Errorf("%w: 名称需为 1 到 64 个字符", ErrInvalidInput)
	}
	input.Dir = strings.TrimSpace(input.Dir)
	if !filepath.IsAbs(input.Dir) || strings.ContainsRune(input.Dir, 0) || input.Dir != filepath.Clean(input.Dir) || input.Dir == "/" {
		return input, fmt.Errorf("%w: 前端目录必须是规范的绝对路径", ErrInvalidInput)
	}
	return input, nil
}

func newFrontendTargetID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "ft_" + hex.EncodeToString(raw[:]), nil
}

func (r *Repository) CreateFrontendTarget(input FrontendTargetInput) (FrontendTarget, error) {
	input, err := validateFrontendTargetInput(input)
	if err != nil {
		return FrontendTarget{}, err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return FrontendTarget{}, fmt.Errorf("begin frontend target creation: %w", err)
	}
	defer tx.Rollback()
	var existing int
	if err := tx.QueryRow("SELECT COUNT(*) FROM frontend_targets WHERE dir = ?", input.Dir).Scan(&existing); err != nil {
		return FrontendTarget{}, fmt.Errorf("check frontend target dir: %w", err)
	}
	if existing > 0 {
		return FrontendTarget{}, fmt.Errorf("%w: 该前端目录已添加", ErrAlreadyExists)
	}
	id, err := newFrontendTargetID()
	if err != nil {
		return FrontendTarget{}, fmt.Errorf("generate frontend target id: %w", err)
	}
	now := time.Now().UTC()
	if _, err := tx.Exec("INSERT INTO frontend_targets(id, name, dir, created_at) VALUES(?, ?, ?, ?)", id, input.Name, input.Dir, now.UnixNano()); err != nil {
		return FrontendTarget{}, fmt.Errorf("insert frontend target: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return FrontendTarget{}, fmt.Errorf("commit frontend target creation: %w", err)
	}
	return FrontendTarget{ID: id, Name: input.Name, Dir: input.Dir, CreatedAt: now}, nil
}

func (r *Repository) ListFrontendTargets() ([]FrontendTarget, error) {
	rows, err := r.db.Query("SELECT id, name, dir, created_at FROM frontend_targets ORDER BY created_at, id")
	if err != nil {
		return nil, fmt.Errorf("read frontend targets: %w", err)
	}
	defer rows.Close()
	targets := make([]FrontendTarget, 0)
	for rows.Next() {
		var target FrontendTarget
		var createdAt int64
		if err := rows.Scan(&target.ID, &target.Name, &target.Dir, &createdAt); err != nil {
			return nil, fmt.Errorf("read frontend target: %w", err)
		}
		target.CreatedAt = time.Unix(0, createdAt).UTC()
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

func (r *Repository) FrontendTarget(id string) (FrontendTarget, error) {
	var target FrontendTarget
	var createdAt int64
	err := r.db.QueryRow("SELECT id, name, dir, created_at FROM frontend_targets WHERE id = ?", id).
		Scan(&target.ID, &target.Name, &target.Dir, &createdAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return FrontendTarget{}, ErrNotFound
		}
		return FrontendTarget{}, fmt.Errorf("read frontend target: %w", err)
	}
	target.CreatedAt = time.Unix(0, createdAt).UTC()
	return target, nil
}

func (r *Repository) DeleteFrontendTarget(id string) error {
	result, err := r.db.Exec("DELETE FROM frontend_targets WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete frontend target: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted frontend target: %w", err)
	}
	if count == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) UpdateFrontendTarget(id string, input FrontendTargetInput) (FrontendTarget, error) {
	input, err := validateFrontendTargetInput(input)
	if err != nil {
		return FrontendTarget{}, err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return FrontendTarget{}, fmt.Errorf("begin frontend target update: %w", err)
	}
	defer tx.Rollback()
	var createdAt int64
	if err := tx.QueryRow("SELECT created_at FROM frontend_targets WHERE id = ?", id).Scan(&createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return FrontendTarget{}, ErrNotFound
		}
		return FrontendTarget{}, fmt.Errorf("read frontend target before update: %w", err)
	}
	var existing int
	if err := tx.QueryRow("SELECT COUNT(*) FROM frontend_targets WHERE dir = ? AND id <> ?", input.Dir, id).Scan(&existing); err != nil {
		return FrontendTarget{}, fmt.Errorf("check frontend target dir conflict: %w", err)
	}
	if existing > 0 {
		return FrontendTarget{}, fmt.Errorf("%w: 该前端目录已添加", ErrAlreadyExists)
	}
	if _, err := tx.Exec("UPDATE frontend_targets SET name = ?, dir = ? WHERE id = ?", input.Name, input.Dir, id); err != nil {
		return FrontendTarget{}, fmt.Errorf("update frontend target: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return FrontendTarget{}, fmt.Errorf("commit frontend target update: %w", err)
	}
	return FrontendTarget{ID: id, Name: input.Name, Dir: input.Dir, CreatedAt: time.Unix(0, createdAt).UTC()}, nil
}

// FrontendServiceSetting 保存内置应用在前端发布页的个性化设置：
// dir 为空表示使用默认的 <appDir>/front/dist，hidden=true 表示被用户移出前端项目列表（不影响应用本身）。
type FrontendServiceSetting struct {
	ServiceID string    `json:"serviceId"`
	Dir       string    `json:"dir"`
	Hidden    bool      `json:"hidden"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (r *Repository) ListFrontendServiceSettings() (map[string]FrontendServiceSetting, error) {
	rows, err := r.db.Query("SELECT service_id, dir, hidden, updated_at FROM frontend_service_settings")
	if err != nil {
		return nil, fmt.Errorf("read frontend service settings: %w", err)
	}
	defer rows.Close()
	settings := make(map[string]FrontendServiceSetting)
	for rows.Next() {
		var item FrontendServiceSetting
		var hidden int
		var updatedAt int64
		if err := rows.Scan(&item.ServiceID, &item.Dir, &hidden, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan frontend service setting: %w", err)
		}
		item.Hidden = hidden != 0
		item.UpdatedAt = time.Unix(0, updatedAt).UTC()
		settings[item.ServiceID] = item
	}
	return settings, rows.Err()
}

func (r *Repository) UpsertFrontendServiceSetting(serviceID, dir string, hidden bool) (FrontendServiceSetting, error) {
	serviceID = strings.TrimSpace(serviceID)
	dir = strings.TrimSpace(dir)
	if serviceID == "" {
		return FrontendServiceSetting{}, fmt.Errorf("%w: service_id 不能为空", ErrInvalidInput)
	}
	if dir != "" && (!filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) || dir != filepath.Clean(dir) || dir == "/") {
		return FrontendServiceSetting{}, fmt.Errorf("%w: 前端目录必须是规范的绝对路径", ErrInvalidInput)
	}
	now := time.Now().UTC()
	if dir == "" && !hidden {
		// 默认目录且可见时删除配置行，保持表内无冗余状态。
		if _, err := r.db.Exec("DELETE FROM frontend_service_settings WHERE service_id = ?", serviceID); err != nil {
			return FrontendServiceSetting{}, fmt.Errorf("reset frontend service setting: %w", err)
		}
		return FrontendServiceSetting{ServiceID: serviceID, UpdatedAt: now}, nil
	}
	hiddenInt := 0
	if hidden {
		hiddenInt = 1
	}
	_, err := r.db.Exec(`INSERT INTO frontend_service_settings(service_id, dir, hidden, updated_at) VALUES(?, ?, ?, ?)
		ON CONFLICT(service_id) DO UPDATE SET dir=excluded.dir, hidden=excluded.hidden, updated_at=excluded.updated_at`,
		serviceID, dir, hiddenInt, now.UnixNano())
	if err != nil {
		return FrontendServiceSetting{}, fmt.Errorf("upsert frontend service setting: %w", err)
	}
	return FrontendServiceSetting{ServiceID: serviceID, Dir: dir, Hidden: hidden, UpdatedAt: now}, nil
}
