package vertesia

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Exercise the post-generation patch without changing committed generated files.
func TestCompletionResultGenerationPatch(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"openapi", "spec"} {
		if err := os.CopyFS(filepath.Join(dir, name), os.DirFS(name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	generated := filepath.Join(dir, "openapi")
	first := make(map[string][]byte)
	for i := 0; i < 2; i++ {
		cmd := exec.Command("bash", "scripts/patch-openapi-permissive-decode.sh", generated)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("patch: %v: %s", err, output)
		}
		models, err := filepath.Glob(filepath.Join(generated, "model_*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, model := range models {
			patched, err := os.ReadFile(model)
			if err != nil {
				t.Fatal(err)
			}
			if i == 1 && !bytes.Equal(first[model], patched) {
				t.Fatalf("patch is not idempotent for %s", filepath.Base(model))
			}
			first[model] = patched
		}
	}
	copied := []string{"completion_result_test.go", "forward_compat_test.go", "oauth_login_union_test.go",
		"required_nullable_write_test.go", "redirect_policy_test.go"}
	// model_options_test.go and agent_run_response_test.go run from their own harnesses.
	run := map[string]bool{"model_options_test.go": true, "agent_run_response_test.go": true}
	for _, name := range copied {
		run[name] = true
	}
	inTestdata, err := filepath.Glob(filepath.Join("testdata", "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range inTestdata {
		if !run[filepath.Base(path)] {
			t.Fatalf("%s runs in no harness: add it to the files this test copies", path)
		}
	}
	for _, name := range copied {
		tests, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(generated, name), tests, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "test", "./openapi")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated model tests: %v: %s", err, output)
	}
}
