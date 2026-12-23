# Как работает MDO-QA-util

Это подробное руководство по коду текущего этапа: **получение, генерация, валидация и синхронизация тестов из OpenAPI**.

> Сейчас реализован только режим `--sync-tests`. Запуска HTTP-тестов и формирования Markdown-отчёта ещё нет — это следующие этапы.

---

## 1. Общая картина

```mermaid
flowchart TD
    U["Пользователь<br/>mdo-qa --sync-tests ..."] --> M["cmd/mdo-qa/main.go"]
    M --> CLI["internal/cli<br/>cli.Run(ctx, args, stdout, stderr)"]
    CLI -->|"source.Open(URI)"| SRC["internal/source<br/>провайдер openapi"]
    SRC -->|"HTTP / HTTPS / file"| RAW["Байты OpenAPI JSON"]
    RAW --> GEN["generateSnapshot<br/>генерация тестов"]
    GEN --> SNAP["source.Snapshot<br/>map[путь]содержимое"]
    SNAP --> SYN["internal/syncer<br/>Apply(config, snapshot)"]
    SYN -->|"1. запись в staging"| VAL["internal/testspec<br/>ValidateSuite"]
    VAL -->|"ошибка"| E2["ValidationError<br/>exit 2"]
    VAL -->|"ok"| CMP["Сравнение с текущими файлами"]
    CMP -->|"есть изменения"| APPLY["Замена suite.yaml, operations/, schemas/"]
    APPLY --> DISK[("tests/<br/>suite.yaml<br/>operations/*.yaml<br/>schemas/*.json")]
    CMP -->|"изменений нет"| OK["Result<br/>exit 0"]
    APPLY --> OK
    DISK -.->|"следующий этап"| RUN["Будущий runner:<br/>выполнение HTTP-тестов"]
```

Главный принцип разделения:

| Слой | Пакет | Отвечает за | Не знает про |
|---|---|---|---|
| Представление / CLI | `internal/cli` | аргументы, вывод, коды возврата | как генерируются файлы |
| Источник | `internal/source` | получение OpenAPI, генерацию снимка | как снимок применяется |
| Синхронизация | `internal/syncer` | проверку и применение снимка | откуда взялся снимок |
| Формат и валидация | `internal/testspec` | структуру YAML, правила проверки | источник и запись на диск |
| Точка входа | `cmd/mdo-qa` | вызов `cli.Run` | всё остальное |

---

## 2. Структура проекта

```text
cmd/
  mdo-qa/
    main.go                 точка входа

internal/
  cli/
    cli.go                  разбор флагов, запуск sync, коды возврата
    cli_test.go

  source/
    source.go               Source, Snapshot, реестр провайдеров
    openapi.go              провайдер openapi: http/https/file + Fetch
    generate.go             генерация YAML-тестов и JSON Schema из OpenAPI
    source_test.go
    testdata/
      openapi.json          мини-спецификация для тестов

  syncer/
    syncer.go               staging, валидация, сравнение, атомарная замена
    syncer_test.go

  testspec/
    model.go                Suite, Test, Validation, YAML parse/marshal
    validate.go             проверка suite.yaml, тестов, схем и ссылок
    validate_test.go

tests/                      результат синхронизации (генерируется)
  suite.yaml
  operations/*.yaml
  schemas/*.json

scripts/
  build.sh                  сборка в bin/
  check.sh                  gofmt, go vet, build, test, golangci-lint
```

---

## 3. Точка входа и CLI

### 3.1. `cmd/mdo-qa/main.go`

```go
func main() {
    os.Exit(cli.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
```

`main` ничего не делает сам: передаёт аргументы и потоки вывода в `cli.Run`. Благодаря этому CLI можно тестировать как обычную функцию, не запуская процесс.

### 3.2. Последовательность вызова

```mermaid
sequenceDiagram
    actor User as Пользователь
    participant Main as main.go
    participant CLI as cli.Run
    participant Src as source.Open / Fetch
    participant Gen as generateSnapshot
    participant Sync as syncer.Apply
    participant Val as testspec.ValidateSuite
    participant FS as Файловая система

    User->>Main: аргументы командной строки
    Main->>CLI: Run(ctx, args, stdout, stderr)
    CLI->>CLI: flag.FlagSet.Parse(args)
    CLI->>CLI: проверка --sync-tests, --config, --tests-source, --timeout

    CLI->>Src: Open("openapi+http://...")
    Src-->>CLI: Source
    CLI->>Src: Fetch(ctx)
    Src->>Gen: байты OpenAPI JSON
    Gen-->>Src: Snapshot{Files}
    Src-->>CLI: Snapshot

    CLI->>Sync: Apply(configPath, Snapshot)
    Sync->>FS: запись снимка в системный temp
    Sync->>Val: ValidateSuite(stage/suite.yaml)
    Val-->>Sync: nil / error
    alt ошибка валидации
        Sync-->>CLI: *ValidationError
        CLI-->>User: сообщение в stderr, exit 2
    else всё валидно
        Sync->>FS: сравнение с tests/
        alt есть изменения
            Sync->>FS: бэкап старых файлов, перенос новых, откат при сбое
        end
        Sync-->>CLI: Result
        CLI-->>User: сводка в stdout, exit 0
    end
```

