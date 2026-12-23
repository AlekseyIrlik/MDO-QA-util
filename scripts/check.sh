#!/bin/sh
set -eu

### Вспомогательный скрипт для валидации и
### форматирования проекта при коммите и пуше.

## Поддерживаются два режима: fast и full




cd "$(dirname "$0")/.."

mode="${1:-full}"
if [ "$mode" != "fast" ] && [ "$mode" != "full" ]; then
    echo "Использование: $0 [fast|full]" >&2
    exit 1
fi

echo "==> gofmt -l ."
files=$(gofmt -l .)
if [ -n "$files" ]; then
    echo "Файлы не отформатированы (выполните: go fmt ./...):" >&2
    printf '%s\n' "$files" >&2
    exit 1
fi

echo "-> go vet ./..."
go vet ./...

echo "-> сборка в bin"
./scripts/build.sh

if [ "$mode" = "fast" ]; then
    exit 0
fi

echo "go test ./..."
go test ./...

echo "golangci-lint run ./..."
if ! command -v golangci-lint >/dev/null 2>&1; then
    echo "golangci-lint не установлен в PATH" >&2
    exit 1
fi
golangci-lint run ./...
