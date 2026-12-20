"""Todo lo que depende de la base de datos: conexión, tipos, consulta y metadatos."""

import os
import warnings
from dataclasses import dataclass
from datetime import datetime, timezone

import pyarrow as pa
import sqlalchemy as sa
from sqlalchemy.dialects import oracle

from . import ErrorPlantilla
from .configuracion import Tabla, normalizar

# Un mismo tamaño para casi todos los importes: ampliar el NUMBER en Oracle no cambia el Parquet.
# - Seis decimales y no más: DuckDB suma las escalas al multiplicar y falla si pasan de 38.
# - 22 cifras enteras y no 32: así queda hueco hasta 38 para que Calliope pueda ampliar la columna.
ENTERAS = 22
DECIMALES = 6


def conectar() -> sa.Engine:
    url = os.environ.get("ORIGEN_URL")
    if url:  # Otras bases de datos (sin probar, ver README)
        return sa.create_engine(url)
    faltan = [v for v in ("ORACLE_DSN", "ORACLE_USER", "ORACLE_PASSWORD") if not os.environ.get(v)]
    if faltan:
        raise ErrorPlantilla(f"Faltan variables de entorno: {', '.join(faltan)}.")
    if os.environ.get("ORACLE_CLIENT_DIR"):  # Oracle 11g o cifrado de red nativo (sin probar)
        import oracledb

        oracledb.init_oracle_client(lib_dir=os.environ["ORACLE_CLIENT_DIR"])
    return sa.create_engine(
        "oracle+oracledb://",
        connect_args={
            "dsn": os.environ["ORACLE_DSN"],
            "user": os.environ["ORACLE_USER"],
            "password": os.environ["ORACLE_PASSWORD"],
        },
        arraysize=5000,
    )


NO_EXTRAER = "no_extraer"


class ValorNoCabe(ErrorPlantilla):
    def __init__(self, columna: str, tipo: str):
        super().__init__(
            f"{columna} tiene valores que no caben en {tipo} sin perder precisión. No se ha subido nada. "
            "Fíjale otro tipo: ver «Tipos» en el README.",
            6,
        )


@dataclass(frozen=True)
class Columna:
    origen: str  # nombre en la base de datos
    nombre: str  # nombre en Calliope
    tipo_origen: str
    comentario: str | None
    tipo: str | None  # None: no se puede subir
    motivo: str | None = None  # por qué no se sube
    sin_precision: bool = False  # NUMBER a secas


@dataclass
class Origen:
    """Una tabla configurada, ya contrastada con lo que hay en la base de datos."""

    tabla: Tabla
    sa_tabla: sa.Table
    columnas: list[Columna]
    avisos: list[str]
    es_oracle: bool

    @property
    def subidas(self) -> list[Columna]:
        return [c for c in self.columnas if c.motivo is None]

    def nombres(self, pedidas) -> list[str]:
        """Traduce nombres de la configuración a nombres de Calliope."""
        return [self.buscar(n).nombre for n in pedidas]

    def buscar(self, pedida: str) -> Columna:
        for c in self.columnas:
            if c.origen.casefold() == pedida.casefold():
                return c
        raise ErrorPlantilla(f"{self.tabla.origen}: no existe la columna «{pedida}».")

    @property
    def fecha(self) -> Columna | None:
        return self.buscar(self.tabla.columna_fecha) if self.tabla.columna_fecha else None

    def esquema(self) -> pa.Schema:
        """Tipos exactos que deben tener todos los Parquet de esta tabla."""
        return pa.schema([pa.field(c.nombre, tipo_arrow(c.tipo)) for c in self.subidas])


# --- Tipos -----------------------------------------------------------------------------------