### 3.3. Флаги

Разбор идёт через стандартный `flag.FlagSet`. Go принимает оба варианта: `-sync-tests` и `--sync-tests`.

| Флаг | Тип | По умолчанию | Назначение |
|---|---|---|---|
| `--sync-tests` | bool | `false` | включить режим синхронизации |
| `--config` | string | — | путь к `suite.yaml`; каталог хранения = его директория |
| `--report` | string | — | принимается для совместимости с ТЗ, в sync-режиме не используется |
| `--tests-source` | string | — | URI источника, например `openapi+https://<host>/openapi.json` |
| `--timeout` | int | `10` | таймаут HTTP-запроса за источником, секунды |

Порядок проверок в `cli.Run`:

```mermaid
flowchart TD
    A["flag.Parse"] -->|"ошибка"| E2["exit 2"]
    A -->|"ErrHelp"| E0["exit 0"]
    A -->|"ok"| B{"--sync-tests?"}
    B -->|"нет"| E2b["stderr: поддерживается только --sync-tests<br/>exit 2"]
    B -->|"да"| C{"--config не пуст?"}
    C -->|"нет"| E2
    C -->|"да"| D{"--tests-source не пуст?"}
    D -->|"нет"| E2
    D -->|"да"| E{"--timeout > 0?"}
    E -->|"нет"| E2
    E -->|"да"| F["source.Open"]
    F -->|"ошибка"| E2
    F -->|"ok"| G["src.Fetch(ctx)"]
    G -->|"ошибка"| E2
    G -->|"ok"| H["syncer.Apply"]
    H -->|"ValidationError"| E2
    H -->|"другая ошибка"| E5["exit 5"]
    H -->|"ok"| I["stdout: сводка<br/>exit 0"]
```

### 3.4. Коды возврата

| Код | Когда |
|---|---|
| `0` | синхронизация успешна (включая случай «изменений нет»), либо `--help` |
| `2` | ошибка флагов, параметров, URI источника, получение/разбор OpenAPI, ошибка валидации снимка |
| `5` | внутренняя/файловая ошибка при применении снимка |

Различение ошибок валидации и внутренних сделано через тип:

```go
var validationErr *syncer.ValidationError
if errors.As(err, &validationErr) {
    return codeInput // 2
}
return codeInternal // 5
```

`syncer.Apply` оборачивает ошибки `testspec.ValidateSuite` в `*syncer.ValidationError`, поэтому CLI понимает причину без разбора текста ошибки.

---

## 4. Пакет `internal/source`: откуда берутся тесты

### 4.1. Модель

```go
type Snapshot struct {
    Files map[string][]byte // относительный путь с '/' -> содержимое файла
}

type Source interface {
    Fetch(ctx context.Context) (Snapshot, error)
}
```

`Snapshot` — это виртуальная файловая система. Источник не пишет на диск, не проверяет YAML и не знает про `tests/`. Он только возвращает набор файлов.

### 4.2. Реестр провайдеров

```mermaid
classDiagram
    class Source {
        <<interface>>
        +Fetch(ctx Context) Snapshot
    }
    class Snapshot {
        +Files map[string][]byte
    }
    class openAPISource {
        -uri *url.URL
        -client *http.Client
        +Fetch(ctx Context) Snapshot
    }
    Source <|.. openAPISource
    openAPISource ..> Snapshot : возвращает
```

- `Register(name, factory)` добавляет фабрику источника в глобальный реестр.
- `Open(rawURI, options)` разбирает URI через `url.Parse`:

```text
openapi+http://<host>/apidoc/openapi-ru.json
   │       │
   │       └── транспорт: http://...
   └── провайдер: openapi
```

Схема URI имеет вид `<провайдер>+<транспорт>`. `Open` берёт часть до `+`, ищет фабрику в реестре и передаёт ей остаток URI (`http://...` или `file:///...`).

Провайдер `openapi` регистрируется в `openapi.go`:

```go
func init() {
    Register("openapi", newOpenAPISource)
}
```

