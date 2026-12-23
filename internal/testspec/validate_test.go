package testspec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validSchema = `{"type":"object","properties":{"id":{"type":"string"}}}`

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			t.Fatalf("создание каталога: %v", err)
		}
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatalf("запись файла: %v", err)
		}
	}
	return root
}

func validFiles() map[string]string {
	return map[string]string{
		"suite.yaml": "base_url: \"https://{host}:{port}\"\ntests:\n  - operations/one.yaml\n",
		"operations/one.yaml": `name: "Проверка"
method: POST
endpoint: /items/${ID}
headers:
  Authorization: "Bearer ${API_TOKEN}"
body:
  login: "${LOGIN}"
expected_status_code: 200
validation:
  json_schema_path: ../schemas/response.json
  response_contains: ["id"]
`,
		"schemas/response.json": validSchema,
	}
}

func TestValidateSuiteSuccess(t *testing.T) {
	root := writeFiles(t, validFiles())
	if err := ValidateSuite(filepath.Join(root, "suite.yaml")); err != nil {
		t.Fatalf("ожидался успех, получена ошибка: %v", err)
	}
}

func TestValidateSuiteErrors(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(map[string]string)
		wantErr string
	}{
		{
			name: "неизвестное поле suite",
			mutate: func(files map[string]string) {
				files["suite.yaml"] += "extra: true\n"
			},
			wantErr: "extra",
		},
		{
			name: "неизвестное поле теста",
			mutate: func(files map[string]string) {
				files["operations/one.yaml"] += "unknown: 1\n"
			},
			wantErr: "unknown",
		},
		{
			name: "недопустимый метод",
			mutate: func(files map[string]string) {
				files["operations/one.yaml"] = strings.Replace(files["operations/one.yaml"], "method: POST", "method: PATCH", 1)
			},
			wantErr: "метод",
		},
		{
			name: "некорректный статус",
			mutate: func(files map[string]string) {
				files["operations/one.yaml"] = strings.Replace(files["operations/one.yaml"], "expected_status_code: 200", "expected_status_code: 99", 1)
			},
			wantErr: "expected_status_code",
		},
		{
			name: "endpoint без слэша",
			mutate: func(files map[string]string) {
				files["operations/one.yaml"] = strings.Replace(files["operations/one.yaml"], "endpoint: /items/${ID}", "endpoint: items", 1)
			},
			wantErr: "endpoint",
		},
		{
			name: "некорректная подстановка",
			mutate: func(files map[string]string) {
				files["operations/one.yaml"] = strings.Replace(files["operations/one.yaml"], "${ID}", "${1BAD}", 1)
			},
			wantErr: "переменной",
		},
		{
			name: "незакрытая подстановка",
			mutate: func(files map[string]string) {
				files["operations/one.yaml"] = strings.Replace(files["operations/one.yaml"], "${ID}", "${ID", 1)
			},
			wantErr: "незакрытая",
		},
		{
			name: "выход за каталог в suite",
			mutate: func(files map[string]string) {
				files["suite.yaml"] = strings.Replace(files["suite.yaml"], "operations/one.yaml", "../evil.yaml", 1)
			},
			wantErr: "пределы",
		},
		{
			name: "повтор теста",
			mutate: func(files map[string]string) {
				files["suite.yaml"] = strings.Replace(files["suite.yaml"], "  - operations/one.yaml", "  - operations/one.yaml\n  - operations/one.yaml", 1)
			},
			wantErr: "повторно",
		},
		{
			name: "нет файла теста",
			mutate: func(files map[string]string) {
				delete(files, "operations/one.yaml")
			},
			wantErr: "чтение теста",
		},
		{
			name: "нет схемы",
			mutate: func(files map[string]string) {
				delete(files, "schemas/response.json")
			},
			wantErr: "JSON Schema",
		},
		{
			name: "внешняя ссылка в схеме",
			mutate: func(files map[string]string) {
				files["schemas/response.json"] = `{"$ref":"https://example.com/schema.json"}`
			},
			wantErr: "внешняя",
		},
		{
			name: "выход за каталог в схеме",
			mutate: func(files map[string]string) {
				files["operations/one.yaml"] = strings.Replace(files["operations/one.yaml"], "../schemas/response.json", "../../schema.json", 1)
			},
			wantErr: "пределы",
		},
		{
			name: "битый JSON схемы",
			mutate: func(files map[string]string) {
				files["schemas/response.json"] = `{`
			},
			wantErr: "некорректный JSON",
		},
		{
			name: "пустой список тестов",
			mutate: func(files map[string]string) {
				files["suite.yaml"] = "base_url: \"https://{host}:{port}\"\ntests: []\n"
			},
			wantErr: "tests",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			files := validFiles()
			test.mutate(files)
			root := writeFiles(t, files)
			err := ValidateSuite(filepath.Join(root, "suite.yaml"))
			if err == nil {
				t.Fatalf("ожидалась ошибка")
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("ошибка %q не содержит %q", err.Error(), test.wantErr)
			}
		})
	}
}

func TestLocalSchemaRefAccepted(t *testing.T) {
	files := validFiles()
	files["schemas/response.json"] = `{"$ref":"./nested.json"}`
	files["schemas/nested.json"] = validSchema
	root := writeFiles(t, files)
	if err := ValidateSuite(filepath.Join(root, "suite.yaml")); err != nil {
		t.Fatalf("ожидался успех, получена ошибка: %v", err)
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	test := Test{
		Name:               "Тест",
		Method:             "GET",
		Endpoint:           "/items/${ID}",
		Headers:            map[string]string{"Accept": "application/json"},
		Body:               map[string]any{"login": "${LOGIN}"},
		ExpectedStatusCode: 200,
		Validation:         &Validation{JSONSchemaPath: "../schemas/response.json"},
	}
	data, err := MarshalTest(test)
	if err != nil {
		t.Fatalf("сериализация: %v", err)
	}
	parsed, err := ParseTest(data)
	if err != nil {
		t.Fatalf("разбор: %v", err)
	}
	if parsed.Name != test.Name || parsed.Endpoint != test.Endpoint || parsed.ExpectedStatusCode != 200 {
		t.Fatalf("несовпадение после round-trip: %+v", parsed)
	}
	suiteData, err := MarshalSuite(Suite{BaseURL: "https://{host}:{port}", Tests: []string{"operations/one.yaml"}})
	if err != nil {
		t.Fatalf("сериализация suite: %v", err)
	}
	if _, err := ParseSuite(suiteData); err != nil {
		t.Fatalf("разбор suite: %v", err)
	}
}