def tipo_de(t: sa.types.TypeEngine) -> str | None:
    """Criterio de tipos. Solo mira la declaración, nunca los datos: así no varía entre cargas."""
    if isinstance(t, sa.types.Float):  # antes que Numeric, porque hereda de él
        return "double"
    if isinstance(t, sa.types.Numeric):
        if t.scale is not None and t.scale <= 0:
            return "entero"
        escala = max(t.scale or 0, DECIMALES)
        enteras = max((t.precision or 0) - (t.scale or 0), ENTERAS)
        return f"decimal({min(enteras + escala, 38)},{escala})"
    if isinstance(t, sa.types.Integer):
        return "entero"
    if isinstance(t, sa.types.Boolean):
        return "booleano"
    if isinstance(t, sa.types.DateTime):  # incluye el DATE de Oracle, que lleva hora
        con_zona = t.timezone or getattr(t, "local_timezone", False)
        return "fecha_hora_utc" if con_zona else "fecha_hora"
    if isinstance(t, sa.types.Date):
        return "fecha"
    if isinstance(t, (sa.types.String, sa.types.Uuid, oracle.RAW)):
        return "texto"
    return None


def tipo_arrow(tipo: str) -> pa.DataType:
    if tipo.startswith("decimal"):
        precision, escala = tipo[8:-1].split(",")
        return pa.decimal128(int(precision), int(escala))
    return {
        "entero": pa.int64(),
        "double": pa.float64(),
        "booleano": pa.bool_(),
        "fecha": pa.date32(),
        "fecha_hora": pa.timestamp("us"),
        "fecha_hora_utc": pa.timestamp("us", tz="UTC"),
        "texto": pa.string(),
    }[tipo]


def tipo_sql(tipo: str) -> sa.types.TypeEngine:
    """Tipo de SQLAlchemy del que dlt deduce la columna del Parquet."""
    if tipo.startswith("decimal"):
        precision, escala = tipo[8:-1].split(",")
        return sa.Numeric(int(precision), int(escala))
    return {
        "entero": sa.BigInteger(),
        "double": sa.Double(),
        "booleano": sa.Boolean(),
        "fecha": sa.Date(),
        "fecha_hora": sa.DateTime(),
        "fecha_hora_utc": sa.DateTime(timezone=True),
        "texto": sa.Text(),
    }[tipo]


class EnteroExacto(sa.types.TypeDecorator):
    """Entero de 64 bits o error. PyArrow convierte 1,9 en 1 sin avisar."""

    impl = sa.Numeric
    cache_ok = True

    def __init__(self, columna: str = ""):
        super().__init__(asdecimal=True)
        self.columna = columna

    def process_result_value(self, valor, dialect):
        if valor is None:
            return None
        entero = int(valor)
        if entero != valor or not -(2**63) <= entero < 2**63:
            raise ValorNoCabe(self.columna, "entero")
        return entero


# --- Lectura del diccionario -----------------------------------------------------------------


def partes(engine: sa.Engine, origen: str) -> tuple[str, str]:
    esquema, nombre = origen.split(".")
    if engine.dialect.requires_name_normalize:  # Oracle guarda en mayúsculas los nombres normales
        return engine.dialect.normalize_name(esquema), engine.dialect.normalize_name(nombre)
    return esquema, nombre


def examinar(engine: sa.Engine, tabla: Tabla) -> Origen:
    """Contrasta la configuración con la base de datos y decide el tipo de cada columna."""
    esquema, nombre = partes(engine, tabla.origen)
    try:
        with warnings.catch_warnings():  # los tipos que no reconoce se avisan más abajo
            warnings.simplefilter("ignore", sa.exc.SAWarning)
            sa_tabla = sa.Table(nombre, sa.MetaData(), schema=esquema, autoload_with=engine, resolve_fks=False)
    except sa.exc.NoSuchTableError:
        raise ErrorPlantilla(
            f"{tabla.origen}: no existe, o el usuario no tiene permiso de lectura sobre ella."
        ) from None

    fuera = {n.casefold() for n in tabla.no_extraer}
    fijados = {n.casefold(): t for n, t in tabla.tipos.items()}
    columnas, avisos = [], []
    for c in sa_tabla.columns:
        tipo, motivo = tipo_de(c.type), None
        numerico = tipo in ("entero", "double") or (tipo or "").startswith("decimal")
        sin_precision = numerico and tipo.startswith("decimal") and c.type.precision is None and c.type.scale is None
        if c.name.casefold() in fuera:
            motivo = NO_EXTRAER
        elif tipo is None:
            motivo = "tipo no admitido"
            avisos.append(f"{c.name.upper()} ({_declarado(c.type)}) no se sube: tipo no admitido.")
        elif c.name.casefold() in fijados:
            if not numerico:
                raise ErrorPlantilla(f"{tabla.origen}: «tipos» solo sirve para columnas numéricas, no {c.name.upper()}.")
            tipo, sin_precision = fijados[c.name.casefold()], False
        columnas.append(
            Columna(c.name, normalizar(c.name), _declarado(c.type), c.comment, tipo, motivo, sin_precision)
        )

    resultado = Origen(tabla, sa_tabla, columnas, avisos, engine.dialect.name == "oracle")
    _validar(resultado)
    return resultado


