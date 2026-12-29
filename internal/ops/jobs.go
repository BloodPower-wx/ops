package ops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrNotFound    = errors.New("not found")
	ErrConflict    = errors.New("应用操作冲突")
	ErrEmptyGroup  = errors.New("group has no services")
	errServiceBusy = fmt.Errorf("%w: 应用有正在执行的任务", ErrConflict)
)

type Job struct {
	ResultUnconfirmed bool       `json:"resultUnconfirmed,omitempty"`
	Error             string     `json:"error,omitempty"`
	Warning           string     `json:"warning,omitempty"`
	Action            string     `json:"action,omitempty"`
	TargetName        string     `json:"targetName,omitempty"`
	GroupID           string     `json:"groupId,omitempty"`
	StartedAt         *time.Time `json:"startedAt,omitempty"`
	FinishedAt        *time.Time `json:"finishedAt,omitempty"`
	ID                string     `json:"id"`
	Status            string     `json:"status"`
	Steps             []Step     `json:"steps"`
	CreatedAt         time.Time  `json:"createdAt,omitempty"`
}

type Step struct {
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Jar        *JarChange `json:"jar,omitempty"`
	ServiceID  string     `json:"serviceId"`
	Action     string     `json:"action"`
	Status     string     `json:"status"`
	Output     string     `json:"output"`
	Error      string     `json:"error"`
}

type Manager struct {
	repository       *Repository
	cfg              Config
	services         map[string]Service
	groups           map[string]Group
	runner           Runner
	mu               sync.RWMutex
	jobs             map[string]Job
	reserved         map[string]string
	jarLaunches      map[string]trackedJarLaunch
	statusGeneration uint64
}

func NewManager(inventory Config, runner Runner) *Manager {
	if runner == nil {
		runner = &ScriptRunner{}
	}
	m := &Manager{
		services:    make(map[string]Service, len(inventory.Services)),
		groups:      make(map[string]Group, len(inventory.Groups)),
		runner:      runner,
		jobs:        make(map[string]Job),
		reserved:    make(map[string]string),
		jarLaunches: make(map[string]trackedJarLaunch),
	}
	m.installInventoryLocked(inventory)
	return m
}

