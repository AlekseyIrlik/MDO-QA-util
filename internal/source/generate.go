package source

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/AlekseyIrlik/MDO-QA-util/internal/testspec"
)

var (
	supportedMethods = []string{"get", "post", "put", "delete"}
	pathParamRe      = regexp.MustCompile(`\{([^{}]+)\}`)
	nonEnvRe         = regexp.MustCompile(`[^A-Za-z0-9]+`)
	nonFileRe        = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)
)

type specDocument struct {
	OpenAPI    string                                `json:"openapi"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

type operationSpec struct {
	Summary     string                  `json:"summary"`
	OperationID string                  `json:"operationId"`
	Security    []json.RawMessage       `json:"security"`
	RequestBody *requestBodySpec        `json:"requestBody"`
	Responses   map[string]responseSpec `json:"responses"`
}

type requestBodySpec struct {
	Required bool                     `json:"required"`
	Content  map[string]mediaTypeSpec `json:"content"`
}

type responseSpec struct {
	Content map[string]mediaTypeSpec `json:"content"`
}

type mediaTypeSpec struct {
	Schema json.RawMessage `json:"schema"`
}

type operationEntry struct {
	method        string
	path          string
	operationID   string
	summary       string
	secured       bool
	requestSchema json.RawMessage
	responseRaw   json.RawMessage
}

type openAPIGenerator struct {
	components    map[string]json.RawMessage
	schemaFiles   map[string][]byte
	componentFile map[string]string
	fileOwners    map[string]string
	queued        map[string]bool
	pending       []string
}

func generateSnapshot(data []byte) (Snapshot, error) {
	var document specDocument
	if err := json.Unmarshal(data, &document); err != nil {
		return Snapshot{}, fmt.Errorf("некорректный JSON OpenAPI: %w", err)
	}
	if !strings.HasPrefix(document.OpenAPI, "3.0.") {
		return Snapshot{}, fmt.Errorf("поддерживается только OpenAPI 3.0.x, получено %q", document.OpenAPI)
	}
	if len(document.Paths) == 0 {
		return Snapshot{}, fmt.Errorf("в спецификации нет paths")
	}

	entries, err := collectOperations(&document)
	if err != nil {
		return Snapshot{}, err
	}
	if len(entries) == 0 {
		return Snapshot{}, fmt.Errorf("в спецификации не найдено поддерживаемых операций")
	}

	summaryCounts := make(map[string]int)
	for _, entry := range entries {
		summary := strings.TrimSpace(entry.summary)
		if summary != "" {
			summaryCounts[summary]++
		}
	}

	generator := &openAPIGenerator{
		components:    document.Components.Schemas,
		schemaFiles:   make(map[string][]byte),
		componentFile: make(map[string]string),
		fileOwners:    make(map[string]string),
		queued:        make(map[string]bool),
	}

	files := make(map[string][]byte)
	usedNames := make(map[string]bool)
	testPaths := make([]string, 0, len(entries))

	for _, entry := range entries {
		operationKey := entry.operationID
		if operationKey == "" {
			operationKey = entry.method + "_" + entry.path
		}
		baseName := uniqueSlug(operationKey, usedNames)
		test, buildErr := generator.buildTest(entry, baseName, summaryCounts)
		if buildErr != nil {
			return Snapshot{}, fmt.Errorf("операция %s %s: %w", strings.ToUpper(entry.method), entry.path, buildErr)
		}
		testData, marshalErr := testspec.MarshalTest(test)
		if marshalErr != nil {
			return Snapshot{}, fmt.Errorf("операция %s %s: %w", strings.ToUpper(entry.method), entry.path, marshalErr)
		}
		testPath := "operations/" + baseName + ".yaml"
		files[testPath] = testData
		testPaths = append(testPaths, testPath)
	}

	if drainErr := generator.drainSchemas(); drainErr != nil {
		return Snapshot{}, drainErr
	}
	for name, content := range generator.schemaFiles {
		files["schemas/"+name] = content
	}

	suiteData, err := testspec.MarshalSuite(testspec.Suite{
		BaseURL: "https://{host}:{port}",
		Tests:   testPaths,
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("формирование suite.yaml: %w", err)
	}
	files["suite.yaml"] = suiteData

	return Snapshot{Files: files}, nil
}

func collectOperations(document *specDocument) ([]operationEntry, error) {
	paths := make([]string, 0, len(document.Paths))
	for path := range document.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	entries := make([]operationEntry, 0, len(paths))
	for _, path := range paths {
		pathItem := document.Paths[path]
		for _, method := range supportedMethods {
			rawOperation, ok := pathItem[method]
			if !ok {
				continue
			}
			var operation operationSpec
			if err := json.Unmarshal(rawOperation, &operation); err != nil {
				return nil, fmt.Errorf("операция %s %s: %w", strings.ToUpper(method), path, err)
			}
			entry := operationEntry{
				method:      method,
				path:        path,
				operationID: operation.OperationID,
				summary:     operation.Summary,
				secured:     len(operation.Security) > 0,
			}
			if operation.RequestBody != nil {
				if media, ok := operation.RequestBody.Content["application/json"]; ok {
					entry.requestSchema = media.Schema
				}
			}
			if response, ok := operation.Responses["200"]; ok {
				if media, ok := response.Content["application/json"]; ok {
					entry.responseRaw = media.Schema
				}
			}
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func (g *openAPIGenerator) buildTest(entry operationEntry, fileName string, summaryCounts map[string]int) (testspec.Test, error) {
	test := testspec.Test{
		Name:               testName(entry.summary, strings.ToUpper(entry.method), entry.path, summaryCounts),
		Method:             strings.ToUpper(entry.method),
		Endpoint:           endpointTemplate(entry.path),
		ExpectedStatusCode: 200,
	}

	headers := map[string]string{"Accept": "application/json"}
	if entry.secured {
		headers["Authorization"] = "Bearer ${API_TOKEN}"
	}

	if len(bytes.TrimSpace(entry.requestSchema)) > 0 {
		body, err := g.buildRequestBody(entry.path, entry.method, entry.requestSchema)
		if err != nil {
			return testspec.Test{}, fmt.Errorf("тело запроса: %w", err)
		}
		test.Body = body
		headers["Content-Type"] = "application/json"
	}
	test.Headers = headers

	schemaPath, err := g.exportResponseSchema(fileName, entry.responseRaw)
	if err != nil {
		return testspec.Test{}, fmt.Errorf("схема ответа: %w", err)
	}
	if schemaPath != "" {
		test.Validation = &testspec.Validation{JSONSchemaPath: schemaPath}
	}
	return test, nil
}

func testName(summary, method, path string, summaryCounts map[string]int) string {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return method + " " + path
	}
	if summaryCounts[summary] > 1 {
		return fmt.Sprintf("%s (%s %s)", summary, method, path)
	}
	return summary
}

func endpointTemplate(path string) string {
	return pathParamRe.ReplaceAllStringFunc(path, func(match string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(match, "{"), "}")
		return "${" + envName(name) + "}"
	})
}

func envName(value string) string {
	name := strings.ToUpper(nonEnvRe.ReplaceAllString(value, "_"))
	name = strings.Trim(name, "_")
	if name == "" {
		return "VALUE"
	}
	if name[0] >= '0' && name[0] <= '9' {
		name = "_" + name
	}
	return name
}

func uniqueSlug(value string, used map[string]bool) string {
	base := strings.Trim(nonFileRe.ReplaceAllString(value, "_"), "._")
	if base == "" {
		base = "operation"
	}
	if !used[base] {
		used[base] = true
		return base
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s_%d", base, i)
		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
}

func (g *openAPIGenerator) buildRequestBody(path, method string, raw json.RawMessage) (any, error) {
	if path == "/authentication/token" && method == "post" {
		return map[string]any{
			"Login":    "${LOGIN}",
			"Password": "${PASSWORD}",
		}, nil
	}

	var node any
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, fmt.Errorf("некорректная схема тела запроса: %w", err)
	}
	root, err := g.resolveTopSchema(node)
	if err != nil {
		return nil, err
	}
	rootMap, ok := root.(map[string]any)
	if !ok {
		return g.buildSchemaValue(root, "BODY", make(map[string]bool), 0)
	}
	if !isObjectSchema(rootMap) {
		return g.buildSchemaValue(rootMap, "BODY", make(map[string]bool), 0)
	}

	result := make(map[string]any)
	for _, field := range requiredFields(rootMap) {
		properties := propertiesOf(rootMap)
		fieldSchema, ok := properties[field]
		if !ok {
			continue
		}
		value, err := g.buildSchemaValue(fieldSchema, field, make(map[string]bool), 1)
		if err != nil {
			return nil, fmt.Errorf("поле %q: %w", field, err)
		}
		result[field] = value
	}

	if len(result) == 0 {
		properties := propertiesOf(rootMap)
		if itemsSchema, ok := properties["items"]; ok {
			if itemSchema, ok := arrayItemSchema(itemsSchema); ok {
				item, err := g.buildSchemaValue(itemSchema, "ITEM", make(map[string]bool), 1)
				if err != nil {
					return nil, fmt.Errorf("элемент items: %w", err)
				}
				result["items"] = []any{item}
			}
		}
		if len(result) == 0 && strings.HasSuffix(path, "_delete") {
			for _, field := range []string{"ids", "names", "node_names", "node_ids"} {
				fieldSchema, ok := properties[field]
				if !ok {
					continue
				}
				placeholder := "${" + envName(field) + "}"
				if isArraySchema(fieldSchema) {
					result[field] = []any{placeholder}
				} else {
					result[field] = placeholder
				}
				break
			}
		}
	}
	return result, nil
}

func (g *openAPIGenerator) resolveTopSchema(node any) (any, error) {
	seen := make(map[string]bool)
	for {
		object, ok := node.(map[string]any)
		if !ok {
			return node, nil
		}
		ref, ok := object["$ref"].(string)
		if !ok {
			return object, nil
		}
		name, err := componentName(ref)
		if err != nil {
			return nil, err
		}
		if seen[name] {
			return map[string]any{}, nil
		}
		seen[name] = true
		raw, ok := g.components[name]
		if !ok {
			return nil, fmt.Errorf("неизвестная схема %q", name)
		}
		if err := json.Unmarshal(raw, &node); err != nil {
			return nil, fmt.Errorf("схема %q: %w", name, err)
		}
	}
}

func (g *openAPIGenerator) buildSchemaValue(node any, hint string, stack map[string]bool, depth int) (any, error) {
	if depth > 8 {
		return map[string]any{}, nil
	}
	object, ok := node.(map[string]any)
	if !ok {
		return nil, nil
	}
	if ref, ok := object["$ref"].(string); ok {
		name, err := componentName(ref)
		if err != nil {
			return nil, err
		}
		if stack[name] {
			return map[string]any{}, nil
		}
		raw, ok := g.components[name]
		if !ok {
			return nil, fmt.Errorf("неизвестная схема %q", name)
		}
		var component any
		if err := json.Unmarshal(raw, &component); err != nil {
			return nil, fmt.Errorf("схема %q: %w", name, err)
		}
		stack[name] = true
		defer delete(stack, name)
		return g.buildSchemaValue(component, hint, stack, depth)
	}
	if enumValues, ok := object["enum"].([]any); ok && len(enumValues) > 0 {
		return enumValues[0], nil
	}
	if defaultValue, ok := object["default"]; ok && defaultValue != nil {
		return defaultValue, nil
	}
	if alternative := firstSchemaAlternative(object); alternative != nil {
		return g.buildSchemaValue(alternative, hint, stack, depth+1)
	}

	switch schemaType(object) {
	case "object":
		result := make(map[string]any)
		properties := propertiesOf(object)
		for _, field := range requiredFields(object) {
			fieldSchema, ok := properties[field]
			if !ok {
				continue
			}
			value, err := g.buildSchemaValue(fieldSchema, field, stack, depth+1)
			if err != nil {
				return nil, fmt.Errorf("поле %q: %w", field, err)
			}
			result[field] = value
		}
		return result, nil
	case "array":
		items, ok := object["items"]
		if !ok {
			return []any{}, nil
		}
		value, err := g.buildSchemaValue(items, hint+"_ITEM", stack, depth+1)
		if err != nil {
			return nil, err
		}
		return []any{value}, nil
	case "string":
		return "${" + envName(hint) + "}", nil
	case "integer", "number":
		return 0, nil
	case "boolean":
		return false, nil
	case "null":
		return nil, nil
	default:
		return map[string]any{}, nil
	}
}

func firstSchemaAlternative(object map[string]any) any {
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		alternatives, ok := object[key].([]any)
		if !ok {
			continue
		}
		for _, alternative := range alternatives {
			altObject, ok := alternative.(map[string]any)
			if !ok {
				continue
			}
			if typ, isString := altObject["type"].(string); isString && typ == "null" {
				continue
			}
			return alternative
		}
	}
	return nil
}

func schemaType(object map[string]any) string {
	if typ, ok := object["type"].(string); ok && typ != "" {
		return typ
	}
	if _, ok := object["properties"]; ok {
		return "object"
	}
	if _, ok := object["items"]; ok {
		return "array"
	}
	return ""
}

func isObjectSchema(object map[string]any) bool {
	return schemaType(object) == "object"
}

func isArraySchema(node any) bool {
	object, ok := node.(map[string]any)
	return ok && schemaType(object) == "array"
}

func arrayItemSchema(node any) (any, bool) {
	object, ok := node.(map[string]any)
	if !ok || schemaType(object) != "array" {
		return nil, false
	}
	items, ok := object["items"]
	if !ok {
		return nil, false
	}
	return items, true
}

func propertiesOf(object map[string]any) map[string]any {
	properties, ok := object["properties"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return properties
}

func requiredFields(object map[string]any) []string {
	raw, ok := object["required"].([]any)
	if !ok {
		return nil
	}
	fields := make([]string, 0, len(raw))
	for _, item := range raw {
		if name, ok := item.(string); ok {
			fields = append(fields, name)
		}
	}
	sort.Strings(fields)
	return fields
}

func componentName(ref string) (string, error) {
	const prefix = "#/components/schemas/"
	if !strings.HasPrefix(ref, prefix) {
		if strings.HasPrefix(ref, "#") {
			return "", fmt.Errorf("неподдерживаемая локальная ссылка %q", ref)
		}
		return "", fmt.Errorf("внешняя ссылка $ref не поддерживается: %s", ref)
	}
	name := strings.TrimPrefix(ref, prefix)
	name = strings.ReplaceAll(name, "~1", "/")
	name = strings.ReplaceAll(name, "~0", "~")
	return name, nil
}

func (g *openAPIGenerator) rewriteRef(ref string) (string, error) {
	if strings.HasPrefix(ref, "#") && !strings.HasPrefix(ref, "#/components/schemas/") {
		return ref, nil
	}
	name, err := componentName(ref)
	if err != nil {
		return "", err
	}
	if _, ok := g.components[name]; !ok {
		return "", fmt.Errorf("ссылка на отсутствующую схему %q", name)
	}
	fileName := g.componentFileName(name)
	if err := g.enqueueSchema(name); err != nil {
		return "", err
	}
	return "./" + fileName, nil
}

func (g *openAPIGenerator) componentFileName(name string) string {
	if fileName, ok := g.componentFile[name]; ok {
		return fileName
	}
	base := sanitizeFileName(name) + ".json"
	candidate := base
	for i := 2; ; i++ {
		owner, exists := g.fileOwners[candidate]
		if !exists {
			break
		}
		if owner == "component:"+name {
			return candidate
		}
		candidate = fmt.Sprintf("%s_%d.json", strings.TrimSuffix(base, ".json"), i)
	}
	g.componentFile[name] = candidate
	g.fileOwners[candidate] = "component:" + name
	return candidate
}

func (g *openAPIGenerator) enqueueSchema(name string) error {
	if _, ok := g.components[name]; !ok {
		return fmt.Errorf("неизвестная схема %q", name)
	}
	if g.queued[name] {
		return nil
	}
	g.queued[name] = true
	g.pending = append(g.pending, name)
	return nil
}

func (g *openAPIGenerator) drainSchemas() error {
	for len(g.pending) > 0 {
		name := g.pending[0]
		g.pending = g.pending[1:]
		var value any
		if err := json.Unmarshal(g.components[name], &value); err != nil {
			return fmt.Errorf("схема %q: %w", name, err)
		}
		converted, err := g.convertSchema(value)
		if err != nil {
			return fmt.Errorf("схема %q: %w", name, err)
		}
		fileName := g.componentFileName(name)
		data, err := marshalSchema(converted)
		if err != nil {
			return fmt.Errorf("схема %q: %w", name, err)
		}
		g.schemaFiles[fileName] = data
	}
	return nil
}

func (g *openAPIGenerator) exportResponseSchema(operationName string, raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	var value any
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", fmt.Errorf("некорректная схема ответа: %w", err)
	}
	if object, ok := value.(map[string]any); ok && len(object) == 0 {
		return "", nil
	}
	if object, ok := value.(map[string]any); ok {
		if ref, ok := object["$ref"].(string); ok && strings.HasPrefix(ref, "#/components/schemas/") {
			rewritten, err := g.rewriteRef(ref)
			if err != nil {
				return "", err
			}
			return "../schemas/" + strings.TrimPrefix(rewritten, "./"), nil
		}
	}
	converted, err := g.convertSchema(value)
	if err != nil {
		return "", err
	}
	fileName := g.allocateInlineFileName(operationName)
	data, err := marshalSchema(converted)
	if err != nil {
		return "", err
	}
	g.schemaFiles[fileName] = data
	return "../schemas/" + fileName, nil
}

func (g *openAPIGenerator) allocateInlineFileName(operationName string) string {
	base := sanitizeFileName(operationName+"_response") + ".json"
	candidate := base
	for i := 2; ; i++ {
		if _, exists := g.fileOwners[candidate]; !exists {
			break
		}
		candidate = fmt.Sprintf("%s_%d.json", strings.TrimSuffix(base, ".json"), i)
	}
	g.fileOwners[candidate] = "inline:" + operationName
	return candidate
}

func (g *openAPIGenerator) convertSchema(value any) (any, error) {
	switch typed := value.(type) {
	case map[string]any:
		nullableBool, hasNullable := typed["nullable"].(bool)
		nullable := hasNullable && nullableBool
		converted := make(map[string]any, len(typed))
		for key, item := range typed {
			if key == "nullable" {
				continue
			}
			if key == "$ref" {
				ref, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("$ref должен быть строкой")
				}
				rewritten, err := g.rewriteRef(ref)
				if err != nil {
					return nil, err
				}
				converted[key] = rewritten
				continue
			}
			child, err := g.convertSchema(item)
			if err != nil {
				return nil, err
			}
			converted[key] = child
		}
		if nullable {
			wrapper := map[string]any{
				"anyOf": []any{converted, map[string]any{"type": "null"}},
			}
			if description, ok := converted["description"]; ok {
				wrapper["description"] = description
				delete(converted, "description")
			}
			return wrapper, nil
		}
		return converted, nil
	case []any:
		converted := make([]any, len(typed))
		for i, item := range typed {
			child, err := g.convertSchema(item)
			if err != nil {
				return nil, err
			}
			converted[i] = child
		}
		return converted, nil
	default:
		return value, nil
	}
}

func sanitizeFileName(name string) string {
	base := strings.Trim(nonFileRe.ReplaceAllString(name, "_"), "._")
	if base == "" {
		return "schema"
	}
	return base
}

func marshalSchema(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("сериализация JSON Schema: %w", err)
	}
	return append(data, '\n'), nil
}
