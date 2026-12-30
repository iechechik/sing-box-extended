#!/usr/bin/env bash
# Сборка и пуш docker-образа форка; тег образа по умолчанию = git describe --tags (наш тег), можно задать DOCKER_TAG=...
set -euo pipefail
DIR=${DIR:-/opt/software/sing-box-extended}
IMAGE=${IMAGE:-docker.io/iechechik/sing-box-extended}
PUSH=${PUSH:-1}
cd "$DIR"
TAG=${DOCKER_TAG:-$(git describe --tags)}   # по умолчанию — git-тег форка; DOCKER_TAG=... — задать вручную
if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
  echo "!! рабочее дерево не закоммичено — тег может не соответствовать коду (сначала tools/save_sbe.sh)" >&2
fi
echo "== образ: $IMAGE:$TAG"
docker build -t "$IMAGE:$TAG" .
if [ "$PUSH" = "1" ]; then
  docker push "$IMAGE:$TAG"
  echo "== запушено: $IMAGE:$TAG"
else
  echo "== PUSH=0 — только собрано"
fi
