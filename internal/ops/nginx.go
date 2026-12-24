package ops

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	maxNginxFileBytes   = 1 << 20
	maxNginxBackups     = 10
	nginxTestTimeout    = 10 * time.Second
	nginxActionTimeout  = 15 * time.Second
	nginxRestartLimit   = 30 * time.Second
	nginxQuitWaitLimit  = 12 * time.Second
	nginxQuitPollPeriod = 150 * time.Millisecond
)

var (
	// ErrNginxDisabled 表示配置里没有启用 nginx 管理。
	ErrNginxDisabled = errors.New("nginx 管理未启用")
	// ErrNginxPath 表示请求的配置文件不在可管理范围内。
	ErrNginxPath = errors.New("配置文件路径不受支持")
	// ErrNginxChanged 表示文件在编辑期间被外部修改。
	ErrNginxChanged = errors.New("配置文件已变化")
	// ErrNginxContent 表示保存内容过大或不是 UTF-8 文本。
	ErrNginxContent = errors.New("配置文件内容不受支持")
	// ErrNginxNotTested 表示当前配置还没有通过 nginx -t。
	ErrNginxNotTested = errors.New("请先测试配置，通过后再执行操作")
	// ErrNginxStale 表示测试通过后配置又发生了变化。
	ErrNginxStale = errors.New("配置文件在测试后已发生变化，请重新测试")
	// ErrNginxNotReady 表示没有找到可用的 nginx 或主配置。
	ErrNginxNotReady = errors.New("nginx 环境未就绪")
)

// NginxConfig 是 config.yaml 里的 nginx 段。字段留空表示自动探测。
type NginxConfig struct {
	Enabled bool   `yaml:"enabled"`
	Bin     string `yaml:"bin"`
	Conf    string `yaml:"conf"`
	Service string `yaml:"service"`
}

func (cfg *NginxConfig) normalize() {
	cfg.Bin = strings.TrimSpace(cfg.Bin)
	cfg.Conf = strings.TrimSpace(cfg.Conf)
	cfg.Service = strings.TrimSpace(cfg.Service)
}

var nginxServiceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]*$`)

func validateNginxConfig(cfg NginxConfig) error {
	for name, value := range map[string]string{"nginx.bin": cfg.Bin, "nginx.conf": cfg.Conf, "nginx.service": cfg.Service} {
		if strings.ContainsRune(value, 0) || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("%s contains an invalid character", name)
		}
	}
	if cfg.Conf != "" && !filepath.IsAbs(cfg.Conf) {
		return fmt.Errorf("nginx.conf must be an absolute path")
	}
	// service 会作为参数传给 systemctl；禁止以 - 开头或包含空白/控制符，避免被解析成选项。
	if cfg.Service != "" && !nginxServiceNamePattern.MatchString(cfg.Service) {
		return fmt.Errorf("nginx.service must be a valid systemd unit name")
	}
	return nil
}

// NginxTestError 是 nginx -t 输出里解析出来的一条错误。
type NginxTestError struct {
	Level   string `json:"level"`
	Message string `json:"message"`
	File    string `json:"file,omitempty"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Managed bool   `json:"managed"`
}

// NginxTestResult 记录最近一次配置测试的结果和当时的配置指纹。
type NginxTestResult struct {
	Passed      bool             `json:"passed"`
	At          string           `json:"at"`
	Output      string           `json:"output"`
	Errors      []NginxTestError `json:"errors"`
	Stale       bool             `json:"stale"`
	Fingerprint string           `json:"-"`
}

// NginxStatus 是配置页顶部的环境信息。
type NginxStatus struct {
	Enabled     bool             `json:"enabled"`
	Ready       bool             `json:"ready"`
	Problem     string           `json:"problem,omitempty"`
	Bin         string           `json:"bin,omitempty"`
	BinSource   string           `json:"binSource,omitempty"`
	Version     string           `json:"version,omitempty"`
	Conf        string           `json:"conf,omitempty"`
	ConfSource  string           `json:"confSource,omitempty"`
	ConfDir     string           `json:"confDir,omitempty"`
	Writable    bool             `json:"writable"`
	WritableErr string           `json:"writableError,omitempty"`
	Service     string           `json:"service,omitempty"`
	RestartMode string           `json:"restartMode,omitempty"`
	Running     *bool            `json:"running,omitempty"`
	Reloadable  bool             `json:"reloadable"`
	LastTest    *NginxTestResult `json:"lastTest,omitempty"`
	// PendingApply 表示当前磁盘配置与最近一次成功 reload/restart 的配置不一致；nil 表示面板内尚未确认过生效状态。
	PendingApply *bool `json:"pendingApply,omitempty"`
}

// NginxLoadedFiles 是通过 nginx -T 解析出的当前实际加载的配置文件绝对路径列表。
type NginxLoadedFiles struct {
	Available bool     `json:"available"`
	Files     []string `json:"files"`
	Problem   string   `json:"problem,omitempty"`
}

// NginxSearchHit 是跨文件内容搜索命中的一行。
type NginxSearchHit struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// NginxSearchResult 是跨文件内容搜索结果。
type NginxSearchResult struct {
	Matches   []NginxSearchHit `json:"matches"`
	Truncated bool             `json:"truncated"`
}

