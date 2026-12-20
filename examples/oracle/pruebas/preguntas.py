#!/usr/bin/env python3
"""Ejecuta en Oracle las preguntas de preguntas.toml y guarda sus resultados."""

import json
import tomllib

import comun


def en_oracle(con) -> list[dict]:
    import oracledb

    preguntas = tomllib.loads((comun.PRUEBAS / "preguntas.toml").read_text(encoding="utf-8"))["preguntas"]
    for p in preguntas:
        with con.cursor() as cur:
            cur.outputtypehandler = lambda cursor, d: (
                cursor.var(oracledb.DB_TYPE_VARCHAR, 100, cursor.arraysize) if d.type_code is oracledb.DB_TYPE_NUMBER else None
            )
            cur.execute(p["sql"])
            nombres = [d[0].lower() for d in cur.description]
            p["resultado"] = [dict(zip(nombres, f)) for f in cur]
    return preguntas


if __name__ == "__main__":
    con = comun.admin()
    with con.cursor() as cur:
        cur.execute("ALTER SESSION SET NLS_NUMERIC_CHARACTERS = '.,'")
    datos = [{"pregunta": p["pregunta"], "resultado": p["resultado"]} for p in en_oracle(con)]
    ruta = comun.PRUEBAS / "preguntas.resultados.json"
    ruta.write_text(json.dumps(datos, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"{len(datos)} preguntas en {ruta}")
