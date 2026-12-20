#!/usr/bin/env python3
"""Oracle a Calliope: extrae tablas a Parquet y las sube con «calliope data push».

Uso habitual, desde cron:         python cargar.py
Primera vez, y de vez en cuando:  python cargar.py --completa
"""

import argparse
import fcntl
import logging
import os
import shutil
import sys
import time
from datetime import datetime, timedelta
from pathlib import Path

import sqlalchemy as sa

from plantilla import ErrorPlantilla, configuracion, envio, origen
from plantilla.avance import Avance, Pendiente, escribir_json
from plantilla.extraccion import extraer

log = logging.getLogger("oracle-a-calliope")

# Si fallan varias tablas, se devuelve el código que antes necesita a una persona.
PRIORIDAD = (3, 4, 2, 6, 1, 5, 7)


def cargar_tabla(cfg, engine, o: origen.Origen, completa: bool, solo_extraer: bool) -> int:
    tabla, avance = o.tabla, Avance(cfg.carpeta_trabajo, o.tabla)
    es_append = tabla.modo == "append"
    marca = None if completa else avance.marca(exigir=not solo_extraer)

    if es_append and not completa and not solo_extraer and (p := avance.pendiente()):
        sobran = set(p.columnas) - {c.nombre for c in o.subidas}
        if sobran:
            raise ErrorPlantilla(
                f"{tabla.origen}: hay un envío pendiente con columnas que ya no se suben ({', '.join(sorted(sobran))}). "
                f"Lanza «--completa {tabla.destino}»."
            )
        log.info("%s: se repite el envío anterior, que no llegó a confirmarse.", tabla.destino)
        p.dudoso = True
        if codigo := _enviar_append(cfg, o, avance, p):
            return codigo
        marca = avance.marca(exigir=not solo_extraer)

    desde = hasta = ahora = None
    margen = timedelta(minutes=cfg.margen_minutos)
    if tabla.columna_fecha:
        ahora = origen.ahora(engine, o)
    if es_append:
        if n := origen.filas_sin_fecha(engine, o):
            raise ErrorPlantilla(f"{tabla.origen}: {n} filas sin {tabla.columna_fecha}. Con append no se enviarían nunca.", 6)
        desde = marca
        hasta = max(ahora - margen, marca or ahora - margen)  # el reloj puede retroceder
    elif marca:
        desde = marca - margen

    carpeta = cfg.carpeta_trabajo / "cargas" / tabla.destino
    extraccion = extraer(engine, o, carpeta, desde, hasta)
    log.info("%s: %d filas extraídas%s.", tabla.destino, extraccion.filas, f" desde {desde}" if desde else "")
    if solo_extraer:
        log.info("%s: ficheros en %s. No se sube nada ni se guarda el avance.", tabla.destino, carpeta)
        return 0

    modo = "replace" if completa else tabla.modo
    if es_append:
        destino = cfg.carpeta_trabajo / "pendientes" / f"{tabla.destino}-{time.time_ns()}"
        destino.parent.mkdir(exist_ok=True)
        carpeta.rename(destino)
        anterior = avance.pendiente()
        p = Pendiente(str(destino), modo, hasta.isoformat(), [c.nombre for c in o.subidas], dudoso=anterior is not None)
        return _enviar_append(cfg, o, avance, p)

    try:
        codigo = envio.enviar(envio.orden(cfg, o, carpeta, modo, completa))
    finally:
        shutil.rmtree(carpeta)  # no se dejan datos del cliente en disco
    if codigo == 0:
        if extraccion.fecha_maxima:  # una fecha futura no debe ocultar los cambios siguientes
            nueva = min(extraccion.fecha_maxima, ahora)
            marca = max(nueva, marca) if marca else nueva
        avance.confirmar(marca)
    return codigo


def _enviar_append(cfg, o, avance: Avance, p: Pendiente) -> int:
    avance.guardar_pendiente(p)  # antes de enviar: si el proceso muere, queda constancia
    codigo = envio.enviar(envio.orden(cfg, o, Path(p.carpeta), p.modo, completa=p.modo == "replace"))
    if codigo == 0:
        avance.confirmar(datetime.fromisoformat(p.marca))
        avance.olvidar_pendiente()
    elif codigo in envio.RECHAZADA and not p.dudoso:
        avance.olvidar_pendiente()  # seguro que no entró: se vuelve a extraer la próxima vez
    else:
        p.dudoso = True
        avance.guardar_pendiente(p)
    return codigo


