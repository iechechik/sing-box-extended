#!/usr/bin/env bash
# Причёсывает и публикует форк после extract_sbe.sh + ручного доведения патча.
# Делает: remotes (origin=ssh форка, upstream=автор), возвращает мета-файлы из форка
# (FORK_CHANGES.md, tools/, .github/README.md), выравнивает указатель сабмодуля
# clients/desktop, собирает настоящий merge-коммит (родители: форк + новый коммит
# автора) с ТЕКУЩИМ содержимым рабочего дерева, ставит тег по шаблону автора
# и отправляет ветку с тегом. Файлы не меняет: дерево 1-в-1 то, что было до запуска.
set -euo pipefail

DIR=${DIR:-/opt/software/sing-box-extended}
FORK_SSH=${FORK_SSH:-git@github.com:iechechik/sing-box-extended.git}
UPSTREAM_URL=${UPSTREAM_URL:-https://github.com/shtorm-7/sing-box-extended}
TAG_SUFFIX=${TAG_SUFFIX:-}  # пусто = авто: следующий P<n>EXP по тегам origin
PUSH=${PUSH:-1}

cd "$DIR"
die() { echo "!! $*" >&2; exit 1; }
say() { echo "== $*"; }

say "0. проверки"
[ -d .git ] || die "не git-репозиторий: $DIR"
git var GIT_COMMITTER_IDENT >/dev/null 2>&1 || die "git не знает user.name/user.email"
REJ=$(find . -name '*.rej' -not -path './vendor-utls/*' | head -5)
if [ -n "$REJ" ]; then
  echo "$REJ" | sed 's/^/   /'
  die "остались .rej — сначала доведи патч руками, потом запускай скрипт"
fi
CUR=$(git rev-parse --abbrev-ref HEAD)

say "1. remotes"
ORIGIN_URL=$(git remote get-url origin 2>/dev/null || true)
UP_URL=$(git remote get-url upstream 2>/dev/null || true)
if ! echo "$UP_URL" | grep -q 'shtorm-7/sing-box-extended'; then
  if echo "$ORIGIN_URL" | grep -q 'shtorm-7/sing-box-extended'; then
    git remote rename origin upstream; UP_URL="$ORIGIN_URL"; echo "   origin автора -> upstream"
  elif [ -z "$UP_URL" ]; then
    git remote add upstream "$UPSTREAM_URL"; echo "   добавлен upstream"
  fi
fi
if git remote get-url origin >/dev/null 2>&1; then
  git remote set-url origin "$FORK_SSH"
else
  git remote add origin "$FORK_SSH"
fi
echo "   origin   = $(git remote get-url origin)"
echo "   upstream = $(git remote get-url upstream)"

say "2. fetch"
git fetch -q --tags upstream
git fetch -q origin || die "не смог получить форк по $FORK_SSH (проверь ssh -T git@github.com)"
A=$(git rev-parse upstream/extended)
F=$(git rev-parse origin/extended)
ATAG=$(git describe --tags --exact-match "$A" 2>/dev/null || true)
[ -n "$ATAG" ] || die "на коммите автора ($A) нет тега версии — не из чего строить имя тега"
PREFIX="${ATAG/-extended-/-ext-}"
if [ -z "$TAG_SUFFIX" ]; then
  LAST=$(git ls-remote --tags origin "refs/tags/${PREFIX}-P*EXP" 2>/dev/null | awk '{print $2}' | while read -r ref; do if [[ $ref =~ -P([0-9]+)EXP(\^\{\})?$ ]]; then echo "${BASH_REMATCH[1]}"; fi; done | sort -n | tail -1)
  if [ -n "$LAST" ]; then
    TAG_SUFFIX="P$((LAST+1))EXP"
  else
    TAG_SUFFIX="P1EXP"
  fi
  echo "   TAG_SUFFIX авто: $TAG_SUFFIX (последний у origin: P${LAST:-нет}EXP)"
fi
TAG="${PREFIX}-${TAG_SUFFIX}"
echo "   автор:   ${A:0:8}  $ATAG"
echo "   форк:    ${F:0:8}"
echo "   наш тег: $TAG"

say "3. мета-файлы из форка"
for p in FORK_CHANGES.md tools .github/README.md; do
  if [ ! -e "$p" ] && git cat-file -e "origin/extended:$p" 2>/dev/null; then
    git checkout origin/extended -- "$p" && echo "   восстановлен: $p"
  fi
done

say "4. указатель сабмодуля clients/desktop"
D_HEAD=$(git ls-tree HEAD clients/desktop 2>/dev/null | awk '{print $3}')
D_AUTH=$(git ls-tree "$A" clients/desktop 2>/dev/null | awk '{print $3}')
if [ -n "$D_AUTH" ] && [ "$D_HEAD" != "$D_AUTH" ]; then
  git checkout "$A" -- clients/desktop; echo "   выровнен по автору"
else
  echo "   совпадает с автором"
fi

say "4b. кумулятивный патч"
# Сначала индексируем всё дерево: git diff не видит новые (untracked) файлы,
# поэтому без add -A патч терял urltest_ext*.go, тесты, FORK_CHANGES.md и tools/.
git add -A
if git cat-file -e "$F:vendor-utls/conn.go" 2>/dev/null && [ -f vendor-utls/conn.go ]; then
  git add -f vendor-utls/conn.go
fi
if [ -x /opt/software/make_sbe_patch.sh ]; then
  /opt/software/make_sbe_patch.sh
  cp /opt/software/iechechik-sbe.patch tools/iechechik-sbe.patch
  echo "   tools/iechechik-sbe.patch обновлён из /opt/software/iechechik-sbe.patch"
else
  echo "   !! /opt/software/make_sbe_patch.sh не найден — кумулятивный патч не обновлён"
fi

say "5. коммит"
git add -A
# vendor-utls/conn.go: в форке он отслеживается, но .gitignore-правило "vendor-utls/"
# его прячет — возвращаем принудительно, чтобы форк не потерял патч utls
if git cat-file -e "$F:vendor-utls/conn.go" 2>/dev/null && [ -f vendor-utls/conn.go ]; then
  git add -f vendor-utls/conn.go
fi
TREE=$(git write-tree)
if [ "$TREE" = "$(git rev-parse "$A^{tree}")" ]; then
  die "дерево совпадает с автором — твоих правок в нём нет (патч не наложен?)"
fi
if git merge-base --is-ancestor "$A" HEAD 2>/dev/null; then
  if git merge-base --is-ancestor "$F" HEAD 2>/dev/null; then
    if [ -n "$(git status --porcelain)" ] || [ "$(git rev-parse HEAD^{tree})" != "$TREE" ]; then
      C=$(git commit-tree "$TREE" -p HEAD -m "sync: $ATAG")
    else
      C=$(git rev-parse HEAD); echo "   всё уже в HEAD, новый коммит не нужен"
    fi
  else
    C=$(git commit-tree "$TREE" -p HEAD -p "$F" -m "sync: $ATAG")
  fi
else
  C=$(git commit-tree "$TREE" -p "$F" -p "$A" -m "sync: $ATAG")
fi
git reset --hard -q "$C"
PARENTS=$(git rev-list --parents -n1 HEAD | cut -d' ' -f2- | tr ' ' '\n' | cut -c1-8 | tr '\n' ' ')
echo "   HEAD=$(git rev-parse --short HEAD)  родители: $PARENTS"

say "6. тег"
git tag -f -a "$TAG" -m "Release $TAG" >/dev/null
echo "   $TAG -> $(git rev-parse --short HEAD)"

say "7. контроль"
git log --oneline --graph -4 | sed 's/^/   /'
echo "   описание: $(git describe --tags)"
echo "   отличия от автора:"; git diff --stat "$A" HEAD | tail -3 | sed 's/^/     /'

if [ "$PUSH" != "1" ]; then
  say "PUSH=0 — остановились перед отправкой (локальный git уже причёсан)"
  exit 0
fi

say "8. отправка"
git push -q -u --force-with-lease="refs/heads/extended:$F" origin HEAD:refs/heads/extended
git push -q --force origin "refs/tags/$TAG"
git ls-remote origin refs/heads/extended "refs/tags/$TAG" | sed 's/^/   /'
echo
echo "ГОТОВО. Ветка $CUR, HEAD=$(git rev-parse --short HEAD), тег $TAG"
