package testspec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidateSuite читает и проверяет suite.yaml, все тесты и их зависимости.
func ValidateSuite(suitePath string) error {
	suiteAbs, err := filepath.Abs(suitePath)
	if err != nil {
		return fmt.Errorf("определение пути suite.yaml: %w", err)
	}
	data, err := os.ReadFile(suiteAbs) //nolint:gosec // путь задан пользователем и проверяется относительно корня
	if err != nil {
		return fmt.Errorf("чтение suite.yaml: %w", err)
	}
	suite, err := ParseSuite(data)
	if err != nil {
		return err
	}
	if strings.TrimSpace(suite.BaseURL) == "" {
		return fmt.Errorf("suite.yaml: поле base_url не может быть пустым")
	}
	if len(suite.Tests) == 0 {
		return fmt.Errorf("suite.yaml: список tests не может быть пустым")
	}

	rootDir := filepath.Dir(suiteAbs)
	seen := make(map[string]struct{}, len(suite.Tests))
	for _, rel := range suite.Tests {
		testPath, err := resolveWithin(rootDir, rootDir, rel)
		if err != nil {
			return fmt.Errorf("suite.yaml: путь теста %q: %w", rel, err)
		}
		ext := strings.ToLower(filepath.Ext(testPath))
		if ext != ".yaml" && ext != ".yml" {
			return fmt.Errorf("suite.yaml: тест %q должен быть YAML-файлом", rel)
		}
		clean := filepath.Clean(testPath)
		if _, ok := seen[clean]; ok {
			return fmt.Errorf("suite.yaml: тест %q указан повторно", rel)
		}
		seen[clean] = struct{}{}

		testData, err := os.ReadFile(testPath) //nolint:gosec // путь проверен resolveWithin
		if err != nil {
			return fmt.Errorf("чтение теста %q: %w", rel, err)
		}
		test, err := ParseTest(testData)
		if err != nil {
			return fmt.Errorf("тест %q: %w", rel, err)
		}
		if err := validateTest(test, testPath, rootDir); err != nil {
			return fmt.Errorf("тест %q: %w", rel, err)
		}
	}
	return nil
}

func validateTest(test Test, testPath, rootDir string) error {
	if strings.TrimSpace(test.Name) == "" {
		return fmt.Errorf("поле name не может быть пустым")
	}
	switch strings.ToUpper(test.Method) {
	case "GET", "POST", "PUT", "DELETE":
	default:
		return fmt.Errorf("недопустимый HTTP-метод %q", test.Method)
	}
	if !strings.HasPrefix(test.Endpoint, "/") || strings.ContainsAny(test.Endpoint, " \t\r\n") {
		return fmt.Errorf("endpoint должен начинаться с / и не содержать пробелов")
	}
	if err := validatePlaceholders(test.Endpoint); err != nil {
		return fmt.Errorf("endpoint: %w", err)
	}
	for name, value := range test.Headers {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("имя заголовка не может быть пустым")
		}
		if err := validatePlaceholders(value); err != nil {
			return fmt.Errorf("заголовок %q: %w", name, err)
		}
	}
	if test.Body != nil {
		if _, err := json.Marshal(test.Body); err != nil {
			return fmt.Errorf("body должно быть совместимо с JSON: %w", err)
		}
		if err := validateBodyPlaceholders(test.Body); err != nil {
			return fmt.Errorf("body: %w", err)
		}
	}
	if test.ExpectedStatusCode < 100 || test.ExpectedStatusCode > 599 {
		return fmt.Errorf("expected_status_code должен быть в диапазоне 100–599")
	}
	if test.Validation != nil {
		if err := validateValidation(*test.Validation, testPath, rootDir); err != nil {
			return err
		}
	}
	return nil
}

func validateValidation(validation Validation, testPath, rootDir string) error {
	for _, item := range validation.ResponseContains {
		if item == "" {
			return fmt.Errorf("validation.response_contains не может содержать пустые строки")
		}
	}
	if validation.JSONSchemaPath == "" {
		return nil
	}
	schemaPath, err := resolveWithin(rootDir, filepath.Dir(testPath), validation.JSONSchemaPath)
	if err != nil {
		return fmt.Errorf("validation.json_schema_path: %w", err)
	}
	visited := make(map[string]struct{})
	if err := validateSchemaFile(rootDir, schemaPath, visited); err != nil {
		return fmt.Errorf("validation.json_schema_path: %w", err)
	}
	return nil
}

