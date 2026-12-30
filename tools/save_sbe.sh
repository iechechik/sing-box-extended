#!/usr/bin/env bash
# Сохранить изменения форка в git: патч -> коммит -> тот же тег -> push.
# Использование: sudo /opt/software/save_sbe.sh ["сообщение коммита"] [--extract]
#   --extract: после push прогнать extract_sbe.sh и сверить развёрнутое дерево с сохранённым HEAD.
set -euo pipefail
REPO=/opt/software/sing-box-extended
MSG=""
DO_EXTRACT=0
for a in "$@"; do
  case "$a" in
    --extract) DO_EXTRACT=1 ;;
    *) MSG="$a" ;;
  esac
done
cd "$REPO"

echo "== проверки"
REJ=$(find . -name '*.rej' -not -path './vendor-utls/*' | head -3 || true)
if [ -n "$REJ" ]; then echo "!! остались .rej:"; echo "$REJ"; exit 1; fi
if command -v gofmt >/dev/null 2>&1; then
  CH=$(git status --porcelain | awk '{print $2}' | grep '\.go$' || true)
  if [ -n "$CH" ]; then
    FM=$(echo "$CH" | xargs -r gofmt -l || true)
    if [ -n "$FM" ]; then echo "!! gofmt:"; echo "$FM"; exit 1; fi
  fi
fi

if [ -n "$(git status --porcelain)" ]; then
  echo "== патч + коммит"
  git add -A
  /opt/software/make_sbe_patch.sh
  cp /opt/software/iechechik-sbe.patch tools/iechechik-sbe.patch
  git add -A
  git commit -m "${MSG:-update: $(date '+%Y-%m-%d %H:%M')}"
else
  echo "== изменений нет — коммит не нужен"
fi

echo "== тег (тот же) и push"
TAG=$(git describe --tags --abbrev=0)
case "$TAG" in
  *-P*EXP) ;;
  *) echo "!! ближайший тег не наш ($TAG) — сначала extract_sbe.sh + publish_sbe.sh"; exit 1 ;;
esac
git tag -f -a "$TAG" -m "${TAG##*-}"
git push origin extended
git push --force origin "$TAG"
echo "   HEAD=$(git rev-parse --short HEAD) тег=$TAG"
git log --oneline -2

if [ "$DO_EXTRACT" = 1 ]; then
  echo "== снимок сохранённого дерева"
  BEFORE=$(mktemp -d /tmp/sbe-before.XXXXXX)
  git archive HEAD | tar -x -C "$BEFORE"
  echo "== extract_sbe.sh"
  /opt/software/extract_sbe.sh
  echo "== сверка: развёрнутое из клона+патча vs сохранённый HEAD"
  DIFF=$(diff -rq --exclude=.git --exclude='*.orig' --exclude=vendor-utls --exclude=.github --exclude=iechechik-sbe.patch "$BEFORE" "$REPO" 2>&1 || true)
  rm -rf "$BEFORE"
  if [ -z "$DIFF" ]; then
    echo "   ИДЕНТИЧНО (кроме .github/README.md и tools/iechechik-sbe.patch — их восстанавливает publish_sbe.sh)"
  else
    echo "$DIFF"
    echo "!! есть отличия"; exit 1
  fi
  echo "== после extract: git describe = $(git describe --tags) (авторский тег — так и должно быть до publish_sbe.sh)"
fi
echo "ГОТОВО."
