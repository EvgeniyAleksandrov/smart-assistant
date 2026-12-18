# smart-assistant

Backend-сервис и CLI для загрузки записей встреч, получения транскрипций, кратких выжимок и поиска по материалам. Поддерживаются изолированные пользователи и сессии, возобновляемая multipart-загрузка, асинхронная обработка с автоматическими повторами, полнотекстовый поиск и вопросы по содержимому встречи. Speech и LLM по умолчанию работают в детерминированном mock-режиме без внешних API.

## Зависимости

- Go 1.27.2;
- Docker с Docker Compose для PostgreSQL 16, Testcontainers и локального whisper.cpp;
- FFmpeg и FFprobe на `PATH` для обработки файлов и integration/E2E-тестов;
- Unix shell с `source` для загрузки `.env` через Makefile.

Unit-тесты требуют только Go. Для обычного mock quick start нужны Docker, FFmpeg и FFprobe, но не нужны API-ключи или скачанная вручную модель whisper.cpp.

## Быстрый старт в mock-режиме

Подготовьте shell-compatible `.env` из примера и запустите локальные сервисы:

```bash
cp configs/mock.env.example .env
make env-up
docker compose -f docker/local/compose.yaml ps
docker compose -f docker/local/compose.yaml exec -T postgres pg_isready -U assistant -d assistant
curl --fail http://127.0.0.1:8081/
```

PostgreSQL публикуется только на `127.0.0.1:5432`, whisper.cpp — на `127.0.0.1:8081`. Первый запуск whisper.cpp скачивает модель `small` в named volume, поэтому healthcheck может занять несколько минут. Backend использует отдельный порт `8080`.

Соберите server и CLI, затем запустите server с `.env`:

```bash
make build
make run-server
```

`make run-server` также выполняет сборку. Если менять существующий `.env` не нужно, тот же mock quick start можно запустить напрямую из примера:

```bash
make run-server ENV_FILE=configs/mock.env.example
```

Для смены режима скопируйте другой пример в `.env` либо передайте его через `ENV_FILE`: `configs/whispercpp.env.example` использует локальный whisper.cpp и mock LLM, а `configs/kimi-code.env.example` дополнительно включает Kimi Code. Перед реальным запуском Kimi замените placeholder `KIMI_API_KEY` в локальном `.env`; не вписывайте действующий ключ в отслеживаемые примеры. `configs/e2e.env.example` предназначен для автоматических E2E.

Остановка не удаляет данные PostgreSQL и модель:

```bash
make env-down
```

Повторный `make env-up` использует те же named volumes. Удаление volumes выполняется только отдельной явной командой пользователя.

## Запуск сервера

Требуются Go 1.27.2, PostgreSQL, FFmpeg и FFprobe. Для запуска обязательно задайте строку подключения и каталог хранения:

```bash
export DATABASE_DSN='postgres://assistant:password@127.0.0.1:5432/assistant?sslmode=disable'
export STORAGE_DIR="$PWD/data"
export HTTP_ADDRESS=':8080'
go run ./cmd/server
```

При старте сервер применяет встроенные миграции и подключается к PostgreSQL. Остальные параметры, включая лимиты загрузок, размер пула, Argon2id и число воркеров, имеют значения по умолчанию и настраиваются переменными окружения.

### Конфигурация

Makefile загружает `.env` через `set -a; source ...; set +a`, поэтому файл должен быть shell-compatible и не содержать секретов в отслеживаемом репозитории. `ENV_FILE` позволяет выбрать другой файл для `run-server` и E2E.

