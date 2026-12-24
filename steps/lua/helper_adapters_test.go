package lua

import (
	"testing"

	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/step"
)

func TestLuaNetworkTimeSizeAndEncodingHelpers(t *testing.T) {
	t.Parallel()
	runner := steptest.Build(t, New, map[string]any{"source": `
local h = wuko.helpers
assert(h.is_ip("localhost") == false)
assert(h.is_ipv6("::1") and h.is_loopback_ip("::1"))
assert(h.is_private_ip("10.0.0.1"))
assert(h.cidr_contains("10.0.0.0/8", "10.1.2.3"))
assert(h.cidr_contains("10.0.0.0/8", "192.0.2.1") == false)
local endpoint = h.split_host_port("[::1]:8080")
assert(endpoint.host == "::1" and endpoint.port == 8080)
assert(h.join_host_port(endpoint.host, endpoint.port) == "[::1]:8080")
assert(h.join_host_port("", "0") == ":0")
assert(h.parse_duration("1h30m") == 5400)
assert(h.format_duration(5400, "s") == "1h30m0s")
assert(h.format_duration(1.5, "ms") == "1.5ms")
local start = "2026-01-01T10:00:00Z"
assert(h.duration_between(start, "2026-01-01T10:59:59.5+01:00") == -0.5)
assert(h.convert_timezone(start, "Europe/Warsaw") == "2026-01-01T11:00:00+01:00")
assert(h.parse_bytes("512MiB") == 536870912)
assert(h.format_bytes(1048576) == "1MiB")
assert(h.base32_encode("foo") == "MZXW6===")
assert(h.base32_decode("MZXW6===") == "foo")
assert(h.mime_type_by_extension(".png") == "image/png")
local mailbox = h.parse_email("Jan Kowalski <jan@example.com>")
assert(mailbox.name == "Jan Kowalski" and mailbox.address == "jan@example.com")
`})
	if _, err := runner.Run(t.Context(), step.Request{StepID: "helpers"}); err != nil {
		t.Fatal(err)
	}
}

func TestLuaUtilityHelpersRejectInvalidInput(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`is_ip(123)`, `is_ipv6("::1", 42)`, `cidr_contains("invalid", "::1")`,
		`join_host_port("x", -1)`, `split_host_port("x:65536")`, `parse_email("invalid")`,
		`parse_duration("1")`, `format_duration("1", "s")`, `duration_between("bad", "bad")`,
		`convert_timezone("2026-01-01T00:00:00Z", "Bad/Zone")`,
		`parse_bytes("9007199254740993B")`, `parse_bytes("9223372036854775807B")`, `format_bytes("1")`, `format_bytes(-1)`,
		`base32_encode(1)`, `base32_decode("74======")`, `mime_type_by_extension()`,
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			runner := steptest.Build(t, New, map[string]any{"source": "wuko.helpers." + source})
			if _, err := runner.Run(t.Context(), step.Request{StepID: "helpers"}); err == nil {
				t.Fatalf("Lua accepted %s", source)
			}
		})
	}
}
