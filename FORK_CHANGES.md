# Личный форк sing-box-extended

Этот репозиторий является форком [shtorm-7/sing-box-extended](https://github.com/shtorm-7/sing-box-extended) и содержит локальные модификации для личного использования.

## Что добавлено в этой ветке

1. **UTLS (`vendor-utls`)**:
   - Добавлен метод `FreeBuffers()` в `vendor-utls/conn.go` для освобождения памяти после закрытия соединения.
   - Использование этого метода в `common/tls/reality_server.go` при закрытии `realityConnWrapper`.

2. **URLTest**:
   - Добавлена поддержка `penalties` в `URLTestOutboundOptions` (`option/group.go`) и логика учета штрафов в `protocol/group/urltest.go`.

3. **TrustTunnel**:
   - В `transport/trusttunnel/protocol.go` добавлена защита от повторного закрытия соединения (`sync.Once`), предотвращающая панику при `Close()`.

4. **Docker**:
   - `Dockerfile`: жестко зашит вызов команды `sing-box run -c /etc/sing-box/config.json` для предотвращения ошибки в конфиге VyOS (не мешает, если аргументы переданы при запуске).
   - Изменен `release/DEFAULT_BUILD_TAGS_DOCKER` под нужды личной сборки (удалены неиспользуемые теги).

5. **URLTest — выбор лучшего outbound, notice-лог смены лидера и версия в строке старта** (`protocol/group/urltest.go`, `box.go`):
   - `Select` находит настоящий минимум `effectiveDelay` (с учётом `penalties`) среди outbound'ов с историей и переключается на него, только если он лучше текущего лидера больше чем на `tolerance`; если у лидера нет истории замеров (например, после ошибки дозвона) или его больше нет в группе — берётся минимум; если истории нет ни у кого — первый outbound, поддерживающий сеть (как и раньше). Раньше цикл в `Select` брал первого кандидата, прошедшего порог `tolerance` относительно текущего, из-за чего выбор зависел от порядка outbound'ов в группе и лидер мог быть хуже минимума (в пределах `tolerance`);
   - при смене выбранного outbound пишется NOTICE-строка (префикс логгера `outbound/urltest[<группа>]`):
     `<old> (Nms) -> <new> (Nms) (<причина>), alive N/M[, dead: tag, ...]`;
     если слоты TCP и UDP выбрали одного и того же нового лидера — одна строка без пометки сети; если разных — `<old> (Nms) -> tcp:<new1> (Nms), udp:<new2> (Nms)`; если старые тоже были разные — `tcp:<old1> (Nms) -> <new1> (Nms); udp:<old2> (Nms) -> <new2> (Nms)`; `-` означает отсутствие замера;
   - причина: `scheduled check` — плановый замер и пересчёт (в т.ч. замер группы через Clash API); `forced check` — замер отдельного узла через Clash API (дашборд) или ошибка дозвона routed-соединения (`route/conn.go`); `dial failure` — ошибка дозвона в `DialContext`/`ListenPacket` самой группы;
   - в `performUpdateCheck` действует условие `exists`: если истории замеров нет вовсе (все замеры пропали), лидер остаётся прежним, а не берётся первый из списка (как было до 2.7.4);
   - в строку старта добавлена версия: `sing-box started (0.40s) version <версия>`;
   - в раунде до 16 параллельных замеров (`WithConcurrencyNum[any](16)` вместо 10) — чтобы за один проход проверялись все outbound'ы групп с >10 участниками;
   - внеплановая проба outbound не используется: поведение при ошибке дозвона как в апстриме (удаление истории и пересчёт).

6. **URLTest: ошибки дозвона не должны «убивать» outbound** (`transport/wireguard/device_stack_gonet.go`, `protocol/group/urltest.go`, `route/conn.go`, `common/urltest/dialerror_unix.go`, `common/urltest/dialerror_other.go`):
   - **gVisor → errno**: ошибки connect из gVisor-стека wireguard/awg (`*tcpip.ErrTimeout`, `ErrConnectionRefused`, `ErrConnectionReset`, `ErrHostUnreachable`, `ErrNetworkUnreachable`) маппятся в соответствующие `syscall.Errno` вместо `errors.New(err.String())`; у `net.OpError` снова работают `Timeout()`/`Temporary()`, и таймаут дозвона к недостижимой цели распознаётся `E.IsClosedOrCanceled(err)` → история outbound'а не стирается;
   - **dead-path только по-настоящему мёртвый путь**: в `URLTest.DialContext`/`ListenPacket` и `route/conn.go:deleteURLTestHistory` вместо `!E.IsClosedOrCanceled(err)` используется `urltest.IsPathDeadDialError(err)` (`common/urltest/dialerror_unix.go`): история удаляется только для локальных `ENETUNREACH`/`EHOSTDOWN`/`ENETDOWN` (`EHOSTUNREACH` убран в п. 8); `ECONNREFUSED`/`ECONNRESET`/timeout/cancel — нет (раньше одна цель, ответившая RST, стирала историю выбранного outbound и вызывала пересчёт/переключение группы, например awg → другой узел); на `!unix` — прежнее поведение (`dialerror_other.go`).

7. **URLTest: надёжные пробы и групповые проверки** (`protocol/group/urltest.go`):
   - **ожидание идущей проверки**: `URLTestGroup.urlTest` при уже идущей проверке (scheduled или чужой запрос) не возвращает пустую карту, а ждёт её завершения (`checkDone`, с уважением к ctx) и отдаёт текущие замеры из истории (`currentDelays()`); поля `checkDone chan struct{}`, `checkAccess sync.Mutex`;
   - **retry**: при ошибке пробы outbound'а — пауза `urlTestRetryDelay` (1.5 c) и вторая попытка (только для outbound'ов с историей, см. п. 8); только вторая неудача считается недоступностью; history удаляется только в плановой проверке (`force=false`), ручной/UI-тест (`force=true`) замеры обновляет, но состояние группы не меняет;
   - **partial-ответ на дедлайне**: пробы идут под `probeCtx` — контекст жизни группы/сервиса (не рвутся при отмене запроса; см. п. 8), таймаут попытки `C.TCPTimeout` (15 c); `urlTestOutbounds` ждёт `b.Wait()` или `ctx.Done()` и отдаёт снимок готового; незавершённые пробы дозавершаются в фоне и обновляют history (`UpdateURLTestHistory` + `NotifyUpdated` в горутине);
   - **перемер выбросов**: если замер > 2× прошлого значения из истории (`urlTestSpikeFactor = 2`) — один дополнительный замер, берётся минимум (шум пробы односторонний: очередь/CPU; одиночные пробы давали 30–100 мс с выбросами до 400–850);
   - **рекурсия вложенных urltest-групп**: в `urlTestBatch.test` член-`*URLTest` больше не запускает отдельный `nested.group.urlTest`/свой batch, а пробует свои листья в том же batch (`b.checked` дедуплицирует: у селектора `proxy_tun1` 23 члена, но 22 уникальных листа, а не 33 пробы); значение самой группы берётся из истории;
   - **stale-fill**: в снимке ответа (в т.ч. на дедлайне) для отсутствующих листьев подставляется последнее значение из истории (если есть; упавшие пробы не маскируются — см. п. 8);
   - **jitter плановых проверок**: `jitteredCheck` для `PostStart` и тика `loopCheck` — случайная задержка `min(10 c, 0.5 c × число участников группы)` перед `CheckOutbounds` (группы не бьют залпом по VPS); UI-путь (`/group/.../delay`, `RunOutbound`) идёт без джиттера.

