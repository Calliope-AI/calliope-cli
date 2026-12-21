# calliope

CLI de [Calliope Data](https://data-0.calliope.so): pregunta en lenguaje
natural sobre tus datos, consulta la documentación, la ontología y las reglas
de negocio de tu organización, desde el terminal y desde agentes de IA.

## Instalación

    brew install Calliope-AI/tap/calliope

    # o bien
    curl -fsSL https://raw.githubusercontent.com/Calliope-AI/calliope-cli/main/install.sh | bash

## Primeros pasos

    calliope auth login --api-key <clave>
    calliope orgs use <organización>
    calliope ask "¿cómo van las ventas este trimestre?"

La clave se crea en el UI, en **Configuración → Claves de API**, con rol Owner
o Admin. Pertenece a **una sola organización**: la que estuviera seleccionada
al crearla. Si `orgs use` apunta a otra, el CLI corta con «No autorizado» y
código de salida 3. Esa pantalla lista las claves de la organización entera, no
solo las tuyas, así que también se ve ahí la que creó un compañero, con su
último uso.

Al lado, en **Configuración → API**, está la referencia HTTP: qué llamada hay
debajo de cada comando, con un `curl` por endpoint y la forma de la respuesta.
Útil para saber qué se puede pedir, y para integrar desde donde no llegue este
CLI.

`calliope doctor` diagnostica instalación, credencial y conectividad.

Hoy la autenticación es solo por clave de API (`auth login --api-key` o la
variable `CALLIOPE_API_KEY`). No hay un flujo de login OAuth interactivo: ver
la sección de estado del proyecto más abajo.

## Comandos

El CLI tiene 24 comandos, agrupados en `auth`, `orgs`, `config`, `data`,
`docs`, `concepts` y `rules`, más los sueltos `ask`, `query`, `schema`, `doctor`,
`skill` y `version`. `calliope <grupo> --help` lista los de cada grupo; la
lista completa, con una línea de descripción por comando, vive en el skill
embebido (ver más abajo) y se mantiene sincronizada con el binario porque se
deriva del árbol de comandos real, no se escribe a mano.

## Subir datos

    calliope data push clientes.parquet --table clientes --mode replace
    calliope data push ./facturas/      --table facturas --mode upsert --key id_factura
    calliope data push log.csv          --table eventos  --mode append

Sube un fichero, o todos los de una carpeta, a una tabla como **una sola
carga**: o entra todo o la tabla no cambia. Espera a que termine y lo resume:

    erp.facturas: 1200 filas recibidas (200 nuevas, 1000 actualizadas). Total: 45200.

El nombre que aparece ahí es el que se usa en SQL; puede no ser igual que el de
`--table`. Con `--json`, `data` lleva la respuesta completa del servidor.

| Modo | Qué hace | Cuándo usarlo |
|---|---|---|
| `append` | Añade las filas | Registros que nunca cambian |
| `upsert` | Actualiza por clave e inserta lo nuevo | Tablas grandes con altas y cambios |
| `replace` | La tabla pasa a ser exactamente lo que subes | Tablas maestras, o cuando importan los borrados |

| Opción | Qué hace |
|---|---|
| `--table` | Tabla de destino (obligatoria). Si no existe, se crea |
| `--mode` | `append`, `upsert` o `replace` (obligatorio) |
| `--key a,b` | Columnas que identifican cada fila. Se recuerda para las cargas siguientes. Con `replace`, `--key ""` olvida la guardada |
| `--datasource` | Origen de datos que agrupa la tabla. Si se omite, el mismo que usan las subidas de la web |
| `--no-samples a,b` | No guarda ni envía ejemplos de esas columnas. **No las oculta**: ver más abajo |
| `--allow-samples a` | Deshace `--no-samples` para esas columnas |
| `--timeout 30m` | Espera máxima **una vez subidos los ficheros**. La subida no tiene límite mientras avance |

Las listas de columnas se separan con comas. Un nombre con comas o comillas va
entre comillas dobles, con cada comilla suya escrita dos veces:
`--no-samples 'dni,"nombre, completo","dice ""hola"""'`.

**Ficheros.** Parquet, CSV con cabecera, `.csv.gz` y `.csv.zst`; hasta 1000 por
carga y 5 GB cada uno. De una carpeta se suben los ficheros admitidos de su
primer nivel, por orden de nombre. Las subcarpetas no se recorren, una carga no
mezcla Parquet con CSV y los enlaces simbólicos dentro de la carpeta se
rechazan.

**Repetir es seguro.** Volver a lanzar el mismo comando no duplica datos: si ya
estaban, responde «nada que hacer» y sale con `0`. Los cortes de red se
reintentan solos. Con Ctrl+C o al agotarse `--timeout`, la carga se cancela si
aún no se había cerrado; si ya estaba en marcha, sigue en el servidor y el
mensaje da su identificador.

**Si cambian las columnas.** Una columna nueva se añade. Si un tipo crece sin
pérdida posible (`DECIMAL(10,2)` a `DECIMAL(12,2)`, `INTEGER` a `DECIMAL(12,2)`),
la columna se amplía y el resumen lo indica. Cualquier otro cambio de tipo hace
fallar la carga sin tocar la tabla. Eso solo funciona con **Parquet**, que
declara los tipos: un CSV no amplía columnas, y un valor que no cabe en el tipo
de la tabla hace fallar la carga con `INVALID_FILE`. Si los tipos pueden
cambiar, usa Parquet y fíjalos al extraer.

**Conserva tus ficheros.** Calliope no guarda una copia de seguridad desde la
que rehacer estas tablas: si se perdieran, habría que volver a subirlas. En una
tabla que solo recibe `upsert`, un `replace` de vez en cuando libera además el
espacio que ocupan los ficheros anteriores en tu plan.

### Columnas con datos personales

    calliope data push ciudadanos.parquet --table ciudadanos --mode replace --no-samples dni,nombre,email

`--no-samples` **no oculta la columna ni evita que se suba**. Esto es lo que hace
y lo que no:

- **Sí:** Calliope no guarda valores de ejemplo, mínimos, máximos ni medias de
  esas columnas, ni los envía al modelo por su cuenta. Se aplica desde la primera
  carga y se recuerda para las siguientes.
- **No:** los datos se cargan y se pueden consultar. Si una consulta del chat o de
  un agente lee la columna, **sus valores se muestran y llegan al modelo**.
- **No reescribe el pasado:** si la columna ya tenía ejemplos, las conversaciones
  y paneles anteriores conservan lo que tuvieran.

Si no quieres ese riesgo, **no subas la columna**: quítala del fichero antes de
subirlo o, si usas la plantilla de Oracle, no la incluyas al extraer. El comando
lo recuerda por stderr cada vez que se usa la opción, sin alterar la salida de
`--json`.

### Desde un cron

El código de salida dice si merece la pena reintentar:

| Código | Significado | ¿Reintentar? |
|---|---|---|
| `0` | Cargado, o nada que hacer | — |
| `1` | Fallo temporal, desconocido o interrumpido | Sí |
| `2` | Uso incorrecto | No |
| `3` | Sin autorización | No |
| `4` | No existe la organización o la carga | No |
| `5` | Demasiadas peticiones | Sí, más tarde |
| `6` | Rechazado por los datos, la tabla o el plan | No, hasta corregirlo |
| `7` | Se agotó `--timeout` | Sí |

`/usr/local/bin/subir-facturas`:

    #!/bin/sh
    # La clave, en un fichero que solo pueda leer el usuario del cron (chmod 600).
    CALLIOPE_API_KEY=$(cat "$HOME/.calliope-clave") || exit 3
    CALLIOPE_ORG=miorg
    export CALLIOPE_API_KEY CALLIOPE_ORG

    intento=1
    while :; do
      calliope data push /datos/facturas/ --table facturas --mode upsert --key id_factura
      salida=$?
      case $salida in
        0) exit 0 ;;
        1|5|7)  # temporal: se repite, es seguro
          if [ "$intento" -ge 3 ]; then
            echo "facturas: sin éxito tras $intento intentos (código $salida)" >&2
            exit "$salida"
          fi
          intento=$((intento + 1))
          sleep 600 ;;
        *)      # 2, 3, 4 y 6: repetir no lo arregla
          echo "facturas: hay que revisarlo a mano (código $salida)" >&2
          exit "$salida" ;;
      esac
    done

