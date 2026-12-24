package expression

import (
	"fmt"
	"strings"
	"testing"
)

func TestPathHelpersAcrossTemplateAndExpr(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, template, expression string
		want                       any
	}{
		{"base", `{{ "src/cmd/" | pathBase }}`, `pathBase("src/cmd/")`, "cmd"},
		{"dir", `{{ "src/cmd/main.go" | pathDir }}`, `pathDir("src/cmd/main.go")`, "src/cmd"},
		{"ext", `{{ "app.tar.gz" | pathExt }}`, `pathExt("app.tar.gz")`, ".gz"},
		{"dotfile ext", `{{ ".env" | pathExt }}`, `pathExt(".env")`, ".env"},
		{"stem", `{{ "dist/app.tar.gz" | pathStem }}`, `pathStem("dist/app.tar.gz")`, "app.tar"},
		{"dotfile stem", `{{ "dir/.env" | pathStem }}`, `pathStem("dir/.env")`, ".env"},
		{"dotfile suffix", `{{ ".env.local" | pathStem }}`, `pathStem(".env.local")`, ".env"},
		{"parent", `{{ ".." | pathStem }}`, `pathStem("..")`, ".."},
		{"double dot stem", `{{ "..foo" | pathStem }}`, `pathStem("..foo")`, "..foo"},
		{"only dots stem", `{{ "a/..." | pathStem }}`, `pathStem("a/...")`, "..."},
		{"join", `{{ "app" | pathJoin "dist" "" "linux" }}`, `pathJoin("dist", "", "linux", "app")`, "dist/linux/app"},
		{"empty join", `{{ pathJoin }}`, `pathJoin()`, ""},
		{"clean", `{{ "a//b/../c" | pathClean }}`, `pathClean("a//b/../c")`, "a/c"},
		{"relative", `{{ "src/cmd" | pathRel "src/pkg" }}`, `pathRel("src/pkg", "src/cmd")`, "../cmd"},
		{"absolute", `{{ "/tmp/file" | pathIsAbs }}`, `pathIsAbs("/tmp/file")`, true},
		{"match", `{{ "src/main.go" | pathMatch "src/*.go" }}`, `pathMatch("src/*.go", "src/main.go")`, true},
		{"separator", `{{ "src/main.go" | pathMatch "*.go" }}`, `pathMatch("*.go", "src/main.go")`, false},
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

func TestPathHelpersRejectInvalidArguments(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, template, expression string }{
		{"pattern", `{{ pathMatch "[" "file" }}`, `pathMatch("[", "file")`},
		{"mixed roots", `{{ pathRel "src" "/tmp" }}`, `pathRel("src", "/tmp")`},
		{"missing argument", `{{ pathRel "src" }}`, `pathRel("src")`},
		{"wrong type", `{{ pathJoin "src" 42 }}`, `pathJoin("src", 42)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := renderTemplate(test.template); err == nil {
				t.Fatalf("template accepted %s", test.template)
			}
			if _, err := Eval(test.expression, map[string]any{}); err == nil {
				t.Fatalf("Expr accepted %s", test.expression)
			}
		})
	}
}

func TestPathHelpersReportDynamicTypeErrors(t *testing.T) {
	t.Parallel()
	env := map[string]any{"vars": map[string]any{"value": 42}}
	for _, source := range []string{
		`pathBase(vars.value)`, `pathJoin("a", vars.value)`, `pathIsAbs(vars.value)`,
		`pathRel("a", vars.value)`, `pathMatch(vars.value, "a")`,
	} {
		_, err := Eval(source, env)
		if err == nil || !strings.Contains(err.Error(), "must be a string") {
			t.Errorf("%s: expected a string type error, got %v", source, err)
		}
	}
}
