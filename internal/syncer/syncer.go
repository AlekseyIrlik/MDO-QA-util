// Package syncer применяет снимок тестов к целевому каталогу.
package syncer

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/AlekseyIrlik/MDO-QA-util/internal/source"
	"github.com/AlekseyIrlik/MDO-QA-util/internal/testspec"
)

var managedEntries = []string{"suite.yaml", "operations", "schemas"}

// Result содержит статистику синхронизации.
type Result struct {
	Added     int
	Updated   int
	Removed   int
	Unchanged int
	Total     int
}

// ValidationError обозначает ошибку проверки снимка до применения.
type ValidationError struct {
	Err error
}

func (e *ValidationError) Error() string {
	return e.Err.Error()
}

func (e *ValidationError) Unwrap() error {
	return e.Err
}

// Apply проверяет снимок и синхронизирует его с каталогом suite.yaml.
func Apply(suitePath string, snapshot source.Snapshot) (result Result, err error) {
	if len(snapshot.Files) == 0 {
		return Result{}, &ValidationError{Err: fmt.Errorf("источник вернул пустой набор файлов")}
	}
	if err = validateSnapshotPaths(snapshot.Files); err != nil {
		return Result{}, &ValidationError{Err: err}
	}

	stageDir, err := os.MkdirTemp("", "mdo-qa-sync-*")
	if err != nil {
		return Result{}, fmt.Errorf("создание временного каталога: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(stageDir); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("очистка временного каталога: %w", cleanupErr))
		}
	}()

	if err = writeSnapshot(stageDir, snapshot.Files); err != nil {
		return Result{}, fmt.Errorf("подготовка временного снимка: %w", err)
	}
	if err = testspec.ValidateSuite(filepath.Join(stageDir, "suite.yaml")); err != nil {
		return Result{}, &ValidationError{Err: fmt.Errorf("валидация снимка: %w", err)}
	}

	suiteAbs, err := filepath.Abs(suitePath)
	if err != nil {
		return Result{}, fmt.Errorf("определение пути suite.yaml: %w", err)
	}
	targetDir := filepath.Dir(suiteAbs)

	existing, err := readManagedFiles(targetDir)
	if err != nil {
		return Result{}, err
	}
	result = compareSnapshots(existing, snapshot.Files)
	if result.Added == 0 && result.Updated == 0 && result.Removed == 0 {
		return result, nil
	}

	if err = os.MkdirAll(targetDir, 0o750); err != nil {
		return Result{}, fmt.Errorf("создание целевого каталога: %w", err)
	}
	newDir, err := os.MkdirTemp(targetDir, ".mdo-qa-new-*")
	if err != nil {
		return Result{}, fmt.Errorf("создание каталога применения: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(newDir); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("очистка каталога применения: %w", cleanupErr))
		}
	}()
	if err = writeSnapshot(newDir, snapshot.Files); err != nil {
		return Result{}, fmt.Errorf("подготовка файлов к применению: %w", err)
	}

	backupDir, err := os.MkdirTemp(targetDir, ".mdo-qa-old-*")
	if err != nil {
		return Result{}, fmt.Errorf("создание каталога резервной копии: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(backupDir); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("очистка каталога резервной копии: %w", cleanupErr))
		}
	}()

	movedOld, err := moveManaged(targetDir, backupDir)
	if err != nil {
		rollbackErr := rollback(targetDir, backupDir, nil, movedOld)
		return Result{}, errors.Join(err, rollbackErr)
	}
	movedNew, err := moveManaged(newDir, targetDir)
	if err != nil {
		rollbackErr := rollback(targetDir, backupDir, movedNew, movedOld)
		return Result{}, errors.Join(err, rollbackErr)
	}
	return result, nil
}

func validateSnapshotPaths(files map[string][]byte) error {
	if len(files) == 0 {
		return fmt.Errorf("набор файлов пуст")
	}
	for key := range files {
		if key == "" {
			return fmt.Errorf("пустой путь в снимке")
		}
		clean := path.Clean(key)
		if clean != key || strings.HasPrefix(clean, "../") || clean == ".." || strings.HasPrefix(clean, "/") {
			return fmt.Errorf("некорректный путь в снимке: %q", key)
		}
		if clean == "suite.yaml" {
			continue
		}
		if strings.HasPrefix(clean, "operations/") || strings.HasPrefix(clean, "schemas/") {
			continue
		}
		return fmt.Errorf("недопустимый путь в снимке: %q", key)
	}
	if _, ok := files["suite.yaml"]; !ok {
		return fmt.Errorf("в снимке отсутствует suite.yaml")
	}
	return nil
}

