package ops

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// InstallBuiltinScript gives flock a stable file to re-execute. Script versions
// use separate paths so replacing the panel cannot change an in-flight command.
func InstallBuiltinScript(dataDir string, source []byte) (string, error) {
	dir := filepath.Join(dataDir, ".jar-ops-runtime")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return "", fmt.Errorf("script runtime directory must be a private directory: %s", dir)
	}

	path := filepath.Join(dir, fmt.Sprintf("app-%x.sh", sha256.Sum256(source)))
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return "", fmt.Errorf("invalid built-in script file: %s", path)
		}
		current, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if bytes.Equal(current, source) {
			return path, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	file, err := os.CreateTemp(dir, "install-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(source)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return "", err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}

func canonicalAppDir(path string) (string, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, '\x00') {
		return "", fmt.Errorf("应用目录必须是绝对路径")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("无法访问应用目录 %s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("无法访问应用目录 %s: %w", path, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("应用目录不是目录: %s", path)
	}
	return resolved, nil
}
