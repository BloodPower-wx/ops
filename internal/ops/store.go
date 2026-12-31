package ops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

var (
	ErrAlreadyExists = errors.New("group or service already exists")
	ErrGroupNotEmpty = errors.New("group has services")
	ErrInvalidInput  = errors.New("invalid inventory input")
)

type GroupInput struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	StartMode string `json:"startMode"`
}

type GroupSettings struct {
	StartMode  string   `json:"startMode"`
	ServiceIDs []string `json:"serviceIds"`
}

type ServiceInput struct {
	ID             string `json:"id"`
	GroupID        string `json:"groupId"`
	Name           string `json:"name"`
	Script         string `json:"script"`
	AppDir         string `json:"appDir"`
	Log            string `json:"log"`
	RotationMarker string `json:"rotationMarker"`
	Port           string `json:"port"`
	AccessURL      string `json:"accessUrl"`
}

type ServiceUpdate struct {
	Name           string `json:"name"`
	GroupID        string `json:"groupId"`
	AppDir         string `json:"appDir"`
	Log            string `json:"log"`
	RotationMarker string `json:"rotationMarker"`
	Port           string `json:"port"`
	AccessURL      string `json:"accessUrl"`
}

type LogSettings struct {
	Log            string `json:"log"`
	RotationMarker string `json:"rotationMarker"`
}

type Repository struct {
	db *sql.DB
}

func OpenRepository(path string) (*Repository, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, '\x00') {
		return nil, fmt.Errorf("database path must be absolute")
	}
	path = filepath.Clean(path)
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		return nil, fmt.Errorf("inspect database directory: %w", err)
	}
	if !directoryInfo.IsDir() || directoryInfo.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("database directory must not be writable by group or others")
	}
	pathInfo, err := os.Lstat(path)
	if err == nil && !pathInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("database path must be a regular file, not a symlink or special file")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect database path: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create database file: %w", err)
	}
	openedInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect opened database file: %w", err)
	}
	pathInfo, err = os.Lstat(path)
	if err != nil || !pathInfo.Mode().IsRegular() || !os.SameFile(openedInfo, pathInfo) {
		_ = file.Close()
		if err != nil {
			return nil, fmt.Errorf("inspect database path after open: %w", err)
		}
		return nil, fmt.Errorf("database path changed during open")
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure database file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close database file: %w", err)
	}
	fileURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
	db, err := sql.Open("sqlite", fileURL+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open SQLite database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect to SQLite database: %w", err)
	}
	repository := &Repository{db: db}
	if err := repository.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return repository, nil
}

func (r *Repository) Close() error {
	return r.db.Close()
}