Y en el crontab, cada noche a las 2:30:

    30 2 * * * /usr/local/bin/subir-facturas >> "$HOME/calliope-facturas.log" 2>&1

Fuera de un terminal la salida es JSON y no hay mensajes de progreso. Si falla,
la última línea de stderr es el error en JSON: `error.code`, `error.reason` con
el motivo concreto (`KEY_HAS_DUPLICATES`, `PLAN_LIMIT_EXCEEDED`…) y
`error.details`, que incluye el `loadId`.

## Subir documentos

    calliope docs add manual.pdf --tag padron
    calliope docs add ./documentacion/
    calliope docs add ./documentacion/ --tag 2026,interno --discover

Sube un documento, o todos los de una carpeta y sus subcarpetas, y espera a que
Calliope termine de procesarlos. Al final lista los omitidos y los fallidos, con
su motivo, y lo resume:

    Subidos: 12. Ya existentes: 3. Omitidos: 1. Fallidos: 0.

> **Los documentos enteros se suben a Calliope, y su contenido puede llegar al
> modelo**: al procesarlos, al responder preguntas y al analizarlos con
> `--discover`. No subas los que no deban salir de tu red.

| Opción | Qué hace |
|---|---|
| `--tag a,b` | Etiquetas para todos los documentos, además de las de sus carpetas |
| `--discover` | Analiza los documentos nuevos en busca de conceptos. **Consume créditos** |
| `--timeout 30m` | Espera máxima **una vez subidos los ficheros**, incluido el análisis |

