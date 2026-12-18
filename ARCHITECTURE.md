# Архитектура Smart Assistant

## 1. Назначение и границы

Smart Assistant — backend и CLI для возобновляемой загрузки записей встреч, нормализации аудио, транскрипции, суммаризации, поиска и асинхронных вопросов по материалам. Основной runtime — один Go server, PostgreSQL и локальное файловое хранилище. Speech и LLM скрыты за provider-интерфейсами; mock-режим не требует внешних API.

Проект не реализует gRPC, объектное хранилище, распределённый брокер сообщений, persistent chat-очередь или production deployment. Ограничения и критерии их пересмотра приведены в разделе 10.

## 2. Слои и направление зависимостей

```mermaid
flowchart LR
    CLI[CLI cmd/assistant] --> REST[REST client outbound/restapi]
    HTTP[HTTP clients] --> API
    API[Inbound HTTP adapters/inbound/httpapi] --> APP[Application internal/app]
    REST --> API
    API --> APP
    APP --> DOMAIN[Domain internal/domain]
    APP --> PORTS[Ports internal/app/ports]
    PG[PostgreSQL adapters/outbound/postgres] --> APP
    FS[Local audio adapters/outbound/localaudio] --> APP
    MEDIA[FFmpeg adapters/outbound/ffmpeg] --> APP
    PROVIDERS[Mock / whisper.cpp / Kimi Code] --> APP
    MEMORY[Memory chat adapters/outbound/memorychat] --> APP
    ROOT[Composition root cmd/server] --> API
    ROOT --> PG
    ROOT --> FS
    ROOT --> MEDIA
    ROOT --> PROVIDERS
    ROOT --> MEMORY
```

Зависимости направлены к application/domain, а не от application к конкретной инфраструктуре. Application services определяют необходимые им интерфейсы; `internal/app/ports` содержит общие контракты аудио, медиа и провайдеров. Адаптеры реализуют эти контракты. `cmd/server/main.go` — единственный composition root, который загружает конфигурацию, применяет миграции и связывает конкретные реализации.

| Слой | Пакеты | Ответственность |
|---|---|---|
| Inbound | `internal/adapters/inbound/httpapi`, `internal/adapters/inbound/cli` | HTTP/CLI-контракты, validation, безопасные ошибки, auth middleware |
| Application | `internal/app/auth`, `meetings`, `processing`, `chat` | Сценарии, state transitions, retry policy, ownership и coordination |
| Domain | `internal/domain` | Meeting/job/upload/chat-модели, статусы и доменные ошибки без инфраструктуры |
| Outbound | `internal/adapters/outbound/*` | PostgreSQL, файлы, FFmpeg, REST client, credential/upload-state, memory store и providers |
| Platform | `internal/platform/config`, `httpserver`, `logging`, `migrations` | Environment, HTTP lifecycle, Zap и встроенные миграции |
| Composition root | `cmd/server` | Создание адаптеров, services, workers и graceful shutdown |

## 3. Компоненты runtime

```mermaid
flowchart TB
    SERVER[cmd/server]
    AUTH[Auth service + Argon2id + PostgreSQL sessions]
    UPLOAD[Upload service + local audio]
    CATALOG[Catalog + PostgreSQL FTS search]
    PIPELINE[Processing pipeline]
    WORKERS[Worker pool + PostgreSQL claims]
    SUMMARY[Map/reduce summarizer]
    CHAT[Async chat + memory store]
    GATE[Provider gate + provider_states]
    CLEANUP[Upload and chat cleanup]
    SPEECH[Speech: mock / whisper.cpp]
    LLM[LLM: mock / Kimi Code]

    SERVER --> AUTH
    SERVER --> UPLOAD
    SERVER --> CATALOG
    SERVER --> PIPELINE
    SERVER --> WORKERS
    SERVER --> CHAT
    SERVER --> CLEANUP
    WORKERS --> PIPELINE
    PIPELINE --> UPLOAD
    PIPELINE --> SUMMARY
    PIPELINE --> SPEECH
    SUMMARY --> LLM
    CHAT --> LLM
    PIPELINE --> GATE
    SUMMARY --> GATE
    CHAT --> GATE
```

Composition root запускает PostgreSQL worker pool, upload cleanup, chat workers и chat cleanup. Сборка выполняется стадией `assembling` основного pipeline; отдельного assembly worker нет. HTTP server обслуживает auth, upload, catalog/search и chat endpoints.

## 4. Модель PostgreSQL

### 4.1 Сущности и связи