def _validar(o: Origen) -> None:
    t = o.tabla
    for nombre in (*t.no_extraer, *t.tipos):
        o.buscar(nombre)  # falla si no existe: una errata aquí subiría la columna
    necesarias = [*t.clave, *t.subir_sin_ejemplos, *([t.columna_fecha] if t.columna_fecha else [])]
    for nombre in necesarias:
        if o.buscar(nombre).motivo:
            raise ErrorPlantilla(f"{t.origen}: «{nombre}» está en la configuración, pero no se puede subir.")
    if o.fecha and not o.fecha.tipo.startswith("fecha"):
        raise ErrorPlantilla(f"{t.origen}: {o.fecha.origen.upper()} no es una columna de fecha.")
    finales = [c.nombre for c in o.subidas]
    repetidos = sorted({n for n in finales if finales.count(n) > 1})
    if repetidos:
        raise ErrorPlantilla(f"{t.origen}: varias columnas quedarían con el mismo nombre: {', '.join(repetidos)}.")
    if "" in finales:
        raise ErrorPlantilla(f"{t.origen}: hay una columna sin ninguna letra ni número en el nombre. Exclúyela.")
    if not finales:
        raise ErrorPlantilla(f"{t.origen}: no queda ninguna columna que subir.")
    sin_precision = [c.origen.upper() for c in o.subidas if c.sin_precision]
    if sin_precision:
        o.avisos.append(
            f"NUMBER sin precisión, se envían con {DECIMALES} decimales: {', '.join(sin_precision)}. "
            "Si son identificadores, ponles «entero» en «tipos» antes de la primera carga."
        )


def _declarado(t: sa.types.TypeEngine) -> str:
    if isinstance(t, sa.types.NullType):
        return "tipo desconocido"
    try:
        return str(t.compile(dialect=oracle.dialect()))
    except sa.exc.CompileError:
        return type(t).__name__


# --- Consulta --------------------------------------------------------------------------------


def ahora(engine: sa.Engine, o: Origen) -> datetime:
    """Reloj de la base de datos, en la misma escala que la columna de fecha y sin zona."""
    utc = o.fecha.tipo == "fecha_hora_utc"
    if utc and not o.es_oracle:
        return datetime.now(timezone.utc).replace(tzinfo=None)
    if o.es_oracle:
        expresion = sa.text(
            "SELECT SYS_EXTRACT_UTC(SYSTIMESTAMP) FROM dual" if utc else "SELECT SYSDATE FROM dual"
        )
    else:
        expresion = sa.select(sa.func.current_timestamp())
    with engine.connect() as con:
        return con.execute(expresion).scalar_one().replace(tzinfo=None)


def _leer(o: Origen, c: Columna) -> sa.ColumnElement:
    """Expresión con la que se lee una columna para que llegue a Python sin perder nada."""
    col = o.sa_tabla.c[c.origen]
    if c.tipo == "entero":
        return sa.type_coerce(col, EnteroExacto(f"{o.tabla.origen}: {c.origen.upper()}"))
    if c.tipo.startswith("decimal"):
        return sa.type_coerce(col, sa.Numeric(asdecimal=True))
    if c.tipo == "double":
        return sa.type_coerce(col, sa.Double(asdecimal=False))
    if o.es_oracle:
        if c.tipo == "fecha_hora_utc":  # el driver descarta la zona: se pasa a UTC en Oracle
            return sa.type_coerce(sa.func.sys_extract_utc(col), sa.DateTime())
        if isinstance(col.type, oracle.RAW):
            return sa.type_coerce(sa.func.rawtohex(col), sa.String())
        if isinstance(col.type, (sa.CHAR, sa.NCHAR)):  # CHAR(n) rellena con espacios
            return sa.type_coerce(sa.func.rtrim(col), sa.String())
    if isinstance(col.type, sa.types.Uuid):
        return sa.cast(col, sa.String(36))
    return col