// NginxFileEntry 是配置文件树里的一项。
type NginxFileEntry struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	Main     bool   `json:"main"`
	// LinkTo 非空表示该项是软链接，保存会写入其指向的真实配置相对路径（两者共享同一物理文件）。
	LinkTo string `json:"linkTo,omitempty"`
}

// NginxFileContent 是单个配置文件的读取结果。
type NginxFileContent struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Version  string `json:"version"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	Main     bool   `json:"main"`
	Preview  bool   `json:"preview"`
	Reason   string `json:"reason,omitempty"`
}

// NginxBackup 是历史版本列表里的一项。
type NginxBackup struct {
	ID   string `json:"id"`
	Time string `json:"time"`
	Size int64  `json:"size"`
}

// NginxActionResult 是测试、重载、重启的输出。
type NginxActionResult struct {
	Output  string `json:"output,omitempty"`
	Message string `json:"message,omitempty"`
}

type nginxDetection struct {
	ready       bool
	problem     string
	bin         string
	binSource   string
	version     string
	conf        string
	confSource  string
	confDir     string
	prefix      string
	writable    bool
	writableErr string
	service     string
	restartMode string
	running     *bool
}

type nginxExecFunc func(ctx context.Context, name string, args ...string) (string, error)

func runNginxCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// NginxManager 封装 nginx 配置文件的读取、保存、测试和重载。
// 所有写操作和命令执行都在同一把锁内串行进行。
type NginxManager struct {
	mu         sync.Mutex
	cfg        NginxConfig
	backupDir  string
	run        nginxExecFunc
	lookPath   func(string) (string, error)
	systemdDir string
	quitLimit  time.Duration
	pidAlive   func(pid int) bool

	detection          *nginxDetection
	lastTest           *NginxTestResult
	appliedFingerprint string
}

func NewNginxManager(cfg NginxConfig, backupDir string) *NginxManager {
	cfg.normalize()
	return &NginxManager{
		cfg:        cfg,
		backupDir:  backupDir,
		run:        runNginxCommand,
		lookPath:   exec.LookPath,
		systemdDir: "/run/systemd/system",
		quitLimit:  nginxQuitWaitLimit,
		pidAlive:   defaultNginxPidAlive,
	}
}

func defaultNginxPidAlive(pid int) bool {
	// EPERM 表示进程存在但当前用户无权发信号，同样视为存活。
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Enabled 返回配置里是否启用了 nginx 管理。
func (m *NginxManager) Enabled() bool {
	return m != nil && m.cfg.Enabled
}

// Refresh 清除环境探测缓存后重新探测二进制、主配置与重启方式（保留最近测试结果）。
func (m *NginxManager) Refresh() NginxStatus {
	if m == nil {
		return NginxStatus{}
	}
	m.mu.Lock()
	m.detection = nil
	m.mu.Unlock()
	return m.Status()
}

var nginxVersionPattern = regexp.MustCompile(`nginx/([0-9][0-9A-Za-z.\-]*)`)
var nginxConfPathPattern = regexp.MustCompile(`--conf-path=(\S+)`)
var nginxPrefixPattern = regexp.MustCompile(`--prefix=(\S+)`)
var nginxPidPattern = regexp.MustCompile(`(?m)^\s*pid\s+([^;\s]+)\s*;`)

func nginxCandidateBins() []string {
	return []string{
		"/usr/sbin/nginx",
		"/usr/local/sbin/nginx",
		"/usr/local/nginx/sbin/nginx",
		"/www/server/nginx/sbin/nginx",
		"/usr/local/openresty/nginx/sbin/nginx",
	}
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// detectLocked 解析 nginx 可执行文件、主配置、重启方式和运行状态。
// 就绪结果缓存到 m.detection（Refresh 可强制重探）；未就绪结果不缓存，便于环境就绪后自动恢复。
func (m *NginxManager) detectLocked() *nginxDetection {
	if m.detection != nil && m.detection.ready {
		return m.detection
	}
	det := &nginxDetection{}
	m.detection = det
	if !m.cfg.Enabled {
		det.problem = "未启用 nginx 管理"
		return det
	}

	// 1. 可执行文件
	if m.cfg.Bin != "" {
		if filepath.IsAbs(m.cfg.Bin) {
			if isExecutableFile(m.cfg.Bin) {
				det.bin, det.binSource = filepath.Clean(m.cfg.Bin), "config"
			}
		} else if resolved, err := m.lookPath(m.cfg.Bin); err == nil {
			det.bin, det.binSource = resolved, "config"
		}
	} else {
		if resolved, err := m.lookPath("nginx"); err == nil {
			det.bin, det.binSource = resolved, "path"
		} else {
			for _, candidate := range nginxCandidateBins() {
				if isExecutableFile(candidate) {
					det.bin, det.binSource = candidate, "auto"
					break
				}
			}
		}
	}
	if det.bin == "" {
		det.problem = "未找到 nginx 可执行文件，请在 config.yaml 的 nginx.bin 中指定路径"
		return det
	}

	// 2. 版本、编译期 conf-path 与 prefix
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	versionOut, _ := m.run(ctx, det.bin, "-V")
	cancel()
	if match := nginxVersionPattern.FindStringSubmatch(versionOut); len(match) == 2 {
		det.version = match[1]
	}
	var compiledConf, compiledPrefix string
	if match := nginxConfPathPattern.FindStringSubmatch(versionOut); len(match) == 2 {
		compiledConf = match[1]
	}
	if match := nginxPrefixPattern.FindStringSubmatch(versionOut); len(match) == 2 {
		compiledPrefix = match[1]
	}
	det.prefix = compiledPrefix

	// 3. 主配置文件
	var conf string
	switch {
	case m.cfg.Conf != "":
		conf, det.confSource = m.cfg.Conf, "config"
	case compiledConf != "":
		conf, det.confSource = compiledConf, "auto"
	default:
		binDir := filepath.Dir(det.bin)
		for _, candidate := range []string{filepath.Join(binDir, "..", "conf", "nginx.conf"), "/etc/nginx/nginx.conf"} {
			if isRegularFile(candidate) {
				conf, det.confSource = candidate, "auto"
				break
			}
		}
	}
	if conf == "" || !isRegularFile(conf) {
		det.problem = "未找到 nginx 主配置文件，请在 config.yaml 的 nginx.conf 中指定路径"
		return det
	}
	conf = filepath.Clean(conf)
	confDir := filepath.Dir(conf)
	if resolved, err := filepath.EvalSymlinks(confDir); err == nil {
		confDir = resolved
	}
	det.confDir = confDir
	det.conf = filepath.Join(confDir, filepath.Base(conf))

	// 4. 当前进程是否有写权限（实测目录访问权限，不猜测）。
	// 写入采用同目录临时文件 + rename，因此目录可写即可，文件本身只读不构成阻碍。
	if err := unix.Access(confDir, unix.W_OK|unix.X_OK); err != nil {
		det.writableErr = err.Error()
	} else {
		det.writable = true
	}

	// 5. 重启方式：优先 systemd 单元，其次 nginx 信号
	service := m.cfg.Service
	if service == "" {
		service = "nginx"
	}
	det.service = service
	// 仅 systemctl 二进制存在且 systemd 正作为 init 运行时才用 systemctl 重启；
	// 否则在容器/非 systemd 机器上 systemctl cat 读得到 unit 文件但 restart 必然失败。
	systemdRunning := m.systemdDir == "" || isDir(m.systemdDir)
	if systemctl, err := m.lookPath("systemctl"); err == nil && systemdRunning {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, catErr := m.run(ctx, systemctl, "cat", service)
		cancel()
		if catErr == nil {
			det.restartMode = "systemd"
		}
	}
	if det.restartMode == "" {
		det.restartMode = "signal"
	}

	// 6. 运行状态
	det.running = m.detectRunningLocked(det)
	det.ready = true
	return det
}

func (m *NginxManager) detectRunningLocked(det *nginxDetection) *bool {
	if det.restartMode == "systemd" {
		systemctl, err := m.lookPath("systemctl")
		if err != nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		output, _ := m.run(ctx, systemctl, "is-active", det.service)
		cancel()
		switch strings.TrimSpace(output) {
		case "active", "activating", "reloading":
			value := true
			return &value
		case "inactive", "failed", "deactivating", "unknown":
			value := false
			return &value
		}
		return nil
	}
	alive, known := m.signalProcessStateLocked(det)
	if !known {
		return nil
	}
	return &alive
}

// signalProcessStateLocked 返回非 systemd 模式下 nginx master 进程是否存活。
func (m *NginxManager) signalProcessStateLocked(det *nginxDetection) (alive, known bool) {
	pidPath := ""
	if data, err := os.ReadFile(det.conf); err == nil {
		if match := nginxPidPattern.FindSubmatch(data); len(match) == 2 {
			pidPath = string(match[1])
			if !filepath.IsAbs(pidPath) && det.prefix != "" {
				pidPath = filepath.Join(det.prefix, pidPath)
			}
		}
	}
	if pidPath == "" {
		prefix := det.prefix
		if prefix == "" {
			prefix = filepath.Dir(filepath.Dir(det.bin))
		}
		pidPath = filepath.Join(prefix, "logs", "nginx.pid")
	}
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return false, true
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false, false
	}
	return m.pidAlive(pid), true
}

// Status 返回环境信息与最近一次测试结果。
func (m *NginxManager) Status() NginxStatus {
	if m == nil || !m.cfg.Enabled {
		return NginxStatus{Enabled: false}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det := m.detectLocked()
	// 运行状态与目录写权限是易变的运行时状态，每次查询实时刷新，不做永久缓存。
	if det.ready {
		det.running = m.detectRunningLocked(det)
		if err := unix.Access(det.confDir, unix.W_OK|unix.X_OK); err != nil {
			det.writable = false
			det.writableErr = err.Error()
		} else {
			det.writable = true
			det.writableErr = ""
		}
	}
	status := NginxStatus{
		Enabled:     true,
		Ready:       det.ready,
		Problem:     det.problem,
		Bin:         det.bin,
		BinSource:   det.binSource,
		Version:     det.version,
		Conf:        det.conf,
		ConfSource:  det.confSource,
		ConfDir:     det.confDir,
		Writable:    det.writable,
		WritableErr: det.writableErr,
		Service:     det.service,
		RestartMode: det.restartMode,
		Running:     det.running,
	}
	if det.ready {
		fp := m.fingerprintLocked(det)
		if m.appliedFingerprint != "" {
			pending := m.appliedFingerprint != fp
			status.PendingApply = &pending
		}
		if m.lastTest != nil {
			copyResult := *m.lastTest
			copyResult.Errors = append([]NginxTestError(nil), m.lastTest.Errors...)
			copyResult.Stale = fp != m.lastTest.Fingerprint
			status.LastTest = &copyResult
			status.Reloadable = copyResult.Passed && !copyResult.Stale
		}
	}
	return status
}

func nginxHiddenName(name string) bool {
	return strings.HasPrefix(name, ".")
}

func pathWithinDir(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// managedNginxNameAllowed 判断相对路径是否属于可编辑的配置：
// .conf 文件、主配置本身，以及 Debian/Ubuntu 常见的 sites-available / sites-enabled 条目。
func managedNginxNameAllowed(rel string, resolvedFull string, det *nginxDetection) bool {
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
	}
	if strings.EqualFold(filepath.Ext(rel), ".conf") || resolvedFull == det.conf {
		return true
	}
	if parts[0] == "sites-available" && len(parts) >= 2 {
		return true
	}
	if parts[0] == "sites-enabled" && len(parts) == 2 {
		return true
	}
	return false
}

// managedFilesLocked 列出主配置目录下可管理的配置文件（含 sites-available/sites-enabled 与内部软链接）。
func (m *NginxManager) managedFilesLocked(det *nginxDetection) []NginxFileEntry {
	entries := make([]NginxFileEntry, 0, 8)
	_ = filepath.WalkDir(det.confDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := entry.Name()
		if path != det.confDir && nginxHiddenName(name) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		clean := filepath.Clean(path)
		rel, relErr := filepath.Rel(det.confDir, clean)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		// 复用统一的路径解析规则：软链接只放行解析后仍位于 confDir 内的目标，且返回真实目标路径。
		resolvedFull, resolveErr := resolveManagedLocked(det, rel)
		if resolveErr != nil {
			return nil
		}
		info, infoErr := os.Stat(resolvedFull)
		if infoErr != nil {
			return nil
		}
		entryOut := NginxFileEntry{
			Path:     rel,
			Name:     name,
			Size:     info.Size(),
			Modified: info.ModTime().UTC().Format("2006-01-02T15:04:05Z"),
			Main:     resolvedFull == det.conf,
		}
		if targetRel, targetErr := filepath.Rel(det.confDir, resolvedFull); targetErr == nil {
			if canonical := filepath.ToSlash(targetRel); canonical != rel {
				entryOut.LinkTo = canonical
			}
		}
		entries = append(entries, entryOut)
		return nil
	})
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries
}

// fingerprintLocked 汇总配置目录下所有非隐藏文件的内容摘要（含被 include 的
// 非 .conf 文件与符号链接目标，如 sites-enabled/default），用于判断测试后配置是否变化。
// 目录外通过绝对路径 include 的文件不在遍历范围内，页面会提示这一边界。
func (m *NginxManager) fingerprintLocked(det *nginxDetection) string {
	hash := sha256.New()
	_ = filepath.WalkDir(det.confDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := entry.Name()
		if path != det.confDir && nginxHiddenName(name) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".jarops-nginx-") {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(det.confDir, path)
		if err != nil || strings.HasPrefix(rel, "..") {
			return nil
		}
		hash.Write([]byte(filepath.ToSlash(rel)))
		hash.Write([]byte{0})
		info, statErr := os.Stat(path) // Stat 跟随符号链接，哈希真实目标内容
		switch {
		case statErr != nil:
			hash.Write([]byte("stat-error:" + statErr.Error()))
		case info.IsDir():
			hash.Write([]byte("dir"))
		default:
			file, openErr := os.Open(path)
			if openErr != nil {
				hash.Write([]byte("open-error:" + openErr.Error()))
			} else {
				_, copyErr := io.Copy(hash, io.LimitReader(file, 64<<20))
				_ = file.Close()
				if copyErr != nil {
					hash.Write([]byte("copy-error:" + copyErr.Error()))
				}
			}
		}
		hash.Write([]byte{'\n'})
		return nil
	})
	return hex.EncodeToString(hash.Sum(nil))
}

// resolveManagedLocked 把相对路径解析为 confDir 内的真实文件路径并返回（跟随内部软链接）。
// 越界软链接、隐藏路径、目录逃逸一律拒绝；返回真实目标可确保原子 rename 不会替换掉软链接本身。
func resolveManagedLocked(det *nginxDetection, rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "/") {
		return "", ErrNginxPath
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return "", ErrNginxPath
		}
	}
	current := det.confDir
	for index, part := range parts {
		current = filepath.Join(current, part)
		stat, err := os.Lstat(current)
		if err != nil {
			return "", ErrNginxPath
		}
		if stat.Mode()&os.ModeSymlink != 0 {
			resolved, evalErr := filepath.EvalSymlinks(current)
			if evalErr != nil || !pathWithinDir(det.confDir, resolved) {
				return "", ErrNginxPath
			}
			current = resolved
			stat, err = os.Stat(current)
			if err != nil {
				return "", ErrNginxPath
			}
		}
		if index < len(parts)-1 {
			if !stat.IsDir() {
				return "", ErrNginxPath
			}
			continue
		}
		if !stat.Mode().IsRegular() {
			return "", ErrNginxPath
		}
	}
	full := filepath.Clean(current)
	if !pathWithinDir(det.confDir, full) || !managedNginxNameAllowed(rel, full, det) {
		return "", ErrNginxPath
	}
	return full, nil
}

func readNginxText(full string) ([]byte, bool, error) {
	file, err := os.Open(full)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxNginxFileBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxNginxFileBytes || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return data, false, nil
	}
	return data, true, nil
}

func (m *NginxManager) requireReadyLocked() (*nginxDetection, error) {
	det := m.detectLocked()
	if !det.ready {
		if det.problem != "" {
			return det, fmt.Errorf("%w：%s", ErrNginxNotReady, det.problem)
		}
		return det, ErrNginxNotReady
	}
	return det, nil
}

// Files 返回可管理的配置文件列表。
func (m *NginxManager) Files() ([]NginxFileEntry, error) {
	if m == nil || !m.cfg.Enabled {
		return nil, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return nil, err
	}
	return m.managedFilesLocked(det), nil
}

// ReadFile 读取单个配置文件；非 UTF-8 或超限文件只返回元信息。
func (m *NginxManager) ReadFile(rel string) (NginxFileContent, error) {
	if m == nil || !m.cfg.Enabled {
		return NginxFileContent{}, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return NginxFileContent{}, err
	}
	full, err := resolveManagedLocked(det, rel)
	if err != nil {
		return NginxFileContent{}, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		return NginxFileContent{}, ErrNginxPath
	}
	result := NginxFileContent{
		Path:     rel,
		Size:     info.Size(),
		Modified: info.ModTime().UTC().Format("2006-01-02T15:04:05Z"),
		Main:     full == det.conf,
	}
	data, ok, err := readNginxText(full)
	if err != nil {
		return NginxFileContent{}, err
	}
	if !ok {
		result.Reason = "文件超过 1 MiB 或不是 UTF-8 文本"
		return result, nil
	}
	sum := sha256.Sum256(data)
	result.Content = string(data)
	result.Version = hex.EncodeToString(sum[:])
	result.Preview = true
	return result, nil
}

// SaveFile 在版本号匹配时原子写入配置文件，并把原内容存入历史版本。
func (m *NginxManager) SaveFile(rel, content, version string) (NginxFileContent, error) {
	if m == nil || !m.cfg.Enabled {
		return NginxFileContent{}, ErrNginxDisabled
	}
	if len(content) > maxNginxFileBytes || !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return NginxFileContent{}, ErrNginxContent
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return NginxFileContent{}, err
	}
	full, err := resolveManagedLocked(det, rel)
	if err != nil {
		return NginxFileContent{}, err
	}
	if err := m.writeManagedLocked(det, rel, full, []byte(content), version); err != nil {
		return NginxFileContent{}, err
	}
	return m.readManagedLocked(det, rel, full)
}

func (m *NginxManager) readManagedLocked(det *nginxDetection, rel, full string) (NginxFileContent, error) {
	info, err := os.Lstat(full)
	if err != nil {
		return NginxFileContent{}, ErrNginxPath
	}
	result := NginxFileContent{
		Path:     rel,
		Size:     info.Size(),
		Modified: info.ModTime().UTC().Format("2006-01-02T15:04:05Z"),
		Main:     full == det.conf,
	}
	data, ok, err := readNginxText(full)
	if err != nil {
		return NginxFileContent{}, err
	}
	if !ok {
		result.Reason = "文件超过 1 MiB 或不是 UTF-8 文本"
		return result, nil
	}
	sum := sha256.Sum256(data)
	result.Content = string(data)
	result.Version = hex.EncodeToString(sum[:])
	result.Preview = true
	return result, nil
}

// writeManagedLocked 校验版本、备份当前内容并原子替换目标文件。
func (m *NginxManager) writeManagedLocked(det *nginxDetection, rel, full string, data []byte, version string) error {
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() {
		return ErrNginxPath
	}
	current, ok, err := readNginxText(full)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNginxContent
	}
	sum := sha256.Sum256(current)
	if hex.EncodeToString(sum[:]) != version {
		return ErrNginxChanged
	}
	if err := m.backupLocked(det, full, current); err != nil {
		return fmt.Errorf("备份当前配置失败：%w", err)
	}
	var uid, gid = -1, -1
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		uid, gid = int(stat.Uid), int(stat.Gid)
	}
	return writeFileAtomic(full, data, info.Mode().Perm(), uid, gid)
}

func writeFileAtomic(full string, data []byte, mode os.FileMode, uid, gid int) error {
	dir := filepath.Dir(full)
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	tempPath := filepath.Join(dir, ".jarops-nginx-"+hex.EncodeToString(random[:]))
	file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()
	if uid >= 0 && gid >= 0 {
		if chownErr := file.Chown(uid, gid); chownErr != nil {
			if !errors.Is(chownErr, unix.EPERM) && !errors.Is(chownErr, unix.EINVAL) {
				_ = file.Close()
				return chownErr
			}
			// 非 root 覆盖他人文件时 chown 会失败；若静默继续 rename，文件属主/属组会被改成面板账号。
			// 这里校验临时文件的真实属主属组，不一致则在 rename 前中止，保持原文件不变。
			if stat, statErr := file.Stat(); statErr != nil {
				_ = file.Close()
				return statErr
			} else if st, ok := stat.Sys().(*syscall.Stat_t); ok && (int(st.Uid) != uid || int(st.Gid) != gid) {
				_ = file.Close()
				return fmt.Errorf("无法保留原文件属主和属组（%d:%d），请用文件属主账号运行面板或以 root 运行", uid, gid)
			}
		}
	}
	if _, err = file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(tempPath, full); err != nil {
		return err
	}
	cleanup = false
	if directory, dirErr := os.Open(dir); dirErr == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}

func (m *NginxManager) backupRootLocked() (string, error) {
	if m.backupDir == "" || !filepath.IsAbs(m.backupDir) {
		return "", fmt.Errorf("备份目录不可用")
	}
	if err := os.MkdirAll(m.backupDir, 0o700); err != nil {
		return "", err
	}
	info, err := os.Lstat(m.backupDir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("备份目录权限不安全")
	}
	return m.backupDir, nil
}

// backupDirForLocked 按解析后的真实文件路径归档历史，sites-enabled 软链接与 sites-available 原文件共享历史。
func (m *NginxManager) backupDirForLocked(det *nginxDetection, full string) (string, error) {
	root, err := m.backupRootLocked()
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(det.confDir + "\x00" + full))
	return filepath.Join(root, hex.EncodeToString(key[:])), nil
}

var nginxBackupIDPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}\.[0-9]{9}(?:-[0-9]+)?$`)

