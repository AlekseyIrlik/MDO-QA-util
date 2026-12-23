package syncer

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/AlekseyIrlik/MDO-QA-util/internal/source"
	"github.com/AlekseyIrlik/MDO-QA-util/internal/testspec"
)

func makeTest(t *testing.T, name string) string {
	t.Helper()
	data, err := testspec.MarshalTest(testspec.Test{
		Name:               name,
		Method:             "GET",
		Endpoint:           "/items/${ID}",
		Headers:            map[string]string{"Accept": "application/json"},
		ExpectedStatusCode: 200,
	})
	if err != nil {
		t.Fatalf("сериализация теста: %v", err)
	}
	return string(data)
}

func makeSnapshot(t *testing.T, baseURL string, tests map[string]string) source.Snapshot {
	t.Helper()
	names := make([]string, 0, len(tests))
	for name := range tests {
		names = append(names, name)
	}
	sort.Strings(names)

	suitePaths := make([]string, 0, len(names))
	files := make(map[string][]byte)
	for _, name := range names {
		suitePaths = append(suitePaths, "operations/"+name)
		files["operations/"+name] = []byte(tests[name])
	}
	suiteData, err := testspec.MarshalSuite(testspec.Suite{BaseURL: baseURL, Tests: suitePaths})
	if err != nil {
		t.Fatalf("сериализация suite: %v", err)
	}
	files["suite.yaml"] = suiteData
	return source.Snapshot{Files: files}
}

func TestApplyLifecycle(t *testing.T) {
	root := t.TempDir()
	suitePath := filepath.Join(root, "suite.yaml")
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("keep me"), 0o600); err != nil {
		t.Fatalf("подготовка файла: %v", err)
	}

	first := makeSnapshot(t, "https://{host}:{port}", map[string]string{
		"one.yaml": makeTest(t, "Первый"),
	})
	result, err := Apply(suitePath, first)
	if err != nil {
		t.Fatalf("первое применение: %v", err)
	}
	if result.Added != 2 || result.Updated != 0 || result.Removed != 0 || result.Unchanged != 0 || result.Total != 2 {
		t.Fatalf("неожиданный результат первого применения: %+v", result)
	}

	second := makeSnapshot(t, "https://{host}:{port}/v2", map[string]string{
		"one.yaml": makeTest(t, "Первый обновлённый"),
		"two.yaml": makeTest(t, "Второй"),
	})
	result, err = Apply(suitePath, second)
	if err != nil {
		t.Fatalf("второе применение: %v", err)
	}
	if result.Added != 1 || result.Updated != 2 || result.Removed != 0 || result.Unchanged != 0 || result.Total != 3 {
		t.Fatalf("неожиданный результат второго применения: %+v", result)
	}

	third := makeSnapshot(t, "https://{host}:{port}/v2", map[string]string{
		"two.yaml": makeTest(t, "Второй"),
	})
	result, err = Apply(suitePath, third)
	if err != nil {
		t.Fatalf("третье применение: %v", err)
	}
	if result.Added != 0 || result.Updated != 1 || result.Removed != 1 || result.Unchanged != 1 || result.Total != 2 {
		t.Fatalf("неожиданный результат третьего применения: %+v", result)
	}
	if _, statErr := os.Stat(filepath.Join(root, "operations", "one.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("удалённый тест остался на диске")
	}
	if _, statErr := os.Stat(filepath.Join(root, "notes.txt")); statErr != nil {
		t.Fatalf("посторонний файл затронут: %v", statErr)
	}

	result, err = Apply(suitePath, third)
	if err != nil {
		t.Fatalf("повторное применение: %v", err)
	}
	if result.Unchanged != 2 || result.Added != 0 || result.Updated != 0 || result.Removed != 0 {
		t.Fatalf("неожиданный результат повторного применения: %+v", result)
	}
}

func TestApplyRejectsInvalidSnapshot(t *testing.T) {
	root := t.TempDir()
	suitePath := filepath.Join(root, "suite.yaml")
	valid := makeSnapshot(t, "https://{host}:{port}", map[string]string{
		"one.yaml": makeTest(t, "Первый"),
	})
	if _, err := Apply(suitePath, valid); err != nil {
		t.Fatalf("подготовка: %v", err)
	}
	before, err := os.ReadFile(suitePath)
	if err != nil {
		t.Fatalf("чтение до: %v", err)
	}

	invalidTest := strings.Replace(makeTest(t, "Плохой"), "method: GET", "method: PATCH", 1)
	invalid := makeSnapshot(t, "https://{host}:{port}", map[string]string{
		"bad.yaml": invalidTest,
	})
	_, err = Apply(suitePath, invalid)
	var validationErr *ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("ожидалась ValidationError, получено: %v", err)
	}
	after, err := os.ReadFile(suitePath)
	if err != nil {
		t.Fatalf("чтение после: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("suite.yaml изменился при ошибке валидации")
	}
	if _, err := os.Stat(filepath.Join(root, "operations", "bad.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("невалидный тест попал на диск")
	}
}

func TestApplyRejectsInvalidPaths(t *testing.T) {
	root := t.TempDir()
	suitePath := filepath.Join(root, "suite.yaml")
	tests := []source.Snapshot{
		{Files: map[string][]byte{}},
		{Files: map[string][]byte{"operations/x.yaml": []byte("x")}},
		{Files: map[string][]byte{"suite.yaml": []byte("base_url: x"), "../escape.yaml": []byte("x")}},
		{Files: map[string][]byte{"suite.yaml": []byte("base_url: x"), "other/file.yaml": []byte("x")}},
	}
	for i, snapshot := range tests {
		_, err := Apply(suitePath, snapshot)
		var validationErr *ValidationError
		if !errors.As(err, &validationErr) {
			t.Fatalf("случай %d: ожидалась ValidationError, получено: %v", i, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "..", "escape.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("файл за пределами каталога создан")
	}
}
