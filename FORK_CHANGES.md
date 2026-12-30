# Личный форк sing-box-extended

Форк [shtorm-7/sing-box-extended](https://github.com/shtorm-7/sing-box-extended) (ветка `extended`) с локальными модификациями для личного использования. Все изменения форка — в кумулятивном патче `/opt/software/iechechik-sbe.patch` (копия в репозитории — `tools/iechechik-sbe.patch`).

## Процесс

Скрипты в `/opt/software/` (зеркало — `tools/`): `extract_sbe.sh`, `publish_sbe.sh`, `save_sbe.sh`, `docker_sbe.sh`, `build_sbe.sh` (полный цикл), `make_sbe_patch.sh` (служебный).

### Обновление с апстримом / сборка с нуля — одна команда
`sudo /opt/software/build_sbe.sh` = по очереди:
1. `extract_sbe.sh` — удаляет репозиторий, клонирует автора (`extended`) и `metacubex/utls`, накатывает `/opt/software/iechechik-sbe.patch` (`patch -p1 -b -z .orig` — оригиналы автора в `*.orig`), настраивает remote (`upstream` — автор, `origin` — форк), пишет SHA апстрима в `sbe-base.txt`. Если апстрим изменился — печатает `git log`/`git diff` по перекрытым файлам (`protocol/group/urltest.go`, `common/urltest/`, `option/group.go`): посмотреть и перенести нужное в `urltest_ext.go`. Конфликт на швах — `patch` падает с `.rej`. После этого шага `git describe` = авторский тег (нашей версии ещё нет — нормально).
2. `publish_sbe.sh` — merge-коммит (форк + автор), перегенерация кумулятивного патча, наш тег `<тег автора с -ext-…>-P<n>EXP` (следующий номер по тегам origin), push ветки и тега. После него версия снова наша.
3. `docker_sbe.sh` — `docker build` + `docker push` образа `docker.io/iechechik/sing-box-extended:<git describe --tags>`; на роутере поменять `image` в конфиге и перезапустить контейнер.

Те же шаги по отдельности: `extract_sbe.sh` → `publish_sbe.sh` → `docker_sbe.sh`. `PUSH=0` у publish/docker — без отправки; `TAG_SUFFIX=P7EXP` — переиспользовать тег вместо нового P<n+1>EXP.

### Внести изменение в код
1. Править файлы в `/opt/software/sing-box-extended`: логика URLTest — `protocol/group/urltest_ext.go`; швы в `urltest.go` не разрастать; новый метод ext, вызываемый из шва, — такую же заглушку в `urltest_ext_stub.go`.
2. Проверка: `gofmt -l <файлы>`; `go build` с тегами из `release/DEFAULT_BUILD_TAGS_DOCKER` и без `with_urltest_ext`; `go test -race -count=1 ./protocol/group/ ./common/urltest/` в обоих вариантах тегов.
3. Сохранить и выложить: `sudo /opt/software/save_sbe.sh "сообщение коммита"` (патч → коммит → тот же тег → push), затем `sudo /opt/software/docker_sbe.sh`.

## Изменения в этой ветке

1. **UTLS (`vendor-utls`)**: метод `FreeBuffers()` в `vendor-utls/conn.go` (освобождение памяти при закрытии соединения) и его вызов в `common/tls/reality_server.go`.
2. **TrustTunnel**: в `transport/trusttunnel/protocol.go` защита от повторного `Close()` (`sync.Once`).
3. **Docker**: `Dockerfile` — зашит запуск `sing-box run -c /etc/sing-box/config.json`; `release/DEFAULT_BUILD_TAGS_DOCKER` — набор тегов под личную сборку (+ `with_urltest_ext`).
4. **URLTest — penalties**: поле `Penalties` в `URLTestOutboundOptions` (`option/group.go`), учёт штрафа в `urltest_ext.go` (`effectiveDelay`, `Select`).
5. **URLTest — выбор лидера и журнал**:
   - `Select`: минимум `effectiveDelay` среди outbound'ов с историей; переключение только если новый лучше текущего лидера больше чем на `tolerance`; если истории нет у кого-либо — первый outbound, поддерживающий сеть (`exists=false`), а при пустой истории у всех лидер не меняется;
   - при смене — NOTICE `outbound/urltest[<группа>]`: `<old> (Nms) -> <new> (Nms) (<причина>), alive N/M[, dead: tag, …]`; одинаковый выбор TCP и UDP — одна строка без сети, разные — `tcp:…, udp:…`; `-` — нет замера; причины: `scheduled check`, `forced check` (ручной/UI-замер, пересчёт `PerformUpdateCheck`), `dial failure`;
   - версия в строке старта (`box.go`): `sing-box started (…) version <версия>`;
   - до 16 параллельных проб за раунд.
6. **URLTest — ошибки дозвона**:
   - gVisor-ошибки connect → `syscall.Errno` (`transport/wireguard/device_stack_gonet.go`), у `net.OpError` снова работают `Timeout()`/`Temporary()`;
   - `common/urltest/dialerror_unix.go` (`IsPathDeadDialError`): dead-path — только локальные `EHOSTDOWN`/`ENETDOWN`/`ENETUNREACH` (`EHOSTUNREACH` — ошибка назначения); используется в шве `handleDialError` и в `route/conn.go`;
   - страйки дозвона (`urlTestExt.dialFails`): отмена/дедлайн вызывающего не считаются (`ctx.Err()`, `E.IsCanceled`), таймаут/EOF/refused/reset — считаются; ≥3 за 15 c и не чаще раза в 30 c — одиночная проба `probeDeadCandidate`: успех → сброс счётчика, провал → удаление истории + пересчёт (`dial failure`); `EHOSTUNREACH`/refused — только страйк;
   - на `!unix` (`dialerror_other.go`) — как в апстриме (dead-path любая не-cancel ошибка), страйки не работают, при старте Warn.
7. **URLTest — надёжность проб и групповые тесты**:
   - идущая проверка: `urlTest` ждёт её завершения и отдаёт текущие замеры из истории;
   - retry 1.5 c — только для outbound'ов с историей; история удаляется только в плановой проверке, ручной тест (`force=true`) её не трогает;
   - `probeCtx` (жизнь группы/сервиса) отдельно от `ctx` запроса; для селекторного `URLTestOutbounds` — `context.WithoutCancel(ctx)`: дедлайн запроса даёт частичный снимок, пробы дозавершаются в фоне (15 c на попытку);
   - успешный замер пишется в историю сразу, удаления — в конце батча; упавшие (после retry) в снимке не маскируются (`failed`), не успевшие получают прошлое значение из истории (stale-fill);
   - свежесть плановой проверки — `interval/2`; перемер выброса (>2× прошлого) и на холодном старте (`prev == nil`), берётся минимум;
   - вложенные urltest-группы пробуются в том же батче (дедуп `b.checked`);
   - jitter плановых проверок (`PostStart`/`loopCheck`): `min(10 c, 0.5 c × число участников)`; UI — без джиттера.
8. **Clash API**: одиночная проба `/proxies/<tag>/delay` (`experimental/clashapi/proxies.go`) больше не удаляет историю при ошибке и не вызывает `PerformUpdateCheck`; удалена неиспользуемая `groupContains`.
9. **Швы под апстрим (рефакторинг)**: вся логика URLTest — в `protocol/group/urltest_ext.go` (`//go:build with_urltest_ext`), стаб — `urltest_ext_stub.go` (`//go:build !with_urltest_ext`), платформенный Warn — `urltest_ext_platform_{unix,other}.go`; `urltest.go` — апстрим + швы (`+26/−2`):

| апстрим (`urltest.go`) | форк (`urltest_ext.go`) | как перекрыто |
|---|---|---|
| `URLTestGroup.Select` | `urlTestExt.Select` | ранний выход `if g.ext != nil` |
| `URLTestGroup.urlTest` | `urlTestExt.urlTest` | ранний выход |
| `URLTestGroup.performUpdateCheck` | `urlTestExt.performUpdateCheck*` | ранний выход |
| `URLTestOutbounds`, `urlTestOutbounds`, `urlTestBatch.test` | `urlTestOutboundsExt`, `urlTestOutboundsWithProbe`, `urlTestExtBatch.test/runProbe` | развилка по `urlTestExtEnabled` |
| `PostStart`, `loopCheck` | `scheduledCheck` | замена вызова `CheckOutbounds` |
| `DialContext`, `ListenPacket` | `noteDialSuccess`, `handleDialError` | точечные вставки; тело апстрима живое |

   В журнале при старте: `urltest: extended algorithm (with_urltest_ext)` или `urltest: upstream algorithm (built without with_urltest_ext)`; в стабе при заданных penalties — Warn `penalties ignored`; без тега собирается чистый апстрим.
10. **Тесты** (`protocol/group/urltest_ext*_test.go` с тегом `with_urltest_ext`, стаб-тест без тега, `common/urltest/dialerror_unix_test.go`; не покрыта вложенная urltest-группа): гистерезис, penalties, выбор без истории, Notice-лог, страйки, классификация ошибок, `handleDialError`, `IsPathDeadDialError`; стенд httptest + фейковый outbound: запись в history сразу, retry только с историей, перемер, force/удаление, свежесть, регрессии `WithoutCancel`/`probeCtx`, stale-fill, ожидание идущей проверки. Запуск: `go test -race -count=1 ./protocol/group/ ./common/urltest/` и то же с `-tags with_gvisor,with_urltest_ext`. Ради тестируемости: `urlTestRetryDelay` — `var`, поле `urlTestExt.probe` (по умолчанию `probeDeadCandidate`).