func (m *NginxManager) backupLocked(det *nginxDetection, full string, current []byte) error {
	dir, err := m.backupDirForLocked(det, full)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	now := time.Now().UTC()
	id := now.Format("20060102-150405.000000000")
	for suffix := 1; ; suffix++ {
		_, statErr := os.Lstat(filepath.Join(dir, id))
		if errors.Is(statErr, os.ErrNotExist) {
			break
		}
		if statErr != nil {
			return statErr
		}
		id = fmt.Sprintf("%s-%d", now.Format("20060102-150405.000000000"), suffix)
	}
	temp, err := os.CreateTemp(dir, ".backup-")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if _, err = temp.Write(current); err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tempPath, filepath.Join(dir, id)); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && nginxBackupIDPattern.MatchString(entry.Name()) {
			ids = append(ids, entry.Name())
		}
	}
	sort.Strings(ids)
	for len(ids) > maxNginxBackups {
		_ = os.Remove(filepath.Join(dir, ids[0]))
		ids = ids[1:]
	}
	return nil
}

// History 列出某个配置文件的历史版本，最新的在前。
func (m *NginxManager) History(rel string) ([]NginxBackup, error) {
	if m == nil || !m.cfg.Enabled {
		return nil, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return nil, err
	}
	full, err := resolveManagedLocked(det, rel)
	if err != nil {
		return nil, err
	}
	dir, err := m.backupDirForLocked(det, full)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []NginxBackup{}, nil
		}
		return nil, err
	}
	backups := make([]NginxBackup, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !nginxBackupIDPattern.MatchString(entry.Name()) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		backups = append(backups, NginxBackup{
			ID:   entry.Name(),
			Time: info.ModTime().UTC().Format("2006-01-02T15:04:05Z"),
			Size: info.Size(),
		})
	}
	sort.Slice(backups, func(i, j int) bool { return backups[i].ID > backups[j].ID })
	return backups, nil
}