| Переменная | Значение по умолчанию / пример | Назначение |
|---|---|---|
| `DATABASE_DSN` | Обязательная | PostgreSQL DSN; скрывается в строковом представлении конфигурации |
| `STORAGE_DIR` | Обязательная, например `./data` | Каталог исходных, normalized и временных аудиофайлов |
| `HTTP_ADDRESS` | `:8080` | Адрес backend |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` или `error` |
| `MAX_FILE_SIZE_BYTES` | `2147483648` | Максимум 2 ГиБ на файл |
| `UPLOAD_PART_SIZE_BYTES` | `16777216` | Размер части; не более 128 частей на загрузку |
| `UPLOAD_TTL` | `24h` | TTL незавершённой загрузки |
| `SESSION_TTL` | `720h` | TTL пользовательской сессии |
| `WORKER_COUNT` | `4` | Workers обработки и chat |
| `PROCESSING_LEASE` / `HEARTBEAT_INTERVAL` | `1m` / `15s` | Lease задачи и продление владения worker |
| `SPEECH_PROVIDER` | `mock` | `mock` или `whispercpp` |
| `WHISPERCPP_URL` | `http://127.0.0.1:8081` в примерах | Только localhost/private HTTP(S) endpoint |
| `WHISPERCPP_LANGUAGE` / `SPEECH_MODEL` | `ru` / `small` для whisper.cpp | Язык и модель распознавания |
| `LLM_PROVIDER` | `mock` | `mock` или `kimi_code` |
| `KIMI_API_KEY` | Обязательный для `kimi_code` | Секрет Kimi; не логируется |
| `KIMI_BASE_URL` / `LLM_MODEL` | Kimi Coding API / `k3.1-pro` | Endpoint и модель LLM |
| `EXTERNAL_TIMEOUT` / `SAVE_TIMEOUT` | `2m` / `5s` | Timeout одного внешнего вызова / сохранения результата |
| `RETRY_INITIAL_DELAY` / `RETRY_MAX_DELAY` | `1s` / `5m` | Границы экспоненциальной задержки повторов |

### Таймауты и автоматические повторы

```bash
export EXTERNAL_TIMEOUT='2m'
export SAVE_TIMEOUT='5s'
export RETRY_INITIAL_DELAY='1s'
export RETRY_MAX_DELAY='5m'
```

`EXTERNAL_TIMEOUT` ограничивает каждую отдельную попытку Speech и каждый LLM-вызов, включая отдельные map/reduce-части суммаризации, а не этап целиком. Временная ошибка переводит задачу в `waiting` с `next_attempt_at`; ожидание выполняет планировщик PostgreSQL, не занимая worker. Задержка экспоненциально растёт от `RETRY_INITIAL_DELAY` с jitter до `RETRY_MAX_DELAY` по числу последовательных ошибок этапа, а `Retry-After` провайдера задаёт минимальную паузу.

Для timeout/transient и rate-limit/unavailable используются отдельные бюджеты: 5 и 20 последовательных ошибок. Смена класса ошибки сбрасывает прежний счётчик, а успешный этап сбрасывает оба. На границе бюджета задача получает `failed` с `reason_code` `transient_retries_exhausted` или `provider_retries_exhausted` и без `next_attempt_at`. Ошибки конфигурации и аутентификации провайдера сразу завершают задачу с `reason_code` `misconfigured`, без автоматического повтора.

`SAVE_TIMEOUT` ограничивает сохранение уже полученных транскрипций, summary parts и финальной выжимки. Такое сохранение не наследует отмену внешнего вызова, но после отмены новый вызов провайдера не начинается. Успешный этап сбрасывает счётчик последовательных ошибок. При graceful shutdown незавершённая задача возвращается в `queued` и продолжается после перезапуска.

## Локальный whisper.cpp

По умолчанию используется `SPEECH_PROVIDER=mock`. `make env-up` запускает pinned CPU-образ с multilingual-моделью `small` вместе с PostgreSQL. Для режима распознавания используйте `configs/whispercpp.env.example` или настройте:

```bash
export SPEECH_PROVIDER='whispercpp'
export WHISPERCPP_URL='http://127.0.0.1:8081'
export SPEECH_MODEL='small'
export WHISPERCPP_LANGUAGE='ru'
export WHISPERCPP_CONCURRENCY='1'
```

