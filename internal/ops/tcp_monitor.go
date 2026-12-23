package ops

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	DefaultTCPMonitorInterval = 60
	minTCPMonitorInterval     = 15
	maxTCPMonitorInterval     = math.MaxInt64 / int64(time.Second)
	tcpProbeLimit             = 2
	tcpProbeTimeout           = 3 * time.Second
)

var ErrTCPMonitorAddressInUse = errors.New("该地址已登记为监测项。")

type TCPMonitorInput struct {
	Name            string `json:"name"`
	Address         string `json:"address"`
	IntervalSeconds int64  `json:"intervalSeconds"`
}

func (input TCPMonitorInput) interval() time.Duration {
	return time.Duration(input.IntervalSeconds) * time.Second
}

type tcpMonitorConfig struct {
	ID string `json:"id"`
	TCPMonitorInput
	Enabled bool `json:"enabled"`
}

type TCPMonitorStatus struct {
	tcpMonitorConfig
	State     string     `json:"state"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	ElapsedMS *int64     `json:"elapsedMs,omitempty"`
	Error     string     `json:"error,omitempty"`
}

type tcpMonitorEntry struct {
	config  tcpMonitorConfig
	readyAt time.Time
	result  *tcpProbeResult
	active  *tcpProbe
}

type tcpProbeResult struct {
	checkedAt time.Time
	elapsedMS int64
	err       string
}

type tcpProbe struct {
	address string
	cancel  context.CancelFunc
}

// TCPMonitor owns both the schedule and the latest results. The database is
// written only when configuration changes, independently of probe frequency.
type TCPMonitor struct {
	repo  *Repository
	probe func(context.Context, string) error
	wake  chan struct{}

	mu      sync.Mutex
	entries map[string]*tcpMonitorEntry
	running map[string]bool
	workers sync.WaitGroup
}

func NewTCPMonitor(repo *Repository) (*TCPMonitor, error) {
	configs, err := repo.loadTCPMonitors()
	if err != nil {
		return nil, err
	}
	m := &TCPMonitor{
		repo: repo, probe: probeTCP, wake: make(chan struct{}, 1),
		entries: make(map[string]*tcpMonitorEntry, len(configs)), running: make(map[string]bool),
	}
	now := time.Now()
	for _, config := range configs {
		m.entries[config.ID] = &tcpMonitorEntry{config: config, readyAt: now}
	}
	return m, nil
}

func (m *TCPMonitor) List() []TCPMonitorStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	statuses := make([]TCPMonitorStatus, 0, len(m.entries))
	for _, entry := range m.entries {
		statuses = append(statuses, entry.status())
	}
	sort.Slice(statuses, func(i, j int) bool {
		if statuses[i].Name == statuses[j].Name {
			return statuses[i].Address < statuses[j].Address
		}
		return statuses[i].Name < statuses[j].Name
	})
	return statuses
}

func (m *TCPMonitor) Create(input TCPMonitorInput) (TCPMonitorStatus, error) {
	input, err := validateTCPMonitorInput(input)
	if err != nil {
		return TCPMonitorStatus{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.addressInUse(input.Address, "") {
		return TCPMonitorStatus{}, ErrTCPMonitorAddressInUse
	}
	id, err := m.repo.insertTCPMonitor(input)
	if err != nil {
		return TCPMonitorStatus{}, err
	}
	entry := &tcpMonitorEntry{
		config:  tcpMonitorConfig{ID: id, TCPMonitorInput: input, Enabled: true},
		readyAt: time.Now(),
	}
	m.entries[id] = entry
	m.notify()
	return entry.status(), nil
}

func (m *TCPMonitor) Update(id string, input TCPMonitorInput) (TCPMonitorStatus, error) {
	input, err := validateTCPMonitorInput(input)
	if err != nil {
		return TCPMonitorStatus{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.entries[id]
	if entry == nil {
		return TCPMonitorStatus{}, ErrNotFound
	}
	if m.addressInUse(input.Address, id) {
		return TCPMonitorStatus{}, ErrTCPMonitorAddressInUse
	}
	if err := m.repo.updateTCPMonitor(id, input); err != nil {
		return TCPMonitorStatus{}, err
	}
	if entry.config.Address != input.Address {
		entry.cancelProbe()
		entry.result = nil
		entry.readyAt = time.Now()
	} else if entry.result != nil {
		entry.readyAt = entry.result.checkedAt.Add(input.interval())
	}
	entry.config.TCPMonitorInput = input
	m.notify()
	return entry.status(), nil
}

func (m *TCPMonitor) SetEnabled(id string, enabled bool) (TCPMonitorStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.entries[id]
	if entry == nil {
		return TCPMonitorStatus{}, ErrNotFound
	}
	if entry.config.Enabled == enabled {
		return entry.status(), nil
	}
	if err := m.repo.setTCPMonitorEnabled(id, enabled); err != nil {
		return TCPMonitorStatus{}, err
	}
	entry.config.Enabled = enabled
	if enabled {
		entry.result = nil
		entry.readyAt = time.Now()
	} else {
		entry.cancelProbe()
	}
	m.notify()
	return entry.status(), nil
}

func (m *TCPMonitor) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.entries[id]
	if entry == nil {
		return ErrNotFound
	}
	if err := m.repo.deleteTCPMonitor(id); err != nil {
		return err
	}
	entry.cancelProbe()
	delete(m.entries, id)
	m.notify()
	return nil
}

func (m *TCPMonitor) addressInUse(address, exceptID string) bool {
	for id, entry := range m.entries {
		if id != exceptID && entry.config.Address == address {
			return true
		}
	}
	return false
}

func (entry *tcpMonitorEntry) cancelProbe() {
	if entry.active != nil {
		entry.active.cancel()
		entry.active = nil
	}
}

func (entry *tcpMonitorEntry) status() TCPMonitorStatus {
	status := TCPMonitorStatus{tcpMonitorConfig: entry.config, State: "pending"}
	if entry.result != nil {
		result := *entry.result
		status.CheckedAt = &result.checkedAt
		status.ElapsedMS = &result.elapsedMS
		status.Error = result.err
		status.State = "up"
		if result.err != "" {
			status.State = "down"
		}
	}
	if !entry.config.Enabled {
		status.State = "paused"
	}
	return status
}

func (m *TCPMonitor) notify() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Run is called once for the lifetime of the server. With no eligible targets
// it sleeps until a configuration change, probe completion, or shutdown.
func (m *TCPMonitor) Run(ctx context.Context) {
	defer m.workers.Wait()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for ctx.Err() == nil {
		var due <-chan time.Time
		if next := m.schedule(ctx, time.Now()); !next.IsZero() {
			timer.Reset(time.Until(next))
			due = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-due:
		}
		timer.Stop()
	}
}

func (m *TCPMonitor) schedule(ctx context.Context, now time.Time) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.running) < tcpProbeLimit && ctx.Err() == nil {
		var next *tcpMonitorEntry
		for _, entry := range m.entries {
			if !entry.config.Enabled || entry.active != nil || m.running[entry.config.Address] {
				continue
			}
			if next == nil || entry.readyAt.Before(next.readyAt) || (entry.readyAt.Equal(next.readyAt) && entry.config.ID < next.config.ID) {
				next = entry
			}
		}
		if next == nil {
			break
		}
		if next.readyAt.After(now) {
			return next.readyAt
		}
		probeCtx, cancel := context.WithTimeout(ctx, tcpProbeTimeout)
		probe := &tcpProbe{address: next.config.Address, cancel: cancel}
		next.active = probe
		m.running[probe.address] = true
		m.workers.Add(1)
		go m.runProbe(probeCtx, next, probe)
	}
	return time.Time{}
}

func (m *TCPMonitor) runProbe(ctx context.Context, entry *tcpMonitorEntry, probe *tcpProbe) {
	defer m.workers.Done()
	start := time.Now()
	err := m.probe(ctx, probe.address)
	finished := time.Now()
	probe.cancel()

	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.running, probe.address)
	if entry.active == probe {
		entry.active = nil
		entry.result = &tcpProbeResult{checkedAt: finished, elapsedMS: finished.Sub(start).Milliseconds(), err: tcpProbeError(err)}
		entry.readyAt = finished.Add(entry.config.interval())
	}
	m.notify()
}

func probeTCP(ctx context.Context, address string) error {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

func tcpProbeError(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "目标拒绝连接。"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "目标网络不可达。"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "连接超时。"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "主机名解析失败。"
	}
	return err.Error()
}

func validateTCPMonitorInput(input TCPMonitorInput) (TCPMonitorInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 80 {
		return input, fmt.Errorf("%w: 名称需为 1 到 80 个字符。", ErrInvalidInput)
	}
	if input.IntervalSeconds < minTCPMonitorInterval || input.IntervalSeconds > maxTCPMonitorInterval {
		return input, fmt.Errorf("%w: 探测间隔需为 %d 到 %d 秒的整数。", ErrInvalidInput, minTCPMonitorInterval, maxTCPMonitorInterval)
	}
	address := strings.TrimSpace(input.Address)
	host, portText, err := net.SplitHostPort(address)
	port, portErr := strconv.ParseUint(portText, 10, 16)
	if err != nil || portErr != nil || port == 0 || len(address) > 300 || strings.IndexFunc(address, unicode.IsSpace) >= 0 || strings.ContainsAny(host, "/\\\x00") {
		return input, fmt.Errorf("%w: 请输入主机名或 IP 加端口，例如 redis.internal:6379。", ErrInvalidInput)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	} else if strings.HasPrefix(address, "[") || !validTCPMonitorHostname(host) {
		return input, fmt.Errorf("%w: 请输入有效的主机名或 IP 地址。", ErrInvalidInput)
	} else {
		host = strings.ToLower(host)
	}
	input.Address = net.JoinHostPort(host, strconv.FormatUint(port, 10))
	return input, nil
}

func validTCPMonitorHostname(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
				return false
			}
		}
	}
	return true
}