```mermaid
erDiagram
    USERS ||--|| USER_CREDENTIALS : has
    USERS ||--o{ SESSIONS : opens
    USERS ||--o{ UPLOAD_SESSIONS : owns
    USERS ||--o{ MEETINGS : owns
    UPLOAD_SESSIONS ||--o{ UPLOAD_PARTS : contains
    UPLOAD_SESSIONS ||--o| MEETINGS : completes_to
    MEETINGS ||--o{ AUDIO_ASSETS : stores
    MEETINGS ||--|| PROCESSING_JOBS : processed_by
    MEETINGS ||--o| TRANSCRIPTIONS : has
    MEETINGS ||--o| SUMMARIES : has
    PROCESSING_JOBS ||--o{ TRANSCRIPTION_PARTS : splits_to
    PROCESSING_JOBS ||--o{ SUMMARY_PARTS : reduces_through

    USERS {
        bigint id PK
        text login UK
        timestamptz created_at
    }
    USER_CREDENTIALS {
        bigint user_id PK,FK
        bytea password_hash
        bytea salt
        integer argon2_memory_kib
        integer argon2_iterations
        smallint argon2_parallelism
    }
    SESSIONS {
        bigint id PK
        bigint user_id FK
        bytea token_hash UK
        timestamptz expires_at
        timestamptz revoked_at
    }
    UPLOAD_SESSIONS {
        bigint id PK
        bigint owner_id FK
        text idempotency_key
        bigint file_size
        integer part_count
        bytea checksum_sha256
        text status
        text completion_key
        timestamptz expires_at
    }
    UPLOAD_PARTS {
        bigint upload_id PK,FK
        integer part_number PK
        bigint size
        bytea checksum_sha256
        text path
    }
    MEETINGS {
        bigint id PK
        bigint owner_id FK
        bigint upload_id FK,UK
        text name
        text original_file_name
        timestamptz created_at
        timestamptz updated_at
    }
    AUDIO_ASSETS {
        bigint id PK
        bigint meeting_id FK
        text kind
        text path UK
        bigint size
        text codec
        double duration_seconds
    }
    PROCESSING_JOBS {
        bigint id PK
        bigint meeting_id FK,UK
        text status
        text stage
        integer attempt
        integer transient_failures
        integer provider_wait_failures
        text reason_code
        text reason
        timestamptz next_attempt_at
        uuid claim_id
        text locked_by
        timestamptz lease_expires_at
        timestamptz heartbeat_at
    }
    TRANSCRIPTIONS {
        bigint meeting_id PK,FK
        text text
        text language
        text provider
        text model
    }
    SUMMARIES {
        bigint meeting_id PK,FK
        text text
        text provider
        text model
    }
    TRANSCRIPTION_PARTS {
        bigint job_id PK,FK
        integer part_number PK
        double start_seconds
        double end_seconds
        text path
        text text
        text language
        text provider
        text model
    }
    SUMMARY_PARTS {
        bigint job_id PK,FK
        integer round PK
        integer part_number PK
        bigint source_start
        bigint source_end
        text text
        text provider
        text model
    }
```

`PROVIDER_STATES` не связана внешним ключом с конкретной задачей: `provider` — primary key, а `blocked_until`, `reason_code` и `updated_at` описывают общую паузу провайдера.

Миграции `000001_init.up.sql`, `000002_provider_retries_and_transcription_parts.up.sql` и `000003_processing_job_claims.up.sql` являются источником полного списка полей и CHECK-ограничений. `upload_sessions.status` — `open/completed/expired`; job status — `queued/running/waiting/completed/failed`; stage — `assembling/normalizing/transcribing/summarizing/completed/failed`. Часть транскрипции длится не более 300 секунд. Текст, язык, provider и model части либо все заполнены, либо все отсутствуют.

### 4.2 Индексы и уникальность

| Данные | Индекс / ограничение | Назначение |
|---|---|---|
| Users | `users.login UNIQUE` | Уникальный логин |
| Sessions | `token_hash UNIQUE`, `sessions_user_id_idx` | Поиск сессии по хешу и сессий пользователя |
| Uploads | `(owner_id, idempotency_key) UNIQUE`, `(id, completion_key) UNIQUE` | Идемпотентное создание и завершение владельцем |
| Parts | `PRIMARY KEY (upload_id, part_number)` | Одна подтверждённая версия номера части |
| Meetings | `upload_id UNIQUE`, `meetings_owner_created_idx(owner_id, created_at DESC)` | Одна встреча на upload и список владельца от новых к старым |
| Audio assets | `path UNIQUE`, `(meeting_id, kind) UNIQUE` | Один original и один normalized asset на встречу |
| Jobs | `meeting_id UNIQUE`, `processing_jobs_available_idx`, `processing_jobs_lease_idx` | Одна задача на встречу, выбор доступных и просроченных jobs |
| Transcriptions | `meeting_id PK`, `transcriptions_fts_idx GIN(to_tsvector('russian', text))` | Один полный текст и русскоязычный FTS |
| Summaries | `meeting_id PK`, `summaries_fts_idx GIN(to_tsvector('russian', text))` | Одна выжимка и поиск по ней |
| Transcription parts | `(job_id, part_number) PK` | Детерминированный resume по частям |
| Summary parts | `(job_id, round, part_number) PK` | Идемпотентные map/reduce-части |
| Provider states | `provider PK` | Одно состояние паузы на provider |

