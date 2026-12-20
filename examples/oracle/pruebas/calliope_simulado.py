#!/usr/bin/env python3
"""Hace de «calliope» en las pruebas: valida los argumentos y aplica la carga según el contrato.

Guarda las tablas en un fichero DuckDB ($SIMULADO_DB). Implementa lo que la plantilla usa del
contrato (docs/api/data-loads-api.md de calliope-data): modos, clave, ampliación de tipos,
repeticiones y códigos de salida. NO demuestra que el backend real se comporte igual.

$SIMULADO_FALLO provoca un fallo: «1» sale con 1 sin cargar; «7+» carga y sale con 7.
"""

import argparse
import hashlib
import json
import os
import re
import sys
from pathlib import Path

import duckdb


class Rechazo(Exception):
    def __init__(self, codigo: int, error: str, mensaje: str):
        super().__init__(error)
        self.codigo, self.error, self.mensaje = codigo, error, mensaje


def salir(codigo: int, error: str, mensaje: str = ""):
    raise Rechazo(codigo, error, mensaje)


def lista(texto):
    return [c.strip().lower() for c in texto.split(",") if c.strip()]


def push(argv):
    p = argparse.ArgumentParser(prog="calliope data push", allow_abbrev=False)
    p.add_argument("ruta", type=Path)
    p.add_argument("--table", required=True)
    p.add_argument("--mode", required=True, choices=["append", "upsert", "replace"])
    p.add_argument("--key", type=lista)
    p.add_argument("--datasource", default="default-uploads")
    p.add_argument("--no-samples", type=lista, default=[])
    p.add_argument("--allow-samples", type=lista, default=[])
    p.add_argument("--timeout", default="30m")
    a = p.parse_args(argv)  # sale con 2 si el uso es incorrecto

    if not re.fullmatch(r"[A-Za-z][A-Za-z0-9_]{0,99}", a.table):
        salir(2, "INVALID_TABLE_NAME")
    if not re.fullmatch(r"(\d+(h|m|s))+", a.timeout):
        salir(2, "USAGE", "--timeout")
    if "--no-samples" in argv and not a.no_samples:
        salir(2, "USAGE", "--no-samples está vacío")
    if set(a.no_samples) & set(a.allow_samples):
        salir(2, "SAMPLES_CONFLICT")
    if a.mode == "append" and a.key:
        salir(2, "KEY_NOT_ALLOWED")
    if a.ruta.is_dir():
        ficheros = sorted(f for f in a.ruta.iterdir() if f.is_file() and not f.name.startswith("."))
        raros = [f.name for f in a.ruta.iterdir() if f.is_dir() or f.suffix != ".parquet"]
        if raros:  # el CLI real solo avisa; aquí se exige que la plantilla no deje restos
            salir(2, "UNSUPPORTED_FILE_TYPE", f"sobran en la carpeta: {raros}")
    else:
        ficheros = [a.ruta] if a.ruta.is_file() else []
    if not ficheros:
        salir(2, "USAGE", "no hay ficheros")
    if len(ficheros) > 1000:
        salir(2, "TOO_MANY_FILES")

    fallo = os.environ.get("SIMULADO_FALLO", "")
    if fallo and not fallo.endswith("+"):
        salir(int(fallo), "FALLO_SIMULADO")

    resultado = cargar(os.environ["SIMULADO_DB"], a, ficheros)
    print(json.dumps({"ok": True, "data": resultado}, ensure_ascii=False, indent=2))
    if fallo:
        sys.exit(int(fallo[:-1]))


def cargar(db, a, ficheros):
    """Aplica la carga en una transacción. También la usa backend_simulado.py."""
    esquema = re.sub(r"[^a-z0-9_]", "_", a.datasource.lower())
    with duckdb.connect(db) as con:
        con.execute("CREATE TABLE IF NOT EXISTS main._cargas (tabla VARCHAR PRIMARY KEY, datos JSON)")
        con.execute(f"CREATE SCHEMA IF NOT EXISTS {esquema}")
        con.execute("BEGIN")
        resultado = aplicar(con, a, f"{esquema}.{a.table.lower()}", ficheros)
        con.execute("COMMIT")
        return resultado


