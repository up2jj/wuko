package expression

import (
	"fmt"
	"path/filepath"
	"strings"
)

// PathStem returns the base name without its last extension. Names that would
// leave only dots, such as .env, .. and ..foo, are returned whole so that a stem
// never turns into a reference to the current or parent directory.
func PathStem(path string) string {
	base := filepath.Base(path)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if strings.Trim(stem, ".") == "" {
		return base
	}
	return stem
}

func exprPathJoin(values ...any) (any, error) {
	parts := make([]string, len(values))
	for i, value := range values {
		part, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("pathJoin argument %d must be a string, got %T", i+1, value)
		}
		parts[i] = part
	}
	return filepath.Join(parts...), nil
}
