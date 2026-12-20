import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).parent.parent))

import comun  # noqa: E402


class Banco:
    """Una carpeta de trabajo, un Calliope simulado y la forma de lanzar la plantilla."""

    def __init__(self, tmp: Path, monkeypatch):
        self.tmp, self.monkeypatch = tmp, monkeypatch
        self.db, self.llamadas_ = tmp / "calliope.duckdb", tmp / "llamadas.jsonl"
        self.trabajo = tmp / "trabajo"
        # El lanzador fija el Python de las pruebas, que es el que tiene duckdb.
        lanzador = tmp / "calliope"
        lanzador.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{comun.PRUEBAS}/calliope_simulado.py" "$@"\n')
        lanzador.chmod(0o755)
        monkeypatch.setenv("CALLIOPE_BIN", str(lanzador))
        monkeypatch.setenv("SIMULADO_DB", str(self.db))
        monkeypatch.setenv("SIMULADO_LLAMADAS", str(self.llamadas_))
        monkeypatch.delenv("SIMULADO_FALLO", raising=False)

    def configurar(self, texto: str) -> Path:
        ruta = self.tmp / "tablas.toml"
        ruta.write_text('[general]\ndatasource = "erp"\n' + texto, encoding="utf-8")
        return ruta

    def lanzar(self, *args: str, fallo: str = "") -> int:
        import cargar

        self.monkeypatch.setenv("SIMULADO_FALLO", fallo)
        return cargar.main(["--config", str(self.tmp / "tablas.toml"), *args])

    def consultar(self, sql: str) -> list[tuple]:
        import duckdb

        with duckdb.connect(str(self.db), read_only=True) as con:
            return con.execute(sql).fetchall()

    def llamadas(self) -> list[dict]:
        return [json.loads(x) for x in self.llamadas_.read_text().splitlines()]


@pytest.fixture
def banco(tmp_path, monkeypatch):
    return Banco(tmp_path, monkeypatch)


@pytest.fixture(scope="session")
def oracle_disponible():
    import oracledb

    try:
        con = comun.admin()
    except oracledb.Error as e:
        pytest.skip(f"sin Oracle de pruebas (pruebas/oracle.sh arrancar): {e}")
    yield con
    con.close()


@pytest.fixture
def lab(oracle_disponible, monkeypatch):
    """Esquema LAB recién creado. Devuelve una función que ejecuta SQL como administrador."""
    for k, v in comun.ENTORNO_LECTOR.items():
        monkeypatch.setenv(k, v)
    monkeypatch.delenv("ORIGEN_URL", raising=False)
    comun.crear_lab(oracle_disponible)
    return lambda *sql: comun.ejecutar(oracle_disponible, *sql)
