package bytesize

import (
	"math"
	"testing"
)

func TestFormatRoundTripsExactSizes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		count int64
		want  string
	}{
		{0, "0B"}, {1024, "1KiB"}, {1536, "1536B"}, {1 << 20, "1MiB"},
		{3 << 30, "3GiB"}, {2 << 40, "2TiB"}, {math.MaxInt64, "9223372036854775807B"},
	} {
		text, err := Format(test.count)
		if err != nil || text != test.want {
			t.Errorf("Format(%d) = %q, %v, want %q", test.count, text, err, test.want)
		}
		got, err := Parse(text)
		if err != nil || got != test.count {
			t.Errorf("Parse(%q) = %d, %v, want %d", text, got, err, test.count)
		}
	}
}

func TestRejectInvalidSizes(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "1", "-1B", "+1B", "1.5MiB", "1KB", "8388608TiB", "9223372036854775808B"} {
		if _, err := Parse(value); err == nil {
			t.Errorf("Parse accepted %q", value)
		}
	}
	if _, err := Format(-1); err == nil {
		t.Error("Format accepted a negative count")
	}
}
