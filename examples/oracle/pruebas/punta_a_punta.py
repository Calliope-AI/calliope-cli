#!/usr/bin/env python3
"""Prueba de punta a punta: Oracle → plantilla → «calliope data push» → consulta en Calliope.

Con el Calliope simulado (no necesita nada más que Oracle):

    pruebas/oracle.sh arrancar
    python pruebas/punta_a_punta.py

Con el CLI y el backend reales, en una organización de pruebas:

    export CALLIOPE_BASE_URL=http://localhost:8080 CALLIOPE_API_KEY=… CALLIOPE_ORG=…
    python pruebas/punta_a_punta.py --real /ruta/a/calliope [--preguntar]

Cada ejecución usa un data source nuevo (e2e_<fecha>), así que no choca con las anteriores y hay
que borrarlo a mano en Calliope. --preguntar hace además las 10 preguntas de preguntas.toml y deja
las respuestas junto al resultado de Oracle, para compararlas a ojo. Consume créditos.
"""

import argparse
import json
import os
import subprocess
import sys
import time
import tomllib
from pathlib import Path

import comun

sys.path.insert(0, str(comun.PLANTILLA))
from plantilla.configuracion import normalizar  # noqa: E402


class Prueba:
    def __init__(self, args):
        self.real = args.real
        sello = time.strftime("%Y%m%d_%H%M%S")
        self.carpeta = comun.PLANTILLA / "resultados" / sello
        self.carpeta.mkdir(parents=True)
        self.entorno = {**os.environ, **comun.ENTORNO_LECTOR}
        self.entorno.pop("ORIGEN_URL", None)
        self.entorno.pop("SIMULADO_FALLO", None)
        if self.real:
            self.calliope = [str(Path(self.real).resolve())]
        else:
            lanzador = self.carpeta / "calliope"
            lanzador.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{comun.PRUEBAS}/calliope_simulado.py" "$@"\n')
            lanzador.chmod(0o755)
            self.calliope = [str(lanzador)]
            self.entorno["SIMULADO_DB"] = str(self.carpeta / "calliope.duckdb")
        self.entorno["CALLIOPE_BIN"] = self.calliope[0]
        # Un «calliope» que falla sin llegar a Calliope: simula un corte antes de subir.
        self.roto = self.carpeta / "calliope-roto"
        self.roto.write_text("#!/bin/sh\necho 'fallo simulado' >&2\nexit 1\n")
        self.roto.chmod(0o755)

        texto = (comun.PRUEBAS / "tablas.pruebas.toml").read_text(encoding="utf-8")
        self.config = self.carpeta / "tablas.toml"
        self.config.write_text(texto.replace('"plantilla_pruebas"', f'"e2e_{sello}"'), encoding="utf-8")
        self.tablas = tomllib.loads(texto)["tablas"]
        self.nombre_sql: dict[str, str] = {}
        self.fallos = 0

    def cargar(self, *args, **entorno) -> int:
        r = subprocess.run(
            [sys.executable, str(comun.PLANTILLA / "cargar.py"), "--config", str(self.config), *args],
            env={**self.entorno, **entorno}, stdout=subprocess.PIPE, text=True,
        )
        with (self.carpeta / "salida.log").open("a", encoding="utf-8") as f:
            f.write(f"\n$ cargar.py {' '.join(args)} → {r.returncode}\n{r.stdout}")
        # El nombre de la tabla en SQL lo decide Calliope: se toma de su respuesta.
        for carga in documentos_json(r.stdout):
            tabla = (carga.get("data") or {}).get("table")
            if tabla:
                self.nombre_sql[normalizar(tabla.split(".")[-1]).replace("_", "")] = tabla
        return r.returncode

    def sql(self, destino: str) -> str:
        return self.nombre_sql[destino.replace("_", "")]

    def consultar(self, sql: str) -> list[dict]:
        r = subprocess.run([*self.calliope, "query", sql, "--json"], env=self.entorno, capture_output=True, text=True)
        if r.returncode:
            raise RuntimeError(f"calliope query ha salido con {r.returncode}: {r.stdout}{r.stderr}")
        return json.loads(r.stdout).get("data") or []

    def comprobar(self, que: str, correcto: bool, detalle="") -> None:
        print(f"{'  bien' if correcto else '  MAL '}  {que}" + (f"\n         {detalle}" if not correcto and detalle else ""))
        self.fallos += not correcto

    def comparar_todo(self, con) -> None:
        for t in self.tablas:
            destino = normalizar(t["origen"].split(".")[1])
            fuera = t.get("no_extraer", [])
            columnas = [(c, x) for c, x in comun.columnas_oracle(con, t["origen"]) if comun.familia(x) and c not in fuera]
            try:
                en_oracle = comun.control_oracle(con, t["origen"], columnas)
                en_calliope = comun.control_duckdb(self.consultar, self.sql(destino), columnas)
            except (KeyError, RuntimeError) as e:
                self.comprobar(t["origen"], False, repr(e))
                continue
            distintas = {k: (v, en_calliope.get(k)) for k, v in en_oracle.items() if v != en_calliope.get(k)}
            self.comprobar(f"{t['origen']}: {en_oracle['filas']} filas, {len(en_oracle)} controles", not distintas, distintas)

    def valor(self, sql: str):
        filas = self.consultar(sql)
        return str(next(iter(filas[0].values()))) if filas else None


def documentos_json(texto: str):
    lector, i = json.JSONDecoder(), 0
    while (i := texto.find("{", i)) >= 0:
        try:
            doc, i = lector.raw_decode(texto, i)
            yield doc
        except json.JSONDecodeError:
            i += 1


