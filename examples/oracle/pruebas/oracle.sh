#!/usr/bin/env bash
# Oracle gratuito en Docker con los esquemas de ejemplo HR y CO de Oracle. Solo para pruebas.
#   ./oracle.sh arrancar    crea el contenedor y carga los esquemas
#   ./oracle.sh borrar      borra el contenedor y sus datos
set -euo pipefail

NOMBRE=calliope-plantilla-oracle
PUERTO=${PUERTO_ORACLE:-15521}
CLAVE=solo_pruebas_1 # contenedor local y desechable, solo escucha en 127.0.0.1
IMAGEN=gvenzl/oracle-free:slim-faststart@sha256:f5ff19033860d662c821cb04eb10483fa94f14f78eae252d054291ea07028093
# oracle-samples/db-sample-schemas v23.3 (licencia MIT), fijado por commit y suma de control.
ORIGEN=https://raw.githubusercontent.com/oracle-samples/db-sample-schemas/e3325a83e56c516815844025418a96ecaf219751
SUMAS='7d5b1e75a450f4e96a2efb23d9bac81963d8331974a72feacee712464091dd47  hr_create.sql
420375c58700178b74949ccfc1a7b22bc2fd305c486fc558fca43f8ce3ddc4df  hr_populate.sql
8ce42790ec255840bcaf22ff8bc4f53e53996ccecb318410a0b3a36a4c3d6cc1  co_create.sql
e636942e49d9f7cb586f779122ffa2b4da95b07cc7f314c0ef1dae60a5f0cefa  co_populate.sql'

sql() { docker exec -i -e NLS_LANG=.AL32UTF8 "$NOMBRE" sqlplus -s -L "$1/$CLAVE@localhost/FREEPDB1"; }

arrancar() {
  docker run -d --name "$NOMBRE" --memory 2500m -p "127.0.0.1:$PUERTO:1521" \
    -e ORACLE_PASSWORD="$CLAVE" "$IMAGEN" >/dev/null
  echo "Esperando a Oracle…"
  for _ in $(seq 120); do
    docker exec "$NOMBRE" healthcheck.sh >/dev/null 2>&1 && break
    sleep 2
  done
  docker exec "$NOMBRE" healthcheck.sh >/dev/null

  local tmp
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' RETURN
  curl -fsSL "$ORIGEN/human_resources/hr_{create,populate}.sql" -o "$tmp/hr_#1.sql"
  curl -fsSL "$ORIGEN/customer_orders/co_{create,populate}.sql" -o "$tmp/co_#1.sql"
  (cd "$tmp" && echo "$SUMAS" | shasum -a 256 -c --quiet)

  for esquema in hr co; do
    echo "Cargando ${esquema}…"
    sql system <<SQL
whenever sqlerror exit failure
create user $esquema identified by $CLAVE quota unlimited on users;
grant db_developer_role to $esquema;
SQL
    { echo 'whenever sqlerror exit failure'; cat "$tmp/${esquema}_create.sql" "$tmp/${esquema}_populate.sql"; echo 'commit;'; } |
      sql "$esquema" >"$tmp/salida.txt" || { tail -30 "$tmp/salida.txt"; exit 1; }
  done
  echo "Listo en 127.0.0.1:$PUERTO/FREEPDB1"
}

case "${1:-}" in
  arrancar) arrancar ;;
  borrar) docker rm -fv "$NOMBRE" ;;
  *) sed -n '2,4p' "$0"; exit 2 ;;
esac
