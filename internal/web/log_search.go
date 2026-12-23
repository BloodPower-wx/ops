package web

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"jarops/internal/ops"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type logSearchEntry struct {
	Time      time.Time `json:"time"`
	Level     string    `json:"level"`
	Text      string    `json:"text"`
	Source    string    `json:"source"`
	Line      int       `json:"line"`
	Reasons   []string  `json:"matchReasons"`
	Before    []string  `json:"before"`
	After     []string  `json:"after"`
	Truncated bool      `json:"contentTruncated"`
}
type logSearchResult struct {
	Entries   []*logSearchEntry `json:"entries"`
	Complete  bool              `json:"scanComplete"`
	Truncated bool              `json:"resultsTruncated"`
	Warnings  []string          `json:"warnings"`
	Zone      string            `json:"logTimezone"`
	Files     int               `json:"scannedFiles"`
	Bytes     int64             `json:"scannedBytes"`
	Matches   int               `json:"matches"`
	Unknown   int               `json:"unrecognizedLines"`
}

func (h *handler) searchLogs(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, 404, "service not found")
		return
	}
	q := r.URL.Query()
	from, e1 := time.Parse(time.RFC3339Nano, q.Get("from"))
	to, e2 := time.Parse(time.RFC3339Nano, q.Get("to"))
	mode := q.Get("mode")
	if e1 != nil || e2 != nil || !from.Before(to) || to.Sub(from) > 7*24*time.Hour || utf8.RuneCountInString(q.Get("q")) > 256 || (mode != "levels" && mode != "suspected" && mode != "all") {
		writeError(w, 400, "时间范围需有效且不超过 7 天；检索模式或关键词无效")
		return
	}
	levels := q.Get("levels")
	if levels == "" {
		levels = "ERROR,FATAL,WARN"
	}
	allowed := map[string]bool{}
	for _, v := range strings.Split(levels, ",") {
		switch v {
		case "TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL", "UNKNOWN":
			allowed[v] = true
		default:
			writeError(w, 400, "invalid levels")
			return
		}
	}
	select {
	case h.logSearchSlots <- struct{}{}:
		defer func() { <-h.logSearchSlots }()
	default:
		writeError(w, 429, "已有日志检索正在执行，请稍后重试")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	loc := time.Local
	if h.config.Server.LogTimezone != "" {
		loc, _ = time.LoadLocation(h.config.Server.LogTimezone)
	}
	result := logSearchResult{Entries: []*logSearchEntry{}, Warnings: []string{}, Complete: true, Zone: loc.String() + " (" + time.Now().In(loc).Format("MST -07:00") + ")"}
	paths := []string{svc.Log}
	dir, dirErr := os.Open(filepath.Dir(svc.Log))
	if dirErr != nil {
		result.Complete = false
		result.Warnings = append(result.Warnings, "归档目录不可读")
	} else {
		defer dir.Close()
		enumerated := 0
		for {
			if ctx.Err() != nil || enumerated >= 8192 {
				result.Complete = false
				result.Warnings = append(result.Warnings, "目录枚举达到预算，归档可能未全部发现")
				break
			}
			batch, err := dir.ReadDir(128)
			enumerated += len(batch)
			for _, entry := range batch {
				name := entry.Name()
				base := filepath.Base(svc.Log) + "-"
				if !strings.HasPrefix(name, base) || !strings.HasSuffix(name, ".gz") || !entry.Type().IsRegular() {
					continue
				}
				date := strings.TrimSuffix(strings.TrimPrefix(name, base), ".gz")
				if _, err := parseArchiveDate(date); err == nil {
					if len(paths) >= 128 {
						result.Complete = false
						continue
					}
					paths = append(paths, filepath.Join(filepath.Dir(svc.Log), name))
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				result.Complete = false
				result.Warnings = append(result.Warnings, "归档目录读取失败")
				break
			}
		}
		if !result.Complete {
			result.Warnings = append(result.Warnings, "归档覆盖可能不完整，请结合原文核对")
		}
	}
	keyword := strings.ToLower(q.Get("q"))
	for i, path := range paths {
		if i >= 128 || result.Bytes >= 256<<20 || ctx.Err() != nil {
			result.Complete = false
			result.Warnings = append(result.Warnings, "达到扫描预算，结果仅覆盖已扫描部分")
			break
		}
		err := scanSearchFile(ctx, path, loc, &result, func(entry *logSearchEntry) {
			entry.Reasons = ops.LogAnomalyReasons(entry.Level, entry.Text)
			if entry.Time.Before(from) || !entry.Time.Before(to) || !strings.Contains(strings.ToLower(entry.Text), keyword) {
				return
			}
			if mode == "levels" && !allowed[entry.Level] || mode == "suspected" && len(entry.Reasons) == 0 {
				return
			}
			result.Matches++
			result.Entries = append(result.Entries, entry)
			sort.SliceStable(result.Entries, func(i, j int) bool { return result.Entries[i].Time.After(result.Entries[j].Time) })
			if len(result.Entries) > 100 {
				result.Entries = result.Entries[:100]
				result.Truncated = true
			}
		})
		if err != nil {
			result.Complete = false
			result.Warnings = append(result.Warnings, filepath.Base(path)+": "+err.Error())
		}
	}
	// Bound encoded responses as well as individual event sizes.
	size := 0
	keep := 0
	for _, e := range result.Entries {
		n := len(e.Text)
		for _, s := range e.Before {
			n += len(s)
		}
		for _, s := range e.After {
			n += len(s)
		}
		if size+n > 256<<10 {
			result.Truncated = true
			break
		}
		size += n
		keep++
	}
	result.Entries = result.Entries[:keep]
	writeJSON(w, http.StatusOK, result)
}

func scanSearchFile(ctx context.Context, path string, loc *time.Location, res *logSearchResult, emit func(*logSearchEntry)) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errLogNotRegular
	}
	res.Files++
	var reader io.Reader = io.NewSectionReader(file, 0, info.Size())
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return err
		}
		defer gz.Close()
		reader = gz
	}
	br := bufio.NewReaderSize(reader, 64<<10)
	var current *logSearchEntry
	var pending []*logSearchEntry
	history := []string{}
	lineNo := 0
	finish := func() {
		if current != nil {
			if current.Truncated {
				res.Warnings = appendUniqueWarning(res.Warnings, "存在超长事件，正文与关键词匹配范围已截断；请结合原文核对")
			}
			emit(current)
			pending = append(pending, current)
			current = nil
		}
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if res.Bytes >= 256<<20 {
			return fmt.Errorf("达到解压扫描字节上限")
		}
		chunk, readErr := br.ReadSlice('\n')
		res.Bytes += int64(len(chunk))
		lineNo++
		long := readErr == bufio.ErrBufferFull
		text := strings.TrimRight(string(chunk), "\r\n")
		contextLine := text
		if len(contextLine) > 1024 {
			contextLine = strings.Clone(contextLine[:1024]) + " [上下文行已截断]"
		}
		if long {
			for readErr == bufio.ErrBufferFull {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if res.Bytes >= 256<<20 {
					return fmt.Errorf("达到扫描上限")
				}
				chunk, readErr = br.ReadSlice('\n')
				res.Bytes += int64(len(chunk))
			}
		}
		if len(text) > 0 || readErr == nil {
			for _, e := range pending {
				if len(e.After) < 10 {
					e.After = append(e.After, contextLine)
				}
			}
			active := pending[:0]
			for _, e := range pending {
				if len(e.After) < 10 {
					active = append(active, e)
				}
			}
			pending = active
			stamp, level, head := ops.ParseLogHead(text, loc)
			if head {
				finish()
				current = &logSearchEntry{Time: stamp, Level: level, Text: text, Source: filepath.Base(path), Line: lineNo, Before: append([]string{}, history...), After: []string{}, Truncated: long}
				// The new header is the first line after the preceding event.
				if len(pending) > 0 {
					pending[len(pending)-1].After = append(pending[len(pending)-1].After, contextLine)
				}
			} else if current != nil {
				if len(current.Text)+len(text)+1 <= 64<<10 {
					current.Text += "\n" + text
				} else {
					current.Truncated = true
				}
				current.Truncated = current.Truncated || long
			} else {
				res.Unknown++
			}
			history = append(history, contextLine)
			if len(history) > 10 {
				history = history[1:]
			}
		}
		if readErr != nil {
			finish()
			if readErr != io.EOF {
				return readErr
			}
			break
		}
	}
	after, err := file.Stat()
	if err != nil {
		return err
	}
	now, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, now) || after.Size() < info.Size() {
		return fmt.Errorf("扫描期间日志发生轮转或截断")
	}
	return nil
}

func appendUniqueWarning(warnings []string, message string) []string {
	for _, w := range warnings {
		if w == message {
			return warnings
		}
	}
	return append(warnings, message)
}
