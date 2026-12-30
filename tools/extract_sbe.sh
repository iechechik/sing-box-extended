#!/usr/bin/env bash
set -euo pipefail

SBE_DIR="/opt/software/sing-box-extended"
PATCH_FILE="/opt/software/iechechik-sbe.patch"
BASE_FILE="/opt/software/sbe-base.txt"
BASE_FILES="protocol/group/urltest.go common/urltest/ option/group.go"

# 0. Предохранитель: не терять несохранённое/неотправленное (обходится FORCE=1)
if [ -d "$SBE_DIR/.git" ] && [ "${FORCE:-0}" != "1" ]; then
  DIRTY=$(cd "$SBE_DIR" && git status --porcelain | head -5 || true)
  AHEAD=$(cd "$SBE_DIR" && git log --oneline origin/extended..HEAD 2>/dev/null | head -5 || true)
  if [ -n "$DIRTY" ] || [ -n "$AHEAD" ]; then
    echo "!! в $SBE_DIR есть несохранённое или неотправленное:"
    [ -n "$DIRTY" ] && echo "$DIRTY"
    [ -n "$AHEAD" ] && echo "$AHEAD"
    echo "   сначала tools/save_sbe.sh; либо запусти с FORCE=1"; exit 1
  fi
fi

# 1. Сносим старую директорию
rm -rf "$SBE_DIR"

# 2. Клонируем SBE автора
echo "=> Клонируем sing-box-extended..."
git clone -b extended https://github.com/shtorm-7/sing-box-extended "$SBE_DIR"
cd "$SBE_DIR"
NEW=$(git rev-parse HEAD)
echo "   апстрим: $NEW ($(git describe --tags HEAD))"

# 2.1 Что автор поменял в перекрытом форком коде с прошлого успешного extract
if [ -f "$BASE_FILE" ]; then
  OLD=$(cat "$BASE_FILE")
  if [ "$OLD" != "$NEW" ]; then
    echo "!! апстрим изменился: $OLD -> $NEW"
    echo "== коммиты автора в перекрытых файлах:"
    git log --oneline "$OLD..$NEW" -- $BASE_FILES || true
    echo "== что именно изменилось (реши осознанно, что перенести в urltest_ext.go):"
    git diff "$OLD" "$NEW" -- $BASE_FILES || true
  else
    echo "== перекрытый код апстрима не менялся ($NEW)"
  fi
else
  echo "== $BASE_FILE нет — запомним текущий апстрим после применения патча"
fi

# 3. Клонируем UTLS
echo "=> Клонируем utls в vendor-utls..."
git clone https://github.com/metacubex/utls.git vendor-utls
rm -rf vendor-utls/.git

# 4. Накатываем патч и СОЗДАЕМ .orig файлы
if [ ! -f "$PATCH_FILE" ]; then
  echo "Ошибка: патч $PATCH_FILE не найден!"
  exit 1
fi
echo "=> Применяем патч $PATCH_FILE с сохранением .orig..."
PATCH_LOG=$(mktemp /tmp/sbe-patch.XXXXXX.log)
if ! patch -p1 -F1 -b -z .orig < "$PATCH_FILE" > "$PATCH_LOG" 2>&1; then
  tail -20 "$PATCH_LOG"
  echo "!! патч не лёг (см. *.rej) — вероятно конфликт на строках швов urltest.go"
  exit 1
fi
if grep -qiE 'fuzz|offset' "$PATCH_LOG"; then
  echo "!! ВНИМАНИЕ: patch применился с fuzz/offset — проверь файлы:"
  grep -iE 'fuzz|offset' "$PATCH_LOG"
fi
rm -f "$PATCH_LOG"
find . -name '*.orig' -size 0 -delete   # patch -b создаёт пустые .orig для новых файлов — не нужны
ln -sf ../FORK_CHANGES.md .github/README.md   # README репозитория (в патч .github не входит)
echo "$NEW" > "$BASE_FILE"

# 5. Настраиваем remote для будущих обновлений
echo "=> Настраиваем remote (upstream и origin)..."
git remote rename origin upstream
git remote add origin https://github.com/iechechik/sing-box-extended.git

echo "Готово! Исходники развернуты, пропатчены, .orig созданы."
echo "== сохраняем в git (tools/save_sbe.sh)"
"$SBE_DIR/tools/save_sbe.sh" "sync: $(git describe --tags HEAD 2>/dev/null || echo upstream)"
exit 0
