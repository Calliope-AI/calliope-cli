"""Llama a «calliope data push». Contrato: docs/api/data-loads-api.md de calliope-data, apartado 8."""

import os
import subprocess
from pathlib import Path

from . import ErrorPlantilla
from .configuracion import Configuracion
from .origen import Origen

# Con estos códigos la carga no se ha aplicado. Con los demás (1, 5 y 7) no se sabe.
RECHAZADA = (2, 3, 4, 6)


def orden(cfg: Configuracion, o: Origen, carpeta: Path, modo: str, completa: bool) -> list[str]:
    args = [os.environ.get("CALLIOPE_BIN", "calliope"), "data", "push", str(carpeta)]
    args += ["--table", o.tabla.destino, "--mode", modo]
    if cfg.datasource:
        args += ["--datasource", cfg.datasource]
    if o.tabla.clave:
        args += ["--key", ",".join(o.nombres(o.tabla.clave))]
    elif completa:  # olvida una clave anterior, que impediría usar append después
        args += ["--key", ""]
    if o.tabla.subir_sin_ejemplos:
        args += ["--no-samples", ",".join(o.nombres(o.tabla.subir_sin_ejemplos))]
    if cfg.timeout:
        args += ["--timeout", cfg.timeout]
    return args


def enviar(args: list[str]) -> int:
    # «calliope» no necesita las credenciales de la base de datos.
    entorno = {k: v for k, v in os.environ.items() if not k.startswith(("ORACLE_", "ORIGEN_"))}
    try:
        codigo = subprocess.run(args, env=entorno, stdin=subprocess.DEVNULL).returncode
    except OSError as e:
        raise ErrorPlantilla(f"No se puede ejecutar «{args[0]}»: {e.strerror}. ¿Está en el PATH?") from None
    return codigo if 0 <= codigo <= 7 else 1
