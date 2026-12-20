#!/usr/bin/env bash
# Lo que lanza cron: carga las credenciales y ejecuta la plantilla con los argumentos que reciba.
set -euo pipefail
cd "$(dirname "$0")"
set -a
# shellcheck disable=SC1090
. "${FICHERO_ENTORNO:-/etc/oracle-a-calliope.env}"
set +a
exec .venv/bin/python cargar.py "$@"