8. **URLTest: правки по ревью — счётчик ошибок дозвона, честный stale-fill, время жизни проб** (`protocol/group/urltest.go`, `common/urltest/dialerror_unix.go`, `transport/wireguard/device_stack_gonet.go`):
   - **быстрый failover при «не-dead-path» ошибках**: в `URLTestGroup` — `dialFails[tag] = {count, since, lastProbe}`; в `URLTest.DialContext`/`ListenPacket` при ошибке (не dead-path, не canceled) → `noteDialFailure` (+1), на успехе → `noteDialSuccess` (сброс); при ≥3 ошибок подряд за 15 c (`urlTestDialFailThreshold`, `urlTestDialFailWindow`) и не чаще раза в 30 c (`urlTestDialFailCooldown`) — фоновая одиночная проба outbound'а (`probeDeadCandidate`, gstatic, `C.TCPTimeout`): успех → сброс счётчика, провал → удаление history + `performUpdateCheck("dial failure")`. Одна недоступная цель (refused/reset/timeout) больше не выбивает живой outbound, но мёртвый VPS/блокировка обнаруживаются за секунды, а не до 5 минут;
   - **dead-path — только локальная авария**: из `IsPathDeadDialError` убран `EHOSTUNREACH` (ICMP от удалённой стороны — ошибка назначения); остались `EHOSTDOWN`/`ENETDOWN`/`ENETUNREACH`;
   - **gVisor → errno**: `ErrHostUnreachable`/`ErrNetworkUnreachable` → `EHOSTUNREACH` (обычная ошибка, не dead-path); `ErrHostDown` → `EHOSTDOWN`, `ErrNoNet` → `ENETDOWN` (`ErrNoRoute` в этой версии gVisor отсутствует);
   - **`failed`-множество**: проба, упавшая после retry, помечается `b.failed[tag]`; stale-fill не подставляет прошлое значение упавшим в UI-тесте (`force=true`, где history не удаляется) — они остаются пустыми;
   - **`probeCtx` — отдельный параметр `urlTestOutbounds`**: для групп — `g.ctx` (время жизни группы; пробы не рвутся при отмене запроса, но прекращаются при остановке группы/sing-box, и `case <-b.probeCtx.Done()` в паузе перед retry снова достижим), для `URLTestOutbounds` (селекторный путь) — `context.WithoutCancel(ctx)`: дедлайн запроса ограничивает только снимок ответа, пробы дозавершаются под своим 15-секундным таймаутом;
   - **retry только для живых**: повторная попытка — только если у outbound'а уже была история (`prev != nil`); для мёртвого (без истории) второй 15-секундный заход не делается (медленный `olg-hy2` больше не тянет раунд ~31 c);
   - **успешные замеры пишутся в history сразу** (`UpdateURLTestHistory` + `NotifyUpdated` из горутины пробы), в конце батча применяются только удаления (`deleted`);
   - **причина пересчёта**: `performUpdateCheck` получает `"forced check"` при `force=true` (UI/ручной) и `"scheduled check"` при плановом.;
   - **таймауты и EOF считаются отказами дозвона**: `noteDialFailure(ctx, …)` отбрасывает только отмену/дедлайн самого вызывающего (`ctx.Err() != nil || E.IsCanceled(dialErr)`); раньше `E.IsClosedOrCanceled` включал `IsTimeout` и `IsClosed` (EOF), поэтому типичные симптомы мёртвого VPS/блокировки (зависший connect) в счётчик не попадали, а счётчик срабатывал только на refused/reset;
   - **отменённая проба — не отказ outbound'а**: в ветке ошибки `if b.probeCtx.Err() != nil { return nil, nil }` стоит до `b.failed[tag] = true` и добавления в `deleted` (пробы, отменённые контекстом проб, не помечаются упавшими);
   - **свежесть для плановых проверок — `interval/2`** (было `interval`): тик и «свежесть» стояли на одной границе (проба завершается на несколько секунд позже старта раунда), из-за чего часть outbound'ов пропускалась через раунд (~10 мин); ручной/UI-тест по-прежнему идёт с `force=true` мимо этого порога;
   - **перемер на холодном старте**: при `prev == nil` (истории нет — после рестарта) успешный замер тоже перемеряется один раз и берётся минимум (как при выбросе > 2× прошлого), чтобы одиночный всплеск не стал единственным замером на весь интервал.
