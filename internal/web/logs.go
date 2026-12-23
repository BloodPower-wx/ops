package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"jarops/internal/ops"
)

const (
	defaultLogLines  = 200
	maxLogLines      = 1000
	maxTailBytes     = 1 << 20
	maxLiveLineBytes = 64 << 10
	maxArchiveBytes  = 1 << 20
	maxArchiveLines  = 1000
)

var errLogNotRegular = errors.New("log is not a regular file")

func (h *handler) logs(w http.ResponseWriter, r *http.Request) {
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "service not found")
		return
	}
	lineCount := defaultLogLines
	if raw := r.URL.Query().Get("lines"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxLogLines {
			writeError(w, http.StatusBadRequest, "lines must be between 1 and 1000")
			return
		}
		lineCount = parsed
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming is unavailable")
		return
	}
	markerInfo := statOptional(service.RotationMarker)
	lines, carry, discard, fileInfo, offset, readErr := readTail(service.Log, lineCount)
	problem := logProblem(readErr)
	if !h.hasSession(r) {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !writeSSE(w, flusher, "snapshot", map[string]any{"lines": lines, "path": service.Log, "problem": problem}) {
		return
	}
	h.followLog(r, w, flusher, service, fileInfo, offset, markerInfo, problem, carry, discard)
}

func (h *handler) followLog(r *http.Request, w http.ResponseWriter, flusher http.Flusher, service ops.Service, previousFile os.FileInfo, offset int64, previousMarker os.FileInfo, previousProblem string, carry []byte, discardLongLine bool) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	lastKeepalive := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
		if !h.hasSession(r) {
			return
		}
		file, currentFile, err := openLog(service.Log)
		var lines []string
		if err == nil {
			marker := statOptional(service.RotationMarker)
			reset := previousFile == nil || !os.SameFile(previousFile, currentFile) || currentFile.Size() < offset || markerChanged(previousMarker, marker)
			if reset {
				offset = 0
				carry = nil
				discardLongLine = false
			}
			if currentFile.Size() > offset {
				data, nextOffset, rangeErr := readRange(file, offset, currentFile.Size(), maxTailBytes/4)
				err = rangeErr
				if err == nil {
					offset = nextOffset
					lines, carry, discardLongLine = splitLiveLines(carry, data, discardLongLine)
				}
			}
			_ = file.Close()
			previousFile = currentFile
			previousMarker = marker
		} else if errors.Is(err, os.ErrNotExist) {
			previousFile = nil
		}
		if problem := logProblem(err); problem != previousProblem {
			if !writeSSE(w, flusher, "file-status", map[string]string{"problem": problem}) {
				return
			}
			previousProblem = problem
		}
		for _, line := range lines {
			if !h.hasSession(r) || !writeSSE(w, flusher, "line", map[string]string{"line": line}) {
				return
			}
		}
		if time.Since(lastKeepalive) >= 15*time.Second {
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
			lastKeepalive = time.Now()
		}
	}
}

func openLog(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errLogNotRegular
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err = file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, errLogNotRegular
	}
	return file, info, nil
}

func logProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, os.ErrNotExist):
		return "日志文件不存在。请检查路径，或等待应用首次输出。"
	case errors.Is(err, os.ErrPermission):
		return "面板账号无法读取日志文件，请检查文件和目录权限。"
	case errors.Is(err, errLogNotRegular):
		return "日志路径需要指向普通文件，请检查是否填成了目录。"
	default:
		return "无法读取日志文件，请检查路径和文件状态。"
	}
}

