package web

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "jarops_session"
	sessionLifetime   = 12 * time.Hour

	// 登录失败限速：同一客户端地址在 5 分钟窗口内累计失败 20 次后，窗口结束
	// 前一律返回 429。阈值刻意取得比正常使用宽松得多：单管理员面板几乎不会
	// 在 5 分钟内连续输错 20 次，所以不会误伤正常操作和现有测试，同时把在线
	// 暴力枚举的速率压到每地址每 5 分钟 20 次。
	loginFailureLimit  = 20
	loginFailureWindow = 5 * time.Minute

	// 失败计数表最多保留 4096 个客户端地址。超限时先清理过期条目，仍然超限
	// 就丢弃最久没有失败过的条目，避免攻击者伪造大量来源地址把内存撑爆。
	maxLoginFailureEntries = 4096
	// 过期条目由失败请求惰性触发清理，最多每分钟一次，避免额外的后台 goroutine。
	loginFailureSweepInterval = time.Minute
)

// loginLimiter 只在内存中记录每个客户端地址的登录失败次数，不写入 SQLite；
// 重启进程即清零，对单管理员面板来说可以接受。
type loginLimiter struct {
	mu        sync.Mutex
	entries   map[string]*loginFailureEntry
	lastSweep time.Time
}

type loginFailureEntry struct {
	failures    int
	inFlight    int
	expires     time.Time
	lastFailure time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{entries: make(map[string]*loginFailureEntry)}
}

const maxForwardedHops = 16

// remoteHost 去掉 RemoteAddr 的端口。解析失败（单元测试里的空字符串或裸主机名）
// 时按约定使用整串，这样每种来源仍然各自拥有独立的计数桶。
func remoteHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// clientIP 取用于限速的客户端地址。只有当直连方本身落在 server.trusted_proxies
// 内时才采用代理头，否则一律用直连地址：否则任何客户端都能伪造
// X-Forwarded-For 换一个桶，限速形同虚设。
// 代理头按从右向左取第一个不属于受信网段的地址，因为最右一项才是最后一跳代理
// 亲眼看到的来源，左侧都可以由客户端预先填充。
func (h *handler) clientIP(r *http.Request) string {
	peer := remoteHost(r.RemoteAddr)
	if len(h.trustedProxies) == 0 {
		return peer
	}
	peerAddress, err := netip.ParseAddr(peer)
	if err != nil || !prefixContains(h.trustedProxies, peerAddress) {
		return peer
	}
	candidates := forwardedAddresses(r)
	for index := len(candidates) - 1; index >= 0; index-- {
		address, err := netip.ParseAddr(candidates[index])
		if err != nil || prefixContains(h.trustedProxies, address) {
			continue
		}
		return address.String()
	}
	return peer
}

// forwardedAddresses 收集代理头里的地址；没有 X-Forwarded-For 时退回 X-Real-IP。
// 条目数量设上限，避免过长的头参与限速判定。
func forwardedAddresses(r *http.Request) []string {
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
			values = []string{realIP}
		}
	}
	// The proxy appends the verified peer on the right. Walk from that end so
	// a client cannot push it out of the bounded list with a long prefix.
	addresses := make([]string, 0, maxForwardedHops)
	for index := len(values) - 1; index >= 0 && len(addresses) < maxForwardedHops; index-- {
		value := values[index]
		for len(value) > 0 && len(addresses) < maxForwardedHops {
			separator := strings.LastIndexByte(value, ',')
			part := value[separator+1:]
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				addresses = append(addresses, trimmed)
			}
			if separator < 0 {
				break
			}
			value = value[:separator]
		}
	}
	// clientIP scans right-to-left, so restore the original header order.
	for left, right := 0, len(addresses)-1; left < right; left, right = left+1, right-1 {
		addresses[left], addresses[right] = addresses[right], addresses[left]
	}
	return addresses
}