Проверка API и пример прямого запроса:

```bash
curl --fail http://127.0.0.1:8081/
curl --fail http://127.0.0.1:8081/inference \
  -F 'file=@examples/audio/valid-meeting.wav' \
  -F 'response_format=json' \
  -F 'language=ru'
```

При первом запуске скачивается модель `ggml-small.bin` (около 487 МБ) в named volume `smart-assistant-local_whispercpp-models`. Restart и `make env-down` не удаляют её. Контейнер работает без capabilities и от непривилегированного пользователя; HTTP опубликован только на `127.0.0.1:8081`. Не публикуйте сервис в недоверенную сеть.

Это CPU-only сценарий без GPU/CUDA: распознавание медленнее, поэтому начальный concurrency равен 1, а длинные записи обрабатываются частями с отдельным timeout на часть. Образ использует `linux/amd64`; на Apple Silicon Docker запускает его через platform emulation, что дополнительно влияет на производительность. Аудио отправляется только на настроенный localhost/private whisper.cpp endpoint, не в Kimi.

## Демонстрационные медиафайлы

`examples/audio/` содержит маленькие fixtures для ручной демонстрации и integration-тестов; речь людей и модели в репозиторий не добавляются.

| Файл | Содержимое | Ожидание |
|---|---|---|
| `valid-meeting.wav` | WAV, 1 секунда, PCM, 16 kHz, mono | Успешная нормализация |
| `valid-other.mp3` | MP3, 0,5 секунды, 44,1 kHz, stereo | Успешная нормализация |
| `valid-video.mp4` | MP4 с видео и двумя аудиодорожками 44,1/48 kHz | Используется первая аудиодорожка, видео отбрасывается |
| `broken-not-audio.wav` | Текст вместо аудиоданных | `ErrAudioInvalid` и безопасная ошибка обработки |
| `broken-truncated.mp3` | Первые 32 байта корректного MP3 | Отказ FFprobe |

Все файлы меньше 128 КиБ. Воспроизвести их можно командами:

```bash
ffmpeg -hide_banner -loglevel error -y \
  -f lavfi -i 'sine=frequency=440:sample_rate=16000:duration=1' \
  -ac 1 -ar 16000 -c:a pcm_s16le examples/audio/valid-meeting.wav
ffmpeg -hide_banner -loglevel error -y \
  -f lavfi -i 'sine=frequency=523.25:sample_rate=44100:duration=0.5' \
  -ac 2 -c:a libmp3lame -b:a 32k examples/audio/valid-other.mp3
ffmpeg -hide_banner -loglevel error -y \
  -f lavfi -i 'testsrc=size=64x64:rate=5:duration=1' \
  -f lavfi -i 'sine=frequency=440:sample_rate=44100:duration=1' \
  -f lavfi -i 'sine=frequency=880:sample_rate=48000:duration=1' \
  -map 0:v -map 1:a -map 2:a \
  -c:v libx264 -preset ultrafast -pix_fmt yuv420p \
  -c:a aac -b:a 32k -shortest examples/audio/valid-video.mp4
dd if=examples/audio/valid-other.mp3 \
  of=examples/audio/broken-truncated.mp3 bs=1 count=32 status=none
```

`broken-not-audio.wav` — обычный текстовый файл с расширением `.wav`. Проверяемая integration-матрица находится в `internal/adapters/outbound/ffmpeg/fixtures_integration_test.go`:

```bash
go test -race -tags=integration ./internal/adapters/outbound/ffmpeg
```

Формат не определяется только расширением и не ограничивается отдельным whitelist: FFprobe анализирует содержимое, а FFmpeg выбирает первую аудиодорожку и нормализует её в WAV PCM s16le, 16 kHz, mono. WAV/MP3/MP4 гарантированно покрыты тестами; поддержка остальных контейнеров и кодеков зависит от установленной сборки FFmpeg. Файл без аудиодорожки, повреждённые данные и запись длительнее 4 часов отклоняются.

