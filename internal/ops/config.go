package ops

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server   ServerConfig `yaml:"server"`
	Nginx    NginxConfig  `yaml:"nginx"`
	Groups   []Group      `yaml:"-"`
	Services []Service    `yaml:"-"`
}

type ServerConfig struct {
	LogTimezone    string `yaml:"log_timezone"`
	Listen         string `yaml:"listen"`
	PasswordHash   string `yaml:"-" json:"-"`
	DBPath         string `yaml:"db_path"`
	PublicOrigin   string `yaml:"public_origin"`
	MaxUploadBytes int64  `yaml:"max_upload_bytes"`
	// TrustedProxies 列出允许设置客户端地址头（X-Forwarded-For / X-Real-IP）的
	// 反向代理 IP 或网段。为空表示不信任任何代理头，只使用直连地址。
	TrustedProxies []string `yaml:"trusted_proxies"`

	trustedPrefixes []netip.Prefix
}

const DefaultMaxUploadBytes = 200 << 20

// TrustedProxyPrefixes 返回启动校验时解析好的受信代理网段。
func (c ServerConfig) TrustedProxyPrefixes() []netip.Prefix {
	return c.trustedPrefixes
}

type Group struct {
	ID        string   `yaml:"-" json:"id"`
	Name      string   `yaml:"-" json:"name"`
	StartMode string   `yaml:"-" json:"startMode"`
	Services  []string `yaml:"-" json:"-"`
}

const (
	StartSequential = "sequential"
	StartParallel   = "parallel"
)

type Service struct {
	ID             string      `yaml:"-" json:"id"`
	GroupID        string      `yaml:"-" json:"-"`
	Name           string      `yaml:"-" json:"name"`
	Script         string      `yaml:"-" json:"-"`
	AppDir         string      `yaml:"-" json:"-"`
	Log            string      `yaml:"-" json:"-"`
	RotationMarker string      `yaml:"-" json:"-"`
	Port           string      `yaml:"-" json:"-"`
	AccessURL      string      `yaml:"-" json:"-"`
	LaunchArgs     *LaunchArgs `yaml:"-" json:"-"`
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func validPortNumber(value string) bool {
	if value == "" || len(value) > 5 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	port, err := strconv.Atoi(value)
	return err == nil && port >= 1 && port <= 65535
}

// LoadConfig decodes server settings. Plaintext passwords are hashed before
// returning and require owner-only permissions when reading from an *os.File.
// The SQLite database is the only source of runtime group and service inventory.
func LoadConfig(r io.Reader) (Config, error) {
	var settings struct {
		Server struct {
			ServerConfig `yaml:",inline"`
			Password     string `yaml:"password"`
		} `yaml:"server"`
		Nginx NginxConfig `yaml:"nginx"`
	}
	settings.Server.MaxUploadBytes = DefaultMaxUploadBytes
	decoder := yaml.NewDecoder(r)
	decoder.KnownFields(true)
	if err := decoder.Decode(&settings); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Config{}, fmt.Errorf("config must contain exactly one YAML document")
		}
		return Config{}, fmt.Errorf("decode trailing config: %w", err)
	}
	if strings.TrimSpace(settings.Server.Password) == "" {
		return Config{}, fmt.Errorf("server.password must not be blank")
	}
	if file, ok := r.(*os.File); ok {
		info, err := file.Stat()
		if err != nil {
			return Config{}, fmt.Errorf("check config file permissions: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return Config{}, fmt.Errorf("server.password requires a regular config file with owner-only permissions (chmod 0600)")
		}
	}
	cfg := Config{Server: settings.Server.ServerConfig, Nginx: settings.Nginx}
	cfg.Nginx.normalize()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	hash, err := HashPassword(settings.Server.Password)
	if err != nil {
		return Config{}, err
	}
	cfg.Server.PasswordHash = hash
	return cfg, nil
}

