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

func exprPathRel(values ...any) (any, error) {
	base, err := utilityString("pathRel base", values[0])
	if err != nil {
		return nil, err
	}
	target, err := utilityString("pathRel target", values[1])
	if err != nil {
		return nil, err
	}
	return filepath.Rel(base, target)
}

func exprPathIsAbs(values ...any) (any, error) {
	path, err := utilityString("pathIsAbs value", values[0])
	if err != nil {
		return nil, err
	}
	return filepath.IsAbs(path), nil
}

func exprPathMatch(values ...any) (any, error) {
	pattern, err := utilityString("pathMatch pattern", values[0])
	if err != nil {
		return nil, err
	}
	name, err := utilityString("pathMatch name", values[1])
	if err != nil {
		return nil, err
	}
	return filepath.Match(pattern, name)
}
