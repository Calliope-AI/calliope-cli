"""Ayudas de las pruebas. Lee Oracle por su cuenta, sin pasar por el código de la plantilla."""

import os
import re
from decimal import Decimal
from pathlib import Path

import oracledb

PRUEBAS = Path(__file__).parent
PLANTILLA = PRUEBAS.parent
DSN = os.environ.get("PRUEBAS_ORACLE_DSN", "127.0.0.1:15521/FREEPDB1")
CLAVE = "solo_pruebas_1"  # la del contenedor desechable de oracle.sh
ENTORNO_LECTOR = {"ORACLE_DSN": DSN, "ORACLE_USER": "lector", "ORACLE_PASSWORD": CLAVE}


def admin() -> oracledb.Connection:
    return oracledb.connect(user="system", password=CLAVE, dsn=DSN)


def ejecutar(con, *sentencias: str) -> None:
    with con.cursor() as cur:
        for s in sentencias:
            cur.execute(s)
    con.commit()


def crear_lab(con) -> None:
    """Deja el esquema LAB y el usuario LECTOR como nuevos."""
    texto = re.sub(r"^--.*$", "", (PRUEBAS / "lab.sql").read_text(encoding="utf-8"), flags=re.M)
    ejecutar(con, *(s.strip() for s in re.split(r"^/$", texto, flags=re.M) if s.strip()))


def columnas_oracle(con, origen: str) -> list[tuple[str, str]]:
    esquema, tabla = origen.split(".")
    with con.cursor() as cur:
        cur.execute(
            "SELECT column_name, data_type FROM all_tab_columns WHERE owner = :1 AND table_name = :2 ORDER BY column_id",
            [esquema, tabla],
        )
        return cur.fetchall()


def familia(tipo: str) -> str | None:
    if tipo == "NUMBER":
        return "numero"
    if tipo in ("FLOAT", "BINARY_DOUBLE", "BINARY_FLOAT"):
        return "double"
    if "TIME ZONE" in tipo:
        return "utc"
    if tipo == "DATE" or tipo.startswith("TIMESTAMP"):
        return "fecha"
    if tipo in ("CHAR", "NCHAR"):
        return "relleno"
    if tipo in ("VARCHAR2", "NVARCHAR2", "CLOB"):
        return "texto"
    if tipo == "RAW":
        return "raw"
    return None  # BLOB, XMLTYPE…: no se suben


def filas_oracle(con, origen: str, columnas: list[tuple[str, str]]) -> list[tuple]:
    """Todas las filas como texto canónico. Oracle convierte los números: el driver no interviene."""
    sql = {
        "numero": "TO_CHAR({}, 'TM9', 'NLS_NUMERIC_CHARACTERS=''.,''')",
        "double": "{}",
        "fecha": "TO_CHAR(CAST({} AS TIMESTAMP(9)), 'YYYY-MM-DD HH24:MI:SS.FF9')",
        "utc": "TO_CHAR(SYS_EXTRACT_UTC({}), 'YYYY-MM-DD HH24:MI:SS.FF9')",
        "relleno": "RTRIM({})",
        "texto": "{}",
        "raw": "RAWTOHEX({})",
    }
    lista = ", ".join(sql[familia(t)].format(f'"{c}"') for c, t in columnas)
    with con.cursor() as cur:
        cur.arraysize = 5000
        cur.execute(f"SELECT {lista} FROM {origen}", fetch_lobs=False)
        return [tuple(canonico(v, familia(t)) for v, (_, t) in zip(f, columnas)) for f in cur]


def canonico(valor, familia_: str):
    """Misma forma de texto para un valor de Oracle y uno de Parquet o DuckDB."""
    if valor is None:
        return None
    if familia_ == "numero":
        n = Decimal(str(valor))
        return "0" if n == 0 else format(n, "f").rstrip("0").rstrip(".") if "." in format(n, "f") else format(n, "f")
    if familia_ == "double":
        return repr(float(valor))
    if familia_ in ("fecha", "utc"):
        if not isinstance(valor, str):
            return valor.strftime("%Y-%m-%d %H:%M:%S.%f")
        return valor[:26]  # Parquet guarda microsegundos: los nanosegundos se cortan
    return valor


def control_oracle(con, origen: str, columnas) -> dict[str, str | None]:
    """Recuentos y sumas de control, calculados por Oracle."""
    return _control(con.cursor(), origen, columnas, "oracle")


def control_duckdb(consultar, tabla: str, columnas) -> dict[str, str | None]:
    """Lo mismo, calculado en Calliope. «consultar» ejecuta SQL y devuelve filas como diccionarios."""
    fila = consultar(f"SELECT {_agregados(columnas, 'duckdb')} FROM {tabla}")[0]
    return _canonizar({k.lower(): v for k, v in fila.items()}, columnas)


def _control(cur, origen, columnas, dialecto):
    cur.execute(f"SELECT {_agregados(columnas, dialecto)} FROM {origen}")
    nombres = [d[0].lower() for d in cur.description]
    return _canonizar(dict(zip(nombres, cur.fetchone())), columnas)


def _agregados(columnas, dialecto) -> str:
    from plantilla.configuracion import normalizar

    oracle = dialecto == "oracle"
    partes = ["COUNT(*) AS filas"]
    for i, (nombre, tipo) in enumerate(columnas):
        c = f'"{nombre if oracle else normalizar(nombre)}"'
        f = familia(tipo)
        if f == "relleno" and oracle:
            c = f"RTRIM({c})"
        elif f == "raw" and oracle:
            c = f"RAWTOHEX({c})"
        partes.append(f"COUNT(CASE WHEN {c} IS NOT NULL THEN 1 END) AS n{i}")  # COUNT(clob) no existe en Oracle
        if f == "numero":
            suma = f"SUM({c})"
            # Como texto: el JSON de una consulta pasaría los decimales por coma flotante.
            partes.append(
                (f"TO_CHAR({suma}, 'TM9', 'NLS_NUMERIC_CHARACTERS=''.,''')" if oracle else f"CAST({suma} AS VARCHAR)")
                + f" AS s{i}"
            )
        elif f in ("fecha", "utc"):
            for letra, funcion in (("a", "MIN"), ("z", "MAX")):
                if oracle:
                    e = f"SYS_EXTRACT_UTC({c})" if f == "utc" else f"CAST({c} AS TIMESTAMP(9))"
                    partes.append(f"TO_CHAR({funcion}({e}), 'YYYY-MM-DD HH24:MI:SS.FF9') AS {letra}{i}")
                else:
                    e = f"({c} AT TIME ZONE 'UTC')" if f == "utc" else c
                    partes.append(f"strftime({funcion}({e}), '%Y-%m-%d %H:%M:%S.%f') AS {letra}{i}")
        elif f in ("texto", "relleno", "raw"):
            partes.append(f"SUM(LENGTH({c})) AS s{i}" if oracle else f"CAST(SUM(LENGTH({c})) AS VARCHAR) AS s{i}")
    return ", ".join(partes)


def _canonizar(fila, columnas):
    return {
        k: canonico(v, "fecha" if k[0] in "az" else "numero") if v is not None else None for k, v in fila.items()
    }
