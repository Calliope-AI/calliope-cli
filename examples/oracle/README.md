# Oracle a Calliope

Extrae tablas de Oracle a Parquet con [dlt](https://dlthub.com) y las sube con `calliope data push`.
Se ejecuta en tu red, con un cron. Calliope no entra en tu base: solo hay tráfico de salida.

```
Oracle ──► cargar.py (tu servidor) ──► Parquet temporal ──► calliope data push ──► Calliope
```

> **Todavía no lo instales en ningún cliente.** Una clave de API de Calliope puede hoy más de lo que
> esta carga necesita, y está por decidir cómo limitarla. Hasta entonces, úsalo solo con datos de prueba.

## 1. Instalación

Necesitas un servidor Linux con Python 3.11 o superior, acceso a Oracle 12.1 o superior, salida HTTPS a
Calliope y el comando [`calliope`](../../README.md) en una versión que tenga `data push`. En el disco debe
caber una copia en Parquet de la tabla más grande.

```bash
python3 -m venv .venv
.venv/bin/pip install --require-hashes -r requirements.txt   # versiones fijadas
cp tablas.ejemplo.toml tablas.toml                           # y adáptalo
```

No hace falta instalar el cliente de Oracle. Solo lo necesitan Oracle 11g y las bases que exigen cifrado de
red nativo: en ese caso, instala Instant Client e indica su carpeta en `ORACLE_CLIENT_DIR` (sin probar).

### Usuario de Oracle

Crea uno solo para esto, con permiso de lectura sobre las tablas que vas a cargar y nada más:

```sql
CREATE USER calliope_lectura IDENTIFIED BY "…";
GRANT CREATE SESSION TO calliope_lectura;
GRANT READ ON erp.provincias TO calliope_lectura;   -- una línea por tabla
GRANT READ ON erp.ciudadanos TO calliope_lectura;
```

`READ` es mejor que `SELECT`, que además permite bloquear filas con `SELECT … FOR UPDATE`.

### Credenciales

Van en variables de entorno, nunca en `tablas.toml`. Para cron, en `/etc/oracle-a-calliope.env`, propiedad del
usuario que ejecuta la carga y con permisos `600`:

```bash
ORACLE_DSN='servidor:1521/SERVICIO'
ORACLE_USER='calliope_lectura'
ORACLE_PASSWORD='…'
CALLIOPE_API_KEY='…'
CALLIOPE_ORG='…'
CALLIOPE_BIN='/usr/local/bin/calliope'   # cron no tiene tu PATH
```

## 2. Qué se carga: `tablas.toml`

[`tablas.ejemplo.toml`](tablas.ejemplo.toml) trae un ejemplo de cada caso. De cada tabla se indica `origen`,
`modo`, y según el modo `clave` y `columna_fecha`.

| Modo | Qué hace | Cuándo usarlo |
|---|---|---|
| `replace` | Envía la tabla entera y sustituye la de Calliope | Tablas pequeñas, o cuando importan los borrados |
| `upsert` | Envía lo modificado desde la última carga y lo actualiza por clave | Tablas grandes con altas y cambios |
| `append` | Envía solo las filas nuevas | Registros que nunca cambian |

- **`columna_fecha` tiene que cambiar con cada modificación de la fila.** Si la aplicación actualiza una fila
  sin tocarla, `upsert` no se entera. Si no te fías de ella, usa `replace`.
- **Esa columna debería tener un índice y ser `NOT NULL`.** Sin eso funciona, pero Oracle lee la tabla entera.
- **La fecha debe seguir el reloj de la base de datos.** Las filas `upsert` sin fecha se envían siempre. Una
  tabla `append` con fechas vacías no se carga.
- **`margen_minutos`** (70) cubre las transacciones que tardan en confirmarse y el cambio de hora. En
  `upsert`, cada carga repite los últimos 70 minutos de la anterior. En `append` no se puede repetir, así
  que las filas de los últimos 70 minutos esperan a la carga siguiente.

### Columnas con datos personales

| Opción | Qué pasa con la columna |
|---|---|
| `no_extraer` | **Nunca sale de Oracle.** No está ni en la consulta |
| `subir_sin_ejemplos` | **Sí se sube.** Calliope no guarda ejemplos, mínimos ni máximos |

`subir_sin_ejemplos` (la opción `--no-samples` del comando) **no oculta la columna**. Si una consulta del chat o
de un agente la lee, sus valores se muestran y **llegan al modelo de lenguaje**. Si no aceptas ese riesgo, usa
`no_extraer`.

- Calliope recuerda `subir_sin_ejemplos`. Quitarla del fichero no la anula: hay que pedirlo a mano con
  `calliope data push … --allow-samples columna`.
- Añadirla más tarde no borra lo que ya estuviera en conversaciones, paneles o respuestas guardadas.
- Si pasas a `no_extraer` una columna ya subida, lanza `--completa` con esa tabla: así desaparece de la tabla
  de Calliope. Hasta entonces, `upsert` falla con el código 6. Las conversaciones anteriores no cambian.

## 3. Primera carga

```bash
set -a; . /etc/oracle-a-calliope.env; set +a

.venv/bin/python cargar.py --comprobar   # qué columnas se suben y con qué tipo. No extrae ni sube nada
.venv/bin/python cargar.py --completa    # carga inicial: sustituye lo que haya en esas tablas de Calliope
.venv/bin/python cargar.py               # las siguientes: solo lo nuevo
```

Se puede limitar a algunas tablas: `cargar.py --completa facturas`. Con `--solo-extraer` genera los Parquet y los
deja en `trabajo/cargas/` para que los revises. Bórralos después: llevan datos reales.

## 4. Programarlo con cron

Una carga cada noche y, los domingos, una completa:

```cron
MAILTO=sistemas@ejemplo.invalid
30 4 * * 1-6  /opt/oracle-a-calliope/ejecutar.sh            >> /var/log/oracle-a-calliope.log 2>&1 || echo "Carga de Calliope: código $?"
30 4 * * 0    /opt/oracle-a-calliope/ejecutar.sh --completa >> /var/log/oracle-a-calliope.log 2>&1 || echo "Carga completa de Calliope: código $?"
```

Solo llega un correo si algo falla. Si coinciden dos ejecuciones, la segunda no hace nada y sale con 1.

**La carga completa periódica hace falta**, por dos motivos:

1. **Borrados.** `upsert` y `append` no ven las filas borradas en Oracle, que siguen en Calliope. `--completa`
   envía la tabla entera con `replace` y las quita. Si un borrado se tiene que notar en el día, pon esa tabla en
   modo `replace`.
2. **Almacenamiento.** Calliope guarda los ficheros de todas las cargas desde el último `replace`, y cuentan en
   tu plan. Sin ninguno, se acumulan sin límite.

Si una tabla es muy grande para hacerlo cada semana, hazlo cada mes. Con `0 5 1 * *` y
`ejecutar.sh --completa movimientos` se lanza solo esa tabla el día 1.

> **Conserva la posibilidad de volver a extraerlo todo.** Calliope no reconstruye hoy estas tablas por sí
> solo si se pierde su base de datos: habría que volver a lanzar `--completa`. Si purgas el histórico en
> Oracle, guarda antes una copia. Además, la siguiente `--completa` también lo quitaría de Calliope.

## 5. Códigos de salida

Son los de `calliope data push`. Si fallan varias tablas, se devuelve el más urgente. El detalle de cada tabla
está en el log.

| Código | Qué significa | Qué hacer |
|---|---|---|
| 0 | Todo cargado, o nada nuevo | Nada |
| 1 | Fallo temporal: red, Oracle inaccesible u otra ejecución en marcha | Nada: la siguiente lo reintenta. Si se repite, mira el log |
| 2 | Configuración incorrecta, o falta el comando `calliope` | Corregir `tablas.toml` o las variables de entorno |
| 3 | Calliope rechaza la clave de API | Comprobar o renovar `CALLIOPE_API_KEY` |
| 4 | No existe la organización | Comprobar `CALLIOPE_ORG` |
| 5 | Demasiadas peticiones | Nada: la siguiente lo reintenta |
| 6 | Los datos, la tabla o el plan no permiten la carga | Leer el mensaje y corregir. Reintentar no sirve |
| 7 | Se agotó el tiempo de espera | Nada: repetir es seguro. Si pasa a menudo, sube `timeout` |

Casos frecuentes del código 6:

| Motivo | Solución |
|---|---|
| `KEY_HAS_DUPLICATES`, `KEY_HAS_NULLS` | La `clave` no identifica cada fila. Usa la clave primaria de Oracle |
| `KEY_MISMATCH`, `TABLE_HAS_KEY` | Cambió la clave o el modo: lanza una vez `--completa` con esa tabla |
| `COLUMNS_MISSING` | Se quitó una columna en Oracle: lanza una vez `--completa` con esa tabla |
| `EMPTY_LOAD` | La tabla está vacía en Oracle. Calliope no borra la suya por si es un error |
| `INCOMPATIBLE_TYPE`, o valores que no caben | Ver «Tipos» |

### Qué pasa si falla una subida

El avance de cada tabla solo se guarda cuando `calliope data push` termina con 0. Si falla, la siguiente ejecución
vuelve a enviar esas filas. Cada ejecución extrae a una carpeta vacía y borra los Parquet al terminar.

Las tablas `append` tienen un cuidado más, porque repetir filas las duplicaría. Si no se sabe si la carga entró
(códigos 1, 5 y 7), se guardan esos mismos ficheros y la siguiente ejecución empieza por reenviarlos: Calliope los
reconoce por su contenido y no los carga dos veces.

**No borres `trabajo/estado/`.** Es lo que recuerda hasta dónde se ha cargado. Si se pierde, lanza `--completa`.
Lánzala también si borras una tabla en Calliope.

## 6. Tipos

El tipo sale siempre de la definición en Oracle, nunca de los datos. Así es igual en todas las cargas, aunque una
noche una columna venga entera a nulos.

| Oracle | Calliope | Notas |
|---|---|---|
| `NUMBER(p)`, `INTEGER` | `BIGINT` | Da igual la precisión |
| `NUMBER(p,s)` | `DECIMAL(28,6)` | Más grande si se declaran más de 6 decimales o de 22 cifras enteras |
| `NUMBER` sin precisión | `DECIMAL(28,6)` | Si es un identificador, ponlo como `entero` en `tipos` |
| `FLOAT`, `BINARY_FLOAT`, `BINARY_DOUBLE` | `DOUBLE` | |
| `DATE` | `TIMESTAMP` | En Oracle lleva hora, aunque no se vea |
| `TIMESTAMP` | `TIMESTAMP` | Hasta microsegundos |
| `TIMESTAMP WITH [LOCAL] TIME ZONE` | `TIMESTAMP WITH TIME ZONE` | Pasado a UTC |
| `VARCHAR2`, `NVARCHAR2`, `CLOB`, `LONG` | `VARCHAR` | |
| `CHAR`, `NCHAR` | `VARCHAR` | Sin los espacios de relleno |
| `RAW` | `VARCHAR` | En hexadecimal |
| `BLOB`, `BFILE`, `XMLTYPE`, `JSON`, `INTERVAL` y otros | **No se suben** | Sale un aviso en cada carga |

Los nombres de tablas y columnas pasan a minúsculas, sin acentos ni símbolos: `AÑO_ALTA` → `ano_alta`.

Si una columna no admitida te hace falta, crea en Oracle una vista que la convierta y carga la vista.

**Ningún valor se redondea ni se recorta en silencio**, salvo los nanosegundos. Si uno no cabe, la carga de esa
tabla falla con el código 6, no se sube nada y el log dice la columna. Se arregla fijando el tipo en `tablas.toml`:

```toml
tipos = { COD_PROVINCIA = "entero", COEFICIENTE = "decimal(32,10)", RATIO = "double" }
```

Para más decimales usa `decimal(22+n, n)`, donde `n` son los decimales. El máximo es 38 cifras en total.

### Si cambian una columna en Oracle

| Cambio en Oracle | Qué pasa | Qué hacer |
|---|---|---|
| `VARCHAR2` más largo | Nada | Nada |
| `NUMBER` más grande, hasta 6 decimales y 22 cifras enteras | Nada | Nada |
| Entero más grande | Nada, mientras el valor quepa en 64 bits (unas 18 cifras) | Si no cabe, `tipos = { X = "decimal(38,0)" }` |
| Entero que pasa a tener decimales | Calliope amplía la columna sola | Nada |
| Más de 6 decimales o de 22 cifras enteras | Calliope la amplía sola si el total no pasa de 38 cifras | Si falla, los pasos de abajo |
| De `NUMBER` a `FLOAT` o `BINARY_DOUBLE`, o al revés | Falla, código 6 | Fijar en `tipos` el de antes, o los pasos de abajo |
| De texto a número o fecha, o al revés; de `TIMESTAMP` a `WITH TIME ZONE` | Falla, código 6 | Los pasos de abajo |
| Columna nueva | Se añade. Las filas que no se reenvíen quedan a nulo | `--completa` si quieres rellenarlas |

Para cambiar un tipo a propósito: borra la tabla en Calliope y lanza `--completa` con ella.

## 7. Comentarios y claves

Cada ejecución de todas las tablas, y también `--comprobar`, deja en `trabajo/metadatos.json` los comentarios de
tablas y columnas y las claves primarias y foráneas. **Es un fichero local: no se envía a Calliope.** Servirá para
importar las descripciones cuando exista un comando para ello.

## 8. Otras bases de datos

La extracción se apoya en SQLAlchemy, así que el mismo esquema debería valer para PostgreSQL, SQL Server y MySQL.
**No está probado con ninguna.** Para intentarlo, instala su driver y define `ORIGEN_URL` en lugar de las variables
`ORACLE_*`:

| Base de datos | Driver | `ORIGEN_URL` |
|---|---|---|
| PostgreSQL | `psycopg[binary]` | `postgresql+psycopg://usuario:clave@servidor/base` |
| SQL Server | `pyodbc` y ODBC Driver 18 | `mssql+pyodbc://usuario:clave@servidor/base?driver=ODBC+Driver+18+for+SQL+Server` |
| MySQL | `pymysql` | `mysql+pymysql://usuario:clave@servidor/base` |

Antes de fiarte, revisa en [`plantilla/origen.py`](plantilla/origen.py):

- `tipo_de`: el criterio de cada tipo. Mira el resultado con `--comprobar`.
- `ahora`: debe dar la hora en la misma zona que la columna de fecha.
- `_leer`: las conversiones que se hacen en la consulta. Las actuales son de Oracle.
- Que la consulta vea una foto coherente de la tabla mientras se lee. En Oracle es así siempre; en SQL Server
  depende del nivel de aislamiento, y sin él una fila podría salir dos veces.

Y compara recuentos y sumas con el origen, como hacen las pruebas.

## 9. Desarrollo y pruebas

```bash
.venv/bin/pip install --require-hashes -r requirements-dev.txt
pruebas/oracle.sh arrancar                      # Oracle gratuito en Docker, en el puerto 15521
.venv/bin/python -m pytest pruebas              # sin Oracle, se salta las que lo necesitan
.venv/bin/python pruebas/punta_a_punta.py       # recorrido completo con un Calliope simulado
pruebas/oracle.sh borrar
```

Las pruebas usan los esquemas de ejemplo HR y CO de Oracle y otro, LAB, con datos inventados y los casos difíciles.

- `CALLIOPE_REAL=/ruta/a/calliope` añade las pruebas con el binario real contra un backend HTTP simulado.
- `pruebas/punta_a_punta.py --real /ruta/a/calliope` hace el recorrido contra un backend de verdad, el de
  `CALLIOPE_BASE_URL`. Con `--preguntar` hace además las 10 preguntas de
  [`pruebas/preguntas.toml`](pruebas/preguntas.toml) y deja las respuestas junto al resultado de Oracle.

Para cambiar una dependencia, edita `requirements.in` y regenera los dos ficheros:

```bash
uv pip compile --universal --python-version 3.11 --generate-hashes --no-header requirements.in -o requirements.txt
uv pip compile --universal --python-version 3.11 --generate-hashes --no-header requirements-dev.in -o requirements-dev.txt
```
