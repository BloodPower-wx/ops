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