def mostrar(o: origen.Origen) -> None:
    t = o.tabla
    print(f"\n{t.origen} → {t.destino} ({t.modo})")
    sin_ejemplos = set(o.nombres(t.subir_sin_ejemplos))
    for c in o.columnas:
        if c.motivo == origen.NO_EXTRAER:
            destino = "NO SE EXTRAE"
        elif c.motivo:
            destino = f"no se sube: {c.motivo}"
        else:
            destino = f"{c.nombre}  {c.tipo}" + ("  (sin ejemplos)" if c.nombre in sin_ejemplos else "")
        print(f"  {c.origen.upper():30} {c.tipo_origen:32} {destino}")


def ejecutar(args) -> int:
    cfg = configuracion.leer(args.config.resolve())
    desconocidas = set(args.tablas) - {t.destino for t in cfg.tablas}
    if desconocidas:
        raise ErrorPlantilla(f"No están en la configuración: {', '.join(sorted(desconocidas))}.")
    cfg.carpeta_trabajo.mkdir(parents=True, exist_ok=True)

    with (cfg.carpeta_trabajo / ".bloqueo").open("w") as bloqueo:
        try:
            fcntl.flock(bloqueo, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise ErrorPlantilla("Ya hay otra ejecución en marcha con esta carpeta de trabajo.", 1) from None

        engine = origen.conectar()
        try:
            with engine.connect():
                pass
        except sa.exc.DBAPIError as e:
            raise ErrorPlantilla(f"No se puede conectar con la base de datos: {e.orig}", 1) from None

        codigos, examinadas = [], []
        for tabla in cfg.tablas:
            if args.tablas and tabla.destino not in args.tablas:
                continue
            try:
                o = origen.examinar(engine, tabla)
                examinadas.append(o)
                for aviso in o.avisos:
                    log.warning("%s: %s", tabla.destino, aviso)
                if args.comprobar:
                    mostrar(o)
                    continue
                codigo = cargar_tabla(cfg, engine, o, args.completa, args.solo_extraer)
                if codigo:
                    log.error("%s: «calliope data push» ha terminado con código %d.", tabla.destino, codigo)
            except ErrorPlantilla as e:
                log.error("%s", e)
                codigo = e.codigo
            except sa.exc.DBAPIError as e:
                log.error("%s: la base de datos ha devuelto un error: %s", tabla.destino, e.orig)
                codigo = 1
            codigos.append(codigo)
            if codigo in (3, 4):
                log.error("Se detiene aquí: las demás tablas fallarían igual.")
                break

        if not args.tablas and examinadas:
            escribir_json(cfg.carpeta_trabajo / "metadatos.json", origen.metadatos(engine, examinadas))
        engine.dispose()
    return next((c for c in PRIORIDAD if c in codigos), 0)


def main(argv=None) -> int:
    os.umask(0o077)  # los Parquet pueden llevar datos personales
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("tablas", nargs="*", help="solo estas tablas (nombre en Calliope); por defecto, todas")
    parser.add_argument("--config", type=Path, default=Path(__file__).parent / "tablas.toml")
    grupo = parser.add_mutually_exclusive_group()
    grupo.add_argument("--completa", action="store_true", help="envía las tablas enteras y sustituye las de Calliope")
    grupo.add_argument("--solo-extraer", action="store_true", help="genera los Parquet y no sube nada")
    grupo.add_argument("--comprobar", action="store_true", help="muestra qué se subiría y con qué tipos, sin extraer")
    args = parser.parse_args(argv)
    logging.basicConfig(level=logging.WARNING, format="%(asctime)s %(levelname)s %(message)s")
    log.setLevel(logging.INFO)
    try:
        return ejecutar(args)
    except ErrorPlantilla as e:
        log.error("%s", e)
        return e.codigo


if __name__ == "__main__":
    sys.exit(main())
