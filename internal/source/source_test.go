package source

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AlekseyIrlik/MDO-QA-util/internal/testspec"
)

func readFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "openapi.json"))
	if err != nil {
		t.Fatalf("чтение фикстуры: %v", err)
	}
	return data
}

func TestGenerateSnapshot(t *testing.T) {
	snapshot, err := generateSnapshot(readFixture(t))
	if err != nil {
		t.Fatalf("генерация: %v", err)
	}

	suiteData, ok := snapshot.Files["suite.yaml"]
	if !ok {
		t.Fatalf("в снимке нет suite.yaml")
	}
	suite, err := testspec.ParseSuite(suiteData)
	if err != nil {
		t.Fatalf("разбор suite.yaml: %v", err)
	}
	if suite.BaseURL != "https://{host}:{port}" {
		t.Fatalf("неожиданный base_url: %q", suite.BaseURL)
	}
	if len(suite.Tests) != 5 {
		t.Fatalf("ожидалось 5 тестов, получено %d", len(suite.Tests))
	}

	root := writeSnapshot(t, snapshot)
	if err := testspec.ValidateSuite(filepath.Join(root, "suite.yaml")); err != nil {
		t.Fatalf("сгенерированный снимок не прошёл валидацию: %v", err)
	}

	authTest := parseTestFile(t, snapshot, "operations/auth_login.yaml")
	if authTest.Name != "Войти" || authTest.Method != "POST" || authTest.Endpoint != "/authentication/token" {
		t.Fatalf("неожиданный тест авторизации: %+v", authTest)
	}
	if _, exists := authTest.Headers["Authorization"]; exists {
		t.Fatalf("у метода авторизации не должно быть Authorization")
	}
	body, ok := authTest.Body.(map[string]any)
	if !ok {
		t.Fatalf("тело авторизации не объект: %T", authTest.Body)
	}
	if body["Login"] != "${LOGIN}" || body["Password"] != "${PASSWORD}" {
		t.Fatalf("неожиданное тело авторизации: %#v", body)
	}
	if authTest.Validation == nil || authTest.Validation.JSONSchemaPath != "../schemas/TokenDto.json" {
		t.Fatalf("неожиданная валидация авторизации: %+v", authTest.Validation)
	}

	stateTest := parseTestFile(t, snapshot, "operations/item_state.yaml")
	if stateTest.Endpoint != "/items/${ID}/state" {
		t.Fatalf("неожиданный endpoint: %q", stateTest.Endpoint)
	}
	if stateTest.Headers["Authorization"] != "Bearer ${API_TOKEN}" {
		t.Fatalf("неожиданный Authorization: %q", stateTest.Headers["Authorization"])
	}

	noSchemaTest := parseTestFile(t, snapshot, "operations/items_state.yaml")
	if noSchemaTest.Validation != nil {
		t.Fatalf("не должно быть validation без схемы ответа: %+v", noSchemaTest.Validation)
	}
	if noSchemaTest.Name != "Состояние (GET /items/state)" {
		t.Fatalf("неожиданное имя при дублирующемся summary: %q", noSchemaTest.Name)
	}

	addTest := parseTestFile(t, snapshot, "operations/items_add.yaml")
	addBody, ok := addTest.Body.(map[string]any)
	if !ok {
		t.Fatalf("тело add не объект: %T", addTest.Body)
	}
	items, ok := addBody["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("неожиданное тело add: %#v", addBody)
	}
	item, ok := items[0].(map[string]any)
	if !ok || item["name"] != "${NAME}" {
		t.Fatalf("неожиданный элемент add: %#v", items[0])
	}
	if addTest.Validation == nil || addTest.Validation.JSONSchemaPath != "../schemas/items_add_response.json" {
		t.Fatalf("неожиданная валидация inline-схемы: %+v", addTest.Validation)
	}

	deleteTest := parseTestFile(t, snapshot, "operations/items_delete.yaml")
	deleteBody, ok := deleteTest.Body.(map[string]any)
	if !ok {
		t.Fatalf("тело delete не объект: %T", deleteTest.Body)
	}
	if _, err := json.Marshal(deleteBody); err != nil {
		t.Fatalf("тело delete не сериализуется: %v", err)
	}

	schemaData := snapshot.Files["schemas/ItemState.json"]
	var schema map[string]any
	if err := json.Unmarshal(schemaData, &schema); err != nil {
		t.Fatalf("разбор схемы: %v", err)
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("в схеме нет properties")
	}
	idSchema, ok := properties["id"].(map[string]any)
	if !ok {
		t.Fatalf("в схеме нет id")
	}
	alternatives, ok := idSchema["anyOf"].([]any)
	if !ok || len(alternatives) != 2 {
		t.Fatalf("nullable не преобразован в anyOf: %#v", idSchema)
	}
}

