package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/AlekseyIrlik/MDO-QA-util/internal/source"
	"github.com/AlekseyIrlik/MDO-QA-util/internal/syncer"
)

const (
	codeOK       = 0
	codeInput    = 2
	codeInternal = 5
)

// Run выполняет команду с переданными аргументами и возвращает код выхода.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mdo-qa", flag.ContinueOnError)
	flags.SetOutput(stderr)
	syncTests := flags.Bool("sync-tests", false, "синхронизировать и провалидировать тесты без запуска")
	configPath := flags.String("config", "", "путь к suite.yaml")
	flags.String("report", "", "путь сохранения отчёта (не используется при синхронизации)")
	testsSource := flags.String("tests-source", "", "URI источника тестов, например openapi+https://host/openapi.json")
	timeoutSeconds := flags.Int("timeout", 10, "таймаут HTTP-запроса в секундах")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return codeOK
		}
		return codeInput
	}
	if !*syncTests {
		fmt.Fprintln(stderr, "поддерживается только режим --sync-tests")
		return codeInput
	}
	if strings.TrimSpace(*configPath) == "" {
		fmt.Fprintln(stderr, "необходимо указать --config")
		return codeInput
	}
	if strings.TrimSpace(*testsSource) == "" {
		fmt.Fprintln(stderr, "необходимо указать --tests-source")
		return codeInput
	}
	if *timeoutSeconds <= 0 {
		fmt.Fprintln(stderr, "--timeout должен быть положительным")
		return codeInput
	}

	client := &http.Client{Timeout: time.Duration(*timeoutSeconds) * time.Second}
	src, err := source.Open(*testsSource, source.Options{HTTPClient: client})
	if err != nil {
		fmt.Fprintf(stderr, "ошибка источника: %v\n", err)
		return codeInput
	}
	snapshot, err := src.Fetch(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "ошибка получения тестов: %v\n", err)
		return codeInput
	}
	result, err := syncer.Apply(*configPath, snapshot)
	if err != nil {
		var validationErr *syncer.ValidationError
		if errors.As(err, &validationErr) {
			fmt.Fprintf(stderr, "ошибка валидации: %v\n", err)
			return codeInput
		}
		fmt.Fprintf(stderr, "внутренняя ошибка: %v\n", err)
		return codeInternal
	}
	fmt.Fprintf(stdout, "Синхронизация завершена: добавлено %d, обновлено %d, удалено %d, без изменений %d (всего %d)\n",
		result.Added, result.Updated, result.Removed, result.Unchanged, result.Total)
	return codeOK
}