Чтобы добавить новый источник, достаточно создать файл в `internal/source` и зарегистрировать новую фабрику — `cli`, `syncer` и `testspec` менять не придётся.

### 4.3. Провайдер `openapi`: загрузка спецификации

`openapi.go` поддерживает транспорты:

| Транспорт | Пример URI | Поведение |
|---|---|---|
| `http` | `openapi+http://host/openapi.json` | HTTP GET |
| `https` | `openapi+https://host/openapi.json` | HTTPS GET |
| `file` | `openapi+file:///path/openapi.json` | чтение локального файла |

Что делает `Fetch`:

1. Загружает байты спецификации (`load`).
2. Вызывает `generateSnapshot(data)`.
3. Возвращает `Snapshot`.

Особенности HTTP-загрузки:

```mermaid
flowchart LR
    A["HTTP GET с context"] --> B["http.Client.Do"]
    B --> C["io.LimitReader<br/>максимум 32 МБ + 1 байт"]
    C --> D["resp.Body.Close()"]
    D --> E{"StatusCode == 200?"}
    E -->|"нет"| X["ошибка"]
    E -->|"да"| F{"размер <= 32 МБ?"}
    F -->|"нет"| X
    F -->|"да"| G["байты OpenAPI"]
```

- Таймаут клиента задаётся из `--timeout` в `cli.Run`.
- Ошибка чтения, закрытия тела, не-200 статус и превышение лимита возвращаются отдельными ошибками.
- Для `file` URI путь извлекается из `url.URL`. На Windows начальный `/C:/...` преобразуется в `C:\...`; относительный путь в `file` URI запрещён.

---

## 5. Пакет `internal/source/generate.go`: генерация из OpenAPI

Это ядро первого этапа.

### 5.1. Общий поток генерации

```mermaid
flowchart TD
    A["Байты OpenAPI JSON"] --> B["json.Unmarshal в specDocument"]
    B --> C{"openapi == 3.0.x?"}
    C -->|"нет"| X["ошибка"]
    C -->|"да"| D["collectOperations"]
    D --> E["operations: method + path + operationId<br/>summary + security + request/response schema"]
    E --> F{"есть операции?"}
    F -->|"нет"| X
    F -->|"да"| G["Подсчёт повторяющихся summary"]
    G --> H["Для каждой операции:"]
    H --> I["uniqueSlug -> имя файла операции"]
    I --> J["buildTest"]
    J --> K["operations/<имя>.yaml"]
    J --> L["exportResponseSchema"]
    L --> M["очередь компонентных схем"]
    M --> N["drainSchemas -> convertSchema"]
    N --> O["schemas/<Имя>.json"]
    K --> P["suite.yaml"]
    O --> P
```

На выходе `generateSnapshot` возвращает `Snapshot` с ключами:

```text
suite.yaml
operations/<operationId>.yaml
schemas/<ComponentName>.json
```

Если операций нет или OpenAPI не 3.0.x — возвращается ошибка.

### 5.2. Разбор OpenAPI

Используются минимальные структуры, чтобы не тащить весь OpenAPI-клиент:

```go
type specDocument struct {
    OpenAPI    string
    Paths      map[string]map[string]json.RawMessage
    Components struct {
        Schemas map[string]json.RawMessage
    }
}
```

`collectOperations`:

- сортирует пути (`sort.Strings`) для детерминированного порядка;
- для каждого пути проверяет методы в фиксированном порядке: `get`, `post`, `put`, `delete`;
- декодирует операцию в `operationSpec`;
- забирает:
  - `summary` и `operationId`;
  - `security` — если массив непустой, операция защищена;
  - `requestBody.content["application/json"].schema`;
  - `responses["200"].content["application/json"].schema`;
- создаёт `operationEntry`.

Почему порядок фиксирован: повторная генерация должна давать те же файлы байт-в-байт, иначе синхронизация каждый раз считала бы файлы изменёнными.

### 5.3. Имена файлов и тестов

**Файл операции** — `uniqueSlug` от `operationId` (или `METHOD_path`, если `operationId` нет). Недопустимые символы заменяются на `_`, при коллизии добавляется `_2`, `_3` и т.д.

**Имя теста** (`testName`):

```text
summary не пустой и уникальный        -> summary
summary не пустой, но повторяется      -> "summary (METHOD path)"
summary пустой                         -> "METHOD path"
```

Повторяющиеся summary в PNext встречаются (например, «состояние», «получить список тегов»), поэтому к ним добавляется метод и путь.

### 5.4. Сборка одного теста (`buildTest`)