func (r *Repository) migrate() error {
	var version int
	if err := r.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read SQLite schema version: %w", err)
	}
	if version > 11 {
		return fmt.Errorf("database schema version %d is newer than supported version 11", version)
	}
	if version == 11 {
		return nil
	}
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin database migration: %w", err)
	}
	defer tx.Rollback()
	var statements []string
	if version == 0 {
		statements = append(statements,
			`CREATE TABLE groups (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			sort_order INTEGER NOT NULL UNIQUE CHECK (sort_order >= 0)
		)`,
			`CREATE TABLE services (
			id TEXT PRIMARY KEY,
			group_id TEXT NOT NULL REFERENCES groups(id) ON DELETE RESTRICT,
			name TEXT NOT NULL,
			script TEXT NOT NULL,
			log TEXT NOT NULL,
			rotation_marker TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL CHECK (sort_order >= 0),
			UNIQUE (group_id, sort_order)
		)`,
			`CREATE INDEX services_group_order ON services(group_id, sort_order)`,
		)
	}
	if version < 2 {
		statements = append(statements,
			`ALTER TABLE services ADD COLUMN app_dir TEXT NOT NULL DEFAULT ''`,
			`CREATE UNIQUE INDEX services_builtin_directory ON services(app_dir) WHERE app_dir <> ''`,
		)
	}
	if version < 3 {
		statements = append(statements,
			`ALTER TABLE groups ADD COLUMN start_mode TEXT NOT NULL DEFAULT 'sequential' CHECK (start_mode IN ('sequential', 'parallel'))`,
			`ALTER TABLE services ADD COLUMN launch_args TEXT NOT NULL DEFAULT ''`,
		)
	}
	if version < 4 {
		statements = append(statements,
			`CREATE TABLE jobs (id TEXT PRIMARY KEY, status TEXT NOT NULL, created_at INTEGER NOT NULL, snapshot TEXT NOT NULL)`,
			`CREATE INDEX jobs_created_at ON jobs(created_at DESC)`,
		)
	}
	if version < 5 {
		statements = append(statements, `CREATE TABLE tcp_monitors (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			address TEXT NOT NULL UNIQUE,
			interval_seconds INTEGER NOT NULL CHECK (interval_seconds BETWEEN 15 AND 9223372036),
			enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1))
		)`)
	}
	if version < 7 {
		statements = append(statements,
			`ALTER TABLE services ADD COLUMN port TEXT NOT NULL DEFAULT ''`,
			`CREATE TABLE jar_launches (
				service_id TEXT PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
				app_dir TEXT NOT NULL,
				path TEXT NOT NULL,
				sha256 TEXT NOT NULL,
				confirmed_at INTEGER NOT NULL,
				pid INTEGER NOT NULL,
				process_identity TEXT NOT NULL
			)`,
		)
	}
	if version < 8 {
		statements = append(statements, `ALTER TABLE services ADD COLUMN access_url TEXT NOT NULL DEFAULT ''`)
	}
	if version < 9 {
		statements = append(statements, `CREATE TABLE frontend_targets (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			dir TEXT NOT NULL UNIQUE,
			created_at INTEGER NOT NULL
		)`)
	}
	if version < 10 {
		statements = append(statements, `CREATE TABLE frontend_service_settings (
			service_id TEXT PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
			dir TEXT NOT NULL DEFAULT '',
			hidden INTEGER NOT NULL DEFAULT 0 CHECK (hidden IN (0, 1)),
			updated_at INTEGER NOT NULL
		)`)
	}
	if version < 11 {
		statements = append(statements,
			`ALTER TABLE frontend_targets ADD COLUMN access_url TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE frontend_service_settings ADD COLUMN access_url TEXT NOT NULL DEFAULT ''`,
		)
	}
	statements = append(statements, `PRAGMA user_version = 11`)
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("apply database migration: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit database migration: %w", err)
	}
	return nil
}

