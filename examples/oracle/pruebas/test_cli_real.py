"""La plantilla con el binario real de «calliope» y un backend simulado.

    CALLIOPE_REAL=/ruta/a/calliope python -m pytest pruebas/test_cli_real.py
"""

import os
import subprocess
import sys

import comun
import pytest
from test_oracle import CLIENTES, MOVIMIENTOS, TARIFAS, restos

REAL = os.environ.get("CALLIOPE_REAL")
pytestmark = pytest.mark.skipif(not REAL, reason="falta CALLIOPE_REAL con la ruta del binario")


@pytest.fixture
def real(banco, lab, monkeypatch, tmp_path):
    from backend_simulado import CLAVE, ORG, Backend

    backend = Backend(tmp_path)
    for k, v in {
        "CALLIOPE_BIN": os.path.abspath(REAL),
        "CALLIOPE_BASE_URL": backend.url,
        "CALLIOPE_API_KEY": CLAVE,
        "CALLIOPE_ORG": ORG["name"],
        "HOME": str(tmp_path),  # sin la configuración ni las credenciales de quien lanza la prueba
        "XDG_CONFIG_HOME": str(tmp_path / "config"),
    }.items():
        monkeypatch.setenv(k, v)
    banco.db = backend.db
    banco.backend = backend
    yield banco
    backend.cerrar()


def test_punta_a_punta(real):
    r = subprocess.run(
        [sys.executable, str(comun.PRUEBAS / "punta_a_punta.py"), "--real", os.path.abspath(REAL)],
        capture_output=True, text=True,
    )
    assert r.returncode == 0, r.stdout + r.stderr
    assert "TODO BIEN" in r.stdout


def test_peticiones(real):
    real.configurar(CLIENTES + MOVIMIENTOS)
    assert real.lanzar("--completa") == 0
    assert real.lanzar() == 0
    assert [c["_peticion"] for c in real.backend.cargas.values()] == [
        {"table": "clientes", "datasource": "erp", "mode": "replace", "key": ["id"], "noSamples": ["email"]},
        {"table": "movimientos", "datasource": "erp", "mode": "replace", "key": []},
        {"table": "clientes", "datasource": "erp", "mode": "upsert", "key": ["id"], "noSamples": ["email"]},
        {"table": "movimientos", "datasource": "erp", "mode": "append"},
    ]
    assert restos(real) == []


def test_codigos_de_salida(real, lab, monkeypatch):
    real.configurar(TARIFAS)
    assert real.lanzar() == 0

    lab("ALTER TABLE lab.tarifas DROP CONSTRAINT tarifas_pk", "UPDATE lab.tarifas SET id = 1")
    assert real.lanzar() == 6  # FAILED: KEY_HAS_DUPLICATES
    lab("DELETE FROM lab.tarifas")
    assert real.lanzar() == 6  # FAILED: EMPTY_LOAD
    assert real.consultar("SELECT count(*) FROM erp.tarifas") == [(3,)]

    for variable, valor, codigo in (
        ("CALLIOPE_API_KEY", "otra", 3),
        ("CALLIOPE_ORG", "no-existe", 4),
        ("CALLIOPE_BIN", "/no/existe/calliope", 2),
    ):
        with monkeypatch.context() as m:
            m.setenv(variable, valor)
            assert real.lanzar() == codigo, variable


@pytest.mark.parametrize("fallo", ["atascada", "atascada+"])
def test_se_agota_el_tiempo_de_espera(real, lab, fallo):
    """Al agotarse --timeout no se sabe si la carga entró: no puede perder ni duplicar filas."""
    texto = MOVIMIENTOS.replace("[[tablas]]", 'timeout = "3s"\n[[tablas]]', 1)
    real.configurar(texto)
    assert real.lanzar("--completa") == 0
    estado = real.trabajo / "estado" / "movimientos.json"
    import json

    estado.write_text(json.dumps(json.loads(estado.read_text()) | {"marca": "2026-01-01T00:00:00"}))
    lab("INSERT INTO lab.movimientos VALUES (900001, 1, CAST(SYSDATE - 1/12 AS TIMESTAMP), 5)")
    real.backend.fallo = fallo
    assert real.lanzar() == 7
    real.backend.fallo = None
    assert real.lanzar() == 0
    assert real.consultar("SELECT count(*), count(*) FILTER (id = 900001) FROM erp.movimientos") == [(120_001, 1)]
