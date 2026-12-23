#!/bin/sh
set -eu

cd "$(dirname "$0")/.."

mkdir -p bin

exe=""
if [ "$(go env GOOS)" = "windows" ]; then
    exe=".exe"
fi

go build -o "bin/mdo-qa${exe}" ./cmd/mdo-qa