```mermaid
flowchart TD
    A["operationEntry"] --> B["Test{Name, Method, Endpoint, ExpectedStatusCode: 200}"]
    B --> C["endpointTemplate: {id} -> ${ID}"]
    B --> D["headers: Accept: application/json"]
    D --> E{"operation.secured?"}
    E -->|"да"| F["Authorization: Bearer ${API_TOKEN}"]
    E -->|"нет"| G["без Authorization"]
    B --> H{"есть requestBody?"}
    H -->|"да"| I["buildRequestBody"]
    I --> J["body + Content-Type: application/json"]
    H -->|"нет"| K["body отсутствует"]
    B --> L{"есть response 200 schema?"}
    L -->|"да"| M["exportResponseSchema"]
    M --> N["validation.json_schema_path"]
    L -->|"нет"| O["validation отсутствует"]
```

Пример результата:

```yaml
name: выбрать операторов
method: POST
endpoint: /manage/operator/operators_query
headers:
  Accept: application/json
  Authorization: Bearer ${API_TOKEN}
  Content-Type: application/json
body: {}
expected_status_code: 200
validation:
  json_schema_path: ../schemas/OperatorsQueryResponse.json
```

### 5.5. Подстановка path-параметров

`endpointTemplate` заменяет `{id}` на `${ID}`:

```text
/territory/{id}/state  ->  /territory/${ID}/state
```

Имя переменной строится через `envName`: всё не-буквенно-цифровое заменяется на `_`, приводится к верхнему регистру; если начинается с цифры — добавляется `_`. Например, `subject_id` → `${SUBJECT_ID}`.

### 5.6. Генерация тела запроса (`buildRequestBody`)

Правила:

1. **Особый случай авторизации.** Если `path == "/authentication/token"` и метод `POST`, возвращается:

   ```go
   map[string]any{
       "Login":    "${LOGIN}",
       "Password": "${PASSWORD}",
   }
   ```

   `Password` в схеме необязателен, но без него тест получения токена бессмысленен.

2. **Корневая схема раскрывается** через `resolveTopSchema`: если корень — `$ref` на компонент, он разворачивается в саму схему.

3. **Если корень — объект:** берутся только `required`-поля (в сортированном порядке). Значения строятся рекурсивно `buildSchemaValue`.

4. **Если required-полей нет (получился бы `{}`):**
   - если в `properties` есть `items` (типично для `*_add` / `*_modify`) и это массив — генерируется `items: [один элемент]` по схеме элемента;
   - иначе, если путь заканчивается на `_delete` — ищутся поля `ids`, `names`, `node_names`, `node_ids`; для массива ставится `["${IDS}"]`, для строки — `"${...}"`.

5. **Если корень не объект** — вызывается `buildSchemaValue` для него.

Правила `buildSchemaValue`:

| Тип схемы | Значение-заглушка |
|---|---|
| `$ref` | разворачивается компонент; защита от циклов через `stack` |
| `enum` | первое значение enum |
| `default` | значение default |
| `oneOf` / `anyOf` / `allOf` | первая альтернатива, у которой тип не `null` |
| `object` | только `required`-поля рекурсивно |
| `array` | один элемент по `items` (или `[]`, если `items` нет) |
| `string` | `"${ПОЛЕ}"`, где имя поля — подсказка `hint` |
| `integer` / `number` | `0` |
| `boolean` | `false` |
| `null` | `nil` |
| неизвестно | `{}` |

Есть ограничение глубины (`depth > 8`) и защита от рекурсивных ссылок, чтобы не зациклиться на самоссылающихся схемах.

### 5.7. Экспорт JSON Schema ответа

```mermaid
flowchart TD
    A["response schema (raw JSON)"] --> B{"пусто или null?"}
    B -->|"да"| Z["validation не создаётся"]
    B -->|"нет"| C{"прямой $ref на компонент?"}
    C -->|"да"| D["rewriteRef -> ./Name.json<br/>компонент в очередь"]
    D --> E["json_schema_path: ../schemas/Name.json"]
    C -->|"нет"| F["convertSchema inline-схемы"]
    F --> G["файл <operation>_response.json"]
    G --> H["json_schema_path: ../schemas/<operation>_response.json"]
```

#### Очередь компонентных схем

Генератор хранит состояние:

```go
type openAPIGenerator struct {
    components    map[string]json.RawMessage // исходные схемы из OpenAPI
    schemaFiles   map[string][]byte          // готовые файлы schemas/*.json
    componentFile map[string]string          // имя компонента -> имя файла
    fileOwners    map[string]string          // защита от коллизий имён файлов
    queued        map[string]bool
    pending       []string
}
```

Алгоритм похож на обход в ширину:

1. `exportResponseSchema` видит `$ref: "#/components/schemas/OperatorsQueryResponse"`.
2. `rewriteRef`:
   - проверяет, что это ссылка на компонент;
   - назначает файл `OperatorsQueryResponse.json` (через `componentFileName`, с учётом возможных коллизий);
   - ставит `OperatorsQueryResponse` в очередь (`enqueueSchema`);
   - возвращает локальную ссылку `./OperatorsQueryResponse.json`.
3. `json_schema_path` в тесте получается заменой `./` на `../schemas/`: `../schemas/OperatorsQueryResponse.json` (потому что тест лежит в `operations/`, а схема в `schemas/`).
4. После генерации всех тестов `drainSchemas` разбирает очередь: декодирует компонент, вызывает `convertSchema`, записывает `schemas/<Имя>.json`.
5. Внутри компонента могут быть вложенные `$ref` — `rewriteRef` снова ставит их в очередь. Так в `schemas/` попадают только **достижимые из ответов** схемы (в PNext это 343 из 596).

#### Правила `convertSchema`

| Что в OpenAPI | Что в JSON Schema |
|---|---|
| `$ref: "#/components/schemas/X"` | `"$ref": "./X.json"` |
| `nullable: true` | `{"anyOf": [<схема>, {"type": "null"}]}` |
| `nullable: false` / отсутствует | ключ `nullable` удаляется |
| остальные поля | рекурсивно копируются |
| внешние `$ref` (`http://...`) | ошибка |

Если у поля была `description`, при оборачивании в `anyOf` она переносится на внешний объект, чтобы не терялась.

Генерация детерминирована: `json.MarshalIndent` сортирует ключи map, YAML-энкодер выдаёт стабильный порядок полей.

---

## 6. Пакет `internal/testspec`: формат и проверка

### 6.1. Структуры

```mermaid
classDiagram
    class Suite {
        +BaseURL string
        +Tests []string
    }
    class Test {
        +Name string
        +Method string
        +Endpoint string
        +Headers map[string]string
        +Body any
        +ExpectedStatusCode int
        +Validation *Validation
    }
    class Validation {
        +JSONSchemaPath string
        +ResponseContains []string
    }
    Suite "1" --> "*" Test : пути файлов в Tests
    Test --> "0..1" Validation
```

Пример `suite.yaml`:

```yaml
base_url: "https://{host}:{port}"
tests:
  - operations/authorization_get_authentication_token.yaml
  - operations/operator_manager_operators_query.yaml
```

Пример файла теста:

```yaml
name: "Создание оператора"
method: POST
endpoint: /manage/operator/operators_add
headers:
  Content-Type: "application/json"
  Authorization: "Bearer ${API_TOKEN}"
body:
  items:
    - login: "${LOGIN}"
expected_status_code: 200
validation:
  json_schema_path: ../schemas/OperatorsAddResponse.json
```

### 6.2. Строгий разбор YAML

`ParseSuite` и `ParseTest` вызывают `decodeStrict`:

```go
dec := yaml.NewDecoder(bytes.NewReader(data))
dec.KnownFields(true)
```

Это даёт:

- ошибку на неизвестное поле (например, `expect_status_code` вместо `expected_status_code`);
- ошибку на пустой документ (`io.EOF`);
- ошибку, если в файле второй YAML-документ (`--- ... --- ...`).

Сравнение с `io.EOF` делается через `errors.Is`, чтобы корректно работать с обёрнутыми ошибками.

`MarshalSuite`/`MarshalTest` сериализуют YAML с отступом 2 пробела через `yaml.Encoder.SetIndent(2)`.

### 6.3. `ValidateSuite`: полный проход по каталогу

```mermaid
flowchart TD
    A["ValidateSuite(suitePath)"] --> B["abs(suitePath), read suite.yaml"]
    B --> C["ParseSuite: KnownFields + один документ"]
    C --> D{"base_url не пуст и tests не пуст?"}
    D -->|"нет"| X["ошибка"]
    D -->|"да"| E["rootDir = каталог suite.yaml"]
    E --> F["Для каждого rel из tests"]
    F --> G["resolveWithin(rootDir, rootDir, rel)"]
    G --> H{"путь внутри rootDir и относительный?"}
    H -->|"нет"| X
    H -->|"да"| I["расширение .yaml/.yml и нет дубликата"]
    I --> J["read + ParseTest"]
    J --> K["validateTest"]
    K --> L{"Validation.JSONSchemaPath задан?"}
    L -->|"да"| M["resolveWithin(rootDir, dir(test), path)"]
    M --> N["validateSchemaFile"]
    N --> O["walk $ref с visited"]
    L -->|"нет"| P["ok"]
    O --> P
```

### 6.4. `resolveWithin`: защита от выхода из каталога