func TestGenerateSnapshotDeterministic(t *testing.T) {
	first, err := generateSnapshot(readFixture(t))
	if err != nil {
		t.Fatalf("первая генерация: %v", err)
	}
	second, err := generateSnapshot(readFixture(t))
	if err != nil {
		t.Fatalf("вторая генерация: %v", err)
	}
	if len(first.Files) != len(second.Files) {
		t.Fatalf("разное количество файлов")
	}
	for name, data := range first.Files {
		if !bytes.Equal(data, second.Files[name]) {
			t.Fatalf("файл %s отличается между запусками", name)
		}
	}
}

func TestFileSource(t *testing.T) {
	fixture, err := filepath.Abs(filepath.Join("testdata", "openapi.json"))
	if err != nil {
		t.Fatalf("путь фикстуры: %v", err)
	}
	fileURL := (&url.URL{Scheme: "file", Path: fixture}).String()
	src, err := Open("openapi+"+fileURL, Options{})
	if err != nil {
		t.Fatalf("открытие источника: %v", err)
	}
	snapshot, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatalf("получение снимка: %v", err)
	}
	if _, ok := snapshot.Files["operations/auth_login.yaml"]; !ok {
		t.Fatalf("в снимке нет сгенерированного теста")
	}
}

func TestHTTPSource(t *testing.T) {
	fixture := readFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(fixture); err != nil {
			t.Errorf("запись ответа: %v", err)
		}
	}))
	defer server.Close()

	src, err := Open("openapi+"+server.URL+"/openapi.json", Options{HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("открытие источника: %v", err)
	}
	snapshot, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatalf("получение снимка: %v", err)
	}
	if _, ok := snapshot.Files["suite.yaml"]; !ok {
		t.Fatalf("в снимке нет suite.yaml")
	}
}

func TestHTTPSourceErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	src, err := Open("openapi+"+server.URL, Options{HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("открытие источника: %v", err)
	}
	if _, err := src.Fetch(context.Background()); err == nil {
		t.Fatalf("ожидалась ошибка статуса")
	}
}

func TestOpenErrors(t *testing.T) {
	tests := []string{
		"http://example.com/openapi.json",
		"unknown+http://example.com/openapi.json",
		"openapi+ftp://example.com/openapi.json",
		"openapi+http://",
		"openapi+file://",
	}
	for _, raw := range tests {
		if _, err := Open(raw, Options{}); err == nil {
			t.Fatalf("для %q ожидалась ошибка", raw)
		}
	}
}

func TestGenerateErrors(t *testing.T) {
	tests := []struct {
		name string
		spec string
	}{
		{name: "битый JSON", spec: `{`},
		{name: "неподдерживаемая версия", spec: `{"openapi":"3.1.0","paths":{}}`},
		{name: "нет paths", spec: `{"openapi":"3.0.0","paths":{}}`},
		{name: "нет операций", spec: `{"openapi":"3.0.0","paths":{"/x":{"parameters":[]}}}`},
		{name: "неизвестная схема", spec: `{"openapi":"3.0.0","paths":{"/x":{"get":{"operationId":"x","responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Missing"}}}}}}}},"components":{"schemas":{}}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := generateSnapshot([]byte(test.spec)); err == nil {
				t.Fatalf("ожидалась ошибка")
			}
		})
	}
}

func TestFileSourceErrors(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "missing.json")
	fileURL := (&url.URL{Scheme: "file", Path: fixture}).String()
	src, err := Open("openapi+"+fileURL, Options{})
	if err != nil {
		t.Fatalf("открытие источника: %v", err)
	}
	if _, err := src.Fetch(context.Background()); err == nil || !strings.Contains(err.Error(), "файла") {
		t.Fatalf("ожидалась ошибка чтения файла, получено: %v", err)
	}
}

func writeSnapshot(t *testing.T, snapshot Snapshot) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range snapshot.Files {
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			t.Fatalf("каталог: %v", err)
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			t.Fatalf("файл: %v", err)
		}
	}
	return root
}

func parseTestFile(t *testing.T, snapshot Snapshot, name string) testspec.Test {
	t.Helper()
	data, ok := snapshot.Files[name]
	if !ok {
		t.Fatalf("в снимке нет %s", name)
	}
	test, err := testspec.ParseTest(data)
	if err != nil {
		t.Fatalf("разбор %s: %v", name, err)
	}
	return test
}
