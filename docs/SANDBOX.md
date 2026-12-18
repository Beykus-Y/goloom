# Optional offline execution on a VPS

The web service starts without an execution broker. When the broker is enabled, the model may propose Python or Bash in chat. By default, the authenticated user must review and approve the exact source for that chat and session within 30 seconds; rejection or expiry does not execute it. Only an explicit per-chat opt-in enables automatic execution. Users can also submit a script manually from the Files panel. Each approved run streams its result and reports files written back to that chat. Only use this for trusted, benign workspace tasks, and inspect what any script reads or changes before approval. Do not mount a Docker socket into `goloom` or expose it over TCP. An app compromise must not have direct access to Docker.

## Enable on a dedicated Linux deployment

1. Configure **rootless Docker** under a dedicated service account, with systemd delegated cgroup v2 controllers for CPU, memory, swap and PID limits. If the broker cannot verify those limits it refuses to start. Build the first sandbox image locally: `docker build -t goloom-sandbox:current sandbox/`. Determine its installed immutable ID with `docker image inspect --format '{{.Id}}' goloom-sandbox:current`.
2. With the verified source, build the broker: `go build -o ./bin/sandboxd ./cmd/sandboxd`. Set `GOLOOM_ROOTLESS_DOCKER_SOCKET` to the rootless daemon's absolute Unix socket path, `GOLOOM_SANDBOX_IMAGE_ID` to the image ID, `GOLOOM_WORKSPACES_DIR` to the exact host directory that the app mounts as `/app/workspaces`, and `GOLOOM_SANDBOX_SOCKET` to the intended Unix socket path on the host. Set a distinct random `GOLOOM_SANDBOX_TOKEN` (e.g. `openssl rand -hex 32`); supply it to both sides, not to the browser or the model.
3. Place this socket in the directory configured by `GOLOOM_SANDBOX_RUN_DIR`. Keep the broker's socket directory and app's workspace private from other local accounts; configure the rootless UID/GID mapping so both the broker and the service can access their relevant paths without granting world write. The broker creates the socket with mode `0660` and refuses a world-writable socket directory. Use a dedicated managed service if you decide to enable startup; the repository does not enable it for you.
4. Start the broker on the host and use the explicit Compose overlay: `docker compose -f docker-compose.yml -f compose.sandbox.yml up -d --build`. Back up existing chat files before switching a previously started deployment from its named volume to a host workspace. The base Compose file stays broker-free. When `scripts/update.sh` rebuilds `goloom-sandbox:current`, review the new image and update the broker's pinned image ID before using it. Use the same Compose files for deployment and updates (e.g. export `COMPOSE_FILE=docker-compose.yml:compose.sandbox.yml` in a dedicated updater service environment).

Each request gets a fixed Python or Bash entry in a disposable container, no networking, dropped capabilities, no new privileges, a non-root identity, read-only root, no Docker socket or host bind mounts, and a bounded temporary workspace and output. Up to 50 regular top-level chat files (24 MiB combined) are copied into a tmpfs named `/workspace`. The immutable image must include the nested-source worker to consume a Pulse source selection. A maximum of 48 selected nested source files (4 MiB) can be included within the same 24 MiB overall budget; changes to these source paths inside the sandbox are discarded. An older image that ignores selected source files is rejected before outputs are published. Only bounded, validated regular top-level file outputs can be written back; deletes and links are never copied. The broker rejects concurrent runs beyond its small capacity. This is a containment layer, not a VM; keep Docker, the host and the sandbox image patched and do not expose this on a shared untrusted VPS.

`go test ./internal/sandbox` covers the broker contract and hardening arguments without running Docker. Validate the real daemon and a benign synthetic script before enabling the live broker. Do not substitute a privileged daemon or disable isolation flags to pass this check.

## Bash для существующего чата (Compose, без переноса файлов)

Базовый Compose сам по себе намеренно не запускает код. `workspace_info`
не является Bash. В чате откройте **Файлы → Bash и Python в песочнице**:
GoLoom показывает, отключён ли брокер, недоступен ли его сокет, неверен ли
токен или нужна новая версия. Ту же проверку выполняет инструмент
`sandbox_status` (без исполнения кода) или авторизованный
`GET /api/sandbox/status`.

Для установки, которая хранит вложения в штатном томе `workspace`:

1. Нужен **уже настроенный отдельный rootless Docker** c cgroup v2/systemd
   и лимитами CPU/memory/swap/PIDs. Не заменяйте его привилегированным
   Docker. Из текущего checkout выполните
   `./scripts/prepare-sandbox.sh /run/user/1000/docker.sock` (укажите
   реальный путь). Скрипт проверит изоляцию, соберёт образ исполнителя,
   зафиксирует его SHA и создаст закрытый файл `.env.sandbox-managed`.
   Существующий токен при повторном запуске не ротируется.
2. **Сохраните все ранее используемые флаги** `-p`, `-f`, `--env-file`,
   контекст Docker и имя проекта. Добавьте флаги нового overlay. Например,
   если приложение использовало только базовый Compose:

   ```sh
   docker compose --env-file .env --env-file .env.sandbox-managed \
     -f docker-compose.yml -f compose.sandbox-managed.yml up -d --build sandbox-broker goloom
   ```

   Для Pulse **оставьте** `-f compose.pulse-client.yml` и его env-файлы.
   Не переключайте контекст существующей установки и не смешивайте этот
   overlay со старым `compose.sandbox.yml`: если раньше использовался
   bind-mount воркспейсов, сохраните его и обновите **существующий** брокер
   (см. выше). Новый overlay делит с приложением тот же именованный том
   данных; сокет Docker есть **только у отдельного брокера**, не у веба
   или кода пользователя. Брокер не подключён к сети.
3. Брокер перед готовностью действительно запускает `pwd`, `grep` и
   `sed` в закреплённом образе на синтетическом файле. В случае ошибки
   проверьте `docker compose … logs sandbox-broker` (те же флаги).
   Откройте «Файлы» или отправьте **в том же чате** «Запусти в Bash
   `pwd; printf "hello\\n" | grep -Fx hello`». Дождитесь запроса
   подтверждения, сверьте код, нажмите запуск: в журнале должны появиться
   `/workspace`, `hello` и код 0. Новая задача обновляет набор инструментов;
   уже идущую задачу не перезапускаем автоматически.
4. После изменения sandbox/ повторите шаги 1–2. Обновляйте и брокер, и
   GoLoom из одного коммита, включайте те же env-файлы и overlay при
   последующих пересборках. Не выдавайте `.env.sandbox-managed` модели и
   не печатайте `docker compose config` в общий лог: там может быть токен.

Только брокер может обращаться к rootless Docker API. Пометка `:ro` на
socket bind **не** делает Docker API «только для чтения»: поэтому для
исполнителя используйте отдельный rootless daemon/аккаунт без посторонних
контейнеров и секретов. Если текущий брокер не прошёл стартовую проверку,
рабочий веб-интерфейс остаётся доступен, а командный инструмент пропадает.

## Режимы одного чата и каталог сетевых зависимостей

В каждом существующем или новом чате по умолчанию действует «Подтверждать» +
«Без сети». Переключение на «Автоматически» в интерфейсе владельца чата
разрешает этому чату запускать код **без отдельного вопроса на каждый скрипт**;
это не даёт прав на GitHub, секреты, хост или другие чаты. В журнале
отображаются точный код и результат. Можно вернуться к ручному режиму.
Смена режима до отправки задания брокеру отменяет устаревшее разрешение;
уже запущенный процесс не отзывается задним числом.

«С зависимостями» означает не подключение процесса к интернету. Веб-сервис
может получить неизменяемые файлы **только** из каталога, заданного оператором.
Оба режима используют один и тот же rootless-контейнер с отключённой сетью.
В `.env` задайте JSON-массив (до 16 записей), используя фактический SHA-256
релизного файла. Пример формата; URL и контрольную сумму замените своими:
```dotenv
GOLOOM_SANDBOX_ARTIFACTS='[{"id":"test-fixture","filename":"fixture.json","url":"https://assets.example.org/v1/fixture.json","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}]'
```
Пересоберите приложение и брокер, закрепите обновлённый worker для файлов
больше 256 КиБ. Владелец чата выбирает 1–4 файла. Файлы доступны только
в одноразовом `/workspace/goloom-deps/<filename>`, не распаковываются и
не запускаются автоматически. Максимум 1 МиБ на файл, 3 МиБ на выбранный
комплект, до 4 МиБ вместе с вложенными исходниками. Неизвестный ID, конфликт
имени, изменение SHA или размера сверх лимита отменяют запуск. Изменение
имени файла или SHA в каталоге требует повторного выбора в этом чате.
Нет передачи PAT, учётных данных, файлов рабочей области или поискового запроса
в сеть: фиксированный HTTPS GET, только публичные IP, без cookie, прокси,
редиректов и query string. Без каталога доступен только офлайн-режим.