func prefixContains(prefixes []netip.Prefix, address netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

// retryAfter 报告 ip 是否正处于限速窗口内，以及需要等待多久。
func (l *loginLimiter) retryAfter(ip string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[ip]
	if !ok || !entry.expires.After(now) || entry.failures < loginFailureLimit {
		return 0, false
	}
	return entry.expires.Sub(now), true
}

// reserve counts requests being verified as well as completed failures, so a
// burst cannot all pass the limit before the first password check finishes.
func (l *loginLimiter) reserve(ip string, now time.Time) (*loginFailureEntry, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) >= loginFailureSweepInterval {
		l.sweepLocked(now)
	}
	entry := l.entries[ip]
	if entry == nil {
		if !l.makeRoomLocked(now) {
			return nil, time.Second
		}
		entry = &loginFailureEntry{expires: now.Add(loginFailureWindow)}
		l.entries[ip] = entry
	} else if !entry.expires.After(now) {
		entry.failures = 0
		entry.expires = now.Add(loginFailureWindow)
	}
	if entry.failures+entry.inFlight >= loginFailureLimit {
		return nil, entry.expires.Sub(now)
	}
	entry.inFlight++
	entry.lastFailure = now
	return entry, 0
}

func (l *loginLimiter) finish(ip string, entry *loginFailureEntry, success bool, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries[ip] != entry {
		return
	}
	entry.inFlight--
	if !entry.expires.After(now) {
		entry.failures = 0
		entry.expires = now.Add(loginFailureWindow)
	}
	if success {
		entry.failures = 0
		if entry.inFlight == 0 {
			delete(l.entries, ip)
		}
	} else {
		entry.failures++
		entry.lastFailure = now
	}
}

// recordFailure 为 ip 记一次失败。固定窗口从首次失败开始计时，窗口到期后重新计数。
func (l *loginLimiter) recordFailure(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) >= loginFailureSweepInterval {
		l.sweepLocked(now)
	}
	entry, ok := l.entries[ip]
	if !ok {
		if !l.makeRoomLocked(now) {
			return
		}
		entry = &loginFailureEntry{expires: now.Add(loginFailureWindow)}
		l.entries[ip] = entry
	} else if !entry.expires.After(now) {
		entry.failures = 0
		entry.expires = now.Add(loginFailureWindow)
	}
	entry.failures++
	entry.lastFailure = now
}

// reset 在登录成功后清空该地址的失败计数。
func (l *loginLimiter) reset(ip string) {
	l.mu.Lock()
	delete(l.entries, ip)
	l.mu.Unlock()
}

func (l *loginLimiter) sweepLocked(now time.Time) {
	for ip, entry := range l.entries {
		if entry.inFlight == 0 && !entry.expires.After(now) {
			delete(l.entries, ip)
		}
	}
	l.lastSweep = now
}

func (l *loginLimiter) makeRoomLocked(now time.Time) bool {
	if len(l.entries) < maxLoginFailureEntries {
		return true
	}
	l.sweepLocked(now)
	for len(l.entries) >= maxLoginFailureEntries {
		oldestIP, found := "", false
		var oldest time.Time
		for ip, entry := range l.entries {
			if entry.inFlight > 0 {
				continue
			}
			if !found || entry.lastFailure.Before(oldest) {
				oldestIP, oldest, found = ip, entry.lastFailure, true
			}
		}
		if !found {
			return false
		}
		delete(l.entries, oldestIP)
	}
	return true
}

// writeRateLimited 返回 429 和以秒为单位的 Retry-After，前端会直接展示 error 文案。
func writeRateLimited(w http.ResponseWriter, wait time.Duration) {
	seconds := int(wait / time.Second)
	if wait%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeError(w, http.StatusTooManyRequests, "登录失败次数过多，请稍后再试。")
}

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: make(map[string]time.Time)}
}

func (s *sessionStore) create() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	s.mu.Lock()
	now := time.Now()
	for session, expires := range s.sessions {
		if !expires.After(now) {
			delete(s.sessions, session)
		}
	}
	s.sessions[token] = now.Add(sessionLifetime)
	s.mu.Unlock()
	return token, nil
}

func (s *sessionStore) valid(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expires, ok := s.sessions[token]
	if !ok {
		return false
	}
	if time.Now().After(expires) {
		delete(s.sessions, token)
		return false
	}
	return true
}

func (s *sessionStore) delete(token string) {
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

func (h *handler) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.hasSession(r) {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if r.Method != http.MethodGet && !sameOrigin(r, h.config.Server.PublicOrigin) {
			writeError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *handler) hasSession(r *http.Request) bool {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return false
	}
	return h.sessions.valid(cookie.Value)
}

func (h *handler) secureSessionCookie(r *http.Request) bool {
	return r.TLS != nil || h.config.Server.PublicOrigin != ""
}

func sameOrigin(r *http.Request, publicOrigin string) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if publicOrigin != "" {
		return strings.EqualFold(origin, publicOrigin)
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	if r.TLS != nil {
		return u.Scheme == "https"
	}
	return u.Scheme == "http"
}