// ReplaceInventory refreshes the in-memory view from the SQLite repository.
// It refuses to discard a service that still has a reserved operation.
func (m *Manager) ReplaceInventory(inventory Config) error {
	services := make(map[string]Service, len(inventory.Services))
	for _, service := range inventory.Services {
		services[service.ID] = service
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for serviceID := range m.reserved {
		if _, exists := services[serviceID]; !exists {
			return fmt.Errorf("cannot refresh inventory while service %q is reserved: %w", serviceID, ErrConflict)
		}
	}
	m.installInventoryLocked(inventory)
	m.statusGeneration++
	return nil
}

func (m *Manager) installInventoryLocked(inventory Config) {
	m.cfg = Config{}
	m.services = make(map[string]Service, len(inventory.Services))
	m.groups = make(map[string]Group, len(inventory.Groups))
	for _, service := range inventory.Services {
		m.services[service.ID] = service
		m.cfg.Services = append(m.cfg.Services, service)
	}
	for _, group := range inventory.Groups {
		group.Services = append([]string{}, group.Services...)
		if group.StartMode == "" {
			group.StartMode = StartSequential
		}
		m.groups[group.ID] = group
		m.cfg.Groups = append(m.cfg.Groups, group)
	}
}

func (m *Manager) StartService(serviceID, action string) (Job, error) {
	if !validAction(action) {
		return Job{}, fmt.Errorf("unsupported action %q", action)
	}
	m.mu.Lock()
	service, ok := m.services[serviceID]
	if !ok {
		m.mu.Unlock()
		return Job{}, ErrNotFound
	}
	serviceIDs := []string{serviceID}
	job, err := m.submitLocked(serviceIDs, Job{Action: action, TargetName: service.Name, Steps: makeSteps(serviceIDs, action)})
	if err == nil {
		job = cloneJob(job)
	}
	m.mu.Unlock()
	if err == nil {
		go m.execute(job.ID, false, m.runLifecycle, nil)
	}
	return job, err
}

func (m *Manager) StartGroup(groupID, action string) (Job, error) {
	if !validAction(action) {
		return Job{}, fmt.Errorf("unsupported action %q", action)
	}
	m.mu.Lock()
	group, ok := m.groups[groupID]
	if !ok {
		m.mu.Unlock()
		return Job{}, ErrNotFound
	}
	forward := append([]string(nil), group.Services...)
	if len(forward) == 0 {
		m.mu.Unlock()
		return Job{}, ErrEmptyGroup
	}
	reverse := append([]string(nil), forward...)
	for left, right := 0, len(reverse)-1; left < right; left, right = left+1, right-1 {
		reverse[left], reverse[right] = reverse[right], reverse[left]
	}
	var steps []Step
	switch action {
	case "start":
		steps = makeSteps(forward, "start")
	case "stop":
		steps = makeSteps(reverse, "stop")
	case "restart":
		steps = append(steps, makeSteps(reverse, "stop")...)
		steps = append(steps, makeSteps(forward, "start")...)
	}
	job, err := m.submitLocked(forward, Job{Action: action, TargetName: group.Name, GroupID: group.ID, Steps: steps})
	if err == nil {
		job = cloneJob(job)
	}
	m.mu.Unlock()
	if err == nil {
		go m.execute(job.ID, group.StartMode == StartParallel, m.runLifecycle, nil)
	}
	return job, err
}

func makeSteps(serviceIDs []string, action string) []Step {
	steps := make([]Step, 0, len(serviceIDs))
	for _, id := range serviceIDs {
		steps = append(steps, Step{ServiceID: id, Action: action, Status: "pending"})
	}
	return steps
}

func (m *Manager) submitLocked(serviceIDs []string, job Job) (Job, error) {
	if len(serviceIDs) == 0 || len(job.Steps) == 0 {
		return Job{}, ErrEmptyGroup
	}
	for _, serviceID := range serviceIDs {
		if _, exists := m.services[serviceID]; !exists {
			return Job{}, ErrNotFound
		}
		if _, busy := m.reserved[serviceID]; busy {
			return Job{}, errServiceBusy
		}
	}
	job.Status = "queued"
	job, err := m.createJobLocked(job)
	if err != nil {
		return Job{}, err
	}
	for _, serviceID := range serviceIDs {
		m.reserved[serviceID] = job.ID
	}
	return job, nil
}

func (m *Manager) createJobLocked(job Job) (Job, error) {
	id, err := newID()
	if err != nil {
		return Job{}, fmt.Errorf("create job id: %w", err)
	}
	job.ID, job.CreatedAt = id, time.Now().UTC()
	if m.repository != nil {
		if err := m.repository.SaveJob(job); err != nil {
			return Job{}, fmt.Errorf("保存操作记录失败: %w", err)
		}
	}
	m.jobs[id] = job
	return job, nil
}

type jobStepRunner func(context.Context, Service, string) (string, error)

func (m *Manager) execute(id string, parallelStarts bool, run jobStepRunner, cleanup func()) {
	m.mu.Lock()
	job := m.jobs[id]
	count := len(job.Steps)
	parallelFrom := -1
	if parallelStarts {
		parallelFrom = slices.IndexFunc(job.Steps, func(step Step) bool { return step.Action == "start" })
	}
	job.Status = "running"
	now := time.Now().UTC()
	job.StartedAt = &now
	err := m.storeJobLocked(job)
	m.mu.Unlock()
	succeeded := err == nil
	for index := 0; index < count && succeeded; index++ {
		if index == parallelFrom {
			// All remaining steps are starts. Keep every service reserved until all finish.
			results := make(chan bool)
			for stepIndex := index; stepIndex < count; stepIndex++ {
				go func() { results <- m.executeStep(id, stepIndex, run) }()
			}
			for remaining := index; remaining < count; remaining++ {
				if !<-results {
					succeeded = false
				}
			}
			break
		}
		if !m.executeStep(id, index, run) {
			succeeded = false
			break
		}
	}
	if cleanup != nil {
		cleanup()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	job = m.jobs[id]
	job.Status = "succeeded"
	if !succeeded {
		job.Status = "failed"
		for i := range job.Steps {
			if job.Steps[i].Status == "pending" {
				job.Steps[i].Status = "skipped"
			}
		}
	}
	finished := time.Now().UTC()
	job.FinishedAt = &finished
	m.storeJobLocked(job)
	m.releaseLocked(job.ID, job.Steps)
	m.pruneJobsLocked()
}

func (m *Manager) pruneJobsLocked() {
	completed := make([]Job, 0)
	for _, job := range m.jobs {
		if job.Status == "succeeded" || job.Status == "failed" {
			completed = append(completed, job)
		}
	}
	sort.Slice(completed, func(i, j int) bool { return completed[i].CreatedAt.After(completed[j].CreatedAt) })
	for i := 50; i < len(completed); i++ {
		delete(m.jobs, completed[i].ID)
	}
}

// storeJobLocked updates memory even when storage fails, so the UI can report the error.
func (m *Manager) storeJobLocked(job Job) error {
	var err error
	if m.repository != nil {
		err = m.repository.SaveJob(job)
		if err != nil {
			job.Error = "操作记录保存失败，请检查面板存储: " + err.Error()
			log.Printf("persist job %s: %v", job.ID, err)
		}
	}
	m.jobs[job.ID] = job
	return err
}

type outputReporterKey struct{}

func (m *Manager) executeStep(id string, index int, run jobStepRunner) bool {
	m.mu.Lock()
	job := m.jobs[id]
	now := time.Now().UTC()
	job.Steps[index].Status, job.Steps[index].StartedAt = "running", &now
	step := job.Steps[index]
	service := m.services[step.ServiceID]
	if err := m.storeJobLocked(job); err != nil {
		job = m.jobs[id]
		job.Steps[index].Status, job.Steps[index].Error, job.Steps[index].FinishedAt = "failed", job.Error, &now
		m.jobs[id] = job
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()
	var lastPersisted time.Time
	report := func(output string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		job := m.jobs[id]
		if len(output) > MaxCommandOutput {
			output = output[:MaxCommandOutput]
		}
		job.Steps[index].Output = output
		m.jobs[id] = job
		if time.Since(lastPersisted) >= 500*time.Millisecond {
			m.storeJobLocked(job)
			lastPersisted = time.Now()
		}
	}
	ctx := context.WithValue(context.Background(), outputReporterKey{}, report)
	output, err := run(ctx, service, step.Action)
	m.mu.Lock()
	defer m.mu.Unlock()
	// Even a failed step can change the process state.
	m.statusGeneration++
	job = m.jobs[id]
	finished := time.Now().UTC()
	if len(output) > MaxCommandOutput {
		output = output[:MaxCommandOutput] + "\n[output truncated]"
	}
	job.Steps[index].Output, job.Steps[index].FinishedAt = output, &finished
	job.Steps[index].Status = "succeeded"
	if err != nil {
		job.Steps[index].Status = "failed"
		job.Steps[index].Error = strings.TrimSpace(err.Error())
	}
	storageErr := m.storeJobLocked(job)
	return err == nil && storageErr == nil
}

func (m *Manager) releaseLocked(jobID string, steps []Step) {
	seen := make(map[string]struct{})
	for _, step := range steps {
		if _, exists := seen[step.ServiceID]; exists {
			continue
		}
		seen[step.ServiceID] = struct{}{}
		if m.reserved[step.ServiceID] == jobID {
			delete(m.reserved, step.ServiceID)
		}
	}
}

// reserveService excludes both individual and group operations during an
// inventory change, without holding the manager mutex during script calls.
func (m *Manager) reserveService(serviceID string) (Service, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	service, exists := m.services[serviceID]
	if !exists {
		return Service{}, nil, ErrNotFound
	}
	if _, busy := m.reserved[serviceID]; busy {
		return Service{}, nil, errServiceBusy
	}
	m.reserved[serviceID] = "inventory"
	return service, func() {
		m.mu.Lock()
		delete(m.reserved, serviceID)
		m.mu.Unlock()
	}, nil
}

func (m *Manager) ValidateBuiltin(ctx context.Context, directory string) (string, error) {
	appDir, err := canonicalAppDir(directory)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := m.runner.CheckBuiltin(ctx, appDir); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return appDir, nil
}

func (m *Manager) UseBuiltin(ctx context.Context, serviceID string, save func(Service, string) error) error {
	legacy, release, err := m.reserveService(serviceID)
	if err != nil {
		return err
	}
	defer release()
	if legacy.AppDir != "" {
		return nil
	}

	appDir, err := m.ValidateBuiltin(ctx, filepath.Dir(legacy.Script))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	builtin := legacy
	builtin.Script = ""
	builtin.AppDir = appDir
	oldStatus := m.runner.Status(ctx, legacy)
	newStatus := m.runner.Status(ctx, builtin)
	if oldStatus.Status == "unknown" || newStatus.Status == "unknown" {
		return fmt.Errorf("%w: 无法确认两种管理方式下的应用状态", ErrConflict)
	}
	bothStopped := oldStatus.Status == "stopped" && newStatus.Status == "stopped"
	sameProcess := oldStatus.Status == "running" && newStatus.Status == "running" &&
		oldStatus.PID != nil && newStatus.PID != nil && *oldStatus.PID > 0 && *oldStatus.PID == *newStatus.PID
	if !bothStopped && !sameProcess {
		return fmt.Errorf("%w: 两种管理方式的应用状态或 PID 不一致", ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := save(legacy, appDir); err != nil {
		return err
	}
	m.replaceService(builtin)
	return nil
}

func (m *Manager) replaceService(service Service) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statusGeneration++
	m.services[service.ID] = service
	for i := range m.cfg.Services {
		if m.cfg.Services[i].ID == service.ID {
			m.cfg.Services[i] = service
			break
		}
	}
}

func (m *Manager) DefaultLogPath(ctx context.Context, appDir string) (string, error) {
	if appDir == "" {
		return "", fmt.Errorf("%w: 项目脚本管理的应用需要填写日志文件路径", ErrInvalidInput)
	}
	path, err := m.runner.BuiltinLogPath(ctx, appDir)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return path, nil
}

func (m *Manager) SetLogSettings(ctx context.Context, id string, settings LogSettings, save func(string, LogSettings) error) (LogSettings, error) {
	service, release, err := m.reserveService(id)
	if err != nil {
		return LogSettings{}, err
	}
	defer release()
	if settings.Log == "" {
		settings.Log, err = m.DefaultLogPath(ctx, service.AppDir)
		if err != nil {
			return LogSettings{}, err
		}
	}
	if err := save(id, settings); err != nil {
		return LogSettings{}, err
	}
	service.Log, service.RotationMarker = settings.Log, settings.RotationMarker
	m.replaceService(service)
	return settings, nil
}

func (m *Manager) UpdateService(ctx context.Context, id string, input ServiceUpdate, save func(string, ServiceUpdate) (Config, error)) error {
	service, release, err := m.reserveService(id)
	if err != nil {
		return err
	}
	defer release()
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 128 {
		return fmt.Errorf("%w: service name must contain 1 to 128 characters", ErrInvalidInput)
	}
	if input.Port != "" && !validPortNumber(input.Port) {
		return fmt.Errorf("%w: 端口需为 1-65535 的数字", ErrInvalidInput)
	}
	if accessURL, err := cleanAccessURL(input.AccessURL); err != nil {
		return err
	} else {
		input.AccessURL = accessURL
	}
	if service.AppDir != "" {
		if input.AppDir == "" {
			return fmt.Errorf("%w: 请填写应用目录的绝对路径", ErrInvalidInput)
		}
		appDir, err := m.ValidateBuiltin(ctx, input.AppDir)
		if err != nil {
			return err
		}
		input.AppDir = appDir
		if input.Log == "" {
			input.Log, err = m.DefaultLogPath(ctx, appDir)
			if err != nil {
				return err
			}
		}
		if appDir != service.AppDir {
			status := m.runner.Status(ctx, service)
			if status.Status != "stopped" {
				return fmt.Errorf("%w: 请先停止应用再修改应用目录", ErrConflict)
			}
		}
	} else {
		input.AppDir = ""
	}
	if err := validateLogSettings(LogSettings{Log: input.Log, RotationMarker: input.RotationMarker}); err != nil {
		return err
	}
	inventory, err := save(id, input)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.installInventoryLocked(inventory)
	m.statusGeneration++
	return nil
}

// DeleteServiceRegistration removes only the panel registration. It never stops
// processes or touches application files, so even broken registrations whose
// status is unknown (or running) can be deleted; only active tasks block removal.
func (m *Manager) DeleteServiceRegistration(serviceID string, deleteFromStore func() error) error {
	_, release, err := m.reserveService(serviceID)
	if err != nil {
		return err
	}
	defer release()

	if err := deleteFromStore(); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.services, serviceID)
	delete(m.jarLaunches, serviceID)
	filtered := m.cfg.Services[:0]
	for _, candidate := range m.cfg.Services {
		if candidate.ID != serviceID {
			filtered = append(filtered, candidate)
		}
	}
	m.cfg.Services = filtered
	for id, group := range m.groups {
		members := group.Services[:0]
		for _, member := range group.Services {
			if member != serviceID {
				members = append(members, member)
			}
		}
		group.Services = members
		m.groups[id] = group
	}
	for index := range m.cfg.Groups {
		if group, ok := m.groups[m.cfg.Groups[index].ID]; ok {
			m.cfg.Groups[index] = group
		}
	}
	m.statusGeneration++
	m.mu.Unlock()
	return nil
}

func (m *Manager) DeleteEmptyGroup(groupID string, deleteFromStore func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	group, exists := m.groups[groupID]
	if !exists {
		return ErrNotFound
	}
	if len(group.Services) != 0 {
		return ErrGroupNotEmpty
	}
	if err := deleteFromStore(); err != nil {
		return err
	}
	delete(m.groups, groupID)
	filtered := m.cfg.Groups[:0]
	for _, candidate := range m.cfg.Groups {
		if candidate.ID != groupID {
			filtered = append(filtered, candidate)
		}
	}
	m.cfg.Groups = filtered
	m.statusGeneration++
	return nil
}

func (m *Manager) UpdateGroupSettings(groupID string, settings GroupSettings, save func(string, GroupSettings) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	group, exists := m.groups[groupID]
	if !exists {
		return ErrNotFound
	}
	for _, serviceID := range group.Services {
		if _, busy := m.reserved[serviceID]; busy {
			return errServiceBusy
		}
	}
	if err := save(groupID, settings); err != nil {
		return err
	}
	group.StartMode = settings.StartMode
	group.Services = slices.Clone(settings.ServiceIDs)
	m.groups[groupID] = group
	for i := range m.cfg.Groups {
		if m.cfg.Groups[i].ID == groupID {
			m.cfg.Groups[i] = group
			break
		}
	}
	m.statusGeneration++
	return nil
}

func (m *Manager) Job(id string) (Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return cloneJob(job), true
}

// WithReservedService excludes lifecycle and inventory operations while fn runs.
func (m *Manager) WithReservedService(id string, fn func(Service) error) error {
	service, release, err := m.reserveService(id)
	if err != nil {
		return err
	}
	defer release()
	return fn(service)
}

// Jobs returns every active job and the 50 most recent completed jobs.
func (m *Manager) Jobs() []Job {
	m.mu.RLock()
	defer m.mu.RUnlock()
	jobs := make([]Job, 0, len(m.jobs))
	for _, job := range m.jobs {
		jobs = append(jobs, cloneJob(job))
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].CreatedAt.After(jobs[j].CreatedAt) })
	result := make([]Job, 0, len(jobs))
	completed := 0
	for _, job := range jobs {
		if job.Status == "succeeded" || job.Status == "failed" {
			completed++
			if completed > 50 {
				continue
			}
		}
		result = append(result, job)
	}
	return result
}

func cloneJob(job Job) Job {
	job.Steps = append([]Step(nil), job.Steps...)
	for i := range job.Steps {
		if job.Steps[i].Jar != nil {
			change := *job.Steps[i].Jar
			job.Steps[i].Jar = &change
		}
	}
	return job
}

func (m *Manager) Service(id string) (Service, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	service, ok := m.services[id]
	return service, ok
}

func (m *Manager) Groups() []Group {
	m.mu.RLock()
	defer m.mu.RUnlock()
	groups := append([]Group(nil), m.cfg.Groups...)
	for i := range groups {
		groups[i].Services = append([]string{}, groups[i].Services...)
	}
	return groups
}

func (m *Manager) ServicesInGroup(group Group) []Service {
	m.mu.RLock()
	defer m.mu.RUnlock()
	services := make([]Service, 0, len(group.Services))
	for _, id := range group.Services {
		if service, ok := m.services[id]; ok {
			services = append(services, service)
		}
	}
	return services
}

func (m *Manager) Status(ctx context.Context, id string) ServiceStatus {
	service, ok := m.Service(id)
	if !ok {
		return ServiceStatus{Status: "unknown"}
	}
	return m.runner.Status(ctx, service)
}

// StatusGeneration identifies refreshes started before the last operation step
// or inventory change that could affect the service list.
func (m *Manager) StatusGeneration() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.statusGeneration
}

func newID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}
