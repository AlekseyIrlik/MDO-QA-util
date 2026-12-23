package cli

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureURI(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "source", "testdata", "openapi.json"))
	if err != nil {
		t.Fatalf("путь фикстуры: %v", err)
	}
	return "openapi+" + (&url.URL{Scheme: "file", Path: path}).String()
}

func TestRunSyncTests(t *testing.T) {
	root := t.TempDir()
	suitePath := filepath.Join(root, "tests", "suite.yaml")
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{
		"--sync-tests",
		"--config", suitePath,
		"--tests-source", fixtureURI(t),
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("ожидался код 0, получен %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Синхронизация завершена") {
		t.Fatalf("неожиданный вывод: %q", stdout.String())
	}
	if _, err := os.Stat(suitePath); err != nil {
		t.Fatalf("suite.yaml не создан: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{
		"--sync-tests",
		"--config", suitePath,
		"--tests-source", fixtureURI(t),
		"--report", filepath.Join(root, "report.md"),
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("повторный запуск: код %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "добавлено 0") || !strings.Contains(stdout.String(), "без изменений") {
		t.Fatalf("неожиданный вывод повторного запуска: %q", stdout.String())
	}
}

func TestRunSyncTestsErrors(t *testing.T) {
	invalidSpec := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(invalidSpec, []byte(`{`), 0o600); err != nil {
		t.Fatalf("подготовка файла: %v", err)
	}
	invalidURI := "openapi+" + (&url.URL{Scheme: "file", Path: invalidSpec}).String()

	tests := []struct {
		name string
		args []string
	}{
		{name: "без синхронизации", args: nil},
		{name: "нет config", args: []string{"--sync-tests", "--tests-source", fixtureURI(t)}},
		{name: "нет source", args: []string{"--sync-tests", "--config", filepath.Join(t.TempDir(), "suite.yaml")}},
		{name: "некорректный timeout", args: []string{"--sync-tests", "--config", filepath.Join(t.TempDir(), "suite.yaml"), "--tests-source", fixtureURI(t), "--timeout", "0"}},
		{name: "некорректный URI источника", args: []string{"--sync-tests", "--config", filepath.Join(t.TempDir(), "suite.yaml"), "--tests-source", "http://example.com/openapi.json"}},
		{name: "битый OpenAPI", args: []string{"--sync-tests", "--config", filepath.Join(t.TempDir(), "suite.yaml"), "--tests-source", invalidURI}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), test.args, &stdout, &stderr)
			if code != 2 {
				t.Fatalf("ожидался код 2, получен %d: %s", code, stderr.String())
			}
		})
	}
}

func TestRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--help"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("ожидался код 0, получен %d", code)
	}
	if !strings.Contains(stderr.String(), "sync-tests") {
		t.Fatalf("в справке нет флага --sync-tests: %q", stderr.String())
	}
}