func validatePlaceholders(value string) error {
	for offset := 0; offset < len(value); {
		start := strings.Index(value[offset:], "${")
		if start < 0 {
			break
		}
		start += offset + 2
		end := strings.IndexByte(value[start:], '}')
		if end < 0 {
			return fmt.Errorf("незакрытая подстановка ${ в строке %q", value)
		}
		name := value[start : start+end]
		if !envNameRe.MatchString(name) {
			return fmt.Errorf("некорректное имя переменной ${%s}", name)
		}
		offset = start + end + 1
	}
	return nil
}

func validateBodyPlaceholders(value any) error {
	switch v := value.(type) {
	case string:
		return validatePlaceholders(v)
	case map[string]any:
		for key, item := range v {
			if err := validateBodyPlaceholders(item); err != nil {
				return fmt.Errorf("поле %q: %w", key, err)
			}
		}
	case []any:
		for i, item := range v {
			if err := validateBodyPlaceholders(item); err != nil {
				return fmt.Errorf("элемент %d: %w", i, err)
			}
		}
	}
	return nil
}

func validateSchemaFile(rootDir, schemaPath string, visited map[string]struct{}) error {
	clean := filepath.Clean(schemaPath)
	if _, ok := visited[clean]; ok {
		return nil
	}
	visited[clean] = struct{}{}

	data, err := os.ReadFile(clean) //nolint:gosec // путь проверен resolveWithin
	if err != nil {
		return fmt.Errorf("чтение JSON Schema: %w", err)
	}
	var schema any
	if err := json.Unmarshal(data, &schema); err != nil {
		return fmt.Errorf("некорректный JSON: %w", err)
	}
	switch schema.(type) {
	case map[string]any, bool:
	default:
		return fmt.Errorf("JSON Schema должен быть объектом или boolean")
	}
	return validateRefs(rootDir, filepath.Dir(clean), schema, visited)
}

func validateRefs(rootDir, baseDir string, value any, visited map[string]struct{}) error {
	switch v := value.(type) {
	case map[string]any:
		if rawRef, ok := v["$ref"]; ok {
			ref, ok := rawRef.(string)
			if !ok {
				return fmt.Errorf("$ref должен быть строкой")
			}
			if err := validateRef(rootDir, baseDir, ref, visited); err != nil {
				return err
			}
		}
		for key, item := range v {
			if key == "$ref" {
				continue
			}
			if err := validateRefs(rootDir, baseDir, item, visited); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := validateRefs(rootDir, baseDir, item, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRef(rootDir, baseDir, ref string, visited map[string]struct{}) error {
	if ref == "" {
		return fmt.Errorf("пустая ссылка $ref")
	}
	if strings.HasPrefix(ref, "#") {
		return nil
	}
	if strings.Contains(ref, "://") || strings.HasPrefix(ref, "//") {
		return fmt.Errorf("внешняя ссылка $ref не поддерживается: %s", ref)
	}
	pathPart := ref
	if idx := strings.IndexByte(ref, '#'); idx >= 0 {
		pathPart = ref[:idx]
	}
	if pathPart == "" {
		return nil
	}
	schemaPath, err := resolveWithin(rootDir, baseDir, pathPart)
	if err != nil {
		return fmt.Errorf("ссылка $ref %q: %w", ref, err)
	}
	return validateSchemaFile(rootDir, schemaPath, visited)
}

func resolveWithin(rootDir, baseDir, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", fmt.Errorf("пустой путь")
	}
	native := filepath.FromSlash(relPath)
	if filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return "", fmt.Errorf("абсолютный путь запрещён")
	}
	rootAbs, err := filepath.Abs(rootDir)
	if err != nil {
		return "", fmt.Errorf("определение корня: %w", err)
	}
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("определение базового каталога: %w", err)
	}
	target := filepath.Clean(filepath.Join(baseAbs, native))
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil {
		return "", fmt.Errorf("проверка пути: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("путь выходит за пределы каталога конфигурации")
	}
	return target, nil
}