Функция проверяет путь до чтения:

1. Пустой путь и абсолютный путь (`/x`, `C:\x`) — ошибка.
2. `filepath.Join(baseDir, filepath.FromSlash(relPath))` + `Clean`.
3. `filepath.Rel(rootDir, target)`:
   - если результат `..` или начинается с `../` — выход за пределы root, ошибка;
   - если абсолютный — ошибка.

Так отсекаются `../secret.yaml`, `/etc/passwd` и подобные пути. Важно понимать: проверка **лексическая**; символические ссылки внутри каталога не раскрываются (`EvalSymlinks` не используется) — это возможное усиление позже.

### 6.5. `validateTest`: что проверяется в одном тесте

| Поле | Правило |
|---|---|
| `name` | после `TrimSpace` не пустое |
| `method` | после `ToUpper` один из `GET`, `POST`, `PUT`, `DELETE` |
| `endpoint` | начинается с `/`, без пробелов и переводов строк |
| `headers` | имя заголовка не пустое; значения проверяются на placeholder-ы |
| `body` | должен сериализоваться в JSON (`json.Marshal`); рекурсивно проверяются placeholder-ы |
| `expected_status_code` | 100–599 |
| `validation.response_contains` | элементы не пустые |
| `validation.json_schema_path` | если задан — путь внутри root, файл существует, JSON корректен, ссылки допустимы |

### 6.6. Проверка `${VAR}`

`validatePlaceholders` ищет конструкции `${...}` в строке:

```text
"Bearer ${API_TOKEN}"       -> ok
"/items/${ID}"              -> ok
"${1BAD}"                   -> ошибка (имя не по шаблону)
"${API_TOKEN"               -> ошибка (нет закрывающей })
"https://host/${}"          -> ошибка (пустое имя)
```

Имя переменной должно матчиться `^[A-Za-z_][A-Za-z0-9_]*$`.

`validateBodyPlaceholders` рекурсивно обходит `map[string]any` и `[]any` из YAML-тела.

### 6.7. Проверка JSON Schema и `$ref`

```mermaid
flowchart TD
    A["validateSchemaFile(root, schemaPath, visited)"] --> B{"уже в visited?"}
    B -->|"да"| Z["ok (цикл)"]
    B -->|"нет"| C["visited[path] = struct{}{}"]
    C --> D["read + json.Unmarshal"]
    D --> E{"верхний уровень object или bool?"}
    E -->|"нет"| X["ошибка"]
    E -->|"да"| F["validateRefs(root, dir(schema), value, visited)"]
    F --> G{"нашли $ref?"}
    G -->|"да"| H["validateRef"]
    H --> I{"ref начинается с #?"}
    I -->|"да"| J["ok: внутренняя ссылка"]
    I -->|"нет"| K{"http(s):// или //?"}
    K -->|"да"| X["ошибка: внешние ссылки запрещены"]
    K -->|"нет"| L["resolveWithin(root, dir(schema), pathPart)"]
    L --> M["validateSchemaFile рекурсивно"]
    G -->|"нет"| N["ok"]
```

Особенности:

- `visited` хранит уже обработанные абсолютные пути схем — циклы `$ref` не приводят к бесконечной рекурсии;
- ссылка `#/...` считается внутренней и разрешена;
- `https://...`, `http://...`, `//...` запрещены;
- относительный путь (`./X.json`, `../schemas/X.json`) разрешается относительно каталога текущей схемы и проверяется через `resolveWithin`.

---

## 7. Пакет `internal/syncer`: как снимок попадает на диск

### 7.1. Что считается управляемыми файлами

Синхронизация управляет только этими путями в целевом каталоге:

```text
suite.yaml
operations/
schemas/
```

Всё остальное (`notes.txt`, пользовательские файлы в той же папке) не трогается.

Проверка `validateSnapshotPaths` дополнительно запрещает:

- пустые ключи;
- абсолютные пути;
- `..` и неочищенные пути (`operations//x.yaml`);
- любые ключи вне `suite.yaml` / `operations/...` / `schemas/...`.

Это защищает от плохого источника, даже если это не наш генератор.

### 7.2. Полный жизненный цикл `Apply`

