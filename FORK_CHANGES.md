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

6. **WireGuard/AWG: ошибки connect из gVisor теперь отдаются как errno** (`transport/wireguard/device_stack_gonet.go`):
   - gVisor-ошибки (`*tcpip.ErrTimeout`, `ErrConnectionRefused`, `ErrConnectionReset`, `ErrHostUnreachable`, `ErrNetworkUnreachable`) маппятся в соответствующие `syscall.Errno`  вместо `errors.New(err.String())`; у `net.OpError` снова работают `Timeout()`/`Temporary()`; 
   - следствие: таймаут дозвона через wireguard/awg к недостижимой цели распознаётся  `E.IsClosedOrCanceled(err)` → `deleteURLTestHistory()`/`performUpdateCheck()` не стирают историю outbound'а; раньше одна недостижимая цель «убивала» awg и переключала группу.                                
                                                           
## Инструменты

В папке `tools/` находятся скрипты для развертывания и обновления:
- `extract_sbe.sh` — полная переустановка с нуля (клонирование автора, применение патча, создание `.orig`).
- `update_sbe.sh` — обновление через git (слияние с upstream).
- `make_sbe_patch.sh` — создание кумулятивного патча.
