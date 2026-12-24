package expression

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestSharedHelpersAcrossTemplateAndExpr(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, template, expression string
		want                       any
	}{
		{"ip", `{{ "192.0.2.1" | isIP }}`, `isIP("192.0.2.1")`, true},
		{"invalid ip", `{{ "localhost" | isIP }}`, `isIP("localhost")`, false},
		{"ipv6", `{{ "::1" | isIPv6 }}`, `isIPv6("::1")`, true},
		{"private", `{{ "fd00::2" | isPrivateIP }}`, `isPrivateIP("fd00::2")`, true},
		{"loopback", `{{ "127.0.0.2" | isLoopbackIP }}`, `isLoopbackIP("127.0.0.2")`, true},
		{"inside", `{{ "10.1.2.3" | cidrContains "10.0.0.0/8" }}`, `cidrContains("10.0.0.0/8", "10.1.2.3")`, true},
		{"outside", `{{ "2001:db9::1" | cidrContains "2001:db8::/32" }}`, `cidrContains("2001:db8::/32", "2001:db9::1")`, false},
		{"mapped inside", `{{ "::ffff:10.0.0.1" | cidrContains "10.0.0.0/8" }}`, `cidrContains("10.0.0.0/8", "::ffff:10.0.0.1")`, true},
		{"zoned inside", `{{ "fe80::1%eth0" | cidrContains "fe80::/10" }}`, `cidrContains("fe80::/10", "fe80::1%eth0")`, true},
		{"join", `{{ "::1" | joinHostPort 8080 }}`, `joinHostPort("::1", 8080)`, "[::1]:8080"},
		{"host", `{{ "[::1]:443" | splitHostPort | get "host" }}`, `splitHostPort("[::1]:443").host`, "::1"},
		{"port", `{{ "localhost:5432" | splitHostPort | get "port" }}`, `splitHostPort("localhost:5432").port`, 5432},
		{"parse duration", `{{ "1h30m" | parseDuration }}`, `parseDuration("1h30m")`, 5400.0},
		{"fraction", `{{ "-250ms" | parseDuration }}`, `parseDuration("-250ms")`, -0.25},
		{"format duration", `{{ 5400 | formatDuration "s" }}`, `formatDuration(5400, "s")`, "1h30m0s"},
		{"round trip", `{{ "2.5ms" | parseDuration | formatDuration "s" }}`, `formatDuration(parseDuration("2.5ms"), "s")`, "2.5ms"},
		{"nanosecond round trip", `{{ "7.919123457s" | parseDuration | formatDuration "s" }}`, `formatDuration(parseDuration("7.919123457s"), "s")`, "7.919123457s"},
		{"elapsed", `{{ "2026-03-29T03:30:00+02:00" | durationBetween "2026-03-29T01:30:00+01:00" }}`, `durationBetween("2026-03-29T01:30:00+01:00", "2026-03-29T03:30:00+02:00")`, 3600.0},
		{"zone", `{{ "2026-07-01T10:00:00.5Z" | convertTimezone "Europe/Warsaw" }}`, `convertTimezone("2026-07-01T10:00:00.5Z", "Europe/Warsaw")`, "2026-07-01T12:00:00.5+02:00"},
		{"bytes", `{{ "512MiB" | parseBytes }}`, `parseBytes("512MiB")`, int64(536870912)},
		{"format bytes", `{{ 1048576 | formatBytes }}`, `formatBytes(1048576)`, "1MiB"},
		{"base32", `{{ "foo" | base32Encode }}`, `base32Encode("foo")`, "MZXW6==="},
		{"decode", `{{ "MZXW6===" | base32Decode }}`, `base32Decode("MZXW6===")`, "foo"},
		{"utf8", `{{ "żółć" | base32Encode | base32Decode }}`, `base32Decode(base32Encode("żółć"))`, "żółć"},
		{"mime", `{{ "logo.PNG" | pathExt | mimeTypeByExtension }}`, `mimeTypeByExtension(pathExt("logo.PNG"))`, "image/png"},
		{"name", `{{ "Jan Kowalski <jan@example.com>" | parseEmail | get "name" }}`, `parseEmail("Jan Kowalski <jan@example.com>").name`, "Jan Kowalski"},
		{"email", `{{ "jan@example.com" | parseEmail | get "address" }}`, `parseEmail("jan@example.com").address`, "jan@example.com"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := renderTemplate(test.template)
			if err != nil || got != fmt.Sprint(test.want) {
				t.Fatalf("template = %q, %v, want %v", got, err, test.want)
			}
			value, err := Eval(test.expression, map[string]any{})
			if err != nil || value != test.want {
				t.Fatalf("Expr = %#v, %v, want %#v", value, err, test.want)
			}
		})
	}
}

