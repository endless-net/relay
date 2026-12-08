# Relay API: registry и mesh

## Контракт допуска устройства 007

Coordinator подписывает DeviceClaims через Signing. Поля session_id и access_revision связывают токен с областью отзыва и версией разрешения. При ClientHello устройство подписывает DeviceProofPayload с sequence 1. Обе стороны используют адрес из доверенной конфигурации и 32 байта TLS exporter с меткой DeviceProofExporterLabel и nil context. Срок токена проверяется при каждом ClientHello. Устройство сохраняет замену из WatchMaps для нового подключения, в том числе к тому же адресу Relay. На аутентифицированном сокете передача разрешённых кадров продолжается после exp.

WatchAccessChanges открывает один поток событий на экземпляр Relay. Relay Coordinator пересылает сообщения WatchAccessResponse исходного Coordinator с неизменной ревизией. После разрыва Relay возобновляет чтение с последней полностью применённой ревизии либо запрашивает снимок. Приём новых допусков открывается после маркера готовности.

AcquireSession и ReleaseSession относятся к регистрации сокета. HeartbeatInstance подтверждает жизнь экземпляра. После восстановления канала ReconcileSessions перечисляет регистрации данного boot с их epoch. При сверке позднее освобождение не должно удалить более новую регистрацию. AuthorizePeer получает идентификаторы источника и его epoch от аутентифицированного Relay.

## Базовый кодек Relay wire SDK

`wire` экспортирует ClientHello/ClientFrame/ServerFrame/Ready/Error/Heartbeat,
константы существующего v1 и `DecodeMessage`/`MarshalMessage`/`NewDecoder`.
Кодек проверяет exact field names, required/non-null поля, nested duplicate keys,
unknown kinds/versions, canonical base64, timestamp и пределы 65536 decoded
payload bytes / 147456 bytes на LF-ended line. После malformed/oversized line
stream decoder больше не используется. Его владелец задаёт I/O deadlines и TLS.
`CredentialSigningPayload` формирует canonical JSON подписанного токена устройства v5. Relay проверяет issuer по настроенному домену доверия. Формат публичных ключей совпадает с регистрацией устройства. Синтетические fixtures не credentials.

Wire v1, forwarding и прежние API types сохраняются. Consumer получает новый
SDK только после успешного main CI/API release и exact published pin, без
local replace или копии DTO. Existing schema/vectors и новые
unit tests проверяют кодек, не реальное peer-соединение.


## Новая MVP-линейка v0

До отдельно объявленного стабильного major новой линейки обратная совместимость
НЕ поддерживается, включая patch. Все изменения — hard cutover без shims,
dual API и fallback ради прошлых версий. Данные сохраняются прямыми миграциями.
API выпускается независимо от runtime обычным тегом `api/v0.MINOR.PATCH`;
consumer закрепляет точную опубликованную версию без first-party local `replace`
и обхода через GOWORK. Wire package identifiers не задают SemVer модуля.
Короткий CI включает unit/static checks, без integration/E2E и Buf breaking.
Исторические сравнения ниже — provenance, а не обязательство совместимости.

Producer — Relay, RB-relay. Этот каталог содержит автономный публичный контракт.
Самостоятельный module — `github.com/endless-net/relay/api`, generated Go/gRPC
package — `github.com/endless-net/relay/api/relay/v1`. Runtime/handlers/storage
и host provisioning/deploy/activation не входят в API-модуль.

## Поверхность и ownership

[proto/relay/v1/relay.proto](proto/relay/v1/relay.proto) содержит RelayControl
RegisterInstance/HeartbeatInstance/AcquireSession/ReconcileSessions/ReleaseSession/
AuthorizePeer и RelayMesh.Connect bidirectional stream. Source/destination
network identities и epoch/boot fencing сохраняют разные поля. Relay передаёт
opaque payload и не принимает организационную политику.

