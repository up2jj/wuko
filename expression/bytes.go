package expression

import "github.com/up2jj/wuko/internal/bytesize"

// ParseBytes returns the byte count for an integer size such as 512MiB.
func ParseBytes(value string) (int64, error) {
	return bytesize.Parse(value)
}

// FormatBytes renders a non-negative integer byte count without rounding.
func FormatBytes(value any) (string, error) {
	count, err := utilityInt64("byte count", value)
	if err != nil {
		return "", err
	}
	return bytesize.Format(count)
}