func (m *NginxManager) readBackupLocked(det *nginxDetection, rel, id string) ([]byte, error) {
	if !nginxBackupIDPattern.MatchString(id) {
		return nil, ErrNginxPath
	}
	targetPath, err := resolveManagedLocked(det, rel)
	if err != nil {
		return nil, err
	}
	dir, err := m.backupDirForLocked(det, targetPath)
	if err != nil {
		return nil, err
	}
	full := filepath.Join(dir, id)
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrNginxPath
	}
	data, ok, err := readNginxText(full)
	if err != nil || !ok {
		return nil, ErrNginxContent
	}
	return data, nil
}

// BackupContent 读取某个历史版本的内容，用于载入草稿或预览。
func (m *NginxManager) BackupContent(rel, id string) (string, error) {
	if m == nil || !m.cfg.Enabled {
		return "", ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return "", err
	}
	if _, err = resolveManagedLocked(det, rel); err != nil {
		return "", err
	}
	data, err := m.readBackupLocked(det, rel, id)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// RestoreBackup 把历史版本写回配置文件（当前内容也会先进入历史）。
func (m *NginxManager) RestoreBackup(rel, id, version string) (NginxFileContent, error) {
	if m == nil || !m.cfg.Enabled {
		return NginxFileContent{}, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return NginxFileContent{}, err
	}
	full, err := resolveManagedLocked(det, rel)
	if err != nil {
		return NginxFileContent{}, err
	}
	data, err := m.readBackupLocked(det, rel, id)
	if err != nil {
		return NginxFileContent{}, err
	}
	if err = m.writeManagedLocked(det, rel, full, data, version); err != nil {
		return NginxFileContent{}, err
	}
	return m.readManagedLocked(det, rel, full)
}

var nginxErrorWithFilePattern = regexp.MustCompile(`^nginx:\s+\[(\w+)\]\s+(.*)\s+in\s+(.+):(\d+)\s*$`)
var nginxErrorPlainPattern = regexp.MustCompile(`^nginx:\s+\[(\w+)\]\s+(.*)$`)

func parseNginxTestErrors(output string, det *nginxDetection) []NginxTestError {
	result := make([]NginxTestError, 0, 2)
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "nginx:") {
			continue
		}
		if match := nginxErrorWithFilePattern.FindStringSubmatch(line); len(match) == 5 {
			item := NginxTestError{Level: match[1], Message: match[2], File: filepath.Clean(match[3])}
			if number, err := strconv.Atoi(match[4]); err == nil {
				item.Line = number
			}
			if det != nil {
				if rel, relErr := filepath.Rel(det.confDir, item.File); relErr == nil {
					rel = filepath.ToSlash(rel)
					if _, resolveErr := resolveManagedLocked(det, rel); resolveErr == nil {
						item.Path = rel
						item.Managed = true
					}
				}
			}
			result = append(result, item)
			continue
		}
		if match := nginxErrorPlainPattern.FindStringSubmatch(line); len(match) == 3 {
			result = append(result, NginxTestError{Level: match[1], Message: match[2]})
		}
	}
	return result
}

