// Package bytesize handles the integer binary sizes used by file steps and expressions.
package bytesize

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

var sizeUnits = []struct {
	suffix     string
	multiplier int64
}{
	{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1},
}

// Parse reads an unsigned decimal quantity and a binary unit.
func Parse(value string) (int64, error) {
	for _, unit := range sizeUnits {
		if !strings.HasSuffix(value, unit.suffix) {
			continue
		}
		number := strings.TrimSuffix(value, unit.suffix)
		if number == "" || strings.HasPrefix(number, "+") || strings.HasPrefix(number, "-") {
			break
		}
		parsed, err := strconv.ParseInt(number, 10, 64)
		if err != nil || parsed > math.MaxInt64/unit.multiplier {
			break
		}
		return parsed * unit.multiplier, nil
	}
	return 0, fmt.Errorf("size must be a non-negative integer followed by B, KiB, MiB, GiB, or TiB")
}

// Format uses the largest exact unit so Parse can recover the original count.
func Format(value int64) (string, error) {
	if value < 0 {
		return "", fmt.Errorf("byte count must be non-negative")
	}
	for _, unit := range sizeUnits {
		if value > 0 && value%unit.multiplier == 0 {
			return strconv.FormatInt(value/unit.multiplier, 10) + unit.suffix, nil
		}
	}
	return "0B", nil
}
