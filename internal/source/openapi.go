package source

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	maxSpecSize    = 32 << 20
	defaultTimeout = 10 * time.Second
)

func init() {
	Register("openapi", newOpenAPISource)
}

type openAPISource struct {
	uri    *url.URL
	client *http.Client
}

func newOpenAPISource(transportURI string, options Options) (Source, error) {
	parsed, err := url.Parse(transportURI)
	if err != nil {
		return nil, fmt.Errorf("некорректный URI OpenAPI: %w", err)
	}
	switch parsed.Scheme {
	case "http", "https":
		if parsed.Host == "" {
			return nil, fmt.Errorf("в URI OpenAPI не указан хост")
		}
	case "file":
		if parsed.Host != "" && parsed.Host != "localhost" {
			return nil, fmt.Errorf("URI file должен указывать на локальный путь")
		}
		if _, err := filePathFromURL(parsed); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("транспорт %q не поддерживается для провайдера openapi", parsed.Scheme)
	}
	client := options.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout}
	}
	return &openAPISource{uri: parsed, client: client}, nil
}

func (s *openAPISource) Fetch(ctx context.Context) (Snapshot, error) {
	data, err := s.load(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot, err := generateSnapshot(data)
	if err != nil {
		return Snapshot{}, fmt.Errorf("генерация тестов из OpenAPI: %w", err)
	}
	return snapshot, nil
}

func (s *openAPISource) load(ctx context.Context) ([]byte, error) {
	if s.uri.Scheme == "file" {
		path, err := filePathFromURL(s.uri)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path) //nolint:gosec // путь передан пользователем явно
		if err != nil {
			return nil, fmt.Errorf("чтение OpenAPI из файла: %w", err)
		}
		if len(data) > maxSpecSize {
			return nil, fmt.Errorf("файл OpenAPI слишком большой")
		}
		return data, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.uri.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("создание HTTP-запроса: %w", err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("получение OpenAPI по HTTP: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxSpecSize+1))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("чтение ответа OpenAPI: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("закрытие ответа OpenAPI: %w", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("получение OpenAPI вернуло статус %d", resp.StatusCode)
	}
	if len(data) > maxSpecSize {
		return nil, fmt.Errorf("ответ OpenAPI слишком большой")
	}
	return data, nil
}

func filePathFromURL(parsed *url.URL) (string, error) {
	if parsed.Opaque != "" {
		return "", fmt.Errorf("URI file должен содержать абсолютный путь")
	}
	path := parsed.Path
	if path == "" {
		return "", fmt.Errorf("URI file не содержит путь")
	}
	if runtime.GOOS == "windows" && len(path) >= 3 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	if !strings.HasPrefix(path, "/") && filepath.VolumeName(path) == "" {
		return "", fmt.Errorf("URI file должен содержать абсолютный путь")
	}
	return filepath.FromSlash(path), nil
}
