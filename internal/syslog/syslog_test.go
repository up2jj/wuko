package syslog

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFormatRecordLimitsLength(t *testing.T) {
	t.Parallel()
	for name, message := range map[string]string{
		"ascii":     strings.Repeat("x", 10_000),
		"multibyte": strings.Repeat("ż", 10_000),
		"offset":    "x" + strings.Repeat("ż", 10_000),
		"invalid":   strings.Repeat("\xff", 1500),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record := formatRecord("wuko", "user", "info", message)
			if len(record) > maxRecordBytes || len(record) < maxRecordBytes-utf8.UTFMax || !utf8.Valid(record) || !strings.HasSuffix(string(record), "...") {
				t.Fatalf("record has %d bytes, valid = %t: %q", len(record), utf8.Valid(record), record)
			}
		})
	}
	if record := string(formatRecord("wuko", "user", "info", "short\nmessage")); !strings.HasSuffix(record, "]: short message") {
		t.Fatalf("short record = %q", record)
	}
}