### 4.3 Транзакционные границы

`postgres.WithTransaction` коммитит при успешном callback, откатывает при ошибке или panic. Rollback получает до 5 секунд через `context.WithoutCancel`, чтобы отмена внешнего вызова не мешала освобождению транзакции.

| Операция | Атомарное содержимое |
|---|---|
| Регистрация | Создание `users` и связанных `user_credentials` |
| `CompleteUpload` | `SELECT ... FOR UPDATE` upload, проверка непрерывности/размеров частей, переход в completed, создание meeting и queued/assembling job |
| Повторный `CompleteUpload` | Под тем же completion key возвращает существующие meeting/job; другой ключ отклоняется |
| `RecordAssembly` | Lock текущего `claim_id`, upsert original `audio_assets` и переход job в queued/normalizing |
| `Claim` | Выбор queued/due waiting/expired running через `FOR UPDATE SKIP LOCKED`, установка running, нового UUID `claim_id`, owner, lease и increment attempt |
| `SaveNormalized` | Lock текущего `claim_id` и upsert normalized asset с медиаинформацией |
| `RegisterTranscriptionParts` | Lock текущего `claim_id` и регистрация полного детерминированного набора частей |
| `SaveTranscriptionPart` | Lock текущего `claim_id`, upsert части и сброс retry-счётчиков |
| `CompleteTranscription` | Lock текущего `claim_id` и parts, проверка полноты и сборка единой `transcriptions` запись |
| `SaveSummaryPart` | Lock текущего `claim_id`, идемпотентная вставка и проверка существующей части |
| Финальные тексты | Lock текущего `claim_id` и upsert `transcriptions` или `summaries` |

Heartbeat и Release/Finish проверяют `(id, claim_id, status='running')`; `locked_by` остаётся только диагностическим полем. Каждое сохранение результата использует `SELECT ... FOR UPDATE` текущего захвата в той же транзакции, поэтому операция прежнего захвата отклоняется целиком и не может изменить данные после reclaim.

## 5. Pipeline обработки

```mermaid
sequenceDiagram
    participant C as Client
    participant U as Upload service
    participant D as Dispatcher
    participant P as Pipeline
    participant F as FFmpeg/local storage
    participant S as Speech provider
    participant L as LLM summarizer
    participant DB as PostgreSQL

    C->>U: complete + Idempotency-Key
    U->>DB: completed upload + meeting + queued/assembling job
    D->>DB: claim, running, lease, attempt + 1
    D->>P: assembling
    P->>F: assemble parts, verify size + SHA-256
    P->>DB: original asset + queued/normalizing
    P->>F: delete uploaded parts
    D->>P: normalizing
    P->>F: FFprobe + first audio -> PCM s16le/16 kHz/mono
    P->>DB: normalized asset + queued/transcribing
    D->>P: transcribing
    P->>F: deterministic split into <=300 s parts
    loop each unsaved part
        P->>S: transcribe with timeout + provider gate
        P->>DB: save part without inherited cancellation
    end
    P->>DB: join parts into transcription + queued/summarizing
    P->>F: delete temporary transcription parts
    D->>P: summarizing
    P->>L: map/reduce with timeout + provider gate
    L->>DB: save resumable summary parts
    P->>DB: final summary
    P->>F: delete normalized.wav
    P->>DB: completed/completed
```

| Текущая стадия | Успех | Возобновление после сбоя |
|---|---|---|
| `assembling` | Original asset, `normalizing` | Повторная сборка проверяет части и checksum; failed file остаётся failed |
| `normalizing` | Normalized asset, `transcribing` | Существующий asset не создаётся повторно |
| `transcribing` | Полная transcription, `summarizing` | Уже сохранённые части пропускаются; остальные продолжаются с нужного номера |
| `summarizing` | Final summary, `completed` | Сохранённые map/reduce-части переиспользуются; normalized удаляется только после успеха |
| Любая активная | `waiting` с той же stage | После `next_attempt_at` claim продолжает этап, а не pipeline с нуля |
| Любая активная | `failed/failed` | Постоянная ошибка содержит только константные `reason_code/reason` |

