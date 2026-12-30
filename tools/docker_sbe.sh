#!/usr/bin/env bash
# Сборка и пуш docker-образа форка; тег образа = git describe --tags (как его ставит publish_sbe.sh).
set -euo pipefail
DIR=${DIR:-/opt/software/sing-box-extended}
IMAGE=${IMAGE:-docker.io/iechechik/sing-box-extended}
PUSH=${PUSH:-1}
cd "$DIR"
TAG=$(git describe --tags)
if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
  echo "!! рабочее дерево не закоммичено — тег может не соответствовать коду (сначала publish_sbe.sh)" >&2
fi
echo "== образ: $IMAGE:$TAG"
docker build -t "$IMAGE:$TAG" .
if [ "$PUSH" = "1" ]; then
  docker push "$IMAGE:$TAG"
  echo "== запушено: $IMAGE:$TAG"
else
  echo "== PUSH=0 — только собрано"
fi