## Kimi Code LLM

По умолчанию используется `LLM_PROVIDER=mock`, и внешние запросы не выполняются. Для реальной суммаризации и ответов по встрече настройте Kimi Code:

```bash
export LLM_PROVIDER='kimi_code'
export KIMI_BASE_URL='https://api.kimi.ai/coding/v1'
export KIMI_API_KEY='create-the-key-in-kimi-code-console'
export LLM_MODEL='k3.1-pro'
export KIMI_OUTPUT_TOKENS='4096'
export KIMI_CONCURRENCY='2'
```

`KIMI_BASE_URL` и `LLM_MODEL` имеют указанные значения по умолчанию для `kimi_code`. API key обязателен и не выводится в строковом представлении конфигурации. Thinking сохраняется с настройками модели по умолчанию; reasoning и сырые ответы не сохраняются и не логируются. При выбранном реальном LLM транскрипция, выжимки частей, вопрос и ограниченный контекст встречи передаются внешнему Kimi API. Не используйте этот режим для материалов, которые нельзя передавать внешнему сервису.

Суммаризация и chat используют общий provider gate `kimi_code`, поскольку расходуют одну квоту. `429` и `Retry-After` приостанавливают оба сценария. `KIMI_CONCURRENCY` ограничивает вызовы только этого экземпляра backend: квота может также расходоваться другими устройствами и приложениями.

Ручной smoke после создания ключа в Kimi Code Console:

```bash
make run-server
# В другом терминале, после настройки ASSISTANT_API_URL и входа:
./bin/assistant load ./meeting.wav
./bin/assistant summary 11
./bin/assistant chat 11 'Что решили по срокам?'
```

Проверьте полный путь `transcript → summary` и `question → answer`. Отдельно проверьте, что `401` сразу даёт `failed/misconfigured`, а `429` переводит запрос в `waiting` с учётом `Retry-After` в пределах бюджета. В логах не должно быть API key, reasoning, текстов материалов или ответов. Ключ не сохраняйте в репозитории. Эти проверки не входят в обычные unit/integration/E2E-тесты и не нужны для mock-режима.

## Аутентификация REST API

| Метод | Аутентификация | Успешный ответ |
|---|---|---|
| `POST /v1/auth/register` | Не требуется | `201 Created` |
| `POST /v1/auth/login` | Не требуется | `200 OK` |
| `POST /v1/auth/logout` | Bearer token | `204 No Content` |

Регистрация:

```bash
curl -i http://127.0.0.1:8080/v1/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"login":"alice","password":"correct-horse"}'
```

Вход с созданием независимой сессии:

```bash
curl -i http://127.0.0.1:8080/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"login":"alice","password":"correct-horse"}'
```

Оба успешных ответа имеют вид:

```json
{
  "user_id": 7,
  "login": "alice",
  "token": "returned-session-token",
  "expires_at": "2026-01-02T03:04:05Z"
}
```

Выход отзывает только текущую сессию:

```bash
curl -i -X POST http://127.0.0.1:8080/v1/auth/logout \
  -H 'Authorization: Bearer valid-token'
```

JSON с неизвестными полями, несколькими объектами или недопустимыми значениями отклоняется с `400 Bad Request`. Занятый логин возвращает `409 Conflict`. Неизвестный логин и неверный пароль возвращают одинаковые `401 Unauthorized` и `{"error":"invalid login or password"}`. Пароль, хеши пароля и токена, а также внутренние строки подключения не включаются в ответы об ошибках.

## CLI

Соберите клиент и укажите адрес сервера:

```bash
make build
export ASSISTANT_API_URL='http://127.0.0.1:8080'
```

Регистрация и вход запрашивают пароль безопасно через терминал; флаг с паролем отсутствует:

```bash
./bin/assistant auth register alice
./bin/assistant auth login alice
./bin/assistant auth logout
```

Токен сохраняется отдельно от общей конфигурации с правами `0600` в `os.UserConfigDir()/smart-assistant/credentials.json` и используется в заголовке `Authorization` последующих запросов. Путь можно изменить через `ASSISTANT_CREDENTIALS_FILE`. После успешного `logout` файл удаляется. Токен и пароль не выводятся командами.

Основной mock-сценарий после запуска server:

```bash
export ASSISTANT_API_URL='http://127.0.0.1:8080'
export ASSISTANT_CREDENTIALS_FILE="$PWD/data/demo-credentials.json"
export ASSISTANT_UPLOAD_STATE_FILE="$PWD/data/demo-upload.json"
./bin/assistant auth register alice
./bin/assistant load examples/audio/valid-meeting.wav
./bin/assistant status 1
./bin/assistant list
./bin/assistant get 1
./bin/assistant summary 1
./bin/assistant find релиз
./bin/assistant chat 1 'Что решили о релизе?'
./bin/assistant auth logout
```

Команда `load` выводит фактические `meeting_id` и `job_id`; используйте их вместо `1`, если в БД уже есть встречи. Дождитесь `completed/completed` перед `get`, `summary` и `chat`. Mock-материалы описывают релиз 15 мая, релизные заметки Ивана до 10 мая и финальное тестирование Анны 12 мая. В выводе `list` и `find` есть `created_at`, а `status` дополнительно содержит `updated_at`; все даты имеют формат RFC3339.

## Работа с встречами через CLI

Загрузите файл частями. При обрыве повторите только неподтверждённые части через локальное состояние `upload.json` с правами `0600`:

```bash
./bin/assistant load ./meeting.wav
./bin/assistant upload resume
```

Путь к состоянию загрузки изменяется через `ASSISTANT_UPLOAD_STATE_FILE`. После успешного `complete` оно удаляется, а команда выводит идентификаторы встречи и задачи.

Просмотр материалов и поиск:

```bash
./bin/assistant list
./bin/assistant status 11
./bin/assistant get 11
./bin/assistant summary 11
./bin/assistant find договорённости сроки
./bin/assistant chat 11 'Что решили по срокам?'
./bin/assistant chat result 6d72aa5b-02d4-4b48-8f7e-70ce0f08f910
```

`list` выводит ID, `created_at` RFC3339, статус, этап и доступную выжимку; `find` выводит ID встречи, `created_at` RFC3339, статус и релевантный фрагмент. `status` сохраняет attempt/reason/next и дополнительно выводит `created_at` и `updated_at` RFC3339. `get` и `summary` возвращают ошибку Not Ready, пока соответствующий материал обрабатывается. Чужой и несуществующий ID возвращают одинаковую ошибку Not Found.

`chat` сразу выводит UUID запроса и `waiting answer`, затем опрашивает сервер до ответа, безопасной ошибки, 404 или Ctrl+C. После вывода результата CLI отправляет ack. Если polling прерван или ack потерян, `chat result <uuid>` продолжает получение без повторной постановки вопроса. Ответ 404 означает, что информация по UUID удалена.

## REST API встреч и загрузок

- `POST /v1/uploads` — создать загрузку с `Idempotency-Key` и JSON `file_name`, `file_size`, `checksum_sha256`.
- `GET /v1/uploads/{id}` — состояние и `confirmed_parts`.
- `PUT /v1/uploads/{id}/parts/{number}` — потоковая часть с `X-Checksum-SHA256`.
- `POST /v1/uploads/{id}/complete` — завершить с `Idempotency-Key`, ответ `202 Accepted` с `meeting_id` и `job_id`.
- `GET /v1/meetings` — список своих встреч; параметр `q` включает поиск.
- `GET /v1/meetings/{id}` — карточка встречи.
- `GET /v1/meetings/{id}/status` — status, stage, attempt, `created_at`, `updated_at`, reason и следующая попытка.
- `GET /v1/meetings/{id}/transcript` — полная транскрипция.
- `GET /v1/meetings/{id}/summary` — выжимка.
- `POST /v1/meetings/{id}/questions` — принять вопрос с JSON `{"question":"Что решили по срокам?"}`; ответ `202 Accepted` с `request_id` и `status`.
- `GET /v1/chat-requests/{uuid}` — получить `queued`, `running`, `waiting`, `completed` или `failed`, а в terminal-статусе ответ либо безопасную ошибку.
- `POST /v1/chat-requests/{uuid}/ack` — подтвердить получение completed/failed-результата; ответ `204 No Content`.