**Ficheros.** PDF, DOCX, Markdown (`.md`, `.markdown`), TXT y HTML (`.html`,
`.htm`); lo demás se lista como omitido. Lo oculto no se sube ni se lista. Un
enlace simbólico solo se sube si lleva a un documento visible de la misma
carpeta. El tamaño máximo lo fija el servidor (100 MB por defecto).

**Las carpetas son etiquetas.** Con `docs add ./documentacion/`,
`documentacion/manuales/padron.pdf` lleva la etiqueta `manuales`. Con varios
niveles, una por nivel.

**Repetir es seguro.** Un documento con el mismo contenido no se duplica: cuenta
como ya existente y no es un error. Se le añaden las etiquetas que le falten y
nunca se le quita ninguna. Si cambias el contenido de un fichero, se sube como un
documento nuevo y el anterior sigue en Calliope.

**Si algo falla.** Los demás documentos siguen, pero la salida no es `0`. Los
códigos son los [mismos que en `data push`](#desde-un-cron), y también sirven
para un cron. Si hay fallos de varias clases, sale antes el que se arregla
repitiendo (`7`, `5` o `1`) que el que hay que corregir (`6` o `2`). Con
`--json`, el resultado de cada ruta está en `data.files` o, si algo ha fallado,
en `error.details.files`.

### Descubrir conceptos

`--discover` busca conceptos, sinónimos y definiciones. El resultado va a la
**bandeja de Propuestas** de Calliope: nada cambia hasta que una persona lo
valida.

- **Consume créditos**, así que solo se hace si lo pides. No pregunta nada, para
  poder usarlo en un cron: antes de empezar dice por stderr cuántos documentos
  va a analizar.
- Analiza solo los documentos **nuevos de esa ejecución**. Los ya existentes no,
  para no pagarlos dos veces.
- Si se acaban los créditos, para, dice cuántos faltan y sale con `6`. Los
  documentos quedan subidos. Repetir el comando no analiza los que faltan: hazlo
  en la ficha de cada documento, en Calliope.

## Uso con agentes

El skill va **embebido en el binario**, así que nunca se desincroniza de la
versión instalada:

    calliope skill

Ese comando vuelca el `SKILL.md` completo -invariantes, catálogo de comandos
y recetas- tal como lo empaquetó la versión instalada.

En Claude Code, instala el plugin de este repositorio y el agente queda
equipado: obtiene el skill, un comando `/calliope` y un aviso al empezar la
sesión si falta el binario o la credencial.

Sobre esa base, las skills de dominio se escriben en Markdown componiendo
comandos, sin tocar Go.

## Salida

Toda salida usa un envelope común, y los `breadcrumbs` indican el siguiente
comando:

    {"ok": true, "data": [...], "summary": "12 documentos",
     "breadcrumbs": [{"action": "show", "cmd": "calliope docs show <id>"}]}

Modos: humano en terminal · JSON en tubería · `--json` · `--quiet` · `--md` ·
`--jq '<expr>'` (el filtro va dentro del binario; no hace falta `jq`).

`calliope query` admite además `--csv` para volcar el resultado en CSV. Es un
modo de render distinto a los anteriores, no una variante de ellos: `--csv`
no se puede combinar con `--json`, `--quiet`, `--md` ni `--jq` (da un error de
uso, código de salida 2, antes de tocar la red).

Códigos de salida: `0` correcto · `1` error · `2` uso incorrecto ·
`3` no autorizado · `4` no encontrado · `5` límite superado ·
`6` rechazado por los datos, el documento, la tabla, el plan o los créditos ·
`7` se agotó `--timeout` (`6` y `7`, solo en `data push` y `docs add`). Es el mismo contrato que documenta
`skills/calliope/SKILL.md`.

## Configuración

Por capas, de mayor a menor precedencia: flags · variables `CALLIOPE_*` ·
`.calliope/config.json` del directorio · el de la raíz del repositorio ·
`~/.config/calliope/config.json` · valores por defecto.

`calliope config list` muestra cada valor **con la capa de la que proviene**.

Por seguridad, la configuración de proyecto (la del directorio actual y la de
la raíz del repositorio) solo puede fijar `org` y `output`; cualquier otra
clave que traiga se ignora, con un aviso en stderr. La razón: un
`.calliope/config.json` viaja dentro de cualquier repositorio clonado, así que
si pudiera fijar `base_url`, clonar un repositorio hostil y ejecutar
`calliope ask` enviaría la credencial del usuario a un backend controlado por
un tercero. `base_url` y `timeout` solo se pueden fijar en la configuración
global o por variable de entorno, nunca desde un repositorio.

## Desarrollo

Requiere Go 1.25 o superior.

    make test     # go test ./... -race
    make build    # bin/calliope
    make snapshot # binarios de todas las plataformas con GoReleaser

Los tests de extremo a extremo van aparte y necesitan credenciales reales:

    CALLIOPE_E2E=1 CALLIOPE_API_KEY=... CALLIOPE_ORG=... go test -tags=e2e ./test/e2e/

Sin esas variables, esos tests se saltan; y por la etiqueta de compilación
`//go:build e2e`, `go test ./...` ni siquiera los compila, así que el CI
normal no depende de ninguna organización real.

## Apuntar a otro backend

`calliope` habla por defecto con `https://data-0.calliope.so`. Para probar
contra un despliegue local o de staging, basta una variable de entorno:

    CALLIOPE_BASE_URL=http://localhost:8080 calliope doctor

`doctor` dice siempre contra qué backend está hablando y de dónde salió ese
valor, así que nunca hay duda:

    calliope doctor --json --jq '.data[]|select(.name=="backend")'

También se puede fijar de forma permanente en la configuración global:

    calliope config set base_url http://localhost:8080

Lo que **no** puede fijarlo es un `.calliope/config.json` de proyecto. Es
deliberado: ese fichero viaja dentro de cualquier repositorio que clones, y si
pudiera cambiar el backend, clonar un repositorio hostil y ejecutar
`calliope ask` mandaría tu token a una máquina ajena. El CLI ignora ese campo
en las capas de proyecto y avisa por stderr.

### Correr el smoke sin backend

`test/e2e/backend-falso.py` levanta un backend de mentira que implementa los
endpoints del smoke, sin dependencias:

    python3 test/e2e/backend-falso.py &
    CALLIOPE_E2E=1 CALLIOPE_API_KEY=cualquiera CALLIOPE_ORG=miorg \
      CALLIOPE_BASE_URL=http://127.0.0.1:8899 \
      go test -tags=e2e ./test/e2e/ -v

Sirve para desarrollar y para CI, pero **no sustituye** al smoke contra el
backend real: un stub que devuelve lo que el CLI espera no puede descubrir
que el CLI espera algo equivocado.

## Estado del proyecto

Con honestidad, esto es lo que falta:

- **Login OAuth no implementado.** Solo hay autenticación por clave de API
  (`auth login --api-key`, o la variable `CALLIOPE_API_KEY`). El tipo de
  credencial `oauth` existe en el código (aceptado vía la variable
  `CALLIOPE_TOKEN`, para inyectar un token ya obtenido por otra vía) pero no
  hay un comando que lleve a un usuario a través de un flujo de login
  interactivo.
- **Tres grupos de tipos nunca se han confirmado contra el backend real.**
  `Me` (lo que usa `auth status`), `Organization` (lo que usa `orgs list`) y
  `SchemaResponse`/`SchemaTable`/`SchemaColumn` (lo que usa `schema`), todos
  en `internal/sdk/models.go`, no salen de una respuesta real del backend ni
  del contrato verificado en `calliope-data-mcp`: se dedujeron leyendo los
  tipos TypeScript de `calliope-data-ui` (`BackendUser`, `Organization`,
  `SchemaResponse`/`SchemaTable`/`SchemaColumn`), que es el cliente que hoy
  consume esos mismos endpoints — una fuente razonable, pero no lo mismo que
  haberlos visto responder. Si el backend real usa otro nombre de campo para
  alguno de ellos, el síntoma **no es un error**: `encoding/json` deja en
  blanco el campo que no encuentra y el comando sigue devolviendo
  `"ok": true`, así que `orgs list`, `auth status` o `schema` saldrían con
  valores vacíos (nombres, IDs, columnas) sin ningún aviso. Quien vaya a
  scriptear contra esas tres salidas debería saberlo antes de confiar en
  ellas a ciegas. La forma de confirmarlos es ejecutar el smoke
  (`test/e2e/smoke_test.go`) con una API key real: `TestCadenaCompletaDeAgente`
  ya ejercita `orgs list` (`Organization`) y `schema`
  (`SchemaResponse`/`SchemaTable`/`SchemaColumn`) contra el backend de
  verdad, y `doctor` ejercita `Me.Email` de paso, en su comprobación de
  conectividad. Ninguno de los dos tests llama a `auth status`, así que para
  confirmar el resto de campos de `Me` —empezando por `id`, el que `auth
  status` expone como `"userId"`— hace falta además correr
  `calliope auth status --json` a mano contra una organización real.
- **El release automático ya está probado de extremo a extremo.** El tag
  `v0.0.1-test` produjo los 13 artefactos (6 archivos, 6 paquetes deb/rpm/apk
  y `checksums.txt`), escribió la fórmula en `Calliope-AI/homebrew-tap` y el
  manifiesto en `Calliope-AI/scoop-bucket`, y
  `brew install Calliope-AI/tap/calliope` instaló un binario que arranca con
  la versión inyectada. `goreleaser check` pasa limpio y el workflow fija
  `version: "~> v2.18"` para que una deprecación futura no rompa un release
  en marcha.

- **El smoke de extremo a extremo nunca se ha ejecutado contra un backend
  real.** `test/e2e/smoke_test.go` compila y sus tests se saltan
  correctamente sin credenciales, pero nadie lo ha corrido todavía con
  `CALLIOPE_E2E=1` y una organización real: no hay credenciales de Calliope
  disponibles en el entorno donde se escribió. Es la primera comprobación
  pendiente en cuanto existan, y de paso confirmaría los tipos `Me`,
  `Organization` y `SchemaResponse`/`SchemaTable`/`SchemaColumn` del bullet
  de más arriba.