func (r *Repository) Inventory() (Config, error) {
	groups := make([]Group, 0)
	groupIndex := make(map[string]int)
	groupRows, err := r.db.Query("SELECT id, name, start_mode FROM groups ORDER BY sort_order, id")
	if err != nil {
		return Config{}, fmt.Errorf("read groups: %w", err)
	}
	for groupRows.Next() {
		var group Group
		if err := groupRows.Scan(&group.ID, &group.Name, &group.StartMode); err != nil {
			_ = groupRows.Close()
			return Config{}, fmt.Errorf("read group: %w", err)
		}
		group.Services = make([]string, 0)
		groupIndex[group.ID] = len(groups)
		groups = append(groups, group)
	}
	if err := groupRows.Err(); err != nil {
		_ = groupRows.Close()
		return Config{}, fmt.Errorf("iterate groups: %w", err)
	}
	if err := groupRows.Close(); err != nil {
		return Config{}, fmt.Errorf("close group query: %w", err)
	}

	services := make([]Service, 0)
	serviceRows, err := r.db.Query(`SELECT s.id, s.group_id, s.name, s.script, s.app_dir, s.log, s.rotation_marker, s.port, s.access_url, s.launch_args
		FROM services s JOIN groups g ON g.id = s.group_id
		ORDER BY g.sort_order, s.sort_order, s.id`)
	if err != nil {
		return Config{}, fmt.Errorf("read services: %w", err)
	}
	for serviceRows.Next() {
		var service Service
		var launchArgs string
		if err := serviceRows.Scan(&service.ID, &service.GroupID, &service.Name, &service.Script, &service.AppDir, &service.Log, &service.RotationMarker, &service.Port, &service.AccessURL, &launchArgs); err != nil {
			_ = serviceRows.Close()
			return Config{}, fmt.Errorf("read service: %w", err)
		}
		if launchArgs != "" {
			if err := json.Unmarshal([]byte(launchArgs), &service.LaunchArgs); err != nil {
				_ = serviceRows.Close()
				return Config{}, fmt.Errorf("read launch arguments for service %q: %w", service.ID, err)
			}
		}
		index, ok := groupIndex[service.GroupID]
		if !ok {
			_ = serviceRows.Close()
			return Config{}, fmt.Errorf("service %q references unknown group %q", service.ID, service.GroupID)
		}
		groups[index].Services = append(groups[index].Services, service.ID)
		services = append(services, service)
	}
	if err := serviceRows.Err(); err != nil {
		_ = serviceRows.Close()
		return Config{}, fmt.Errorf("iterate services: %w", err)
	}
	if err := serviceRows.Close(); err != nil {
		return Config{}, fmt.Errorf("close service query: %w", err)
	}
	return Config{Groups: groups, Services: services}, nil
}

func (r *Repository) SetLaunchArgs(id string, args *LaunchArgs) error {
	value := ""
	if args != nil {
		if err := args.validate(); err != nil {
			return err
		}
		encoded, err := json.Marshal(args)
		if err != nil {
			return fmt.Errorf("encode launch arguments: %w", err)
		}
		value = string(encoded)
	}
	result, err := r.db.Exec("UPDATE services SET launch_args = ? WHERE id = ? AND app_dir <> ''", value, id)
	if err != nil {
		return fmt.Errorf("save launch arguments: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check saved launch arguments: %w", err)
	}
	if updated != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) CreateGroup(input GroupInput) error {
	if input.StartMode == "" {
		input.StartMode = StartSequential
	}
	if err := validateGroupInput(input); err != nil {
		return err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin group creation: %w", err)
	}
	defer tx.Rollback()
	var existing int
	if err := tx.QueryRow("SELECT COUNT(*) FROM groups WHERE id = ?", input.ID).Scan(&existing); err != nil {
		return fmt.Errorf("check group id: %w", err)
	}
	if existing > 0 {
		return ErrAlreadyExists
	}
	var order int
	if err := tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) + 1 FROM groups").Scan(&order); err != nil {
		return fmt.Errorf("allocate group order: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO groups(id, name, sort_order, start_mode) VALUES(?, ?, ?, ?)", input.ID, strings.TrimSpace(input.Name), order, input.StartMode); err != nil {
		return fmt.Errorf("insert group: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit group creation: %w", err)
	}
	return nil
}