// readTail returns only complete lines and carries an unfinished final line into
// the live follower. The offset reflects bytes actually read if truncation races us.
func readTail(path string, count int) ([]string, []byte, bool, os.FileInfo, int64, error) {
	file, info, err := openLog(path)
	if err != nil {
		return []string{}, nil, false, nil, 0, err
	}
	defer file.Close()
	start := info.Size() - maxTailBytes
	if start < 0 {
		start = 0
	}
	data := make([]byte, info.Size()-start)
	n, err := file.ReadAt(data, start)
	if err != nil && err != io.EOF {
		return []string{}, nil, false, nil, 0, err
	}
	data = data[:n]
	offset := start + int64(n)
	if start > 0 {
		if newline := bytes.IndexByte(data, '\n'); newline >= 0 {
			data = data[newline+1:]
		} else {
			return []string{}, nil, true, info, offset, nil
		}
	}
	lines, carry, discard := splitLiveLines(nil, data, false)
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	if lines == nil {
		lines = []string{}
	}
	return lines, carry, discard, info, offset, nil
}

func splitLiveLines(carry, data []byte, discardLongLine bool) ([]string, []byte, bool) {
	combined := append(append([]byte(nil), carry...), data...)
	var lines []string
	if discardLongLine {
		if newline := bytes.IndexByte(combined, '\n'); newline >= 0 {
			combined = combined[newline+1:]
			discardLongLine = false
		} else {
			return nil, nil, true
		}
	}
	parts := bytes.Split(combined, []byte{'\n'})
	for _, line := range parts[:len(parts)-1] {
		lines = append(lines, clampLine(line))
	}
	carry = parts[len(parts)-1]
	if len(carry) > maxLiveLineBytes {
		lines = append(lines, clampLine(carry))
		carry = nil
		discardLongLine = true
	}
	return lines, carry, discardLongLine
}

func clampLine(line []byte) string {
	if len(line) > maxLiveLineBytes {
		return string(line[:maxLiveLineBytes]) + "… [line truncated]"
	}
	return string(line)
}

func readRange(file *os.File, offset, end int64, max int64) ([]byte, int64, error) {
	if end-offset > max {
		end = offset + max
	}
	data := make([]byte, end-offset)
	n, err := file.ReadAt(data, offset)
	if err != nil && err != io.EOF {
		return nil, offset, err
	}
	return data[:n], offset + int64(n), nil
}

func statOptional(path string) os.FileInfo {
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	return info
}

func markerChanged(previous, current os.FileInfo) bool {
	if previous == nil || current == nil {
		return previous != current
	}
	return !os.SameFile(previous, current) || previous.Size() != current.Size() || !previous.ModTime().Equal(current.ModTime())
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, event string, payload any) bool {
	data, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func (h *handler) listArchives(w http.ResponseWriter, r *http.Request) {
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "service not found")
		return
	}
	dates, err := archiveDates(service.Log)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list log archives")
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"dates": dates})
}

func (h *handler) archive(w http.ResponseWriter, r *http.Request) {
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "service not found")
		return
	}
	date := r.PathValue("date")
	path, err := archivePath(service.Log, date)
	if err != nil {
		writeError(w, http.StatusBadRequest, "date must use YYYY-MM-DD format")
		return
	}
	lines, truncated, err := readArchive(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "log archive not found")
		} else {
			writeError(w, http.StatusInternalServerError, "could not read log archive")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"date": date, "lines": lines, "truncated": truncated})
}

func archiveDates(logPath string) ([]string, error) {
	directory := filepath.Dir(logPath)
	base := filepath.Base(logPath) + "-"
	entries, err := os.ReadDir(directory)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	}
	dates := make([]string, 0)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, base) || !strings.HasSuffix(name, ".gz") || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		date := strings.TrimSuffix(strings.TrimPrefix(name, base), ".gz")
		if _, err := parseArchiveDate(date); err == nil && entry.Type().IsRegular() {
			dates = append(dates, date)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dates)))
	return dates, nil
}

func archivePath(logPath, date string) (string, error) {
	if _, err := parseArchiveDate(date); err != nil {
		return "", err
	}
	return logPath + "-" + date + ".gz", nil
}

func parseArchiveDate(date string) (time.Time, error) {
	parsed, err := time.Parse("2006-01-02", date)
	if err != nil || parsed.Format("2006-01-02") != date {
		return time.Time{}, fmt.Errorf("invalid date")
	}
	return parsed, nil
}

