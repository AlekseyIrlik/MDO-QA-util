// Package testspec описывает формат YAML-тестов и его валидацию.
package testspec

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v3"
)

// Suite описывает файл suite.yaml со списком тестов.
type Suite struct {
	BaseURL string   `yaml:"base_url"`
	Tests   []string `yaml:"tests"`
}

// Test описывает один HTTP-тест.
type Test struct {
	Name               string            `yaml:"name"`
	Method             string            `yaml:"method"`
	Endpoint           string            `yaml:"endpoint"`
	Headers            map[string]string `yaml:"headers,omitempty"`
	Body               any               `yaml:"body,omitempty"`
	ExpectedStatusCode int               `yaml:"expected_status_code"`
	Validation         *Validation       `yaml:"validation,omitempty"`
}

// Validation описывает проверки тела ответа.
type Validation struct {
	JSONSchemaPath   string   `yaml:"json_schema_path,omitempty"`
	ResponseContains []string `yaml:"response_contains,omitempty"`
}

// ParseSuite разбирает содержимое suite.yaml.
func ParseSuite(data []byte) (Suite, error) {
	var suite Suite
	if err := decodeStrict(data, &suite); err != nil {
		return Suite{}, fmt.Errorf("suite.yaml: %w", err)
	}
	return suite, nil
}

// ParseTest разбирает содержимое YAML-файла теста.
func ParseTest(data []byte) (Test, error) {
	var test Test
	if err := decodeStrict(data, &test); err != nil {
		return Test{}, err
	}
	return test, nil
}

// MarshalSuite сериализует suite.yaml.
func MarshalSuite(suite Suite) ([]byte, error) {
	return marshalYAML(suite)
}

// MarshalTest сериализует файл теста.
func MarshalTest(test Test) ([]byte, error) {
	return marshalYAML(test)
}

func decodeStrict(data []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("пустой YAML-документ")
		}
		return fmt.Errorf("некорректный YAML: %w", err)
	}
	var extra any
	decodeErr := dec.Decode(&extra)
	if !errors.Is(decodeErr, io.EOF) {
		if decodeErr == nil {
			return fmt.Errorf("ожидается один YAML-документ")
		}
		return fmt.Errorf("некорректный YAML: %w", decodeErr)
	}
	return nil
}

func marshalYAML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("сериализация YAML: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("завершение сериализации YAML: %w", err)
	}
	return buf.Bytes(), nil
}