def aplicar(con, a, tabla, ficheros):
    fila = con.execute("SELECT datos FROM main._cargas WHERE tabla = ?", [tabla]).fetchone()
    g = json.loads(fila[0]) if fila else {"clave": [], "ultima": None, "hashes": [], "sin_muestras": []}
    existente = columnas(con, tabla) if fila else {}
    clave = g["clave"] if a.key is None else a.key

    if a.mode == "upsert" and not clave:
        salir(2, "KEY_REQUIRED")
    if a.mode == "upsert" and g["clave"] and sorted(clave) != sorted(g["clave"]):
        salir(6, "KEY_MISMATCH")
    if a.mode == "append" and g["clave"]:
        salir(6, "TABLE_HAS_KEY")

    hashes = [hashlib.sha256(f.read_bytes()).hexdigest() for f in ficheros]
    total = con.execute(f"SELECT count(*) FROM {tabla}").fetchone()[0] if existente else 0
    g["sin_muestras"] = sorted((set(g["sin_muestras"]) | set(a.no_samples)) - set(a.allow_samples))
    if a.mode == "append":
        pares = [(f, h) for f, h in zip(ficheros, hashes) if h not in g["hashes"]]
        repetida = not pares
        ficheros = [f for f, _ in pares]
    else:
        repetida = g["ultima"] == [a.mode, sorted(clave), sorted(hashes), total]
    if repetida:
        return terminar(con, tabla, g, a, "NO_CHANGES", total, 0, 0, 0)

    rutas = "[" + ", ".join("'" + str(f).replace("'", "''") + "'" for f in ficheros) + "]"
    con.execute(f"CREATE TEMP TABLE nueva AS SELECT * FROM read_parquet({rutas})")
    nuevas = columnas(con, "nueva")
    recibidas = con.execute("SELECT count(*) FROM nueva").fetchone()[0]
    desconocidas = [c for c in a.no_samples if c not in nuevas and c not in existente]
    if desconocidas:
        salir(6, "SAMPLES_COLUMN_NOT_FOUND", str(desconocidas))
    if [c for c in clave if c not in nuevas]:
        salir(6, "KEY_COLUMN_NOT_FOUND")
    if clave and a.mode != "append":
        lista_clave = ", ".join(f'"{c}"' for c in clave)
        nulos = " OR ".join(f'"{c}" IS NULL' for c in clave)
        if con.execute(f"SELECT count(*) FROM nueva WHERE {nulos}").fetchone()[0]:
            salir(6, "KEY_HAS_NULLS")
        if con.execute(f"SELECT count(*) FROM (SELECT DISTINCT {lista_clave} FROM nueva)").fetchone()[0] != recibidas:
            salir(6, "KEY_HAS_DUPLICATES")
    if a.mode == "upsert" and (faltan := [c for c in existente if c not in nuevas]):
        salir(6, "COLUMNS_MISSING", str(faltan))
    tipos = {c: ampliar(c, existente.get(c, t), t) for c, t in nuevas.items()}

    insertadas, actualizadas = recibidas, 0
    if not recibidas and a.mode == "replace" and total:
        salir(6, "EMPTY_LOAD")
    if a.mode == "replace" or not existente:
        seleccion = ", ".join(f'"{c}"::{t} AS "{c}"' for c, t in tipos.items())
        con.execute(f"CREATE OR REPLACE TABLE {tabla} AS SELECT {seleccion} FROM nueva")
    else:
        for c, t in tipos.items():
            if c not in existente:
                con.execute(f'ALTER TABLE {tabla} ADD COLUMN "{c}" {t}')
            elif existente[c] != t:
                con.execute(f'ALTER TABLE {tabla} ALTER "{c}" TYPE {t}')
        if a.mode == "upsert":
            cruce = " AND ".join(f't."{c}" = n."{c}"' for c in clave)
            actualizadas = con.execute(f"SELECT count(*) FROM {tabla} t JOIN nueva n ON {cruce}").fetchone()[0]
            con.execute(f"DELETE FROM {tabla} t USING nueva n WHERE {cruce}")
            insertadas -= actualizadas
        con.execute(f"INSERT INTO {tabla} BY NAME SELECT * FROM nueva")

    total = con.execute(f"SELECT count(*) FROM {tabla}").fetchone()[0]
    g["clave"] = clave
    g["hashes"] = hashes if a.mode == "replace" else g["hashes"] + hashes
    g["ultima"] = [a.mode, sorted(clave), sorted(hashes), total]
    return terminar(con, tabla, g, a, "COMPLETED", total, recibidas, insertadas, actualizadas)


