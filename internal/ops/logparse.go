package ops

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

var logHead = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?)\s+(.*)$`)
var logLevel = regexp.MustCompile(`^(?:(?:\d+|\[[^\]]*\])\s+)*(TRACE|DEBUG|INFO|WARN|ERROR|FATAL)\b`)
var stackFrame = regexp.MustCompile(`(?m)^\s*(?:at [\w.$]+\(|Caused by:|Suppressed:)`)

// ParseLogHead recognizes supported event headers without interpreting message words as levels.
func ParseLogHead(line string, location *time.Location) (time.Time, string, bool) {
	stamp, level := "", "UNKNOWN"
	if strings.HasPrefix(strings.TrimSpace(line), "{") {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &obj) == nil {
			for _, key := range []string{"timestamp", "@timestamp"} {
				if json.Unmarshal(obj[key], &stamp) == nil && stamp != "" {
					break
				}
			}
			for _, key := range []string{"level", "log.level"} {
				var s string
				if json.Unmarshal(obj[key], &s) == nil {
					level = strings.ToUpper(s)
					break
				}
			}
		}
	} else if m := logHead.FindStringSubmatch(line); m != nil {
		stamp = m[1]
		if l := logLevel.FindStringSubmatch(m[2]); l != nil {
			level = l[1]
		}
	}
	switch level {
	case "TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL":
	default:
		level = "UNKNOWN"
	}
	stamp = strings.ReplaceAll(stamp, ",", ".")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999-0700", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999"} {
		if t, err := time.ParseInLocation(layout, stamp, location); err == nil {
			return t, level, true
		}
	}
	return time.Time{}, level, false
}

func LogAnomalyReasons(level, text string) []string {
	reasons := []string{}
	if strings.HasPrefix(strings.TrimSpace(text), "{") {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(text), &obj) == nil {
			for _, key := range []string{"message", "stack_trace", "error.stack_trace"} {
				var value string
				if json.Unmarshal(obj[key], &value) == nil {
					text += "\n" + value
				}
			}
		}
	}
	if level == "ERROR" || level == "FATAL" || level == "WARN" {
		reasons = append(reasons, "原始 "+level)
	}
	if stackFrame.MatchString(text) {
		reasons = append(reasons, "Java 异常堆栈")
	}
	for _, pair := range [][2]string{{"OutOfMemoryError", "内存不足异常"}, {"Connection refused", "连接拒绝"}} {
		if strings.Contains(text, pair[0]) {
			reasons = append(reasons, pair[1])
		}
	}
	return reasons
}