// TestConfig 执行 nginx -t 并记录结果与当前配置指纹。
func (m *NginxManager) TestConfig() (NginxTestResult, error) {
	if m == nil || !m.cfg.Enabled {
		return NginxTestResult{}, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return NginxTestResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	output, runErr := m.run(ctx, det.bin, "-t", "-c", det.conf)
	cancel()
	result := NginxTestResult{
		Passed:      runErr == nil,
		At:          time.Now().Format(time.RFC3339),
		Output:      strings.TrimSpace(output),
		Errors:      parseNginxTestErrors(output, det),
		Fingerprint: m.fingerprintLocked(det),
	}
	if result.Output == "" && runErr != nil {
		result.Output = runErr.Error()
	}
	if result.Errors == nil {
		result.Errors = []NginxTestError{}
	}
	stored := result
	m.lastTest = &stored
	return result, nil
}

func (m *NginxManager) requireTestedLocked(det *nginxDetection) error {
	if m.lastTest == nil || !m.lastTest.Passed {
		return ErrNginxNotTested
	}
	if m.fingerprintLocked(det) != m.lastTest.Fingerprint {
		return ErrNginxStale
	}
	return nil
}

// Reload 在配置测试通过且文件未变化时执行 nginx -s reload。
func (m *NginxManager) Reload() (NginxActionResult, error) {
	if m == nil || !m.cfg.Enabled {
		return NginxActionResult{}, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return NginxActionResult{}, err
	}
	if err = m.requireTestedLocked(det); err != nil {
		return NginxActionResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), nginxActionTimeout)
	output, runErr := m.run(ctx, det.bin, "-s", "reload", "-c", det.conf)
	cancel()
	result := NginxActionResult{Output: strings.TrimSpace(output), Message: "配置已重载"}
	if runErr != nil {
		if result.Output == "" {
			result.Output = runErr.Error()
		}
		return result, fmt.Errorf("重载失败：%s", result.Output)
	}
	m.appliedFingerprint = m.lastTest.Fingerprint
	return result, nil
}