func writeSnapshot(dir string, files map[string][]byte) error {
	for key, data := range files {
		target := filepath.Join(dir, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return fmt.Errorf("создание каталога для %q: %w", key, err)
		}
		if err := os.WriteFile(target, data, 0o600); err != nil { //nolint:gosec // 0600 достаточно для локальных файлов
			return fmt.Errorf("запись %q: %w", key, err)
		}
	}
	return nil
}

func compareSnapshots(existing, incoming map[string][]byte) Result {
	result := Result{Total: len(incoming)}
	for key, newData := range incoming {
		oldData, ok := existing[key]
		switch {
		case !ok:
			result.Added++
		case bytes.Equal(oldData, newData):
			result.Unchanged++
		default:
			result.Updated++
		}
	}
	for key := range existing {
		if _, ok := incoming[key]; !ok {
			result.Removed++
		}
	}
	return result
}

func readManagedFiles(targetDir string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	info, err := os.Stat(targetDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return files, nil
	case err != nil:
		return nil, fmt.Errorf("проверка целевого каталога: %w", err)
	case !info.IsDir():
		return nil, fmt.Errorf("целевой путь %q не является каталогом", targetDir)
	}

	suitePath := filepath.Join(targetDir, "suite.yaml")
	if suiteInfo, statErr := os.Lstat(suitePath); statErr == nil {
		if suiteInfo.Mode().IsRegular() {
			data, readErr := os.ReadFile(suitePath) //nolint:gosec // путь внутри целевого каталога
			if readErr != nil {
				return nil, fmt.Errorf("чтение текущего suite.yaml: %w", readErr)
			}
			files["suite.yaml"] = data
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("проверка текущего suite.yaml: %w", statErr)
	}

	for _, dirName := range []string{"operations", "schemas"} {
		root := filepath.Join(targetDir, dirName)
		dirInfo, statErr := os.Lstat(root)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return nil, fmt.Errorf("проверка каталога %s: %w", dirName, statErr)
		}
		if !dirInfo.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(root, func(current string, entry fs.DirEntry, entryErr error) error {
			if entryErr != nil {
				return entryErr
			}
			if entry.IsDir() || !entry.Type().IsRegular() {
				return nil
			}
			rel, relErr := filepath.Rel(targetDir, current)
			if relErr != nil {
				return relErr
			}
			data, readErr := os.ReadFile(current) //nolint:gosec // путь внутри целевого каталога
			if readErr != nil {
				return readErr
			}
			files[filepath.ToSlash(rel)] = data
			return nil
		})
		if walkErr != nil {
			return nil, fmt.Errorf("чтение каталога %s: %w", dirName, walkErr)
		}
	}
	return files, nil
}

func moveManaged(fromDir, toDir string) ([]string, error) {
	moved := make([]string, 0, len(managedEntries))
	for _, name := range managedEntries {
		sourcePath := filepath.Join(fromDir, name)
		if _, err := os.Lstat(sourcePath); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return moved, fmt.Errorf("проверка %s: %w", name, err)
		}
		if err := os.Rename(sourcePath, filepath.Join(toDir, name)); err != nil {
			return moved, fmt.Errorf("перемещение %s: %w", name, err)
		}
		moved = append(moved, name)
	}
	return moved, nil
}

func rollback(targetDir, backupDir string, movedNew, movedOld []string) error {
	var errs []error
	for _, name := range movedNew {
		if err := os.RemoveAll(filepath.Join(targetDir, name)); err != nil {
			errs = append(errs, fmt.Errorf("удаление нового %s: %w", name, err))
		}
	}
	for _, name := range movedOld {
		if err := os.Rename(filepath.Join(backupDir, name), filepath.Join(targetDir, name)); err != nil {
			errs = append(errs, fmt.Errorf("возврат прежнего %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}
