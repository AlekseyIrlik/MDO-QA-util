// Package source предоставляет абстракцию источника тестов и провайдеры.
package source

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Snapshot содержит сгенерированные или полученные файлы тестов.
// Ключи — относительные пути с разделителем '/'.
type Snapshot struct {
	Files map[string][]byte
}

// Source получает снимок файлов тестов.
type Source interface {
	Fetch(ctx context.Context) (Snapshot, error)
}

// Options содержит общие настройки источников.
type Options struct {
	HTTPClient *http.Client
}

// Factory создаёт источник по URI без префикса провайдера.
type Factory func(transportURI string, options Options) (Source, error)

var factories = make(map[string]Factory)

// Register регистрирует провайдера источника по имени.
func Register(name string, factory Factory) {
	if name == "" || factory == nil {
		panic("source: некорректная регистрация провайдера")
	}
	if _, exists := factories[name]; exists {
		panic(fmt.Sprintf("source: провайдер %q уже зарегистрирован", name))
	}
	factories[name] = factory
}

// Open создаёт источник по URI вида <провайдер>+<транспорт>://...
func Open(rawURI string, options Options) (Source, error) {
	parsed, err := url.Parse(rawURI)
	if err != nil {
		return nil, fmt.Errorf("некорректный URI источника: %w", err)
	}
	if parsed.Scheme == "" {
		return nil, fmt.Errorf("URI источника должен иметь схему")
	}
	provider, _, ok := strings.Cut(parsed.Scheme, "+")
	if !ok {
		return nil, fmt.Errorf("URI источника должен иметь формат <провайдер>+<транспорт> (например, openapi+http://host/openapi.json)")
	}
	factory, ok := factories[provider]
	if !ok {
		return nil, fmt.Errorf("неизвестный провайдер источника %q", provider)
	}
	transportURI := rawURI[len(provider)+1:]
	return factory(transportURI, options)
}
