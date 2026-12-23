package ops

import (
	"context"
	"sync"
	"time"
)

type ReadinessStatus struct {
	Status    string     `json:"status"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

func readinessStatus(code string) *ReadinessStatus {
	var status, reason string
	switch code {
	case "":
		return nil
	case "pending":
		return &ReadinessStatus{Status: "unknown", Reason: "等待首次就绪检查"}
	case "ready":
		status = "ready"
	case "process_stopped":
		return &ReadinessStatus{Status: "unknown", Reason: "应用进程未运行，未执行就绪检查"}
	case "process_unknown":
		return &ReadinessStatus{Status: "unknown", Reason: "无法确认进程身份，未执行就绪检查"}
	case "missing_curl":
		status, reason = "unknown", "未找到 curl，无法执行健康检查"
	case "invalid_url":
		status, reason = "unknown", "健康检查 URL 无效，请检查配置中的 HTTP 或 HTTPS 地址"
	case "http_error":
		status, reason = "not_ready", "健康检查 URL 返回了错误状态"
	case "http_timeout":
		status, reason = "not_ready", "健康检查 URL 请求超时"
	case "http_unreachable":
		status, reason = "not_ready", "无法访问健康检查 URL，请检查连接和证书"
	case "port_closed":
		status, reason = "not_ready", "配置的 TCP 端口未监听，请检查应用的端口配置"
	case "port_unavailable":
		status, reason = "unknown", "无法读取监听端口，请检查 ss 或 netstat"
	default:
		status, reason = "unknown", "无法识别就绪检查结果"
	}
	checkedAt := time.Now().UTC()
	return &ReadinessStatus{Status: status, CheckedAt: &checkedAt, Reason: reason}
}

const (
	readinessParallelism = 8
	readinessFreshness   = 10 * time.Second
	readinessRetention   = time.Minute
)

type readinessSampler struct {
	mu        sync.Mutex
	samples   map[string]*readinessSample
	queue     []string
	workers   int
	nextPrune time.Time
}

type readinessSample struct {
	key      string
	queued   bool
	running  bool
	lastUsed time.Time
	result   *ReadinessStatus
}

func (r *ScriptRunner) listStatus(ctx context.Context, service Service) ServiceStatus {
	status, key := r.status(ctx, service, "--readiness-state")
	if key != "" && ctx.Err() == nil {
		if sampled := r.sampleReadiness(service.AppDir, key); sampled != nil {
			status.Readiness = sampled
		}
	}
	return status
}

// Readiness probes only run when requested by the list. Browsers share samples
// and pending requests for the same app and check configuration.
func (r *ScriptRunner) sampleReadiness(appDir, key string) *ReadinessStatus {
	now := time.Now()
	sampler := &r.readiness
	sampler.mu.Lock()
	defer sampler.mu.Unlock()
	if sampler.samples == nil {
		sampler.samples = make(map[string]*readinessSample)
	}
	if now.After(sampler.nextPrune) {
		for directory, sample := range sampler.samples {
			if !sample.queued && !sample.running && now.Sub(sample.lastUsed) > readinessRetention {
				delete(sampler.samples, directory)
			}
		}
		sampler.nextPrune = now.Add(readinessRetention)
	}
	sample := sampler.samples[appDir]
	if sample == nil {
		sample = &readinessSample{key: key}
		sampler.samples[appDir] = sample
	} else if sample.key != key {
		sample.key = key
		sample.result = nil
	}
	sample.lastUsed = now
	if !sample.queued && !sample.running && (sample.result == nil || now.Sub(*sample.result.CheckedAt) >= readinessFreshness) {
		sample.queued = true
		sampler.queue = append(sampler.queue, appDir)
		if sampler.workers < readinessParallelism {
			sampler.workers++
			go r.runReadinessSamples()
		}
	}
	return sample.result
}

func (r *ScriptRunner) runReadinessSamples() {
	sampler := &r.readiness
	for {
		sampler.mu.Lock()
		if len(sampler.queue) == 0 {
			sampler.workers--
			sampler.mu.Unlock()
			return
		}
		appDir := sampler.queue[0]
		sampler.queue[0] = ""
		sampler.queue = sampler.queue[1:]
		sample := sampler.samples[appDir]
		key := sample.key
		sample.queued = false
		sample.running = true
		sampler.mu.Unlock()

		status, observedKey := r.status(context.Background(), Service{AppDir: appDir}, "--readiness", key)
		result := status.Readiness
		if observedKey == "" && status.Status == "unknown" && result == nil {
			checkedAt := time.Now().UTC()
			result = &ReadinessStatus{Status: "unknown", CheckedAt: &checkedAt, Reason: status.StatusReason}
		}
		sampler.mu.Lock()
		sample.running = false
		if sample.key == key && (observedKey == "" || observedKey == key) && result != nil && result.CheckedAt != nil {
			sample.result = result
		}
		sampler.mu.Unlock()
	}
}

// StatusForList optionally includes a readiness probe. Operation checks use
// Status so they can confirm process state independently of network health.
func (m *Manager) StatusForList(ctx context.Context, id string) ServiceStatus {
	service, exists := m.Service(id)
	if !exists {
		return ServiceStatus{Status: "unknown", StatusReason: "应用已从清单中移除"}
	}
	if runner, ok := m.runner.(interface {
		listStatus(context.Context, Service) ServiceStatus
	}); ok && service.AppDir != "" {
		return runner.listStatus(ctx, service)
	}
	return m.runner.Status(ctx, service)
}