`status` описывает состояние всей задачи, а `stage` — выполняемую работу. `attempt` увеличивается при каждом claim и поэтому не равен числу вызовов конкретного provider. Для waiting возвращаются `reason_code` и `next_attempt_at`; человекочитаемый reason предназначен для failed.

## 6. Worker pool, lease и provider gate

Каждый свободный worker сам вызывает `processing.Dispatcher.Claim`; буфера заранее захваченных задач нет, поэтому lease начинается непосредственно перед обработкой. Dispatcher выбирает queued, наступившие waiting и running с истёкшим lease, а `FOR UPDATE SKIP LOCKED` исключает выбор одной строки параллельными workers. Каждый захват получает новый UUID `claim_id`; worker продлевает `lease_expires_at` через heartbeat с тем же идентификатором. Ошибка heartbeat отменяет job context. После reclaim heartbeat, Release/Finish и сохранение результатов прежнего захвата отклоняются даже при совпадающем `locked_by`.

По SIGTERM/SIGINT отменяется общий context. Workers прекращают claim, завершают текущую реакцию на отмену и возвращают незавершённую работу в queued с той же stage. Release выполняется с независимым 5-секундным timeout. Сохранение полученных текстов и parts также использует `SAVE_TIMEOUT` без унаследованной отмены, но новый provider-вызов после отмены не начинается. Composition root дожидается остановки processing, upload cleanup, chat workers и chat cleanup; HTTP shutdown имеет собственный `HTTP_SHUTDOWN_TIMEOUT`.

Каждый внешний Speech/LLM-вызов ограничен `EXTERNAL_TIMEOUT`. `processing.ClassifyError` разделяет:

- permanent/invalid request/misconfigured — немедленный failed с безопасной причиной;
- timeout/transient — до 5 последовательных ошибок, затем `transient_retries_exhausted`;
- rate limit/unavailable — до 20 последовательных ошибок, затем `provider_retries_exhausted`;
- cancellation — возврат в queued.

Задержка экспоненциальная с jitter от `RETRY_INITIAL_DELAY` до `RETRY_MAX_DELAY`; provider `Retry-After` задаёт минимум. Смена класса сбрасывает прежний счётчик, успех — оба. `ProviderGate` ограничивает параллелизм локальными semaphores и сохраняет `blocked_until` в `provider_states`. Pipeline и chat используют общий Kimi gate, поэтому rate limit приостанавливает оба сценария. Semaphore действует внутри одного backend; состояние паузы доступно через PostgreSQL.

## 7. Файловый lifecycle

1. Каждая часть пишется во временный файл с ограничением ожидаемого размера и вычислением SHA-256. После `file.Sync` и закрытия она атомарно переименовывается в уникальный неизменяемый `<partNumber>-<uuid>.part`; затем синхронизируется содержащий каталог. При создании каталогов синхронизируются и их родительские directory entries. Только после этого путь подтверждается в `upload_parts`.
2. Assembly читает упорядоченные пути подтверждённых частей из БД, проверяет общий размер и SHA-256 и по тому же temp/rename/fsync-протоколу публикует уникальный `meetings/{id}/original-{uuid}.audio`. Параллельные попытки не перезаписывают общий файл; прежние canonical paths остаются читаемыми через сохранённые значения БД.
3. Upload parts удаляются только после успешного `RecordAssembly`. Ошибка этой post-commit очистки не отменяет переход к normalizing и повторяется reconciler. Незавершённые expired uploads удаляются cleanup вместе с файлами.
4. FFmpeg создаёт normalized через временный файл и rename; transcription parts детерминированы для одинакового входа.
5. Полные transcriptions/summaries сохраняются в PostgreSQL. Temporary transcription parts удаляются после сборки полного текста, normalized WAV — после финальной summary.
6. Original audio сохраняется для lifecycle встречи. При старте и на каждом интервале upload cleanup reconciler повторно удаляет части completed uploads с подтверждённым original, а также неreferenced part/temp/original-candidate файлы известных шаблонов старше 24 часов. Referenced, свежие, canonical `original.audio`, normalized и неизвестные файлы такая очистка не удаляет.

`localaudio.safePath` и `safeArtifactPath` выполняют лексическую валидацию элементов и преобразуют legacy absolute paths в root-relative. Все последующие операции чтения, создания, rename и удаления выполняются через открытый `os.Root`, который ограничивает их `STORAGE_DIR`, включая разрешение symbolic links. Абсолютный `rootPath` используется только для artifact paths в БД и передачи файлов внешним процессам; root закрывается после остановки workers и cleanup.

