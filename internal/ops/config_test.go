package ops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validConfigYAML = `
server:
  listen: 127.0.0.1:8080
  password: 'test password'
  db_path: ./data/jar-ops.db
`

func TestLoadConfigReadsServerAndDatabaseSettings(t *testing.T) {
	cfg, err := LoadConfig(strings.NewReader(validConfigYAML))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if cfg.Server.Listen != "127.0.0.1:8080" || cfg.Server.DBPath != "./data/jar-ops.db" {
		t.Fatalf("server config = %#v", cfg.Server)
	}
	if len(cfg.Groups) != 0 || len(cfg.Services) != 0 {
		t.Fatalf("YAML must not populate inventory: %#v", cfg)
	}
}

func TestLoadConfigDefaultsLoopbackAndRejectsInventoryInYAML(t *testing.T) {
	withoutListen := strings.Replace(validConfigYAML, "  listen: 127.0.0.1:8080\n", "", 1)
	cfg, err := LoadConfig(strings.NewReader(withoutListen))
	if err != nil || cfg.Server.Listen != "127.0.0.1:8080" {
		t.Fatalf("default listen = %q, error = %v", cfg.Server.Listen, err)
	}
	withInventory := strings.TrimSpace(validConfigYAML) + "\ngroups: []\n"
	if _, err := LoadConfig(strings.NewReader(withInventory)); err == nil {
		t.Fatal("LoadConfig() accepted groups from YAML")
	}
}

func TestLoadConfigRequiresPrivateFileForPlaintextPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const config = "server:\n  password: 'test # password'\n  db_path: ./data/jar-ops.db\n"
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func() (Config, error) {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		return LoadConfig(file)
	}
	if _, err := load(); err != nil {
		t.Fatalf("private plaintext config rejected: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := load(); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected file permission error, got %v", err)
	}
}

func TestLoadConfigRejectsPasswordHashField(t *testing.T) {
	config := strings.Replace(validConfigYAML, "password: 'test password'", "password_hash: pbkdf2-sha256$100000$00112233445566778899aabbccddeeff$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1)
	if _, err := LoadConfig(strings.NewReader(config)); err == nil || !strings.Contains(err.Error(), "field password_hash not found") {
		t.Fatalf("expected unsupported password_hash field error, got %v", err)
	}
}

func TestLoadConfigRejectsInvalidServerValues(t *testing.T) {
	tests := []struct {
		name string
		edit func(string) string
	}{
		{name: "missing password", edit: func(s string) string {
			return strings.Replace(s, "  password: 'test password'\n", "", 1)
		}},
		{name: "blank password", edit: func(s string) string {
			return "server:\n  password: '  '\n  db_path: ./data/jar-ops.db\n"
		}},
		{name: "invalid listener", edit: func(s string) string { return strings.Replace(s, "127.0.0.1:8080", "localhost:bad", 1) }},
		{name: "missing database path", edit: func(s string) string { return strings.Replace(s, "  db_path: ./data/jar-ops.db\n", "", 1) }},
		{name: "public origin with path", edit: func(s string) string { return s + "  public_origin: https://ops.example/path\n" }},
		{name: "insecure public origin", edit: func(s string) string { return s + "  public_origin: http://ops.example\n" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadConfig(strings.NewReader(tc.edit(validConfigYAML))); err == nil {
				t.Fatal("LoadConfig() unexpectedly succeeded")
			}
		})
	}
}

func TestLoadConfigParsesTrustedProxies(t *testing.T) {
	cfg, err := LoadConfig(strings.NewReader(`server:
  password: 'secret'
  db_path: ./data/jar-ops.db
  trusted_proxies:
    - 127.0.0.1
    - 10.1.2.3/8
    - " ::1 "
`))
	if err != nil {
		t.Fatal(err)
	}
	prefixes := cfg.Server.TrustedProxyPrefixes()
	if len(prefixes) != 3 {
		t.Fatalf("prefix count = %d, want 3", len(prefixes))
	}
	if got := prefixes[0].String(); got != "127.0.0.1/32" {
		t.Errorf("single address prefix = %q, want 127.0.0.1/32", got)
	}
	if got := prefixes[1].String(); got != "10.0.0.0/8" {
		t.Errorf("host bits were not masked: %q", got)
	}
	if got := prefixes[2].String(); got != "::1/128" {
		t.Errorf("ipv6 prefix = %q, want ::1/128", got)
	}
}

func TestLoadConfigRejectsInvalidTrustedProxies(t *testing.T) {
	cases := map[string]string{
		"not an address": "    - ops.example\n",
		"empty entry":    "    - ''\n",
		"trusts all v4":  "    - 0.0.0.0/0\n",
		"trusts all v6":  "    - '::/0'\n",
		"too many":       strings.Repeat("    - 10.0.0.1\n", maxTrustedProxies+1),
	}
	for name, list := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadConfig(strings.NewReader("server:\n  password: 'secret'\n  db_path: ./data/jar-ops.db\n  trusted_proxies:\n" + list)); err == nil {
				t.Fatal("LoadConfig accepted an invalid trusted_proxies list")
			}
		})
	}
}

func TestLoadJARUploadLimit(t *testing.T) {
	for _, tc := range []struct {
		setting string
		want    int64
	}{
		{"", 209715200},
		{"  max_upload_bytes: 1048576\n", 1048576},
		{"  max_upload_bytes: 2147483648\n", 2147483648},
		{"  max_upload_bytes: 0\n", 0},
		{"  max_upload_bytes: 1048575\n", 0},
		{"  max_upload_bytes: 2147483649\n", 0},
	} {
		cfg, err := LoadConfig(strings.NewReader("server:\n  password: correct horse\n  db_path: ops.db\n" + tc.setting))
		if tc.want == 0 {
			if err == nil {
				t.Errorf("accepted %s", tc.setting)
			}
		} else if err != nil || cfg.Server.MaxUploadBytes != tc.want {
			t.Errorf("setting %q: limit = %d, error = %v", tc.setting, cfg.Server.MaxUploadBytes, err)
		}
	}
}
