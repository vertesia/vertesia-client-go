package main

import (
	"strings"
	"testing"
)

// As openapi-generator 7.28.0 writes a model with a literal tag, a required enum and a nullable
// enum.
const generated = `package openapi

import (
	"encoding/json"
	"fmt"
)

type Task struct{}

func (o *Task) validateStringEnumValues(data []byte) error {
	var fields struct {
		Type   json.RawMessage ` + "`json:\"type\"`" + `
		Status json.RawMessage ` + "`json:\"status\"`" + `
		Method json.RawMessage ` + "`json:\"billing_method\"`" + `
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if raw := fields.Type; raw != nil {
		if string(raw) == "null" {
			return fmt.Errorf("invalid null value for property %s", "type")
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if value != "activity" {
			return fmt.Errorf("invalid value %q for property %s", value, "type")
		}
	}
	if raw := fields.Status; raw != nil {
		if string(raw) == "null" {
			return fmt.Errorf("invalid null value for property %s", "status")
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if value != "scheduled" && value != "running" {
			return fmt.Errorf("invalid value %q for property %s", value, "status")
		}
	}
	if raw := fields.Method; raw != nil {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if string(raw) != "null" && (value != "stripe" && value != "invoice") {
			return fmt.Errorf("invalid value %q for property %s", value, "billing_method")
		}
	}
	return nil
}

// Not the validation method: left alone.
func (o *Task) other(fields struct{ Status []byte }) error {
	if raw := fields.Status; raw != nil {
		value := string(raw)
		if value != "a" && value != "b" {
			return fmt.Errorf("other")
		}
	}
	return nil
}
`

func TestPatchSourceDropsMultiValueChecks(t *testing.T) {
	patched, changed, err := patchSource("model_task.go", []byte(generated))
	if err != nil || !changed {
		t.Fatalf("patchSource: changed=%v err=%v", changed, err)
	}
	validate, other, _ := strings.Cut(string(patched), "// Not the validation method")
	if !strings.Contains(validate, `if value != "activity" {`) {
		t.Errorf("dropped the literal tag check:\n%s", validate)
	}
	for _, check := range []string{"fields.Status; raw != nil", "fields.Method; raw != nil"} {
		if strings.Contains(validate, check) {
			t.Errorf("kept %q:\n%s", check, validate)
		}
	}
	if !strings.Contains(other, `if value != "a" && value != "b"`) {
		t.Errorf("patched a method other than %s:\n%s", method, other)
	}

	again, changed, err := patchSource("model_task.go", patched)
	if err != nil || changed || string(again) != string(patched) {
		t.Fatalf("patch is not idempotent: changed=%v err=%v", changed, err)
	}
}

func TestPatchSourceLeavesLiteralOnlyModels(t *testing.T) {
	src := "package openapi\n\nimport \"fmt\"\n\ntype Tag struct{}\n\n" +
		"func (o *Tag) validateStringEnumValues(data []byte) error {\n" +
		"\tvar fields struct{ Type []byte }\n" +
		"\tif raw := fields.Type; raw != nil {\n\t\tvalue := string(raw)\n" +
		"\t\tif value != \"text\" {\n\t\t\treturn fmt.Errorf(\"type\")\n\t\t}\n\t}\n\treturn nil\n}\n"
	if _, changed, err := patchSource("model_tag.go", []byte(src)); err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
}
