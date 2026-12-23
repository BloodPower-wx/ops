package ops

import (
	"testing"
	"time"
)

func TestParseLogHeads(t *testing.T) {
	loc := time.FixedZone("test", 8*3600)
	for _, tc := range []struct {
		line, level string
		ok          bool
	}{
		{"2026-11-20 14:00:00.123 INFO 12 --- [main] app : ERROR is a message", "INFO", true},
		{"2026-11-20T14:00:00.123+08:00 ERROR 12 --- [main] app : failure", "ERROR", true},
		{`{"@timestamp":"2026-11-20T06:00:00Z","log.level":"WARN","message":"retry"}`, "WARN", true},
		{"at example.Main.run(Main.java:12)", "UNKNOWN", false},
		{"2026-11-20 14:00:00 message mentions ERROR", "UNKNOWN", true},
	} {
		stamp, level, ok := ParseLogHead(tc.line, loc)
		if ok != tc.ok || level != tc.level {
			t.Errorf("%s: %v %s", tc.line, ok, level)
		}
		if ok && stamp.Hour() != 14 && stamp.Hour() != 6 {
			t.Error(stamp)
		}
	}
	stamp, _, _ := ParseLogHead("2026-11-20 14:00:00 INFO message", loc)
	if stamp.UTC().Hour() != 6 {
		t.Fatal(stamp)
	}
}
func TestAnomalyRules(t *testing.T) {
	if len(LogAnomalyReasons("INFO", "ERROR count=0; timeout configured")) != 0 {
		t.Fatal("message words treated as errors")
	}
	if len(LogAnomalyReasons("INFO", "failure\n at example.Main.run(Main.java:12)")) == 0 {
		t.Fatal("missing stack")
	}
}
