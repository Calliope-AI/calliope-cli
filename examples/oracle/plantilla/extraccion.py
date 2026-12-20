"""Extrae una tabla a Parquet con dlt."""

import os
import shutil
import tempfile
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path

# Antes de importar dlt: nada sale de la red del cliente salvo lo que sube «calliope».
os.environ["RUNTIME__DLTHUB_TELEMETRY"] = "false"
os.environ.setdefault("RUNTIME__LOG_LEVEL", "ERROR")
# Ficheros de unos 256 MB: el límite de Calliope es de 5 GB por fichero y 1000 por carga.
os.environ.setdefault("DATA_WRITER__FILE_MAX_BYTES", str(256 * 1024**2))

import dlt  # noqa: E402
import pyarrow as pa  # noqa: E402
import pyarrow.compute as pc  # noqa: E402
import pyarrow.parquet as pq  # noqa: E402
import sqlalchemy as sa  # noqa: E402
from dlt.sources.sql_database import sql_table  # noqa: E402

from . import ErrorPlantilla  # noqa: E402
from .origen import Origen, ValorNoCabe, consulta, tipo_sql  # noqa: E402


@dataclass(frozen=True)
class Extraccion:
    carpeta: Path
    filas: int
    fecha_maxima: datetime | None


def vaciar(carpeta: Path) -> None:
    if carpeta.exists():
        shutil.rmtree(carpeta)
    carpeta.mkdir(parents=True)


def extraer(
    engine: sa.Engine, o: Origen, carpeta: Path, desde: datetime | None = None, hasta: datetime | None = None
) -> Extraccion:
    """Deja en «carpeta», siempre vacía al empezar, una sola versión de cada fila.

    Es una única consulta, así que Oracle la responde con una foto coherente de la tabla.
    """
    vaciar(carpeta)
    for resto in carpeta.parent.glob(".dlt-*"):  # de una ejecución interrumpida
        shutil.rmtree(resto)
    esquema = o.esquema()
    # dlt recibe la tabla con los nombres y tipos finales, y la consulta ya escrita.
    md = sa.MetaData()
    sa.Table(o.tabla.destino, md, *(sa.Column(c.nombre, tipo_sql(c.tipo)) for c in o.subidas))

    with tempfile.TemporaryDirectory(dir=carpeta.parent, prefix=".dlt-") as temporal:
        recurso = sql_table(
            credentials=engine,
            table=o.tabla.destino,
            metadata=md,
            backend="pyarrow",
            chunk_size=50_000,
            query_adapter_callback=lambda _consulta, _tabla: consulta(o, desde, hasta),
        )
        # Un pipeline nuevo cada vez: el avance no lo lleva dlt, sino avance.py, porque solo
        # vale cuando «calliope data push» termina bien.
        pipeline = dlt.pipeline(
            pipeline_name="extraccion",
            pipelines_dir=str(Path(temporal) / "dlt"),
            destination=dlt.destinations.filesystem(
                bucket_url=(Path(temporal) / "salida").as_uri(), layout="{table_name}/{file_id}.{ext}"
            ),
            dataset_name="datos",
            dev_mode=False,
        )
        try:
            pipeline.run(recurso, loader_file_format="parquet", schema=dlt.Schema("extraccion"))
        except Exception as e:
            raise _explicar(e, o) from e
        generados = sorted((Path(temporal) / "salida" / "datos" / o.tabla.destino).glob("*.parquet"))
        for i, fichero in enumerate(generados, 1):
            fichero.rename(carpeta / f"{o.tabla.destino}_{i:04}.parquet")

    ficheros = sorted(carpeta.glob("*.parquet"))
    if not ficheros:  # sin filas: un Parquet vacío conserva las columnas y sus tipos
        pq.write_table(esquema.empty_table(), carpeta / f"{o.tabla.destino}_0001.parquet")
    filas, maxima = 0, None
    for fichero in ficheros:
        with pq.ParquetFile(fichero) as p:
            if [(f.name, f.type) for f in p.schema_arrow] != [(f.name, f.type) for f in esquema]:
                raise ErrorPlantilla(f"{o.tabla.origen}: {fichero.name} no tiene los tipos previstos.", 6)
            filas += p.metadata.num_rows
            if o.fecha:
                for lote in p.iter_batches(columns=[o.fecha.nombre]):
                    valor = pc.max(lote.column(0)).as_py()
                    if valor is not None:
                        valor = datetime.combine(valor, datetime.min.time()) if not isinstance(valor, datetime) else valor
                        valor = valor.replace(tzinfo=None)
                        maxima = valor if maxima is None else max(maxima, valor)
    return Extraccion(carpeta, filas, maxima)


def _explicar(error: Exception, o: Origen) -> Exception:
    """Convierte los fallos de conversión en algo accionable, sin copiar valores de las filas."""
    causa: BaseException | None = error
    while causa is not None:
        if isinstance(causa, ErrorPlantilla):
            return causa
        columna = getattr(causa, "field_name", None)
        if columna:
            c = next(c for c in o.columnas if c.nombre == columna)
            return ValorNoCabe(f"{o.tabla.origen}: {c.origen.upper()}", c.tipo)
        if isinstance(causa, sa.exc.DBAPIError):
            return ErrorPlantilla(f"{o.tabla.origen}: la base de datos ha devuelto un error: {causa.orig}", 1)
        if isinstance(causa, pa.ArrowException):
            return ErrorPlantilla(f"{o.tabla.origen}: hay valores que no caben en el tipo previsto.", 6)
        causa = causa.__cause__ or causa.__context__
    return ErrorPlantilla(f"{o.tabla.origen}: ha fallado la extracción: {type(error).__name__}.", 1)