9. **Clash API: ручная одиночная проба `/proxies/<tag>/delay` не ломает историю и не меняет лидера** (`experimental/clashapi/proxies.go`, `getProxyDelay`):
   - при ошибке пробы история листа больше НЕ удаляется (раньше `DeleteURLTestHistory(realTag)` → лидер оставался «без истории»/dead и группа переключалась из-за одного ручного замера; при «Test all» под нагрузкой часть проб падала по таймауту и группы прыгали);
   - убран вызов `PerformUpdateCheck()` после одиночной пробы — успешный замер по-прежнему пишется в историю (`StoreURLTestHistory`), но лидер не пересчитывается: «Test all»/клик по узлу в дашборде больше не перекидывают группы на шумных цифрах;
   - плановые проверки, dial-failure-логика и групповой тест `/group/<g>/delay` (меряет все листья разом и пересчитывает честно) не изменены; неиспользуемая функция `groupContains` удалена.

10. **Рефакторинг URLTest под лёгкий мерж с апстримом** (`protocol/group/urltest.go` — только швы; новые `protocol/group/urltest_ext.go` (`//go:build with_urltest_ext`), `protocol/group/urltest_ext_stub.go` (`//go:build !with_urltest_ext`), `protocol/group/urltest_ext_platform_{unix,other}.go`; тег `with_urltest_ext` в `release/DEFAULT_BUILD_TAGS_DOCKER`):
   - вся форк-логика (jitter, Select с penalties/tolerance, batch с retry/stale-fill/спайк-перемером, dialFails/проба/страйки, performUpdateCheck с reason и notice-логом, currentDelays, describe*) перенесена в urltest_ext.go без изменения алгоритма;
   - в urltest.go остались швы: поля `penalties` и `ext *urlTestExt`, строка в `NewURLTest`, attach `group.ext = newURLTestExt(...)` в `Start`, ранние делегирования в `Select`/`urlTest`/`performUpdateCheck`, `scheduledCheck` в `PostStart`/`loopCheck`, развилка в `URLTestOutbounds` по `urlTestExtEnabled`; в `DialContext`/`ListenPacket` — только вставленные строки (`noteDialSuccess` на успехе и `handleDialError` перед upstream-проверкой), тела апстрима живы; `NewURLTestGroup` — как у автора;
   - без тега `with_urltest_ext` собирается чистый upstream-алгоритм (стаб); в журнале при старте одна строка: `urltest: extended algorithm (with_urltest_ext)` или `urltest: upstream algorithm (built without with_urltest_ext)`; в стабе при заданных penalties — Warn `penalties ignored: built without with_urltest_ext`; на `!unix` — Warn `dial-failure strikes are disabled on this platform` (Windows-коды ошибок не реализованы; там `dialerror_other.go` считает dead-path любую ошибку);
   - карта перекрытых функций (апстрим изменил левое → решить, нужно ли то же в правом):
     | апстрим (urltest.go) | форк (urltest_ext.go) | как перекрыто |
     |---|---|---|
     | `URLTestGroup.Select` | `urlTestExt.Select` | ранний выход `if g.ext != nil` |
     | `URLTestGroup.urlTest` | `urlTestExt.urlTest` | ранний выход |
     | `URLTestGroup.performUpdateCheck` | `urlTestExt.performUpdateCheck*` | ранний выход |
     | `URLTestOutbounds`, `urlTestOutbounds`, `urlTestBatch.test` | `urlTestOutboundsExt`, `urlTestOutboundsWithProbe`, `urlTestExtBatch.test/runProbe` | развилка по `urlTestExtEnabled` |
     | `PostStart`, `loopCheck` | `scheduledCheck` | замена вызова `CheckOutbounds` |
     | `DialContext`, `ListenPacket` | `noteDialSuccess`, `handleDialError` | точечные швы; тело апстрима живое |
   - обновление с апстримом — через `extract_sbe.sh`: после клона он сравнивает HEAD автора с `/opt/software/sbe-base.txt` и печатает `git log`/`git diff` по перекрытым файлам (`protocol/group/urltest.go`, `common/urltest/`, `option/group.go`) — что перенести в urltest_ext.go; если автор задел строки швов, `patch` упадёт с `.rej`. После успешного развёртывания `tools/publish_sbe.sh` делает merge-коммит (форк + автор), сам обновляет кумулятивный патч, ставит следующий тег `…-P<n>EXP` и пушит; `tools/docker_build_push.sh` собирает и пушит образ с этим тегом.