func TestSharedHelpersRejectInvalidInput(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ template, expression string }{
		{`{{ cidrContains "bad" "::1" }}`, `cidrContains("bad", "::1")`},
		{`{{ cidrContains "::/0" "bad" }}`, `cidrContains("::/0", "bad")`},
		{`{{ "[::1]" | joinHostPort 80 }}`, `joinHostPort("[::1]", 80)`},
		{`{{ "host" | joinHostPort 65536 }}`, `joinHostPort("host", 65536)`},
		{`{{ "host" | joinHostPort 1.5 }}`, `joinHostPort("host", 1.5)`},
		{`{{ splitHostPort "::1:80" }}`, `splitHostPort("::1:80")`},
		{`{{ splitHostPort "x:http" }}`, `splitHostPort("x:http")`},
		{`{{ parseDuration "1d" }}`, `parseDuration("1d")`},
		{`{{ formatDuration "s1h" 1 }}`, `formatDuration(1, "s1h")`},
		{`{{ formatDuration "h" 999999999 }}`, `formatDuration(999999999, "h")`},
		{`{{ formatDuration "h" 1e300 }}`, `formatDuration(1e300, "h")`},
		{`{{ durationBetween "1000-01-01T00:00:00Z" "2000-01-01T00:00:00Z" }}`, `durationBetween("1000-01-01T00:00:00Z", "2000-01-01T00:00:00Z")`},
		{`{{ convertTimezone "Bad/Zone" "2026-01-01T00:00:00Z" }}`, `convertTimezone("2026-01-01T00:00:00Z", "Bad/Zone")`},
		{`{{ parseBytes "12MB" }}`, `parseBytes("12MB")`},
		{`{{ formatBytes 1.5 }}`, `formatBytes(1.5)`},
		{`{{ base32Decode "MY" }}`, `base32Decode("MY")`},
		{`{{ base32Decode "74======" }}`, `base32Decode("74======")`},
		{`{{ parseEmail "bad" }}`, `parseEmail("bad")`},
	} {
		t.Run(test.expression, func(t *testing.T) {
			t.Parallel()
			if _, err := renderTemplate(test.template); err == nil {
				t.Errorf("template accepted %s", test.template)
			}
			if _, err := Eval(test.expression, map[string]any{}); err == nil {
				t.Errorf("Expr accepted %s", test.expression)
			}
		})
	}
}

func TestSharedHelpersReportDynamicTypeErrors(t *testing.T) {
	t.Parallel()
	env := map[string]any{"vars": map[string]any{"bad": false}}
	for _, source := range []string{
		`isIP(vars.bad)`, `cidrContains("::/0", vars.bad)`, `joinHostPort(vars.bad, 80)`,
		`parseDuration(vars.bad)`, `formatDuration(1, vars.bad)`, `parseEmail(vars.bad)`,
	} {
		_, err := Eval(source, env)
		if err == nil || !strings.Contains(err.Error(), "must be a string") {
			t.Errorf("%s: expected a string type error, got %v", source, err)
		}
	}
}

func TestFormatDurationAcceptsJSONNumbers(t *testing.T) {
	t.Parallel()
	for number, want := range map[json.Number]string{"1.5": "1.5s", "90": "1m30s", "1e3": "16m40s"} {
		got, err := FormatDuration(number, "s")
		if err != nil || got != want {
			t.Errorf("FormatDuration(%s) = %q, %v, want %q", number, got, err, want)
		}
	}
	if _, err := FormatDuration(math.NaN(), "s"); err == nil {
		t.Error("FormatDuration accepted NaN")
	}
}

func TestTemplateSecondsAvoidScientificNotation(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`{{ "336h" | parseDuration }}`,
		`{{ durationBetween "2026-01-01T00:00:00Z" "2026-01-15T00:00:00Z" }}`,
	} {
		got, err := renderTemplate(source)
		if err != nil || got != "1209600" {
			t.Errorf("%s = %q, %v, want 1209600", source, got, err)
		}
	}
}
