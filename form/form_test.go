package form

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.yaml.in/yaml/v3"
)

func TestResolveDynamicChoicesAndSubmitTypedValue(t *testing.T) {
	t.Parallel()
	node := decodeFormNode(t, `
title: Select a pod
fields:
  - variable: pod
    label: Pod
    type: string
    required: true
    from: data.pods
    label_field: name
    value_field: uid
    description_field: status
`)
	definition, err := Decode(node, map[string]any{"pod": nil})
	if err != nil {
		t.Fatal(err)
	}
	fields, err := definition.Resolve(map[string]any{"pod": nil}, map[string]any{"pods": []any{
		map[string]any{"name": "api-123", "uid": "pod-a", "status": "Running"},
		map[string]any{"name": "api-456", "uid": "pod-b", "status": "Pending"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(fields[0].Options) != 2 || fields[0].Options[1].Description != "Pending" {
		t.Fatalf("options = %#v", fields[0].Options)
	}
	values, fieldErrors := Submit(fields, url.Values{"field_0": {"1"}})
	if len(fieldErrors) != 0 {
		t.Fatalf("errors = %#v", fieldErrors)
	}
	if values["pod"] != "pod-b" {
		t.Fatalf("pod = %#v", values["pod"])
	}
}

func TestSecretKeepsExistingValueWithoutRenderingItAsSubmission(t *testing.T) {
	t.Parallel()
	node := decodeFormNode(t, `
title: Credentials
fields:
  - variable: token
    label: Token
    type: string
    required: true
    secret: true
`)
	definition, err := Decode(node, map[string]any{"token": nil})
	if err != nil {
		t.Fatal(err)
	}
	fields, err := definition.Resolve(map[string]any{"token": "existing-secret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	values, fieldErrors := Submit(fields, url.Values{"field_0": {""}})
	if len(fieldErrors) != 0 || values["token"] != "existing-secret" {
		t.Fatalf("values = %#v, errors = %#v", values, fieldErrors)
	}
}

func TestRejectsStepChoiceSource(t *testing.T) {
	t.Parallel()
	node := decodeFormNode(t, `
title: Invalid
fields:
  - variable: pod
    label: Pod
    from: steps.pods.values
`)
	_, err := Decode(node, map[string]any{"pod": nil})
	if err == nil || !strings.Contains(err.Error(), "vars. or data.") {
		t.Fatalf("error = %v", err)
	}
}

func TestArrayChoiceSubmissionPreservesTypedOrder(t *testing.T) {
	t.Parallel()
	node := decodeFormNode(t, `
title: Targets
fields:
  - variable: targets
    label: Targets
    type: array
    choices:
      - {label: One, value: 1}
      - {label: Two, value: 2}
`)
	definition, err := Decode(node, map[string]any{"targets": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	fields, err := definition.Resolve(map[string]any{"targets": []any{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	values, fieldErrors := Submit(fields, url.Values{"field_0": {"1", "0"}})
	if len(fieldErrors) != 0 {
		t.Fatalf("errors = %#v", fieldErrors)
	}
	if diff := cmp.Diff([]any{2, 1}, values["targets"]); diff != "" {
		t.Fatalf("targets mismatch (-want +got):\n%s", diff)
	}
}

func TestEmptyChoicesClearOptionalValuesAndBlockRequiredFields(t *testing.T) {
	t.Parallel()
	vars := map[string]any{"region": "old", "pods": []any{"old"}, "environment": "old", "regions": []any{}}
	node := decodeFormNode(t, `
title: Empty choices
fields:
  - variable: region
    label: Region
    from: vars.regions
  - variable: pods
    label: Pods
    type: array
    from: data.pods
  - variable: environment
    label: Environment
    choices: []
    required: true
`)
	definition, err := Decode(node, vars)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := definition.Resolve(vars, map[string]any{"pods": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	values, fieldErrors := Submit(fields, nil)
	if diff := cmp.Diff(map[string]any{"region": nil, "pods": []any{}}, values); diff != "" {
		t.Fatalf("values mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]string{"environment": "no options available"}, fieldErrors); diff != "" {
		t.Fatalf("field errors mismatch (-want +got):\n%s", diff)
	}

	values, fieldErrors = Submit(fields, url.Values{"field_0": {"staging"}, "field_1": {`["pod"]`}, "field_2": {"0"}})
	if len(values) != 0 || len(fieldErrors) != 3 {
		t.Fatalf("submitted unavailable choices: values = %#v, errors = %#v", values, fieldErrors)
	}
}

func TestSubmitTextWidgets(t *testing.T) {
	t.Parallel()
	vars := map[string]any{"notes": "draft", "date": nil}
	node := decodeFormNode(t, `
title: Release
fields:
  - variable: notes
    label: Notes
    widget: textarea
    max_length: 12
  - variable: date
    label: Date
    type: string
    widget: date
`)
	definition, err := Decode(node, vars)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := definition.Resolve(vars, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, date string
		valid      bool
	}{
		{name: "leap day", date: "2028-02-29", valid: true},
		{name: "optional", valid: true},
		{name: "invalid calendar date", date: "2026-02-29"},
		{name: "wrong format", date: "1/31/2026"},
		{name: "zero year", date: "0000-01-01"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			values, fieldErrors := Submit(fields, url.Values{"field_0": {"hello\r\nworld!"}, "field_1": {tt.date}})
			if values["notes"] != "hello\nworld!" {
				t.Fatalf("notes = %#v, error = %q", values["notes"], fieldErrors["notes"])
			}
			if tt.valid {
				if values["date"] != tt.date || fieldErrors["date"] != "" {
					t.Fatalf("date = %#v, error = %q", values["date"], fieldErrors["date"])
				}
			} else if fieldErrors["date"] == "" {
				t.Fatalf("accepted invalid date %q", tt.date)
			}
		})
	}
}

func TestSubmitRejectsTrailingJSONValues(t *testing.T) {
	t.Parallel()
	fields := []ResolvedField{
		{Field: Field{Variable: "count", Type: TypeNumber}},
		{Field: Field{Variable: "items", Type: TypeArray}},
		{Field: Field{Variable: "config", Type: TypeObject}},
	}
	_, fieldErrors := Submit(fields, url.Values{
		"field_0": {"1 true"},
		"field_1": {`[1] {}`},
		"field_2": {`{} []`},
	})
	for _, variable := range []string{"count", "items", "config"} {
		if fieldErrors[variable] == "" {
			t.Fatalf("errors = %#v, want error for %s", fieldErrors, variable)
		}
	}
}

func decodeFormNode(t *testing.T, body string) *yaml.Node {
	t.Helper()
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(body), &document); err != nil {
		t.Fatal(err)
	}
	return document.Content[0]
}

func TestSubmitAcceptsEmptyOptionalTextWithRules(t *testing.T) {
	t.Parallel()
	minimum := 3
	fields := []ResolvedField{
		{Field: Field{Variable: "tag", Type: TypeString, MinLength: &minimum, pattern: regexp.MustCompile(`^v\d+$`)}},
		{Field: Field{Variable: "name", Type: TypeString, Required: true, MinLength: &minimum}},
	}
	values, fieldErrors := Submit(fields, url.Values{"field_0": {""}, "field_1": {""}})
	if fieldErrors["tag"] != "" || values["tag"] != "" {
		t.Fatalf("optional field: values = %#v, errors = %#v", values, fieldErrors)
	}
	if fieldErrors["name"] == "" {
		t.Fatalf("required field accepted an empty value: %#v", values)
	}
	if _, fieldErrors = Submit(fields, url.Values{"field_0": {"x"}, "field_1": {"abc"}}); fieldErrors["tag"] == "" {
		t.Fatal("a non-empty optional value skipped its rules")
	}
}