// Restart 在配置测试通过且文件未变化时重启 nginx。
func (m *NginxManager) Restart() (NginxActionResult, error) {
	if m == nil || !m.cfg.Enabled {
		return NginxActionResult{}, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return NginxActionResult{}, err
	}
	if err = m.requireTestedLocked(det); err != nil {
		return NginxActionResult{}, err
	}
	if det.restartMode == "systemd" {
		systemctl, err := m.lookPath("systemctl")
		if err != nil {
			return NginxActionResult{}, fmt.Errorf("未找到 systemctl")
		}
		ctx, cancel := context.WithTimeout(context.Background(), nginxRestartLimit)
		output, runErr := m.run(ctx, systemctl, "restart", det.service)
		cancel()
		result := NginxActionResult{Output: strings.TrimSpace(output), Message: "nginx 服务已重启"}
		if runErr != nil {
			if result.Output == "" {
				result.Output = runErr.Error()
			}
			return result, fmt.Errorf("重启失败：%s", result.Output)
		}
		m.appliedFingerprint = m.lastTest.Fingerprint
		return result, nil
	}
	// 非 systemd：先给正在运行的 master 发 quit，并等待旧进程退出后再启动新进程。
	// 优雅退出可能耗时数秒，立即 start 会因监听端口尚未释放而 bind 失败。
	quitOutput := ""
	if alive, known := m.signalProcessStateLocked(det); known && alive {
		quitCtx, quitCancel := context.WithTimeout(context.Background(), nginxActionTimeout)
		out, quitErr := m.run(quitCtx, det.bin, "-s", "quit", "-c", det.conf)
		quitCancel()
		quitOutput = strings.TrimSpace(out)
		if quitErr != nil {
			if quitOutput == "" {
				quitOutput = quitErr.Error()
			}
			return NginxActionResult{Output: quitOutput}, fmt.Errorf("重启失败（发送 quit 信号未成功）：%s", quitOutput)
		}
		waitLimit := m.quitLimit
		if waitLimit <= 0 {
			waitLimit = nginxQuitWaitLimit
		}
		deadline := time.Now().Add(waitLimit)
		for {
			alive, known = m.signalProcessStateLocked(det)
			if known && !alive {
				break
			}
			if time.Now().After(deadline) {
				return NginxActionResult{Output: quitOutput}, fmt.Errorf("重启未完成：旧 nginx 进程在 %s 内未退出（存在长连接优雅退出中），未启动新进程以避免端口冲突，请稍后再试", waitLimit.Round(time.Second))
			}
			time.Sleep(nginxQuitPollPeriod)
		}
	}
	startCtx, startCancel := context.WithTimeout(context.Background(), nginxActionTimeout)
	startOutput, startErr := m.run(startCtx, det.bin, "-c", det.conf)
	startCancel()
	output := strings.TrimSpace(quitOutput + "\n" + strings.TrimSpace(startOutput))
	result := NginxActionResult{Output: output, Message: "nginx 已重启"}
	if startErr != nil {
		if result.Output == "" {
			result.Output = startErr.Error()
		}
		return result, fmt.Errorf("重启失败（旧进程已退出）：%s", result.Output)
	}
	m.appliedFingerprint = m.lastTest.Fingerprint
	return result, nil
}