11. **Тесты URLTest** (`protocol/group/urltest_ext_test.go`, `urltest_ext_probe_test.go`, `urltest_ext_helpers_test.go` — `//go:build with_urltest_ext`; `protocol/group/urltest_ext_stub_test.go` — `//go:build !with_urltest_ext`; `common/urltest/dialerror_unix_test.go` — `//go:build unix`):
   - уровень 1 (без сети): гистерезис Select/tolerance, penalties (включая ограничение 65535 и неизвестный тег), выбор без истории (`exists=false`), Notice в performUpdateCheck (первый выбор без лога, обобщение TCP+UDP, смена только TCP, `alive N/M, dead: ...`), неизменность лидера при пустой истории, страйки noteDialFailure (порог 3 / окно 15 c / cooldown 30 c / сброс успехом), классификация ошибок дозвона (отмена вызывающего не считается; timeout/EOF/refused/reset считаются), handleDialError (dead-path → удаление истории + перепроверка `dial failure`; EHOSTUNREACH/refused → только страйк; nil-приёмник → false), IsPathDeadDialError (EHOSTDOWN/ENETDOWN/ENETUNREACH true; EHOSTUNREACH/refused/timeout/EOF/cancel/nil false);
   - уровень 2 (стенд: httptest-сервер 204 + фейковый outbound, дозвон до сервера; управляемые задержка / первые N ошибок / блокировка до отмены ctx): запись замера в history сразу, retry только у outbound'ов с историей, перемер выброса (>2× прошлого) и холодного старта (`prev == nil`), force=true не удаляет историю упавшего vs force=false удаляет, свежесть `interval/2`, регрессии отмены запроса (`WithoutCancel`) и отмены `probeCtx` (проверка `probeCtx.Err()`), stale-fill (прошлый замер для не успевшего; упавший не маскируется), ожидание идущей проверки (`currentDelays`);
   - не покрыто: вложенная urltest-группа (дедуп `b.checked`) — нужен стенд с OutboundManager;
   - ради тестируемости (без изменения поведения): `urlTestRetryDelay` из `const` в `var`; поле `urlTestExt.probe` (по умолчанию `probeDeadCandidate`) — чтобы считать запуски одиночной пробы;
   - запуск: `go test -race -count=1 ./protocol/group/ ./common/urltest/` (сборка без тега — тесты стаба и dialerror) и то же с `-tags with_gvisor,with_urltest_ext`; проверено, что тесты регрессий падают при возврате `ctx` вместо `context.WithoutCancel(ctx)` и при снятии проверки `probeCtx.Err()`.

## Инструменты

В папке `tools/` находятся скрипты для развертывания и обновления:
- `extract_sbe.sh` — полная переустановка с нуля (клонирование автора, применение патча, создание `.orig`).
- `update_sbe.sh` — обновление через git (слияние с upstream).
- `make_sbe_patch.sh` — создание кумулятивного патча.
- `publish_sbe.sh` — после extract/доводки: merge-коммит (форк + автор), обновление кумулятивного патча (`make_sbe_patch.sh`), авто-тег `…-P<n>EXP` (следующий номер по тегам origin), push ветки и тега (`PUSH=0` — без отправки).
- `docker_build_push.sh` — `docker build` + `docker push` образа `docker.io/iechechik/sing-box-extended:<git describe --tags>` (`PUSH=0` — только собрать).