func (r *Repository) UpdateGroupSettings(id string, settings GroupSettings) error {
	if err := validateStartMode(settings.StartMode); err != nil {
		return err
	}
	if settings.ServiceIDs == nil {
		return fmt.Errorf("%w: 请提交完整的组内应用列表", ErrInvalidInput)
	}
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin group settings update: %w", err)
	}
	defer tx.Rollback()
	var count, offset int64
	err = tx.QueryRow(`SELECT COUNT(s.id), COALESCE(MAX(s.sort_order), -1) + 1
		FROM groups g LEFT JOIN services s ON s.group_id = g.id WHERE g.id = ? GROUP BY g.id`, id).Scan(&count, &offset)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read group order: %w", err)
	}
	invalidOrder := fmt.Errorf("%w: 应用列表与当前组成员不一致，请重新打开组设置", ErrConflict)
	if count != int64(len(settings.ServiceIDs)) {
		return invalidOrder
	}
	// Move old positions out of the way so swaps cannot violate the unique index.
	if _, err := tx.Exec("UPDATE services SET sort_order = sort_order + ? WHERE group_id = ?", offset, id); err != nil {
		return fmt.Errorf("stage group order: %w", err)
	}
	for index, serviceID := range settings.ServiceIDs {
		result, err := tx.Exec("UPDATE services SET sort_order = ? WHERE group_id = ? AND id = ? AND sort_order >= ?", index, id, serviceID, offset)
		if err != nil {
			return fmt.Errorf("update service order: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check updated service order: %w", err)
		}
		if changed != 1 {
			return invalidOrder
		}
	}
	if _, err := tx.Exec("UPDATE groups SET start_mode = ? WHERE id = ?", settings.StartMode, id); err != nil {
		return fmt.Errorf("update group start mode: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit group settings: %w", err)
	}
	return nil
}

func (r *Repository) DeleteGroup(id string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin group deletion: %w", err)
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow("SELECT COUNT(*) FROM groups WHERE id = ?", id).Scan(&exists); err != nil {
		return fmt.Errorf("check group: %w", err)
	}
	if exists == 0 {
		return ErrNotFound
	}
	var count int
	if err := tx.QueryRow("SELECT COUNT(*) FROM services WHERE group_id = ?", id).Scan(&count); err != nil {
		return fmt.Errorf("check group members: %w", err)
	}
	if count != 0 {
		return ErrGroupNotEmpty
	}
	if _, err := tx.Exec("DELETE FROM groups WHERE id = ?", id); err != nil {
		return fmt.Errorf("delete group: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit group deletion: %w", err)
	}
	return nil
}

