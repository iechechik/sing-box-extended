#!/usr/bin/env bash
# Полный цикл сборки форка: extract (клон автора + наш патч) -> publish (merge+тег+push) -> docker (build+push).
set -euo pipefail
/opt/software/extract_sbe.sh
/opt/software/publish_sbe.sh
/opt/software/docker_sbe.sh
echo "ГОТОВО: образ $(git -C /opt/software/sing-box-extended describe --tags) собран и запушен; обнови image в конфиге роутера."
