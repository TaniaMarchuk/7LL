# Camunda 8 (Zeebe) Order Automation Service (Go)

## About

A demo order-processing service built with Go and Camunda 8.6 (Zeebe). It exposes an HTTP API and runs a BPMN/DMN workflow with validation, discounts, manager approval, payment confirmation, inventory, invoicing, notifications, and Operate monitoring.

Демонстраційний Go-проект для автоматизації бізнес-процесів на базі **Camunda 8.6 (Zeebe gRPC SDK v8)** з використанням стандартної бібліотеки (`net/http`, `log/slog`).

## Що продемонстровано в BPMN / DMN

Процес [`bpmn/order-processing.bpmn`](bpmn/order-processing.bpmn) (з повним `<bpmndi:BPMNDiagram>`: `BPMNShape` для всіх вузлів, `BPMNEdge`/waypoints для всіх 38 потоків та підписи для іменованих потоків) + таблиця рішень [`bpmn/discount-rules.dmn`](bpmn/discount-rules.dmn):

### Типи задач (4)
- **Service Task** (`zeebe:taskDefinition`) — 12 Go Job Workers (`validate-order`, `charge-payment`, `reserve-inventory`, `generate-invoice`, `ship-order`, `notify-email`, `notify-sms`, `audit-order`, `send-approval-reminder`, `record-payment-failure`, `refund-payment`, `notify-rejection`).
- **Business Rule Task** (`zeebe:calledDecision`) — викликає DMN `discount-rules` для розрахунку `discountRate` і `approvalThreshold`.
- **Script Task** (`zeebe:script`, FEEL) — обчислює `pricing.finalAmount` та `pricing.requiresApproval` всередині Zeebe.
- **User Task** (`zeebe:userTask`) — ручне погодження менеджером (`candidateGroups="managers"`), коли сума досягає порогу.

### Типи гейтвеїв (4)
- **Exclusive (XOR)** — `isValid?`, `requiresApproval?`, `approved?`, `paymentStatus` check перед виконанням та merge-gateway перед оплатою.
  - `Gateway_RequiresApproval` fail-closed: default-потік `Flow_NeedsApproval` веде на ручне погодження. Потік без погодження (`Flow_NoApproval`) має явну умову `pricing.requiresApproval = false`; відсутній/некоректний прапорець не обходить погодження.
  - `Gateway_ManagerDecision` за замовчуванням відхиляє замовлення (`Flow_ManagerRejected`).
  - `Gateway_PaymentStatus` за замовчуванням не пропускає оплату далі (`Flow_PaymentNotConfirmed`).
- **Event-Based Gateway** — очікує `payment-confirmed` або таймер `PT5M`.
- **Parallel (AND fork/join)** — паралельне виконання `reserve-inventory` та `generate-invoice`.
- **Inclusive (OR fork/join)** — умовні канали сповіщень (`notify-email`, `notify-sms`, `audit-order` завжди). Вимагає **Zeebe 8.6+** (зафіксовано `camunda/zeebe:8.6.0` у `docker-compose.yml`).

### Типи подій
- **None Start Event** — запуск через `POST /api/v1/orders`.
- **Intermediate Message Catch Event** — `payment-confirmed` (кореляція за `=orderId`, `TimeToLive` + `MessageId` для дедуплікації).
- **Intermediate Timer Catch Event** — `PT5M` таймаут очікування підтвердження оплати.
- **Interrupting Boundary Error Event** — `PAYMENT_FAILED` на `charge-payment`.
- **Non-interrupting Boundary Timer Event** — `PT1M` нагадування менеджеру (`send-approval-reminder`) без переривання User Task.
- **Interrupting Boundary Timer Event** — `PT10M` таймаут погодження: перериває `Task_ManagerApproval` і веде на `EndEvent_OrderRejected` (`notify-rejection`), а не залишає процес без явного відхилення.
- **Message End Event** — `notify-rejection` для відхилених/прострочених замовлень.
- **Terminate End Event** — завершення процесу після вичерпання очікування оплати (`EndEvent_OrderExpired`).
- **None End Event** — успішне завершення (`EndEvent_OrderCompleted`).

## Швидкий старт