var nginxDumpFileHeader = "# configuration file "

// LoadedFiles 执行 nginx -T 解析当前配置实际加载的文件路径（含被 include 的任意路径文件）。
// 当 nginx -T 本身失败（如配置有语法错误）时返回 Available=false，由页面隐藏提示避免误报。
func (m *NginxManager) LoadedFiles() (NginxLoadedFiles, error) {
	if m == nil || !m.cfg.Enabled {
		return NginxLoadedFiles{}, ErrNginxDisabled
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return NginxLoadedFiles{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	output, runErr := m.run(ctx, det.bin, "-T", "-c", det.conf)
	cancel()
	if runErr != nil {
		return NginxLoadedFiles{Available: false, Problem: "nginx -T 未能执行成功（可能当前配置存在错误），暂不提示文件引用状态"}, nil
	}
	seen := map[string]bool{}
	files := make([]string, 0, 16)
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if !strings.HasPrefix(line, nginxDumpFileHeader) || !strings.HasSuffix(line, ":") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(line, nginxDumpFileHeader), ":")
		if !filepath.IsAbs(name) {
			if det.prefix != "" {
				name = filepath.Join(det.prefix, name)
			} else {
				name = filepath.Join(det.confDir, name)
			}
		}
		clean := filepath.Clean(name)
		paths := []string{clean}
		if resolved, evalErr := filepath.EvalSymlinks(clean); evalErr == nil {
			paths = append(paths, resolved)
		}
		for _, p := range paths {
			if !seen[p] {
				seen[p] = true
				files = append(files, filepath.ToSlash(p))
			}
		}
	}
	sort.Strings(files)
	return NginxLoadedFiles{Available: true, Files: files}, nil
}

