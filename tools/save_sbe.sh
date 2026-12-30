#!/usr/bin/env bash
# Сохранить состояние форка: патч -> коммит -> тег -> push. Запускать из репо: tools/save_sbe.sh ["сообщение"].
# Работает и после ручных правок, и сразу после extract_sbe.sh (merge-коммит с историей форка).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
MSG="${1:-}"
cd "$REPO"

REJ=$(find . -name '*.rej' -not -path './vendor-utls/*' | head -3 || true)
if [ -n "$REJ" ]; then echo "!! остались .rej:"; echo "$REJ"; exit 1; fi

echo "== патч"
git add -A
"$HERE/make_sbe_patch.sh"
PATCH=/opt/software/iechechik-sbe.patch
PREV="$HERE/iechechik-sbe.patch"
grep -q '^diff --git a/protocol/group/urltest_ext.go ' "$PATCH" || { echo "!! в патче нет protocol/group/urltest_ext.go (патч неполный)"; exit 1; }
if [ -f "$PREV" ]; then
  OLDL=$(wc -l < "$PREV"); NEWL=$(wc -l < "$PATCH")
  if [ "$OLDL" -gt 0 ] && [ "$NEWL" -lt $((OLDL * 7 / 10)) ]; then
    echo "!! патч усох: $OLDL -> $NEWL строк — прерываю"; exit 1
  fi
fi
cp "$PATCH" "$PREV"

echo "== коммит"
git fetch -q origin 2>/dev/null || true
F=$(git rev-parse -q --verify origin/extended 2>/dev/null || true)
[ -n "$F" ] || { echo "!! нет origin/extended (git fetch origin не удался?)"; exit 1; }
git add -A
if git merge-base --is-ancestor "$F" HEAD 2>/dev/null; then
  if [ -n "$(git status --porcelain)" ]; then
    git commit -q -m "${MSG:-update: $(date '+%Y-%m-%d %H:%M')}"
  else
    echo "   изменений нет"
  fi
else
  # свежее развёртывание (extract): HEAD — коммит автора, истории форка рядом нет -> merge-коммит
  ATAG=$(git describe --tags --exact-match HEAD 2>/dev/null || true)
  TREE=$(git write-tree)
  C=$(git commit-tree "$TREE" -p "$F" -p HEAD -m "${MSG:-sync: ${ATAG:-upstream}}")
  git reset --hard -q "$C"
fi

echo "== тег"
ATAG=$(git describe --tags --match 'v*-extended-*' --abbrev=0 HEAD 2>/dev/null || true)
[ -n "$ATAG" ] || { echo "!! в истории не найден тег автора v*-extended-*"; exit 1; }
PREFIX="${ATAG/-extended-/-ext-}"
if [ -z "${TAG_SUFFIX:-}" ]; then
  LAST=$(git ls-remote --tags origin "refs/tags/${PREFIX}-P*EXP" 2>/dev/null | awk '{print $2}' | while read -r ref; do if [[ $ref =~ -P([0-9]+)EXP(\^\{\})?$ ]]; then echo "${BASH_REMATCH[1]}"; fi; done | sort -n | tail -1)
  if [ -n "$LAST" ]; then TAG_SUFFIX="P${LAST}EXP"; else TAG_SUFFIX="P1EXP"; fi
fi
TAG="${PREFIX}-${TAG_SUFFIX}"
git tag -f -a "$TAG" -m "$TAG_SUFFIX" >/dev/null
echo "   $TAG"

echo "== push"
git push -q --force-with-lease origin HEAD:refs/heads/extended
git push -q --force origin "refs/tags/$TAG"
echo "ГОТОВО: $(git log --oneline -1) | версия: $(git describe --tags)"