Для всех защищённых endpoint требуется `Authorization: Bearer <token>`.

Возобновляемая загрузка использует SHA-256 всего файла при создании и SHA-256 каждой части при `PUT`. После обрыва клиент запрашивает `GET /v1/uploads/{id}`, сверяет `confirmed_parts` с локальным `ASSISTANT_UPLOAD_STATE_FILE` и повторяет только неподтверждённые части. Повторное создание с теми же владельцем и `Idempotency-Key` возобновляет совместимую сессию; изменение параметров файла даёт конфликт. `complete` также требует отдельный `Idempotency-Key`. CLI автоматизирует этот протокол командами `load` и `upload resume`.

Основные коды ошибок REST:

| Код | Случаи |
|---|---|
| `400 Bad Request` | Некорректный JSON/поля, пустой вопрос или query, неверные checksum, номер части или upload |
| `401 Unauthorized` | Отсутствующая/недействительная сессия или неверные учётные данные |
| `404 Not Found` | Неизвестный или чужой meeting/upload/chat UUID; чужой ресурс не раскрывается |
| `409 Conflict` | Занятый логин, конфликт idempotency/checksum/загрузки, материал или chat-результат ещё не готов |
| `413 Content Too Large` | Размер файла превышает настроенный лимит |
| `503 Service Unavailable` | Постановка вопроса временно недоступна из-за provider gate |
| `500 Internal Server Error` | Внутренний сбой с безопасным сообщением без DSN, секретов и исходной ошибки |

Пример статуса постоянной ошибки содержит стабильный `reason_code` и безопасный `reason` без исходного текста провайдера:

```json
{
  "meeting_id": 11,
  "status": "failed",
  "stage": "failed",
  "attempt": 1,
  "reason_code": "permanent",
  "reason": "speech recognition failed",
  "created_at": "2026-01-02T03:04:05Z",
  "updated_at": "2026-01-02T03:04:06Z"
}
```

Для `waiting` возвращаются `reason_code` и `next_attempt_at`, а поле `reason` отсутствует. CLI выводит `reason` для `failed`; при ответе прежнего сервера без этого поля используется `reason_code`.

### Асинхронные вопросы по встрече

**Breaking change:** `POST /v1/meetings/{id}/questions` больше не возвращает синхронный `answer`. Клиент получает UUID и должен выполнять polling:

```bash
curl -i http://127.0.0.1:8080/v1/meetings/11/questions \
  -H 'Authorization: Bearer valid-token' \
  -H 'Content-Type: application/json' \
  -d '{"question":"Что решили по срокам?"}'
# 202 {"request_id":"6d72aa5b-02d4-4b48-8f7e-70ce0f08f910","status":"queued",...}

curl -i http://127.0.0.1:8080/v1/chat-requests/6d72aa5b-02d4-4b48-8f7e-70ce0f08f910 \
  -H 'Authorization: Bearer valid-token'

curl -i -X POST http://127.0.0.1:8080/v1/chat-requests/6d72aa5b-02d4-4b48-8f7e-70ce0f08f910/ack \
  -H 'Authorization: Bearer valid-token'
```