```mermaid
flowchart TD
    A["syncer.Apply(suitePath, snapshot)"] --> B{"snapshot.Files пуст?"}
    B -->|"да"| VE["ValidationError"]
    B -->|"нет"| C["validateSnapshotPaths"]
    C -->|"ошибка"| VE
    C -->|"ok"| D["MkdirTemp: staging"]
    D --> E["writeSnapshot: записать все файлы"]
    E --> F["testspec.ValidateSuite(stage/suite.yaml)"]
    F -->|"ошибка"| VE
    F -->|"ok"| G["targetDir = dir(abs(suitePath))"]
    G --> H["readManagedFiles(targetDir)"]
    H --> I["compareSnapshots: added/updated/removed/unchanged"]
    I --> J{"added+updated+removed == 0?"}
    J -->|"да"| RES["вернуть Result без записи"]
    J -->|"нет"| K["MkdirAll(targetDir)"]
    K --> L["newDir = MkdirTemp(targetDir, .mdo-qa-new-*)"]
    L --> M["writeSnapshot(newDir, snapshot)"]
    M --> N["backupDir = MkdirTemp(targetDir, .mdo-qa-old-*)"]
    N --> O["moveManaged(targetDir -> backupDir)"]
    O -->|"ошибка"| RB0["rollback частично перенесённого старого<br/>ошибка"]
    O -->|"ok"| P["moveManaged(newDir -> targetDir)"]
    P -->|"ошибка"| RB["rollback: удалить новое, вернуть старое из backup"]
    P -->|"ok"| Q["defer: удалить staging/newDir/backupDir"]
    Q --> RES2["вернуть Result"]
```

### 7.3. Визуализация замены каталогов

```text
До синхронизации:              Во время применения:                 После:

tests/                         tests/                               tests/
├── suite.yaml   (old)         ├── .mdo-qa-old-abc/                 ├── suite.yaml   (new)
├── operations/  (old)         │   ├── suite.yaml    (old)          ├── operations/  (new)
├── schemas/     (old)         │   ├── operations/   (old)          ├── schemas/     (new)
└── notes.txt                  │   └── schemas/      (old)          └── notes.txt     (не тронут)
                               ├── .mdo-qa-new-def/                  
                               │   ├── suite.yaml    (new)          
                               │   ├── operations/   (new)          
                               │   └── schemas/      (new)          
                               └── notes.txt
```

Почему именно так:

- **Удаление устаревших тестов бесплатно.** Каталог `operations/` подменяется целиком новым снимком; файлов, которых нет в новом снимке, после замены не остаётся. Отдельно вычислять и удалять каждый старый файл не нужно.
- **Минимум точек отказа.** `os.Rename` в пределах одной файловой системы быстрый; `newDir` и `backupDir` создаются внутри `targetDir`, чтобы гарантированно быть на том же томе.
- **Откат.** Если перенос новых файлов упал на середине, `rollback` удаляет уже перенесённые новые элементы и возвращает старые из `backupDir`.
- **Временные каталоги** удаляются через `defer`; ошибки очистки присоединяются к итоговой ошибке через `errors.Join`.

### 7.4. `Result`

```go
type Result struct {
    Added     int
    Updated   int
    Removed   int
    Unchanged int
    Total     int
}
```

`compareSnapshots` сравнивает содержимое файлов побайтно через `bytes.Equal`:

- ключ есть в новом снимке, но не на диске → `Added`;
- есть и одинаковый → `Unchanged`;
- есть и разный → `Updated`;
- был на диске, но отсутствует в новом → `Removed`;
- `Total` = число файлов в новом снимке.

CLI печатает:

```text
Синхронизация завершена: добавлено 0, обновлено 0, удалено 0, без изменений 526 (всего 526)
```

---

## 8. Полный пример: что происходит при запуске

Команда:

```bash
mdo-qa --sync-tests \
  --config ./tests/suite.yaml \
  --tests-source "openapi+https://<host>/openapi.json"
```

| Шаг | Где | Что происходит |
|---|---|---|
| 1 | `main.go` | `cli.Run` с аргументами |
| 2 | `cli.Run` | `flag.FlagSet` разбирает флаги, проверяет обязательные |
| 3 | `cli.Run` | создаёт `http.Client{Timeout: 10s}` (или `--timeout`) |
| 4 | `source.Open` | URI `openapi+https://...` → провайдер `openapi`, транспорт `https` |
| 5 | `openapi.Fetch` | HTTP GET спецификации, лимит 32 МБ, проверка статуса 200 |
| 6 | `generateSnapshot` | JSON → `specDocument`, сбор 182 операций |
| 7 | `generateSnapshot` | для каждой операции: YAML-тест, schemas, suite.yaml |
| 8 | `cli.Run` | получает `Snapshot{Files}` |
| 9 | `syncer.Apply` | проверяет пути snapshot, пишет staging, валидирует |
| 10 | `testspec.ValidateSuite` | проверяет suite, 182 теста, 343 схемы, все `$ref` |
| 11 | `syncer.Apply` | читает текущие `tests/`, считает diff |
| 12 | `syncer.Apply` | переносит старые `suite.yaml`/`operations`/`schemas` в backup |
| 13 | `syncer.Apply` | переносит новые файлы из `.mdo-qa-new-*` в `tests/` |
| 14 | `syncer.Apply` | удаляет backup/staging, возвращает `Result` |
| 15 | `cli.Run` | печатает сводку и возвращает `0` |