## 8. Асинхронный chat

`meetings.NewChatService` строит ограниченный контекст из принадлежащей пользователю summary, transcription и FTS-фрагментов. `chat.Service` создаёт UUID и ставит запрос в `memorychat` store. Workers выполняют LLM Answer с теми же timeout/retry/gate-правилами, что summarization.

```mermaid
stateDiagram-v2
    [*] --> queued: POST question
    queued --> running: memory worker claim
    running --> waiting: transient / rate limit / unavailable
    waiting --> queued: next_attempt_at
    running --> completed: answer saved
    running --> failed: permanent or retries exhausted
    completed --> [*]: ack or 1 minute TTL
    failed --> [*]: ack or 1 minute TTL
```

До ack terminal-результат можно читать повторно. Ack до готовности возвращает 409. Чужой, неизвестный, истёкший и удалённый UUID возвращают одинаковый 404. Перезапуск backend удаляет все in-memory requests, но не затрагивает meeting materials в PostgreSQL.

## 9. Автоматические проверки архитектуры

- `internal/adapters/outbound/postgres/*_integration_test.go` — миграции, транзакции, claim/lease/recovery, catalog, search и parts.
- `internal/adapters/outbound/ffmpeg/*_integration_test.go` — содержимое/форматы, первая аудиодорожка, split и повреждённые fixtures.
- `internal/app/processing` — pipeline, retry budgets, timeout, heartbeat, transitions, summarizer и provider gate.
- `internal/app/chat` — asynchronous lifecycle, retry, ack/TTL и shutdown.
- `test/e2e/flow_test.go` — register, chunked resume, materials, search, chat и forced mocks.
- `test/e2e/resilience_test.go`, `lifecycle_test.go`, `chat_test.go` — ошибки providers, timeouts, reclaim, graceful shutdown и recovery.

Команды `make test-unit`, `make test-integration`, `make test-e2e` и `make verify` описаны в README.

## 10. Design discussion и критерии пересмотра

### REST вместо gRPC

REST/JSON достаточен для публичного CLI/curl-сценария, простой диагностики и небольшого набора endpoints. Streaming upload реализован обычными HTTP body, а long-running processing/chat — polling статусов. gRPC добавил бы schema/tooling и клиентские требования без текущей необходимости в двунаправленных streams или языковых SDK.

**Пересмотреть**, если появятся несколько typed SDK, строгий межсервисный контракт с высокой нагрузкой, server-push или двунаправленный streaming. При этом существующий REST contract потребует отдельной migration strategy.

### PostgreSQL-очередь вместо брокера

Одна БД уже хранит meetings/jobs, поэтому transactional claim, `SKIP LOCKED`, lease и индексы дают восстанавливаемую очередь без второй инфраструктуры. Промежуточные parts позволяют не повторять дорогие вызовы. Компромисс — polling и нагрузка на PostgreSQL.

**Пересмотреть**, если число backends и throughput сделают polling/locks узким местом, понадобятся независимое масштабирование consumers, delayed queues большого объёма или гарантии отдельного брокера. Сначала следует измерить claim latency, lock contention и DB load.

### Multipart resume и локальное хранилище

Клиент хеширует файл и части, server подтверждает каждую часть, а local state позволяет повторять только отсутствующие номера. Idempotency-Key разделяет создание и complete. Это понятный протокол для файлов до 2 ГиБ без обязательного S3.

**Пересмотреть**, если server должен быть stateless за несколькими репликами, локальный диск не имеет общего lifecycle с БД, требуется geo-durability или прямые client-to-storage uploads. Тогда нужен общий object storage, garbage collection и переносимый upload protocol.

### In-memory chat

Chat — короткий интерактивный запрос к уже persistent материалам. UUID polling, ack и TTL упрощают доставку без второй таблицы/очереди. Потеря запроса при restart явно принимается; вопрос можно отправить повторно.

**Пересмотреть**, если вопросы должны переживать restart, выполняться на другой реплике, иметь audit history или exactly-once-like client recovery. Тогда потребуется persistent request store с owner/status/lease/TTL и миграция memory-контракта.

### Текущие ограничения

Один процесс ограничивает provider semaphores; нет distributed rate limiter, production HA, S3, persistent chat, общего удаления orphaned original files и нагрузочных SLO. Форматы зависят от FFmpeg, а whisper.cpp CPU/emulation влияет на задержку. Эти ограничения документируются как границы текущего решения, а не как гарантии production-системы.