Источник: [63b65114dc2db99db1788ce3e4781f634690cfb8](https://github.com/endless-net/relay/blob/63b65114dc2db99db1788ce3e4781f634690cfb8/proto/relay/v1/relay.proto).
Исторический callback [upstream.proto](https://github.com/endless-net/relay/blob/63b65114dc2db99db1788ce3e4781f634690cfb8/proto/relay/v1/upstream.proto)
описывал RelayUpstreamService.AuthorizeCredential/AuthorizePeerPair/GetTrustBundle.
Он не скопирован и не генерируется как canonical Relay SDK: Network/Node/pair
authority принадлежит Coordinator, purpose trust — Signing. EDGE-Q05 сохраняет
необходимость wire/ownership migration; наличие ссылки не утверждает новую
совместимость и не создаёт второго policy producer.

Внешний `relay-v1-tls` dataplane с JSON framing и opaque WireGuard payload —
отдельный wire contract. Он не заменён на Protobuf RPC. Experimental extensions
не становятся частью текущего v1. Историческая recursive rejection unknown
protobuf fields — runtime behavior; tests preservation unknown bytes в SDK
не утверждают его acceptance этим runtime.

## Генерация и версии

Exact source/tool/runtime pins: [toolchain.json](toolchain.json). Buf1.50.0,
protoc-gen-go1.36.10 и protoc-gen-go-grpc1.5.1 — локальные инструменты; remote
plugins и schema registry не используются. Go минимум1.27.4 для `crypto/mldsa`.

```bash
buf format --diff --exit-code
buf build
buf lint
buf generate
goimports -w .
go build ./...
go vet ./...
go test -short ./...
```

Goimports — exact v0.48.0. Повторяется полный generation/format pipeline,
сравниваются bytes/SHA256 generated Go files. Узкие исторические lint exceptions
объясняют сохранённые package path/RelayControl/RelayMesh/Connect naming;
Остальные STANDARD действуют. Breaking FILE остаётся только историческим
анализом и не блокирует выпуск новой v0-линейки.

Первый выпуск новой API-линейки — `api/v0.1.0`, commit
`6e9e7c04334047f489979e7454709bfdc77c1a11`. Он независим от wire
`endlessnet.relay.v1` и runtime; consumers закрепляют `github.com/endless-net/relay/api v0.1.0`.
Поддержки прошлых версий нет. [migration.json](migration.json) фиксирует 2 намеренно
несовместимых historical findings: Go import переход `relayapi/` → `api/` и
quarantine upstream.proto. Сравнение нормализованных оставшихся wire shapes
проходит; это не скрывает удаления callback и не является release baseline.
Consumer/runtime imports в этом этапе не меняются.

Контрактные tests проверяют inventory без foreign authority, направленные
network identities, epoch/opaque bytes roundtrip и malformed wire. Они не
реализуют signature/upstream permission/cache/lease semantics: эти runtime gates
и numeric budgets должны быть согласованы отдельно до реализации.

Dependency security gate: `golang.org/x/net` закреплён на `v0.60.0` после
findings GO-2026-6617/6612/6611/6603 в `v0.58.0`. Транзитивные
`x/sys v0.48.0` и `x/text v0.42.0` и minimum Go1.26 согласованы в go.mod.
Повторные результаты обязательного vulnerability scan фиксируются workspace.

Public dataplane JSON shapes, framing, limits и offline vectors находятся в
[PUBLIC-WIRE.md](PUBLIC-WIRE.md), отдельно от registry/mesh Protobuf. Схема
`urn:endlessnet:relay:public-wire:v2` остаётся producer-owned. Эти fixtures
не подтверждают подпись, доверенную ротацию, pair authorization или production.


## Кандидат009: mesh deadline

Неопубликованный candidate `api/v0.2.0` добавляет обязательный
`MeshFrame.authorization_expires_unix_nano` для mesh protocol_version=1.
Это hard cutover: обе стороны отвергают кадры без нового обязательного поля, нулевой/истёкший deadline
и срок дальше10с от локального времени после вычитания clock margin. Отправитель берёт минимум исходных
pair/session/credential/trust/instance сроков; retries/reconnect не продлевают его.
Каждые часы допускают1с относительно общего authority (pairwise до2с).
Принимающий вычитает2с clock margin и ограничивает этим сроком очередь и
фактическую запись. Дополнительно destination queue residence≤2с. Public JSON
v1 и RelayControl не меняются. Поле сохраняется SDK roundtrip; это не является
доказательством runtime проверки. Runtime пока закреплён на опубликованном
v0.1.0; зависимый переход запрещён до выпуска нового SDK.

## JSON SDK api/v0.3.0

Пакет `github.com/endless-net/relay/api/wire` экспортирует `Endpoint`,
`EndpointSnapshot` и `Credential` для producer-owned public JSON v1. Поля совпадают
с опубликованной схемой и retained wire; `expires_at` — `time.Time`, не protobuf
Unix nano field. Golden fixture roundtrip и nanosecond/uint64 precision проверяются
unit tests. DTO сами не подтверждают подпись, trust, expiry, pair authorization
или production readiness. Private keys и runtime в эту API-поставку не входят.


## Кандидат api/v0.7.0: ML-DSA-65

Поверх опубликованного `api/v0.6.1` (`0b45422a547d618302e62ea7a65e26f81bca9d17`)
подготовлен несовместимый контракт `ml-dsa-65-relay-device-v5`.
Credential и device proof используют pure ML-DSA-65 над исходным каноническим
сообщением, с пустым контекстом. Identity key: `enp_` + raw URL base64 1952 байт;
key ID издателя: `ml-dsa-65:` + raw URL base64 SHA-256 публичного ключа.
Подпись — 3309 байт (4412 символов raw URL base64). Proof domain и TLS exporter
label имеют версию2; bundle shape — version2. Schema URI — public-wire:v2.
Алгоритм задаёт версионированный формат, fallback на Ed25519 отсутствует.

Внешний JSON framing version1, endpoint protocol `relay-v1-tls`, предел строки
147456 байт включая LF и opaque payload 65536 байт сохраняются. Новый hello
содержит ключ1952 и две подписи3309 байт; codec по-прежнему проверяет предел
всей строки до обработки. Проверки подписи не заменяют доверенный issuer/purpose,
сроки ключей, авторизацию пары, sequence/replay и проверку TLS у runtime.
Protobuf registry/mesh SDK не меняется. Runtime и его API pin этой поставкой
не переключаются; публикация и native Ubuntu26.04 CI проверяются отдельно.