def terminar(con, tabla, g, a, estado, total, recibidas, insertadas, actualizadas):
    con.execute("INSERT OR REPLACE INTO main._cargas VALUES (?, ?)", [tabla, json.dumps(g)])
    return {
        "status": estado,
        "table": tabla,
        "mode": a.mode,
        "key": g["clave"],
        "samplesExcluded": g["sin_muestras"],
        "result": {
            "rowsReceived": recibidas,
            "rowsInserted": insertadas,
            "rowsUpdated": actualizadas,
            "rowsTotal": total,
        },
    }


def columnas(con, tabla):
    return {f[0]: f[1] for f in con.execute(f"DESCRIBE {tabla}").fetchall()}


def ampliar(columna, a, b):
    """El menor tipo que contiene los dos, como en el apartado 2.3 del contrato."""
    if a == b:
        return a

    def cifras(t):
        if t == "BIGINT":
            return 19, 0
        m = re.fullmatch(r"DECIMAL\((\d+),(\d+)\)", t)
        return (int(m[1]) - int(m[2]), int(m[2])) if m else None

    x, y = cifras(a), cifras(b)
    if not x or not y:
        salir(6, "INCOMPATIBLE_TYPE", f"{columna}: {a} y {b}")
    enteras, escala = max(x[0], y[0]), max(x[1], y[1])
    if enteras + escala > 38:
        salir(6, "INCOMPATIBLE_TYPE", f"{columna}: {a} y {b} necesitan más de 38 cifras")
    if (enteras, escala) == (19, 0) and "BIGINT" in (a, b):
        return "BIGINT"
    return f"DECIMAL({enteras + escala},{escala})"


def query(argv):
    p = argparse.ArgumentParser(prog="calliope query", allow_abbrev=False)
    p.add_argument("sql")
    p.add_argument("--json", action="store_true")
    a = p.parse_args(argv)
    con = duckdb.connect(os.environ["SIMULADO_DB"], read_only=True)
    try:
        r = con.execute(a.sql)
    except duckdb.Error as e:
        salir(1, "QUERY", str(e))
    nombres = [d[0] for d in r.description]
    filas = [dict(zip(nombres, f)) for f in r.fetchall()]
    print(json.dumps({"ok": True, "data": filas}, ensure_ascii=False, default=str))


if __name__ == "__main__":
    if os.environ.get("SIMULADO_LLAMADAS"):
        with open(os.environ["SIMULADO_LLAMADAS"], "a") as f:
            f.write(json.dumps({"argv": sys.argv[1:], "entorno": sorted(os.environ)}) + "\n")
    try:
        if sys.argv[1:3] == ["data", "push"]:
            push(sys.argv[3:])
        elif sys.argv[1:2] == ["query"]:
            query(sys.argv[2:])
        else:
            salir(2, "USAGE", f"orden desconocida: {sys.argv[1:]}")
    except Rechazo as r:
        print(json.dumps({"ok": False, "error": {"code": r.error, "message": r.mensaje}}), file=sys.stderr)
        sys.exit(r.codigo)
