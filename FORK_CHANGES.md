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

5. **URLTest — внеплановая проба вместо мгновенного переключения** (`protocol/group/urltest.go`, `route/conn.go`, `adapter/experimental.go`):
   - при ошибке dial (кроме timeout/cancel/close) история outbound больше не удаляется и лидер не переключается сразу — запускается внеплановая проба только этого outbound (тот же тестовый URL, `force=true`), не чаще 1 раза в 30 с на outbound, таймаут пробы 5 с;
   - проба прошла — история обновляется свежей задержкой, пересчёт по обычным правилам (с `tolerance`/`penalties`); не прошла или не уложилась в 5 с — история удаляется и выбор переключается;
   - в `performUpdateCheck` возвращена проверка `exists` (как было до 2.7.4);
   - в раунде до 16 параллельных замеров (было 10);
   - логи уровня notice: `probing outbound <tag> after failed connection: tcp|udp` и смена лидера `<tcp|udp> <old> (Nms) -> <new> (Nms) (scheduled check|probe|dial failure|api request) delays: ...`.

## Инструменты

В папке `tools/` находятся скрипты для развертывания и обновления:
- `extract_sbe.sh` — полная переустановка с нуля (клонирование автора, применение патча, создание `.orig`).
- `update_sbe.sh` — обновление через git (слияние с upstream).
- `make_sbe_patch.sh` — создание кумулятивного патча.