### 1. Запуск через Docker Compose
`API_KEY` обовʼязковий, мінімум 16 символів без пробілів. Згенеруйте ключ і додайте його у `.env` або експортуйте в shell:
```bash
cp .env.example .env
# Впишіть у .env згенерований ключ:
openssl rand -hex 24
# або:
export API_KEY="$(openssl rand -hex 24)"
docker compose up --build
```
> У `docker-compose.yml` усі порти прив'язані до `127.0.0.1`, для Zeebe та Elasticsearch увімкнено readiness healthcheck і персистентні volumes `zeebe-data` / `elasticsearch-data`, а для застосунку — healthcheck через `/app/server -healthcheck`. `ALLOW_PAYMENT_ERR_SIMULATION=false` за замовчуванням.
>
> Після старту доступні:
> - API застосунку: `http://127.0.0.1:8080`
> - Camunda Operate (перегляд процесів, інстансів, змінних та інцидентів): `http://127.0.0.1:8081` (за появи екрана входу — `demo` / `demo`)
> - Elasticsearch: `http://127.0.0.1:9200` (тільки локально)
>
> Operate показує стан процесів, але не завершує User Tasks і не надсилає повідомлення/команди для просування процесу. Якщо інстанс стоїть на `await payment confirmation`, натискати в Operate нічого не потрібно — надішліть `POST /api/v1/orders/{orderId}/payment-confirmation` (приклад нижче) і оновіть сторінку Operate. Для завершення `Task_ManagerApproval` підключіть Camunda Tasklist або використайте Zeebe REST API v2.

### 2. Локальна перевірка
```bash
make vet
make cover
make build
```
`make cover` запускає тести з race detector і завершується помилкою, якщо сумарне покриття нижче **80%**.

Інтеграційний E2E тест із реальним Zeebe (за замовчуванням пропускається):
```bash
docker compose up -d zeebe
ZEEBE_ADDRESS=localhost:26500 ZEEBE_PLAINTEXT=true ZEEBE_REST_URL=http://127.0.0.1:9600 make test-integration
```
У compose для Zeebe увімкнено `CAMUNDA_REST_QUERY_ENABLED=true` і налаштовано Elasticsearch exporter, щоб працювали alpha Query API та Operate. Команда `docker compose up -d zeebe` також піднімає залежний Elasticsearch. Тест деплоїть BPMN/DMN, стартує воркери, створює процес, публікує підтвердження оплати і перевіряє через Orchestration Cluster REST API, що процес завершився зі станом `COMPLETED` (за потреби можна задати `CAMUNDA_API_TOKEN`).

## Приклади HTTP API

`API_KEY` тепер обов'язковий. Усі запити до `/api/v1/*` мають містити `X-API-Key: <key>`. `/healthz` і `/readyz` доступні без ключа. Для `/api/v1/*` діє ліміт `RATE_LIMIT_PER_MINUTE` на IP клієнта (відповідь `429` з `Retry-After`).

### Перше замовлення: повний цикл
```bash
docker compose up -d --build
set -a; source .env; set +a
curl -sS http://localhost:8080/readyz

curl -i -X POST http://localhost:8080/api/v1/orders \
  -H "X-API-Key: ${API_KEY}" \
  -H 'Content-Type: application/json' \
  -d '{
    "orderId": "ord-1001",
    "customerEmail": "buyer@example.com",
    "customerTier": "GOLD",
    "amount": 700,
    "currency": "USD",
    "items": ["sku-1", "sku-2"],
    "notifyByEmail": true,
    "notifyBySMS": true
  }'

curl -i -X POST http://localhost:8080/api/v1/orders/ord-1001/payment-confirmation \
  -H "X-API-Key: ${API_KEY}" \
  -H 'Content-Type: application/json' \
  -d '{"transactionId":"tx-9001","status":"CONFIRMED"}'
```
Створення замовлення повертає `202 Accepted`; для повторного запуску використайте новий `orderId`, наприклад `ord-1002`. Після створення процес може зупинитися на `await payment confirmation` — у Operate це лише стан очікування, кнопки для продовження немає. Надішліть curl `payment-confirmation` вище (для іншого `orderId` замініть його в URL) й оновіть Operate; очікується `202 Accepted`.

### Health / Readiness
```bash
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
```

### Успішне замовлення (без ручного погодження)
```bash
curl -X POST http://localhost:8080/api/v1/orders \
  -H "X-API-Key: ${API_KEY}" \
  -H 'Content-Type: application/json' \
  -d '{
    "orderId": "ord-1001",
    "customerEmail": "buyer@example.com",
    "customerTier": "GOLD",
    "amount": 700,
    "currency": "USD",
    "items": ["sku-1", "sku-2"],
    "notifyByEmail": true,
    "notifyBySMS": true
  }'
```
Перше створення повертає `202 Accepted`. Повторний запит із тим самим `orderId` і тим самим нормалізованим payload повертає `200 OK` і заголовок `Idempotency-Replayed: true` без повторного запуску процесу. Той самий `orderId` з іншим payload повертає `409 Conflict`. Після помилки engine запис не кешується, тому запит можна безпечно повторити.

### Підтвердження оплати (Message Correlation для Event-Based Gateway)
Дозволені статуси: `CONFIRMED` або `PAID`.
```bash
curl -X POST http://localhost:8080/api/v1/orders/ord-1001/payment-confirmation \
  -H "X-API-Key: ${API_KEY}" \
  -H 'Content-Type: application/json' \
  -d '{
    "transactionId": "tx-9001",
    "status": "CONFIRMED"
  }'
```
`202 Accepted` означає, що Zeebe прийняв повідомлення в буфер (TTL `MESSAGE_TTL`); воно може бути доставлено в catch event пізніше. Це **не** гарантія, що активний catch event уже існує. У відповіді `data.delivery = "buffered"`, `messageId` детермінований (`<orderId>:<transactionId>`).