// SearchContent 在可管理的配置文件内容中做大小写不敏感的子串搜索，返回文件与行号（按真实目标去重）。
func (m *NginxManager) SearchContent(query string, limit int) (NginxSearchResult, error) {
	result := NginxSearchResult{Matches: make([]NginxSearchHit, 0)}
	keyword := strings.TrimSpace(query)
	if keyword == "" || len(keyword) > 400 {
		return result, ErrNginxContent
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	det, err := m.requireReadyLocked()
	if err != nil {
		return result, err
	}
	lowerKeyword := strings.ToLower(keyword)
	seenFull := map[string]bool{}
	for _, entry := range m.managedFilesLocked(det) {
		if len(result.Matches) >= limit {
			result.Truncated = true
			break
		}
		full, resolveErr := resolveManagedLocked(det, entry.Path)
		if resolveErr != nil || seenFull[full] {
			continue
		}
		seenFull[full] = true
		data, ok, readErr := readNginxText(full)
		if readErr != nil || !ok {
			continue
		}
		for idx, line := range strings.Split(string(data), "\n") {
			if strings.Contains(strings.ToLower(line), lowerKeyword) {
				trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
				if len(trimmed) > 240 {
					trimmed = trimmed[:240] + "…"
				}
				result.Matches = append(result.Matches, NginxSearchHit{Path: entry.Path, Line: idx + 1, Text: trimmed})
				if len(result.Matches) >= limit {
					result.Truncated = true
					break
				}
			}
		}
	}
	return result, nil
}
