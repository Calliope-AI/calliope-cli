"""Hasta dónde se ha cargado cada tabla. Solo avanza cuando «calliope data push» termina con 0."""

import json
import os
import shutil
from dataclasses import asdict, dataclass
from datetime import datetime
from pathlib import Path

from . import ErrorPlantilla
from .configuracion import Tabla


def escribir_json(ruta: Path, datos: dict) -> None:
    """Escritura atómica: un corte deja el fichero anterior, nunca uno a medias."""
    ruta.parent.mkdir(parents=True, exist_ok=True)
    temporal = ruta.with_suffix(".tmp")
    with temporal.open("w", encoding="utf-8") as f:
        json.dump(datos, f, ensure_ascii=False, indent=2)
        f.flush()
        os.fsync(f.fileno())
    os.replace(temporal, ruta)


@dataclass
class Pendiente:
    """Envío de una tabla «append» cuyo resultado no se conoce.

    Repetir filas en append las duplicaría. Por eso se guardan los mismos ficheros: si la
    carga anterior llegó a aplicarse, Calliope los reconoce por su contenido y los omite.
    """

    carpeta: str
    modo: str
    marca: str | None
    columnas: list[str]
    dudoso: bool = False


class Avance:
    def __init__(self, trabajo: Path, tabla: Tabla):
        self.tabla = tabla
        self.estado = trabajo / "estado" / f"{tabla.destino}.json"
        self.ruta_pendiente = trabajo / "estado" / f"{tabla.destino}.pendiente.json"
        # Lo que, si cambia, hace que la marca guardada ya no signifique lo mismo.
        self.firma = {
            "origen": tabla.origen.casefold(),
            "modo": tabla.modo,
            "clave": sorted(c.casefold() for c in tabla.clave),
            "columna_fecha": tabla.columna_fecha and tabla.columna_fecha.casefold(),
        }

    def marca(self, exigir: bool = True) -> datetime | None:
        """Última fecha confirmada, o None si aún no hay ninguna carga correcta."""
        if not self.estado.exists():
            if self.tabla.modo == "append" and exigir:
                raise ErrorPlantilla(
                    f"{self.tabla.origen}: no hay ninguna carga anterior guardada. La primera vez lanza "
                    f"«--completa {self.tabla.destino}»: sustituye lo que haya en Calliope y evita duplicados."
                )
            return None
        datos = json.loads(self.estado.read_text(encoding="utf-8"))
        if self.tabla.modo != "replace" and datos["firma"] != self.firma:
            raise ErrorPlantilla(
                f"{self.tabla.origen}: ha cambiado el origen, el modo, la clave o la columna de fecha. "
                f"Lanza una vez «--completa {self.tabla.destino}» para empezar de nuevo."
            )
        return datetime.fromisoformat(datos["marca"]) if datos["marca"] else None

    def confirmar(self, marca: datetime | None) -> None:
        escribir_json(self.estado, {"firma": self.firma, "marca": marca.isoformat() if marca else None})

    # --- Solo append ---

    def pendiente(self) -> Pendiente | None:
        if not self.ruta_pendiente.exists():
            return None
        return Pendiente(**json.loads(self.ruta_pendiente.read_text(encoding="utf-8")))

    def guardar_pendiente(self, p: Pendiente) -> None:
        anterior = self.pendiente()
        escribir_json(self.ruta_pendiente, asdict(p))
        if anterior and anterior.carpeta != p.carpeta:
            shutil.rmtree(anterior.carpeta, ignore_errors=True)

    def olvidar_pendiente(self) -> None:
        if p := self.pendiente():
            self.ruta_pendiente.unlink()
            shutil.rmtree(p.carpeta, ignore_errors=True)