func (cfg *Config) Validate() error {
	if cfg.Server.LogTimezone != "" {
		if _, err := time.LoadLocation(cfg.Server.LogTimezone); err != nil {
			return fmt.Errorf("invalid server.log_timezone: %w", err)
		}
	}
	if cfg.Server.Listen == "" {
		cfg.Server.Listen = "127.0.0.1:8080"
	}
	host, portText, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		return fmt.Errorf("server.listen must be host:port: %w", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("server.listen port must be between 1 and 65535")
	}
	_ = host // Empty host is valid and has the net/http all-interface meaning.
	if strings.TrimSpace(cfg.Server.DBPath) == "" {
		return fmt.Errorf("server.db_path is required")
	}
	if strings.ContainsRune(cfg.Server.DBPath, '\x00') {
		return fmt.Errorf("server.db_path contains an invalid character")
	}
	if cfg.Server.MaxUploadBytes < 1<<20 || cfg.Server.MaxUploadBytes > 2<<30 {
		return fmt.Errorf("server.max_upload_bytes must be between 1048576 and 2147483648 bytes")
	}
	cfg.Server.PublicOrigin = strings.TrimSpace(cfg.Server.PublicOrigin)
	if cfg.Server.PublicOrigin != "" {
		origin, err := url.Parse(cfg.Server.PublicOrigin)
		if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
			(origin.Path != "" && origin.Path != "/") || origin.ForceQuery || origin.RawQuery != "" || origin.Fragment != "" {
			return fmt.Errorf("server.public_origin must be an HTTPS origin such as https://ops.example")
		}
		cfg.Server.PublicOrigin = "https://" + strings.TrimSuffix(origin.Host, ":443")
	}
	prefixes, err := parseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		return err
	}
	cfg.Server.trustedPrefixes = prefixes
	if err := validateNginxConfig(cfg.Nginx); err != nil {
		return err
	}
	return nil
}

const maxTrustedProxies = 32

// parseTrustedProxies 把配置项解析成网段。允许写单个 IP（视为主机路由）或 CIDR；
// 拒绝空项、无法解析的取值，以及会信任所有来源的 /0 前缀。
func parseTrustedProxies(entries []string) ([]netip.Prefix, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > maxTrustedProxies {
		return nil, fmt.Errorf("server.trusted_proxies supports at most %d entries", maxTrustedProxies)
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		value := strings.TrimSpace(entry)
		if value == "" {
			return nil, fmt.Errorf("server.trusted_proxies must not contain an empty entry")
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			address, addressErr := netip.ParseAddr(value)
			if addressErr != nil {
				return nil, fmt.Errorf("server.trusted_proxies entry %q is not an IP address or CIDR", entry)
			}
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		prefix = prefix.Masked()
		if prefix.Bits() == 0 {
			return nil, fmt.Errorf("server.trusted_proxies must not trust every address (%s); list the proxy network instead", entry)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

func netIsAbsPath(path string) bool {
	return filepath.IsAbs(path)
}

// ValidPasswordHash accepts the versioned PBKDF2-SHA256 format used for the
// single administrator credential: algorithm$iterations$saltHex$digestHex.
func ValidPasswordHash(encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 100_000 || iterations > 2_000_000 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) < 16 || len(salt) > 64 {
		return false
	}
	digest, err := hex.DecodeString(parts[3])
	return err == nil && len(digest) == 32
}

// HashPassword creates a salted PBKDF2-SHA256 verifier for login.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("password must not be empty")
	}
	const iterations = 310_000
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}
	digest := pbkdf2SHA256([]byte(password), salt, iterations)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", iterations, hex.EncodeToString(salt), hex.EncodeToString(digest)), nil
}

// VerifyPassword compares a provided password against a validated PBKDF2 hash.
func VerifyPassword(password, encoded string) bool {
	if !ValidPasswordHash(encoded) {
		return false
	}
	parts := strings.Split(encoded, "$")
	iterations, _ := strconv.Atoi(parts[1])
	salt, _ := hex.DecodeString(parts[2])
	want, _ := hex.DecodeString(parts[3])
	got := pbkdf2SHA256([]byte(password), salt, iterations)
	return subtle.ConstantTimeCompare(got, want) == 1
}

func pbkdf2SHA256(password, salt []byte, iterations int) []byte {
	mac := hmac.New(sha256.New, password)
	first := make([]byte, len(salt)+4)
	copy(first, salt)
	first[len(salt)+3] = 1
	mac.Write(first)
	u := mac.Sum(nil)
	result := append([]byte(nil), u...)
	for round := 1; round < iterations; round++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(nil)
		for i := range result {
			result[i] ^= u[i]
		}
	}
	return result
}