// readArchive reads one rotated gzip archive without following a symlink.
// O_NOFOLLOW closes the Lstat/open race: the returned descriptor can only refer
// to the regular file that was at path when it was opened, never to a link
// target, which matches the file-browsing policy in files.go. O_NONBLOCK keeps
// a FIFO planted at the archive path from blocking the open; the Fstat check
// below then rejects it as a non-regular file. The error keeps wrapping
// os.ErrNotExist so the HTTP handler still answers 404 for missing archives.
func readArchive(path string) ([]string, bool, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return nil, false, fmt.Errorf("archive is not a regular file")
	}
	defer file.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, false, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, false, fmt.Errorf("archive is not a regular file")
	}
	gz, err := gzip.NewReader(file)
	if err != nil {
		return nil, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(gz, maxArchiveBytes+1))
	closeErr := gz.Close()
	if readErr != nil {
		return nil, false, readErr
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	truncated := len(data) > maxArchiveBytes
	if truncated {
		data = data[:maxArchiveBytes]
	}
	all := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(all) == 1 && all[0] == "" {
		all = []string{}
	}
	if len(all) > maxArchiveLines {
		all = all[:maxArchiveLines]
		truncated = true
	}
	return all, truncated, nil
}

// multiLogs tails up to four registered files over one authenticated connection.
func (h *handler) multiLogs(w http.ResponseWriter, r *http.Request) {
	ids := r.URL.Query()["app"]
	if len(ids) == 0 || len(ids) > 4 {
		writeError(w, http.StatusBadRequest, "select one to four applications")
		return
	}
	type state struct {
		service      ops.Service
		info, marker os.FileInfo
		offset       int64
		carry        []byte
		discard      bool
		problem      string
	}
	states := make([]*state, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			writeError(w, http.StatusBadRequest, "duplicate application")
			return
		}
		seen[id] = true
		service, ok := h.manager.Service(id)
		if !ok {
			writeError(w, http.StatusNotFound, "service not found")
			return
		}
		states = append(states, &state{service: service})
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	for _, s := range states {
		marker := statOptional(s.service.RotationMarker)
		lines, carry, discard, info, offset, err := readTail(s.service.Log, defaultLogLines)
		s.info, s.offset, s.marker, s.problem, s.carry, s.discard = info, offset, marker, logProblem(err), carry, discard
		if !writeSSE(w, flusher, "snapshot", map[string]any{"serviceId": s.service.ID, "lines": lines, "path": s.service.Log, "problem": s.problem}) {
			return
		}
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	lastKeepalive := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
		if !h.hasSession(r) {
			return
		}
		for _, s := range states {
			file, info, err := openLog(s.service.Log)
			var lines []string
			if err == nil {
				marker := statOptional(s.service.RotationMarker)
				if s.info == nil || !os.SameFile(s.info, info) || info.Size() < s.offset || markerChanged(s.marker, marker) {
					s.offset = 0
					s.carry = nil
					s.discard = false
				}
				if info.Size() > s.offset {
					var data []byte
					data, s.offset, err = readRange(file, s.offset, info.Size(), maxTailBytes/4)
					if err == nil {
						lines, s.carry, s.discard = splitLiveLines(s.carry, data, s.discard)
					}
				}
				_ = file.Close()
				s.info, s.marker = info, marker
			} else if errors.Is(err, os.ErrNotExist) {
				s.info = nil
			}
			if problem := logProblem(err); problem != s.problem {
				s.problem = problem
				if !writeSSE(w, flusher, "file-status", map[string]string{"serviceId": s.service.ID, "problem": problem}) {
					return
				}
			}
			for _, line := range lines {
				if !writeSSE(w, flusher, "line", map[string]string{"serviceId": s.service.ID, "line": line}) {
					return
				}
			}
		}
		if time.Since(lastKeepalive) >= 15*time.Second {
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
			lastKeepalive = time.Now()
		}
	}
}