def main() -> int:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--real", metavar="CALLIOPE", help="binario real; sin esto se usa el simulado")
    p.add_argument("--preguntar", action="store_true", help="hace las 10 preguntas con «calliope ask»")
    args = p.parse_args()
    if args.real:
        faltan = [v for v in ("CALLIOPE_BASE_URL", "CALLIOPE_API_KEY", "CALLIOPE_ORG") if not os.environ.get(v)]
        if faltan:  # sin CALLIOPE_BASE_URL, el CLI hablaría con producción
            p.error(f"con --real hay que definir {', '.join(faltan)}")
    elif args.preguntar:
        p.error("--preguntar necesita --real")

    con = comun.admin()
    comun.crear_lab(con)
    e = Prueba(args)
    print(f"Calliope: {args.real or 'SIMULADO'} · resultados en {e.carpeta}")

    print("\n1. Primera carga, completa")
    e.comprobar("termina con 0", e.cargar("--completa") == 0)
    e.comparar_todo(con)
    clientes = e.sql("clientes")
    descritas = {str(f.get("column_name")).lower() for f in e.consultar(f"DESCRIBE {clientes}")}
    e.comprobar("DNI no existe en Calliope; NOMBRE sí", "dni" not in descritas and "nombre" in descritas, descritas)

    print("\n2. Segunda ejecución sin cambios")
    e.comprobar("termina con 0", e.cargar() == 0)
    e.comparar_todo(con)

    print("\n3. Una fila modificada, una nueva y dos borradas")
    comun.ejecutar(
        con,
        "UPDATE lab.clientes SET saldo = 7.77, modificado = SYSDATE WHERE id = 10",
        "INSERT INTO lab.clientes (id, nombre, modificado) VALUES (201, 'Ñoño Nuevo', SYSDATE)",
        "DELETE FROM lab.clientes WHERE id = 200",
        "DELETE FROM lab.tarifas WHERE id = 3",
    )
    e.comprobar("termina con 0", e.cargar() == 0)
    saldo = f"SELECT CAST(CAST(saldo AS DECIMAL(12,2)) AS VARCHAR) AS v FROM {clientes} WHERE id = 10"
    e.comprobar("la modificada aparece actualizada", e.valor(saldo) == "7.77")
    e.comprobar("la nueva aparece", e.valor(f"SELECT nombre AS v FROM {clientes} WHERE id = 201") == "Ñoño Nuevo")
    e.comprobar("la borrada desaparece con replace", e.valor(f"SELECT count(*) AS n FROM {e.sql('tarifas')}") == "2")
    borrada = f"SELECT count(*) AS n FROM {clientes} WHERE id = 200"
    e.comprobar("la borrada sigue con upsert (es lo esperado)", e.valor(borrada) == "1")

    print("\n4. Un corte al subir")
    comun.ejecutar(con, "UPDATE lab.clientes SET saldo = 8.88, modificado = SYSDATE WHERE id = 10")
    e.comprobar("termina con 1", e.cargar("clientes", CALLIOPE_BIN=str(e.roto)) == 1)
    e.comprobar("Calliope sigue como estaba", e.valor(saldo) == "7.77")
    e.comprobar("la siguiente ejecución termina con 0", e.cargar("clientes") == 0)
    e.comprobar("y trae la fila que faltaba", e.valor(saldo) == "8.88")

    print("\n5. Columnas ampliadas en Oracle")
    comun.ejecutar(
        con,
        "ALTER TABLE lab.clientes MODIFY (nombre VARCHAR2(200 CHAR), saldo NUMBER(12,4), hijos NUMBER(12,2))",
        "UPDATE lab.clientes SET saldo = 1.2345, hijos = 1.5, modificado = SYSDATE WHERE id = 10",
    )
    e.comprobar("termina con 0", e.cargar("clientes") == 0)
    e.comprobar("el entero admite decimales", e.valor(f"SELECT CAST(hijos = 1.5 AS VARCHAR) AS v FROM {clientes} WHERE id = 10") == "true")

    print("\n6. Carga completa periódica")
    e.comprobar("termina con 0", e.cargar("--completa") == 0)
    e.comprobar("la fila borrada desaparece", e.valor(borrada) == "0")
    e.comparar_todo(con)

    if args.preguntar:
        print("\n7. Preguntas")
        esperados = json.loads((comun.PRUEBAS / "preguntas.resultados.json").read_text(encoding="utf-8"))
        with (e.carpeta / "respuestas.md").open("w", encoding="utf-8") as f:
            for i, q in enumerate(esperados, 1):
                r = subprocess.run([*e.calliope, "ask", q["pregunta"], "--json"], env=e.entorno, capture_output=True, text=True)
                f.write(f"## {i}. {q['pregunta']}\n\nOracle:\n\n```json\n{json.dumps(q['resultado'], ensure_ascii=False, indent=1)}\n```\n\n")
                f.write(f"Calliope (salida {r.returncode}):\n\n```json\n{r.stdout}{r.stderr}\n```\n\n")
                print(f"  {i}. {q['pregunta']} (salida {r.returncode})")
        print(f"  Compara a mano las respuestas en {e.carpeta / 'respuestas.md'}")

    print(f"\n{'TODO BIEN' if not e.fallos else f'{e.fallos} COMPROBACIONES MAL'}")
    return 1 if e.fallos else 0


if __name__ == "__main__":
    sys.exit(main())