func (r *Repository) CreateService(input ServiceInput) error {
	if err := validateServiceInput(input); err != nil {
		return err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin service creation: %w", err)
	}
	defer tx.Rollback()
	var existing int
	if err := tx.QueryRow("SELECT COUNT(*) FROM services WHERE id = ?", input.ID).Scan(&existing); err != nil {
		return fmt.Errorf("check service id: %w", err)
	}
	if existing > 0 {
		return ErrAlreadyExists
	}
	var groupExists int
	if err := tx.QueryRow("SELECT COUNT(*) FROM groups WHERE id = ?", input.GroupID).Scan(&groupExists); err != nil {
		return fmt.Errorf("check service group: %w", err)
	}
	if groupExists == 0 {
		return ErrNotFound
	}
	directory := input.AppDir
	if input.Script != "" {
		directory, _ = canonicalAppDir(filepath.Dir(input.Script))
	}
	if directory != "" {
		if err := checkDirectoryAvailable(tx, input.ID, directory, input.AppDir != ""); err != nil {
			return err
		}
	}
	var order int
	if err := tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) + 1 FROM services WHERE group_id = ?", input.GroupID).Scan(&order); err != nil {
		return fmt.Errorf("allocate service order: %w", err)
	}
	accessURL, err := cleanAccessURL(input.AccessURL)
	if err != nil {
		return err
	}
	input.AccessURL = accessURL
	_, err = tx.Exec(`INSERT INTO services(id, group_id, name, script, app_dir, log, rotation_marker, port, access_url, sort_order)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, input.ID, input.GroupID, strings.TrimSpace(input.Name), input.Script, input.AppDir, filepath.Clean(input.Log), cleanOptional(input.RotationMarker), input.Port, accessURL, order)
	if err != nil {
		return fmt.Errorf("insert service: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit service creation: %w", err)
	}
	return nil
}

func (r *Repository) UpdateService(id string, input ServiceUpdate) error {
	if !identifierPattern.MatchString(input.GroupID) {
		return fmt.Errorf("%w: groupId is invalid", ErrInvalidInput)
	}
	if strings.TrimSpace(input.Name) == "" || utf8.RuneCountInString(strings.TrimSpace(input.Name)) > 128 {
		return fmt.Errorf("%w: service name must contain 1 to 128 characters", ErrInvalidInput)
	}
	if input.Port != "" && !validPortNumber(input.Port) {
		return fmt.Errorf("%w: 端口需为 1-65535 的数字", ErrInvalidInput)
	}
	if err := validateLogSettings(LogSettings{Log: input.Log, RotationMarker: input.RotationMarker}); err != nil {
		return err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin service update: %w", err)
	}
	defer tx.Rollback()
	var groupID, appDir string
	err = tx.QueryRow(`SELECT group_id, app_dir FROM services WHERE id = ?`, id).Scan(&groupID, &appDir)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read service: %w", err)
	}
	if appDir != "" {
		if !cleanAbsolutePath(input.AppDir) {
			return fmt.Errorf("%w: 请填写应用目录的绝对路径", ErrInvalidInput)
		}
		if resolved, err := canonicalAppDir(input.AppDir); err == nil {
			input.AppDir = resolved
		}
		if err := checkDirectoryAvailable(tx, id, input.AppDir, true); err != nil {
			return err
		}
	} else {
		input.AppDir = ""
	}
	var groupExists int
	if err := tx.QueryRow("SELECT COUNT(*) FROM groups WHERE id = ?", input.GroupID).Scan(&groupExists); err != nil {
		return fmt.Errorf("check service group: %w", err)
	}
	if groupExists == 0 {
		return ErrNotFound
	}
	name := strings.TrimSpace(input.Name)
	logPath := filepath.Clean(input.Log)
	rotationMarker := cleanOptional(input.RotationMarker)
	accessURL, err := cleanAccessURL(input.AccessURL)
	if err != nil {
		return err
	}
	if groupID != input.GroupID {
		var order int
		if err := tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) + 1 FROM services WHERE group_id = ?", input.GroupID).Scan(&order); err != nil {
			return fmt.Errorf("allocate service order: %w", err)
		}
		_, err = tx.Exec(`UPDATE services SET group_id = ?, sort_order = ?, name = ?, app_dir = ?, log = ?, rotation_marker = ?, port = ?, access_url = ? WHERE id = ?`,
			input.GroupID, order, name, input.AppDir, logPath, rotationMarker, input.Port, accessURL, id)
	} else {
		_, err = tx.Exec(`UPDATE services SET name = ?, app_dir = ?, log = ?, rotation_marker = ?, port = ?, access_url = ? WHERE id = ?`,
			name, input.AppDir, logPath, rotationMarker, input.Port, accessURL, id)
	}
	if err != nil {
		return fmt.Errorf("update service: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit service update: %w", err)
	}
	return nil
}

func (r *Repository) SetLogSettings(id string, settings LogSettings) error {
	if err := validateLogSettings(settings); err != nil {
		return err
	}
	result, err := r.db.Exec("UPDATE services SET log = ?, rotation_marker = ? WHERE id = ?", settings.Log, settings.RotationMarker, id)
	if err != nil {
		return fmt.Errorf("save log settings: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check saved log settings: %w", err)
	}
	if changed == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) SwitchServiceToBuiltin(old Service, appDir string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkDirectoryAvailable(tx, old.ID, appDir, true); err != nil {
		return err
	}
	result, err := tx.Exec(`UPDATE services SET app_dir = ?, script = ''
		WHERE id = ? AND app_dir = '' AND script = ?`, appDir, old.ID, old.Script)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("%w: 应用登记已发生变化", ErrConflict)
	}
	return tx.Commit()
}

func checkDirectoryAvailable(tx *sql.Tx, id, appDir string, includeLegacy bool) error {
	rows, err := tx.Query(`SELECT script, app_dir FROM services WHERE id <> ? AND (app_dir <> '' OR ?)`, id, includeLegacy)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var script, directory string
		if err := rows.Scan(&script, &directory); err != nil {
			return err
		}
		if directory == "" {
			directory, _ = canonicalAppDir(filepath.Dir(script))
		}
		if directory == appDir {
			return fmt.Errorf("%w: 该应用目录已登记", ErrConflict)
		}
	}
	return rows.Err()
}

func (r *Repository) DeleteService(id string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin service deletion: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.Exec("DELETE FROM services WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete service: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted service: %w", err)
	}
	if count == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit service deletion: %w", err)
	}
	return nil
}

func validateGroupInput(input GroupInput) error {
	if !identifierPattern.MatchString(input.ID) {
		return fmt.Errorf("%w: group id is invalid", ErrInvalidInput)
	}
	if strings.TrimSpace(input.Name) == "" || utf8.RuneCountInString(strings.TrimSpace(input.Name)) > 128 {
		return fmt.Errorf("%w: group name must contain 1 to 128 characters", ErrInvalidInput)
	}
	return validateStartMode(input.StartMode)
}

func validateStartMode(mode string) error {
	if mode != StartSequential && mode != StartParallel {
		return fmt.Errorf("%w: 启动方式必须为顺序启动或同时启动", ErrInvalidInput)
	}
	return nil
}

func validateServiceInput(input ServiceInput) error {
	if !identifierPattern.MatchString(input.ID) {
		return fmt.Errorf("%w: service id is invalid", ErrInvalidInput)
	}
	if !identifierPattern.MatchString(input.GroupID) {
		return fmt.Errorf("%w: groupId is invalid", ErrInvalidInput)
	}
	if strings.TrimSpace(input.Name) == "" || utf8.RuneCountInString(strings.TrimSpace(input.Name)) > 128 {
		return fmt.Errorf("%w: service name must contain 1 to 128 characters", ErrInvalidInput)
	}
	if (input.Script == "") == (input.AppDir == "") {
		return fmt.Errorf("%w: 请在应用目录和脚本路径中只填写一项", ErrInvalidInput)
	}
	path, key := input.AppDir, "appDir"
	if input.Script != "" {
		path, key = input.Script, "script"
	}
	if !cleanAbsolutePath(path) {
		return fmt.Errorf("%w: service %s path must be a clean absolute path", ErrInvalidInput, key)
	}
	if input.Script != "" && filepath.Base(input.Script) != "app.sh" {
		return fmt.Errorf("%w: service script must point to app.sh", ErrInvalidInput)
	}
	if input.Port != "" && !validPortNumber(input.Port) {
		return fmt.Errorf("%w: 端口需为 1-65535 的数字", ErrInvalidInput)
	}
	if _, err := cleanAccessURL(input.AccessURL); err != nil {
		return err
	}
	return validateLogSettings(LogSettings{Log: input.Log, RotationMarker: input.RotationMarker})
}

// CleanAccessURL trims and validates an optional browser-accessible link.
// Only http(s) URLs with a host and no embedded credentials are accepted.
func CleanAccessURL(value string) (string, error) {
	return cleanAccessURL(value)
}

func cleanAccessURL(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 2048 || strings.ContainsAny(trimmed, "\r\n\t") {
		return "", fmt.Errorf("%w: 访问地址过长或包含非法字符", ErrInvalidInput)
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return "", fmt.Errorf("%w: 访问地址需为 http:// 或 https:// 开头的有效链接", ErrInvalidInput)
	}
	return trimmed, nil
}

func validateLogSettings(settings LogSettings) error {
	if !cleanAbsolutePath(settings.Log) {
		return fmt.Errorf("%w: 请填写日志文件的绝对路径", ErrInvalidInput)
	}
	if settings.RotationMarker != "" && !cleanAbsolutePath(settings.RotationMarker) {
		return fmt.Errorf("%w: 轮转标记需要填写绝对路径", ErrInvalidInput)
	}
	return nil
}

func cleanAbsolutePath(path string) bool {
	return netIsAbsPath(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, '\x00')
}

func cleanOptional(path string) string {
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}
