package main

import (
	"strings"
	"testing"
)

// As openapi-generator 7.28.0 writes an optional map, a required map and an optional pointer.
const generated = `package openapi

type Entry struct {
	Overrides *map[string]string ` + "`json:\"namespace_overrides,omitempty\"`" + `
	Required map[string]string ` + "`json:\"required\"`" + `
	Name *string ` + "`json:\"name,omitempty\"`" + `
}

func (o *Entry) GetOverrides() map[string]string {
	if o == nil || IsNil(o.Overrides) {
		var ret map[string]string
		return ret
	}
	return *o.Overrides
}

func (o *Entry) GetOverridesOk() (*map[string]string, bool) {
	if o == nil || IsNil(o.Overrides) {
		return nil, false
	}
	return o.Overrides, true
}

func (o *Entry) SetOverrides(v map[string]string) {
	o.Overrides = &v
}

func (o *Entry) GetRequiredOk() (*map[string]string, bool) {
	if o == nil {
		return nil, false
	}
	return &o.Required, true
}

func (o *Entry) SetRequired(v map[string]string) {
	o.Required = v
}

func (o *Entry) GetNameOk() (*string, bool) {
	if o == nil || IsNil(o.Name) {
		return nil, false
	}
	return o.Name, true
}

func (o *Entry) SetName(v string) {
	o.Name = &v
}

func (o Entry) ToMap() (map[string]interface{}, error) {
	toSerialize := map[string]interface{}{}
	if !IsNil(o.Overrides) {
		toSerialize["namespace_overrides"] = o.Overrides
	}
	return toSerialize, nil
}
`

// As openapi-generator 7.22.0 wrote the same accessors.
var want = []string{
	"Overrides map[string]string `json:\"namespace_overrides,omitempty\"`",
	"\treturn o.Overrides\n}",
	"func (o *Entry) GetOverridesOk() (map[string]string, bool) {\n" +
		"\tif o == nil || IsNil(o.Overrides) {\n\t\treturn map[string]string{}, false\n\t}\n\treturn o.Overrides, true\n}",
	"func (o *Entry) SetOverrides(v map[string]string) {\n\to.Overrides = v\n}",
	"Required map[string]string `json:\"required\"`",
	"func (o *Entry) GetRequiredOk() (map[string]string, bool) {\n" +
		"\tif o == nil {\n\t\treturn map[string]string{}, false\n\t}\n\treturn o.Required, true\n}",
	"func (o *Entry) SetRequired(v map[string]string) {\n\to.Required = v\n}",
	// Other properties are left alone.
	"Name *string `json:\"name,omitempty\"`",
	"func (o *Entry) GetNameOk() (*string, bool) {\n\tif o == nil || IsNil(o.Name) {\n\t\treturn nil, false",
	"func (o *Entry) SetName(v string) {\n\to.Name = &v\n}",
	"if !IsNil(o.Overrides) {\n\t\ttoSerialize[\"namespace_overrides\"] = o.Overrides",
}

func TestPatchSource(t *testing.T) {
	patched, changed, err := patchSource("model_entry.go", []byte(generated))
	if err != nil || !changed {
		t.Fatalf("patchSource: changed=%v err=%v", changed, err)
	}
	normalized := strings.Join(strings.Fields(string(patched)), " ")
	for _, w := range want {
		if !strings.Contains(normalized, strings.Join(strings.Fields(w), " ")) {
			t.Errorf("patched source lacks %q:\n%s", w, patched)
		}
	}
	if strings.Contains(string(patched), "*map[") {
		t.Errorf("a map pointer is left:\n%s", patched)
	}

	again, changed, err := patchSource("model_entry.go", patched)
	if err != nil || changed || string(again) != string(patched) {
		t.Fatalf("patch is not idempotent: changed=%v err=%v", changed, err)
	}
}

func TestPatchSourceKeepsRequiredMapPointers(t *testing.T) {
	src := "package openapi\n\ntype Body struct {\n\tValues *map[string]string `json:\"values\"`\n}\n"
	if _, changed, err := patchSource("model_body.go", []byte(src)); err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
}