Completed/failed-результат можно читать повторно до ack. Ack удаляет его, а до готовности результата возвращает `409 Conflict`. Без ack результат удаляется через одну минуту после готовности (`chat.ChatResultTTL`), включая проверку TTL при чтении. Чужой, неизвестный, удалённый и истёкший UUID возвращают одинаковый `404 Not Found`.

Запросы хранятся только в памяти сервера. После перезапуска сервера прежние UUID возвращают 404; вопрос нужно отправить заново. Временные ошибки LLM переводят запрос в `waiting` с `next_attempt_at` и автоматически повторяются в пределах тех же бюджетов 5/20. При исчерпании бюджета, постоянной ошибке или `misconfigured` запрос получает `failed` с безопасной причиной и начинает TTL ожидания ack; материалы встречи не изменяются.

Проверка приведённых REST-запросов и CLI-команд:

```bash
go test ./internal/adapters/inbound/httpapi ./internal/adapters/inbound/cli
```

## Логирование

Сервис использует структурированные Zap-события с уровнем из `LOG_LEVEL`:

- `info` — нормальные lifecycle-события: регистрация и сессии, загрузка, переходы обработки и chat, запуск и graceful shutdown компонентов;
- `warn` — ожидаемые отказы и ожидание повтора с `reason_code` и `next_attempt_at`;
- `error` — постоянные ошибки обработки и внутренние сбои хранения, сохранения переходов и фоновых компонентов;
- `debug` — polling, heartbeat, acquire/release provider gate, части загрузки и суммаризации, cleanup ticks.

Событие записывает компонент, который владеет решением, без повторной записи той же ошибки на каждом слое. В поля включаются только технические идентификаторы, статусы, категории и измерения. Запрещены логины, пароли, токены и их хеши, DSN и строки подключения, секреты провайдеров, имена и пути файлов, тексты встреч, вопросы, ответы, исходные ошибки и сырые ответы внешних API.

## Безопасность и ограничения

Пароли хранятся как Argon2id-хеши с отдельной солью и параметрами, сессионные токены — только как SHA-256-хеши. Credential и upload-state файлы CLI создаются с правами `0600`. Все операции с встречами ограничены владельцем; чужой и несуществующий ресурс возвращают одинаковый 404. Ответы и логи не содержат исходные ошибки провайдеров, пароли, токены, DSN и API-ключи.

Mock-режим не выполняет внешние Speech/LLM-вызовы. Whisper.cpp разрешён только на localhost/private endpoint; локальные Docker-порты опубликованы на `127.0.0.1`. При включении Kimi Code транскрипция, ограниченный контекст и вопрос передаются внешнему API — это осознанный opt-in. Действующие ключи храните только в локальном `.env` или менеджере секретов.

Текущие границы эксплуатации:

- максимальный размер файла — 2 ГиБ, максимальная длительность — 4 часа;
- одна загрузка содержит не более 128 частей; незавершённые загрузки удаляются после `UPLOAD_TTL`;
- обработка рассчитана на один backend с PostgreSQL-очередью и настраиваемый worker pool, а не на production-нагрузочный кластер;
- chat-запросы и результаты хранятся только в памяти: после перезапуска server UUID теряются, а готовый результат без ack удаляется через одну минуту;
- гарантированная матрица форматов — WAV/MP3/MP4 из fixtures; остальные форматы зависят от FFmpeg и содержимого файла.

## Troubleshooting