def consulta(o: Origen, desde: datetime | None, hasta: datetime | None) -> sa.Select:
    """SELECT de las columnas que se suben. Las de «no_extraer» ni se nombran."""
    q = sa.select(*(_leer(o, c).label(c.nombre) for c in o.subidas)).select_from(o.sa_tabla)
    if desde is None and hasta is None:
        return q
    columna = o.sa_tabla.c[o.fecha.origen]
    limite = lambda v: v  # noqa: E731
    if o.fecha.tipo == "fecha_hora_utc":
        if o.es_oracle:
            columna = _leer(o, o.fecha)
        else:
            limite = lambda v: v.replace(tzinfo=timezone.utc)  # noqa: E731
    if hasta is not None:  # append: ventana cerrada por abajo y abierta por arriba
        q = q.where(columna < limite(hasta))
        return q if desde is None else q.where(columna >= limite(desde))
    reciente = columna >= limite(desde)
    if not o.sa_tabla.c[o.fecha.origen].nullable:  # sin el OR, Oracle puede usar el índice
        return q.where(reciente)
    # upsert: las filas sin fecha van siempre, porque no hay forma de saber si han cambiado
    return q.where(sa.or_(reciente, columna.is_(None)))


def filas_sin_fecha(engine: sa.Engine, o: Origen) -> int:
    columna = o.sa_tabla.c[o.fecha.origen]
    with engine.connect() as con:
        return con.execute(sa.select(sa.func.count()).select_from(o.sa_tabla).where(columna.is_(None))).scalar_one()


# --- Metadatos -------------------------------------------------------------------------------


def metadatos(engine: sa.Engine, origenes: list[Origen]) -> dict:
    """Comentarios y claves. Solo se escriben en un fichero local: no se envían a ningún sitio."""
    inspector = sa.inspect(engine)
    destinos = {partes(engine, o.tabla.origen): o.tabla.destino for o in origenes}
    tablas = []
    for o in origenes:
        esquema, nombre = partes(engine, o.tabla.origen)
        try:
            comentario = inspector.get_table_comment(nombre, schema=esquema)["text"]
        except NotImplementedError:
            comentario = None
        tablas.append(
            {
                "tabla": o.tabla.destino,
                "origen": o.tabla.origen,
                "comentario": comentario,
                "columnas": [
                    {
                        "nombre": c.nombre,
                        "origen": c.origen.upper() if o.es_oracle and c.origen.islower() else c.origen,
                        "tipo_origen": c.tipo_origen,
                        "tipo": c.tipo if c.motivo is None else None,
                        "comentario": c.comentario,
                        "subida": c.motivo is None,
                    }
                    for c in o.columnas
                ],
                "clave_primaria": [
                    normalizar(c)
                    for c in inspector.get_pk_constraint(nombre, schema=esquema)["constrained_columns"]
                ],
                "claves_foraneas": [
                    {
                        "columnas": [normalizar(c) for c in fk["constrained_columns"]],
                        "origen_referenciado": f"{fk['referred_schema'] or esquema}.{fk['referred_table']}".upper()
                        if o.es_oracle
                        else f"{fk['referred_schema'] or esquema}.{fk['referred_table']}",
                        # null si la tabla referenciada no está en la configuración
                        "tabla_referenciada": destinos.get((fk["referred_schema"] or esquema, fk["referred_table"])),
                        "columnas_referenciadas": [normalizar(c) for c in fk["referred_columns"]],
                    }
                    for fk in sorted(
                        inspector.get_foreign_keys(nombre, schema=esquema), key=lambda f: f["constrained_columns"]
                    )
                ],
            }
        )
    return {"version": 1, "tablas": tablas}
