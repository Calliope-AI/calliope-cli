"""Lee y valida tablas.toml. Las credenciales no van aquí: solo en variables de entorno."""

import re
import tomllib
import unicodedata
from dataclasses import dataclass, field
from pathlib import Path

from . import ErrorPlantilla

MODOS = ("append", "upsert", "replace")
NOMBRE_TABLA = re.compile(r"[a-z][a-z0-9_]{0,99}")
TIPO = re.compile(r"entero|double|decimal\((\d+),(\d+)\)")


def normalizar(nombre: str) -> str:
    """Nombre que tendrá en Calliope: minúsculas, sin acentos y solo letras, números y «_»."""
    sin_acentos = unicodedata.normalize("NFKD", nombre).encode("ascii", "ignore").decode()
    return re.sub(r"[^a-z0-9_]", "_", sin_acentos.lower())


@dataclass(frozen=True)
class Tabla:
    origen: str
    destino: str
    modo: str
    clave: tuple[str, ...] = ()
    columna_fecha: str | None = None
    no_extraer: tuple[str, ...] = ()
    subir_sin_ejemplos: tuple[str, ...] = ()
    tipos: dict[str, str] = field(default_factory=dict)


@dataclass(frozen=True)
class Configuracion:
    tablas: tuple[Tabla, ...]
    carpeta_trabajo: Path
    datasource: str | None = None
    margen_minutos: int = 70
    timeout: str | None = None


def leer(ruta: Path) -> Configuracion:
    try:
        datos = tomllib.loads(ruta.read_text(encoding="utf-8"))
    except FileNotFoundError:
        raise ErrorPlantilla(f"No existe {ruta}. Copia tablas.ejemplo.toml y adáptalo.") from None
    except (tomllib.TOMLDecodeError, UnicodeDecodeError) as e:
        raise ErrorPlantilla(f"{ruta} no es un TOML válido: {e}") from None

    _sin_desconocidos(datos, {"general", "tablas"}, "el fichero")
    general = datos.get("general", {})
    _sin_desconocidos(
        general, {"carpeta_trabajo", "datasource", "margen_minutos", "timeout"}, "[general]"
    )
    margen = general.get("margen_minutos", 70)
    if type(margen) is not int or margen < 0:
        raise ErrorPlantilla("[general]: margen_minutos debe ser un entero igual o mayor que 0.")

    tablas = tuple(_tabla(t) for t in datos.get("tablas", []))
    if not tablas:
        raise ErrorPlantilla("No hay ninguna [[tablas]] configurada.")
    destinos = [t.destino for t in tablas]
    for destino in destinos:
        if destinos.count(destino) > 1:
            raise ErrorPlantilla(f"Dos tablas van a «{destino}». Pon un «destino» distinto a cada una.")

    return Configuracion(
        tablas=tablas,
        # Relativa al fichero, no al directorio actual: cron arranca en otro sitio.
        carpeta_trabajo=(ruta.parent / general.get("carpeta_trabajo", "trabajo")).resolve(),
        datasource=general.get("datasource"),
        margen_minutos=margen,
        timeout=general.get("timeout"),
    )


def _tabla(datos: dict) -> Tabla:
    origen = datos.get("origen")
    if not isinstance(origen, str) or origen.count(".") != 1 or not all(origen.split(".")):
        raise ErrorPlantilla(f"Cada tabla necesita origen = \"ESQUEMA.TABLA\" (hay: {origen!r}).")
    _sin_desconocidos(datos, set(Tabla.__dataclass_fields__), origen)

    for campo in ("clave", "no_extraer", "subir_sin_ejemplos"):
        valor = datos.get(campo, [])
        if not isinstance(valor, list) or not all(isinstance(v, str) and v for v in valor):
            raise ErrorPlantilla(f"{origen}: «{campo}» debe ser una lista de columnas entre corchetes.")
    tabla = Tabla(
        origen=origen,
        destino=datos.get("destino") or normalizar(origen.split(".")[1]),
        modo=datos.get("modo"),
        clave=tuple(datos.get("clave", [])),
        columna_fecha=datos.get("columna_fecha"),
        no_extraer=tuple(datos.get("no_extraer", [])),
        subir_sin_ejemplos=tuple(datos.get("subir_sin_ejemplos", [])),
        tipos=dict(datos.get("tipos", {})),
    )

    def exigir(condicion, mensaje):
        if not condicion:
            raise ErrorPlantilla(f"{origen}: {mensaje}")

    exigir(
        NOMBRE_TABLA.fullmatch(tabla.destino),
        f"«{tabla.destino}» no vale como destino: minúsculas sin acento, números y «_», "
        "empezando por letra y con 100 caracteres como mucho.",
    )
    exigir(tabla.modo in MODOS, f"«modo» debe ser uno de {', '.join(MODOS)}.")
    if tabla.modo == "append":
        exigir(not tabla.clave, "append no admite «clave». Si las filas cambian, usa upsert.")
        exigir(tabla.columna_fecha, "append necesita «columna_fecha» para no repetir filas.")
    elif tabla.modo == "upsert":
        exigir(tabla.clave, "upsert necesita «clave».")
        exigir(
            tabla.columna_fecha,
            "upsert necesita «columna_fecha» para extraer solo lo nuevo. Si la tabla no tiene "
            "una fecha de modificación fiable, usa replace.",
        )
    else:
        exigir(not tabla.columna_fecha, "replace envía la tabla entera: quita «columna_fecha».")
    for columna, tipo in tabla.tipos.items():
        partes = TIPO.fullmatch(tipo) if isinstance(tipo, str) else None
        exigir(partes, f"tipo {tipo!r} no válido en {columna}: entero, double o decimal(p,s).")
        if partes[1]:
            exigir(
                1 <= int(partes[1]) <= 38 and int(partes[2]) <= int(partes[1]),
                f"{tipo} no válido en {columna}: la precisión máxima es 38.",
            )

    def en_minusculas(nombres):
        return {n.casefold() for n in nombres}

    fuera = en_minusculas(tabla.no_extraer)
    necesarias = [*tabla.clave, *([tabla.columna_fecha] if tabla.columna_fecha else [])]
    exigir(
        not fuera & en_minusculas(necesarias),
        "la clave y la columna de fecha no pueden estar en «no_extraer».",
    )
    exigir(
        not fuera & en_minusculas(tabla.subir_sin_ejemplos),
        "una columna está en «no_extraer» y en «subir_sin_ejemplos»: elige una de las dos.",
    )
    return tabla


def _sin_desconocidos(datos: dict, admitidos: set, donde: str) -> None:
    # Estricto a propósito: un «no_extrae» mal escrito subiría la columna sin avisar.
    sobran = sorted(set(datos) - admitidos)
    if sobran:
        raise ErrorPlantilla(
            f"{donde}: opciones desconocidas: {', '.join(sobran)}. Admitidas: {', '.join(sorted(admitidos))}."
        )