### Демонстрація Boundary Error Event (`PAYMENT_FAILED`)
Працює, коли `ALLOW_PAYMENT_ERR_SIMULATION=true` (у production за замовчуванням `false`).
```bash
curl -X POST http://localhost:8080/api/v1/orders \
  -H "X-API-Key: ${API_KEY}" \
  -H 'Content-Type: application/json' \
  -d '{
    "orderId": "ord-fail-1",
    "customerEmail": "buyer@example.com",
    "customerTier": "STANDARD",
    "amount": 250,
    "currency": "USD",
    "items": ["sku-1"],
    "simulatePaymentErr": true
  }'
```

## Валідація та обмеження
- `orderId`: `1..64` символів, `[A-Za-z0-9._-]`, починається з літери/цифри; `transactionId` — аналогічно.
- `customerEmail`: валідний email, нормалізується до нижнього регістру.
- `customerTier`: `STANDARD`, `GOLD`, `VIP` (регістр і пробіли ігноруються, нормалізується у верхній регістр) — узгоджено з DMN.
- `currency`: активний ISO 4217 код з allowlist (нормалізується у верхній регістр); довільні три літери не приймаються.
- `items`: від 1 до 100 непорожніх рядків (пробіли обрізаються).
- `amount` / `pricing.finalAmount`: скінченне число; сума замовлення `> 0` і `<= 50000` (узгоджено з лімітом платежу `MaxPaymentAmount = MaxOrderAmount = 50000`).
- `charge-payment` fail-closed: якщо `pricing.finalAmount` відсутній, не є числом або некоректний, задача кидає BPMN error `PAYMENT_FAILED`; тихого fallback на `amount` немає.
- `validate-order` додатково перевіряє та нормалізує поля всередині процесу; невалідне замовлення потрапляє на `isValid=false` → `EndEvent_OrderRejected`.

## Конфігурація (змінні середовища)
Див. [`.env.example`](.env.example).

| Змінна | За замовчуванням | Опис |
|---|---|---|
| `HTTP_ADDR` | `:8080` | Адреса HTTP-сервера (`host:port`, валідується) |
| `ZEEBE_ADDRESS` | `localhost:26500` | gRPC-адреса Zeebe gateway (`host:port`, валідується) |
| `ZEEBE_PLAINTEXT` | `false` | Вимкнути TLS (увімкнено явно у `docker-compose.yml`/`.env.example`) |
| `DEPLOY_ON_START` | `true` | Автоматично деплоїти BPMN і DMN при старті |
| `BPMN_PATH` | `bpmn/order-processing.bpmn` | Шлях до BPMN файлу |
| `DMN_PATH` | `bpmn/discount-rules.dmn` | Шлях до DMN файлу |
| `REQUEST_TIMEOUT` | `10s` | Таймаут HTTP/gRPC операцій (`100ms`–`60s`) |
| `SHUTDOWN_TIMEOUT` | `REQUEST_TIMEOUT + 10s` (зазвичай `20s`) | Graceful shutdown timeout (`1s`–`120s`) |
| `MESSAGE_TTL` | `15m` | TTL буферизації повідомлень у Zeebe (`1s`–`24h`) |
| `WORKER_MAX_JOBS_ACTIVE` | `32` | Загальний ліміт активних задач (`12`–`256`); розподіляється між усіма 12 job types, сума лімітів дорівнює значенню |
| `RATE_LIMIT_PER_MINUTE` | `60` | Ліміт запитів `/api/v1/*` на IP за хвилину (`1`–`10000`) |
| `API_KEY` | — | **Обовʼязковий**, `16`–`256` символів без пробілів; заголовок `X-API-Key` |
| `ALLOW_PAYMENT_ERR_SIMULATION` | `false` | Дозволити `simulatePaymentErr` (тільки dev/demo) |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

## Нотатки для production
- Обов'язково задайте сильний `API_KEY` (або додайте JWT/mTLS на reverse proxy), TLS на HTTP та `ZEEBE_PLAINTEXT=false` для gRPC.
- Не вмикайте `ALLOW_PAYMENT_ERR_SIMULATION` у production.
- `API_KEY` не можна залишати порожнім: сервіс не стартує без нього; `httpapi.NewServer` також відхиляє слабкий/порожній ключ.
- Закрийте порти `26500`/`9600` Zeebe в ізольованій мережі та запускайте `govulncheck ./...` у CI.
- Zeebe readiness перевіряється через `/actuator/health/readiness`; застосунок має власний healthcheck і персистентний volume для даних Zeebe.
