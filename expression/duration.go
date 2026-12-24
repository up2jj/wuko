package expression

import (
	"encoding/json"
	"fmt"
	"math"
	"time"
)

// ParseDuration returns the signed number of seconds in a Go duration.
func ParseDuration(value string) (float64, error) {
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("parsing duration: %w", err)
	}
	return d.Seconds(), nil
}

var durationUnits = map[string]time.Duration{
	"ns": time.Nanosecond,
	"us": time.Microsecond, "µs": time.Microsecond, "μs": time.Microsecond,
	"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour,
}

// FormatDuration converts a numeric quantity in the given unit to a Go duration.
// Fractional quantities round to the nearest nanosecond.
func FormatDuration(value any, unit string) (string, error) {
	scale, ok := durationUnits[unit]
	if !ok {
		return "", fmt.Errorf("unsupported duration unit %q", unit)
	}
	if number, ok := value.(json.Number); ok {
		if _, err := number.Int64(); err != nil {
			parsed, err := number.Float64()
			if err != nil {
				return "", fmt.Errorf("parsing duration quantity: %w", err)
			}
			value = parsed
		}
	}
	if number, ok := value.(float64); ok {
		nanoseconds := math.Round(number * float64(scale))
		// The negated form also rejects NaN; float64(math.MaxInt64) is 2^63.
		if !(nanoseconds >= math.MinInt64 && nanoseconds < math.MaxInt64) {
			return "", fmt.Errorf("duration is out of range")
		}
		return time.Duration(nanoseconds).String(), nil
	}
	count, err := utilityInt64("duration", value)
	if err != nil {
		return "", err
	}
	duration := time.Duration(count) * scale
	if duration/scale != time.Duration(count) {
		return "", fmt.Errorf("duration is out of range")
	}
	return duration.String(), nil
}

// templateSeconds keeps whole seconds out of the scientific notation that
// text/template uses for large floats.
func templateSeconds(seconds float64, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	if whole := int64(seconds); float64(whole) == seconds {
		return whole, nil
	}
	return seconds, nil
}

// DurationBetween returns end minus start in seconds, accounting for UTC offsets.
func DurationBetween(start, end string) (float64, error) {
	from, err := parseCanonicalTime(start)
	if err != nil {
		return 0, fmt.Errorf("start: %w", err)
	}
	to, err := parseCanonicalTime(end)
	if err != nil {
		return 0, fmt.Errorf("end: %w", err)
	}
	d := to.Sub(from)
	if !from.Add(d).Equal(to) {
		return 0, fmt.Errorf("time difference exceeds the Go duration range")
	}
	return d.Seconds(), nil
}

// ConvertTimezone preserves the instant and formats it with the requested offset.
func ConvertTimezone(value, timezone string) (string, error) {
	return FormatTime(value, DefaultTimeLayout, timezone)
}