| Проблема | Проверка и решение |
|---|---|
| Docker недоступен | Выполните `docker info` и запустите Docker Desktop/демон перед `env-up`, integration или E2E |
| Порт `5432`, `8080` или `8081` занят | Найдите listener через `lsof -nP -iTCP:5432 -sTCP:LISTEN`, заменив номер порта. Завершите конфликтующий процесс; при невидимом listener перезапустите Docker Desktop. Для backend можно изменить `HTTP_ADDRESS` |
| PostgreSQL не healthy | Выполните `docker compose -f docker/local/compose.yaml ps` и `... exec -T postgres pg_isready -U assistant -d assistant`; проверьте, что DSN в `.env` совпадает с примером |
| whisper.cpp долго запускается | Первый запуск скачивает около 487 МБ. Дождитесь healthy, проверьте сеть и `curl --fail http://127.0.0.1:8081/`; не удаляйте named volume между запусками |
| whisper.cpp медленно распознаёт | CPU-only и emulation на Apple Silicon ожидаемо медленные; оставьте `WHISPERCPP_CONCURRENCY=1` и не запускайте лишние распознавания параллельно |
| `ffmpeg`/`ffprobe` не найдены | Проверьте `command -v ffmpeg ffprobe` и `ffmpeg -version`; установите их в `PATH` либо задайте `FFMPEG_BINARY` и `FFPROBE_BINARY` |
| Файл отклонён | Выполните `ffprobe -v error путь-к-файлу`; проверьте наличие первой аудиодорожки, целостность, поддержку кодека установленным FFmpeg и длительность до 4 часов |
| После restart chat UUID возвращает 404 | Это ожидаемое следствие in-memory chat: отправьте вопрос повторно. Meetings, transcriptions и summaries при этом остаются в PostgreSQL |

## Проверки и Makefile

| Категория | Build tag | Внешние зависимости | Команда |
|---|---|---|---|
| Unit | Нет | Только Go; Docker и реальные FFmpeg/FFprobe не запускаются | `make test-unit` |
| Integration | `integration` | Docker для Testcontainers PostgreSQL 16, FFmpeg и FFprobe | `make test-integration` |
| Mock E2E | `e2e` | Docker, FFmpeg и FFprobe; `.env` загружается, но Speech/LLM принудительно mock | `make test-e2e` |
| Real whisper.cpp E2E | `e2e && whispercpp` | Запущенный whisper.cpp и явно заданный `WHISPERCPP_E2E_URL` | `make test-e2e-whisper` |

Integration-команда также выполняет unit-тесты в тех же пакетах. Обычные E2E перекрывают унаследованные из `.env` `SPEECH_PROVIDER`, `LLM_PROVIDER` и сценарии ошибок безопасными mock-значениями, поэтому реальные Speech/LLM API не вызываются. Реальный whisper.cpp используется только отдельной командой с явным opt-in.

Внутри unit-категории чистые вычисления backoff/delay проверяются обычными тестами и fake sleeper, а heartbeat, timers, retry и workers используют `testing/synctest` с in-memory doubles и виртуальным временем. PostgreSQL, FFmpeg и реальные HTTP-вызовы в synctest-bubble не помещаются: они остаются в integration/E2E-сценариях с указанными выше тегами.

Основные команды:

| Команда | Назначение |
|---|---|
| `make build` | Собрать `bin/server` и `bin/assistant` |
| `make run-server` | Собрать и запустить server с переменными из `.env` |
| `make env-up` / `make env-down` | Запустить / остановить локальные PostgreSQL и whisper.cpp без удаления volumes |
| `make fmt-check` / `make vet` | Проверить форматирование / выполнить `go vet ./...` |
| `make test-all` | Последовательно выполнить unit, integration и mock E2E |
| `make bench` | Выполнить PostgreSQL search benchmark с тегом `integration` и processing benchmarks |
| `make verify` | Выполнить fmt-check, vet, сборку и `test-all`; реальные API и whisper E2E не запускаются |

Эквивалентные Go-команды для отдельных категорий:

```bash
go test -race ./...
go test -race -tags=integration ./...
set -a; source ./.env; set +a
go test -count=1 -tags=e2e ./test/e2e
```

`.env` должен использовать shell-compatible синтаксис `KEY=value`. Worker pool дополнительно проверяется через `goleak`. E2E собирает реальные server/CLI и проверяет загрузку, resume, обработку, ошибки провайдеров, graceful shutdown и reclaim.
