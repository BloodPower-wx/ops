package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"jarops/internal/ops"
)

const securityTestPassword = "correct horse"

// securityTestHandler 只构造登录需要的依赖，manager 和 repository 为 nil 不影响登录路由。
func securityTestHandler(t *testing.T) http.Handler {
	t.Helper()
	config, err := ops.LoadConfig(strings.NewReader("server:\n  password: 'correct horse'\n  db_path: ./data/jar-ops.db\n"))
	if err != nil {
		t.Fatal(err)
	}
	return NewHandler(config, nil, nil)
}

func attemptLogin(handler http.Handler, remoteAddr, password string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"password":`+strconv.Quote(password)+`}`))
	request.RemoteAddr = remoteAddr
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestLoginRateLimitBlocksAfterRepeatedFailures(t *testing.T) {
	handler := securityTestHandler(t)
	const ip = "203.0.113.7"
	// 同一 IP 的不同源端口必须共享计数，否则换个连接就能绕过限速。
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		response := attemptLogin(handler, net.JoinHostPort(ip, strconv.Itoa(40000+attempt)), "wrong password")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	blocked := attemptLogin(handler, net.JoinHostPort(ip, "41000"), "wrong password")
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("status after %d failures = %d, want %d", loginFailureLimit, blocked.Code, http.StatusTooManyRequests)
	}
	if contentType := blocked.Header().Get("Content-Type"); !strings.Contains(contentType, "application/json") {
		t.Errorf("429 content-type = %q, want JSON", contentType)
	}
	var body map[string]string
	if err := json.Unmarshal(blocked.Body.Bytes(), &body); err != nil || body["error"] == "" {
		t.Errorf("429 body = %s, want an error message", blocked.Body.String())
	}
	retryAfter := blocked.Header().Get("Retry-After")
	seconds, err := strconv.Atoi(retryAfter)
	if err != nil || seconds < 1 || seconds > int(loginFailureWindow/time.Second) {
		t.Errorf("Retry-After = %q, want an integer between 1 and %d", retryAfter, int(loginFailureWindow/time.Second))
	}
	// 限速在验证密码之前生效，窗口内即使提交正确密码也保持 429，避免绕过锁定期。
	if response := attemptLogin(handler, net.JoinHostPort(ip, "41001"), securityTestPassword); response.Code != http.StatusTooManyRequests {
		t.Errorf("correct password during block = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
}

func TestLoginSuccessResetsRateLimitCounter(t *testing.T) {
	handler := securityTestHandler(t)
	const remoteAddr = "198.51.100.9:55555"
	for attempt := 1; attempt < loginFailureLimit; attempt++ {
		if response := attemptLogin(handler, remoteAddr, "wrong password"); response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if response := attemptLogin(handler, remoteAddr, securityTestPassword); response.Code != http.StatusOK {
		t.Fatalf("successful login status = %d, want %d", response.Code, http.StatusOK)
	}
	// 计数已清零：再失败满阈值次仍然都是 401，第 21 次才 429。
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		response := attemptLogin(handler, remoteAddr, "wrong password")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d after successful login = %d, want %d (counter was not reset)", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if response := attemptLogin(handler, remoteAddr, "wrong password"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("failure after reset threshold = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
}

func TestLoginRateLimitIsScopedPerClientAddress(t *testing.T) {
	handler := securityTestHandler(t)
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		attemptLogin(handler, net.JoinHostPort("192.0.2.44", strconv.Itoa(50000+attempt)), "wrong password")
	}
	if response := attemptLogin(handler, "192.0.2.44:51000", "wrong password"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("limited address status = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
	if response := attemptLogin(handler, "192.0.2.45:51000", "wrong password"); response.Code != http.StatusUnauthorized {
		t.Fatalf("other address status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if response := attemptLogin(handler, "192.0.2.45:51001", securityTestPassword); response.Code != http.StatusOK {
		t.Fatalf("other address login status = %d, want %d", response.Code, http.StatusOK)
	}
}

func TestLoginRateLimitHandlesUnparsableRemoteAddr(t *testing.T) {
	handler := securityTestHandler(t)
	// 没有端口的 RemoteAddr 解析失败，按约定使用整串作为限速键。
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		if response := attemptLogin(handler, "unix-socket-client", "wrong password"); response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if response := attemptLogin(handler, "unix-socket-client", "wrong password"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("unparsed address status = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
	// 空 RemoteAddr 也不能 panic，并且独立计数。
	if response := attemptLogin(handler, "", "wrong password"); response.Code != http.StatusUnauthorized {
		t.Fatalf("empty RemoteAddr status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestLoginLimiterBoundsTrackedAddresses(t *testing.T) {
	limiter := newLoginLimiter()
	now := time.Now()
	for index := 0; index <= maxLoginFailureEntries; index++ {
		limiter.recordFailure("198.51.100."+strconv.Itoa(index), now)
	}
	limiter.mu.Lock()
	size := len(limiter.entries)
	limiter.mu.Unlock()
	if size > maxLoginFailureEntries {
		t.Fatalf("tracked addresses = %d, want at most %d", size, maxLoginFailureEntries)
	}
}

func TestReadArchiveRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "app.log-2026-01-01.gz")
	writeGzipArchive(t, target, "first\nsecond\n")

	lines, truncated, err := readArchive(target)
	if err != nil {
		t.Fatalf("regular archive error = %v", err)
	}
	if truncated || len(lines) != 2 || lines[0] != "first" || lines[1] != "second" {
		t.Fatalf("regular archive = %#v (truncated %v), want two lines", lines, truncated)
	}

	link := filepath.Join(dir, "app.log-2026-01-02.gz")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	lines, truncated, err = readArchive(link)
	if err == nil {
		t.Fatalf("symlink archive was followed: %#v", lines)
	}
	if lines != nil || truncated {
		t.Fatalf("symlink archive returned %#v (truncated %v), want nothing", lines, truncated)
	}
	if info, statErr := os.Lstat(link); statErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink archive was modified: info = %v, error = %v", info, statErr)
	}
}

func TestReadArchiveReportsMissingFile(t *testing.T) {
	_, _, err := readArchive(filepath.Join(t.TempDir(), "missing.log-2026-01-01.gz"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing archive error = %v, want os.ErrNotExist", err)
	}
}

func TestAPIResponsesSetSecurityHeaders(t *testing.T) {
	handler := testHandler(t)
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	}
	for _, path := range []string{"/api/session", "/api/groups", "/api/does-not-exist"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		for header, value := range want {
			if got := response.Header().Get(header); got != value {
				t.Errorf("GET %s %s = %q, want %q", path, header, got, value)
			}
		}
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, want no-store", path, got)
		}
	}
}

func TestStaticResponsesDoNotGetAPISecurityHeaders(t *testing.T) {
	handler := testHandler(t)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("static index status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, header := range []string{"X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if got := response.Header().Get(header); got != "" {
			t.Errorf("static response %s = %q, want unset", header, got)
		}
	}
}

func writeGzipArchive(t *testing.T, path, content string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// securityTestHandlerWithProxies 在 server.trusted_proxies 下构造 handler，
// trustedProxies 是 YAML 列表项（已带缩进的 `- 127.0.0.1/32` 行）。
func securityTestHandlerWithProxies(t *testing.T, trustedProxies string) http.Handler {
	t.Helper()
	config, err := ops.LoadConfig(strings.NewReader(
		"server:\n  password: 'correct horse'\n  db_path: ./data/jar-ops.db\n  trusted_proxies:\n" + trustedProxies))
	if err != nil {
		t.Fatal(err)
	}
	return NewHandler(config, nil, nil)
}

func attemptLoginViaProxy(handler http.Handler, remoteAddr, forwardedFor, realIP, password string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"password":`+strconv.Quote(password)+`}`))
	request.RemoteAddr = remoteAddr
	request.Header.Set("Content-Type", "application/json")
	if forwardedFor != "" {
		request.Header.Set("X-Forwarded-For", forwardedFor)
	}
	if realIP != "" {
		request.Header.Set("X-Real-IP", realIP)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestLoginRateLimitUsesForwardedAddressFromTrustedProxy(t *testing.T) {
	handler := securityTestHandlerWithProxies(t, "    - 127.0.0.0/8\n")
	const client = "198.51.100.10"
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		response := attemptLoginViaProxy(handler, "127.0.0.1:40000", client, "", "wrong password")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if blocked := attemptLoginViaProxy(handler, "127.0.0.1:40001", client, "", "wrong password"); blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("status for the throttled client = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
	// 反向代理下的另一个客户端必须有自己的桶，不能被同一条隧道连坐。
	if other := attemptLoginViaProxy(handler, "127.0.0.1:40002", "198.51.100.11", "", "wrong password"); other.Code != http.StatusUnauthorized {
		t.Fatalf("status for a different client = %d, want %d", other.Code, http.StatusUnauthorized)
	}
	if ok := attemptLoginViaProxy(handler, "127.0.0.1:40003", "198.51.100.11", "", securityTestPassword); ok.Code != http.StatusOK {
		t.Fatalf("login for a different client = %d, want %d", ok.Code, http.StatusOK)
	}
}

func TestLoginRateLimitIgnoresForwardedAddressWithoutTrustedProxy(t *testing.T) {
	handler := securityTestHandler(t)
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		// 未配置受信代理时，伪造的 X-Forwarded-For 不允许换桶。
		response := attemptLoginViaProxy(handler, "127.0.0.1:41000", fmt.Sprintf("198.51.100.%d", attempt), "", "wrong password")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if blocked := attemptLoginViaProxy(handler, "127.0.0.1:41001", "203.0.113.99", "", "wrong password"); blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("status with spoofed X-Forwarded-For = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
}

func TestLoginRateLimitIgnoresForwardedAddressFromUntrustedPeer(t *testing.T) {
	handler := securityTestHandlerWithProxies(t, "    - 10.0.0.0/8\n")
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		// 直连方不在受信网段内，它自己填的头必须被忽略。
		response := attemptLoginViaProxy(handler, "203.0.113.9:42000", fmt.Sprintf("198.51.100.%d", attempt), "", "wrong password")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if blocked := attemptLoginViaProxy(handler, "203.0.113.9:42001", "198.51.100.200", "", "wrong password"); blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("status with spoofed header from untrusted peer = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
}

func TestLoginRateLimitUsesRightmostUntrustedForwardedAddress(t *testing.T) {
	handler := securityTestHandlerWithProxies(t, "    - 127.0.0.1/32\n")
	// 客户端可以在左侧预填任意地址，最右侧才是代理追加的真实来源。
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		response := attemptLoginViaProxy(handler, "127.0.0.1:43000",
			fmt.Sprintf("1.2.3.%d, 203.0.113.50", attempt), "", "wrong password")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if blocked := attemptLoginViaProxy(handler, "127.0.0.1:43001", "9.9.9.9, 203.0.113.50", "", "wrong password"); blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("status for reused rightmost address = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
	if other := attemptLoginViaProxy(handler, "127.0.0.1:43002", "9.9.9.9, 203.0.113.51", "", "wrong password"); other.Code != http.StatusUnauthorized {
		t.Fatalf("status for a new rightmost address = %d, want %d", other.Code, http.StatusUnauthorized)
	}
}

func TestLoginRateLimitFallsBackToXRealIP(t *testing.T) {
	// 单个 IP 写法等价于 /32 主机路由，同时覆盖 X-Real-IP 回退路径。
	handler := securityTestHandlerWithProxies(t, "    - 127.0.0.1\n")
	const client = "198.51.100.30"
	for attempt := 1; attempt <= loginFailureLimit; attempt++ {
		response := attemptLoginViaProxy(handler, "127.0.0.1:44000", "", client, "wrong password")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}
	if blocked := attemptLoginViaProxy(handler, "127.0.0.1:44001", "", client, "wrong password"); blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("status via X-Real-IP = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
	if other := attemptLoginViaProxy(handler, "127.0.0.1:44002", "", "198.51.100.31", "wrong password"); other.Code != http.StatusUnauthorized {
		t.Fatalf("status for another X-Real-IP = %d, want %d", other.Code, http.StatusUnauthorized)
	}
}

func TestTrustedProxyUsesRightmostAddressWhenForwardedChainExceedsLimit(t *testing.T) {
	handler := securityTestHandlerWithProxies(t, "    - 127.0.0.1/32\n")
	spoofed := strings.Repeat("198.51.100.12, ", maxForwardedHops)
	for i := 0; i < loginFailureLimit; i++ {
		response := attemptLoginViaProxy(handler, "127.0.0.1:40000", spoofed+"203.0.113.50", "", "wrong")
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, response.Code)
		}
	}
	blocked := attemptLoginViaProxy(handler, "127.0.0.1:40000", strings.Repeat("198.51.100.13, ", maxForwardedHops)+"203.0.113.50", "", "wrong")
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("real client bypassed limit: %d", blocked.Code)
	}
}

type blockingLoginBody struct {
	entered chan<- struct{}
	release <-chan struct{}
	once    sync.Once
	body    *strings.Reader
}

func (b *blockingLoginBody) Read(p []byte) (int, error) {
	b.once.Do(func() { b.entered <- struct{}{}; <-b.release })
	return b.body.Read(p)
}

func TestLoginRateLimitReservesConcurrentAttempts(t *testing.T) {
	handler := securityTestHandler(t)
	total := loginFailureLimit + 1
	entered := make(chan struct{}, total)
	results := make(chan int, total)
	release := make(chan struct{})
	var closeOnce sync.Once
	defer closeOnce.Do(func() { close(release) })
	for i := 0; i < total; i++ {
		go func() {
			body := &blockingLoginBody{entered: entered, release: release, body: strings.NewReader(`{"password":"wrong"}`)}
			req := httptest.NewRequest(http.MethodPost, "/api/login", io.NopCloser(body))
			req.RemoteAddr = "203.0.113.9:4444"
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			results <- res.Code
		}()
	}
	statuses := make([]int, 0, total)
	for arrived := 0; arrived < total; arrived++ {
		select {
		case <-entered:
		case status := <-results:
			statuses = append(statuses, status)
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent login requests did not reach limiter")
		}
	}
	closeOnce.Do(func() { close(release) })
	for len(statuses) < total {
		select {
		case status := <-results:
			statuses = append(statuses, status)
		case <-time.After(10 * time.Second):
			t.Fatal("login requests did not finish")
		}
	}
	unauthorized, limited := 0, 0
	for _, status := range statuses {
		switch status {
		case http.StatusUnauthorized:
			unauthorized++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("unexpected status %d", status)
		}
	}
	if unauthorized != loginFailureLimit || limited != 1 {
		t.Fatalf("unauthorized=%d limited=%d; want %d and 1", unauthorized, limited, loginFailureLimit)
	}
}