---

## 9. Коды возврата и сообщения об ошибках

```mermaid
flowchart LR
    A["Ошибка"] --> B{"Где?"}
    B -->|"флаги/параметры/URI/HTTP/OpenAPI"| C["cli возвращает 2"]
    B -->|"testspec + ValidationError"| C
    B -->|"файловая/внутренняя при Apply"| D["cli возвращает 5"]
    C --> E["stdout пуст<br/>stderr: понятное сообщение"]
    D --> E
```

Примеры сообщений:

- `необходимо указать --config` — код 2;
- `ошибка источника: URI источника должен иметь формат ...` — код 2;
- `ошибка получения тестов: ...` — код 2;
- `ошибка валидации: валидация снимка: ...` — код 2;
- `внутренняя ошибка: ...` — код 5.

---

## 10. Тесты и проверки

| Пакет | Что проверяется |
|---|---|
| `internal/testspec` | валидный suite; неизвестные поля; методы/статусы/endpoint; `${VAR}`; path traversal; дубликаты; отсутствующая/битая/внешняя схема; локальные `$ref`; round-trip YAML |
| `internal/source` | генерация снимка из фикстуры; детерминированность; HTTP через `httptest`; file-URI; статус 500; ошибки OpenAPI 3.1/битого JSON/неизвестных схем; неизвестный провайдер/транспорт |
| `internal/syncer` | добавление/обновление/удаление/без изменений; сохранение посторонних файлов; отказ при невалидном снимке без изменения диска; защита от path traversal |
| `internal/cli` | успешная синхронизация; повторный запуск (0 изменений); коды ошибок 2; `--help` |

Запуск:

```bash
go test ./...
go test -v ./...
./scripts/check.sh full
```

`scripts/check.sh full` выполняет:

```text
gofmt -l .
go vet ./...
go build ./... (через scripts/build.sh в bin/)
go test ./...
golangci-lint run ./...
```

---

## 11. Как расширять код

### 11.1. Новый источник тестов

1. Создать файл в `internal/source`, например `git.go`.
2. Описать структуру, реализующую `Source.Fetch(ctx) (Snapshot, error)`.
3. В `init()` вызвать `Register("git", newGitSource)`.
4. `Open` сам начнёт понимать URI вида `git+https://...`.
5. Синхронизатор и валидатор не меняются — им всё равно, кто собрал `Snapshot`.

### 11.2. Новая проверка теста

Добавляется в `internal/testspec/validate.go` (например, проверка уникальности имён). Генерация и синхронизация автоматически получат её, потому что `syncer.Apply` вызывает `ValidateSuite` перед записью.

### 11.3. Следующий этап — выполнение тестов

Предполагаемый поток:

```mermaid
flowchart LR
    A["tests/suite.yaml"] --> B["testspec.ParseSuite / ParseTest"]
    B --> C["Подстановка ${VAR} из окружения"]
    C --> D["HTTP-клиент: запросы к base_url"]
    D --> E["Проверка expected_status_code"]
    E --> F["response_contains / JSON Schema через jsonschema"]
    F --> G["Результаты тестов"]
    G --> H["CLI-вывод (цвет/прогресс/статистика)"]
    G --> I["Markdown-отчёт"]
```

Для этого уже есть:
- `testspec`-структуры и парсер;
- `json_schema_path`, указывающий на локальные схемы;
- `scripts/check.sh` для проверок.

---

## 12. Ограничения текущего MVP

- Генерируются **скелеты тестов**: placeholder-ы `${...}` не подставляются, реальные ID/логины/токены не известны.
- Ручные правки в `tests/` будут перезаписаны при следующей синхронизации — это осознанное поведение («источник — истина»).
- Поддерживается OpenAPI **3.0.x**; 3.1 пока не поддерживается.
- `nullable` и `$ref` конвертируются под нужды валидации; полноценная валидация JSON Schema появится вместе с runner-ом.
- Проверка путей в `resolveWithin` лексическая — символические ссылки отдельно не разрешаются.
- Авторизация самого источника (Basic/Bearer) и настройка CA для самоподписанных HTTPS-сертификатов пока не реализованы.
- Провайдер источника один — `openapi`; интерфейс `Source` готов для добавления других.
- Таймаут сети задаётся `--timeout` (по умолчанию 10 секунд); при нестабильной сети его можно увеличить.
