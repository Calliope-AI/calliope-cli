"""Pruebas sin base de datos."""

import sqlalchemy as sa
from sqlalchemy.dialects import oracle

import pytest
from plantilla import ErrorPlantilla, configuracion
from plantilla.configuracion import normalizar
from plantilla.origen import tipo_de

UPSERT = '[[tablas]]\norigen = "A.T"\nmodo = "upsert"\nclave = ["ID"]\ncolumna_fecha = "F"\n'


def test_configuracion_correcta(banco):
    cfg = configuracion.leer(banco.configurar(UPSERT + 'no_extraer = ["DNI"]\nsubir_sin_ejemplos = ["EMAIL"]\n'))
    t = cfg.tablas[0]
    assert (t.destino, t.modo, t.clave, t.no_extraer, t.subir_sin_ejemplos) == ("t", "upsert", ("ID",), ("DNI",), ("EMAIL",))
    assert cfg.carpeta_trabajo == banco.trabajo.resolve()  # junto al fichero, no en el directorio actual


@pytest.mark.parametrize(
    "texto, esperado",
    [
        ("", "ninguna"),
        ('[[tablas]]\norigen = "T"\nmodo = "replace"', "ESQUEMA.TABLA"),
        ('[[tablas]]\norigen = "A.T"\nmodo = "merge"', "modo"),
        ('[[tablas]]\norigen = "A.T"\nmodo = "upsert"\ncolumna_fecha = "F"', "clave"),
        ('[[tablas]]\norigen = "A.T"\nmodo = "upsert"\nclave = ["ID"]', "columna_fecha"),
        ('[[tablas]]\norigen = "A.T"\nmodo = "append"', "columna_fecha"),
        ('[[tablas]]\norigen = "A.T"\nmodo = "append"\nclave = ["ID"]\ncolumna_fecha = "F"', "append no admite"),
        ('[[tablas]]\norigen = "A.T"\nmodo = "replace"\ncolumna_fecha = "F"', "replace"),
        (UPSERT + 'no_extraer = ["id"]', "no pueden estar"),
        (UPSERT + 'no_extraer = ["f"]', "no pueden estar"),
        (UPSERT + 'no_extraer = ["DNI"]\nsubir_sin_ejemplos = ["dni"]', "elige una"),
        (UPSERT + 'no_extrae = ["DNI"]', "desconocidas"),
        (UPSERT + 'no_extraer = "DNI"', "lista"),
        (UPSERT + 'password = "x"', "desconocidas"),
        (UPSERT + 'destino = "Mis Facturas"', "destino"),
        (UPSERT + 'tipos = { X = "number" }', "no válido"),
        (UPSERT + 'tipos = { X = "decimal(40,2)" }', "38"),
        (UPSERT + UPSERT, "Dos tablas"),
    ],
)
def test_configuracion_incorrecta(banco, texto, esperado):
    with pytest.raises(ErrorPlantilla, match=esperado) as e:
        configuracion.leer(banco.configurar(texto))
    assert e.value.codigo == 2


def test_nombres():
    assert [normalizar(n) for n in ("ID_FACTURA", "AÑO_ALTA", "Última Ópera", "IMP€")] == [
        "id_factura", "ano_alta", "ultima_opera", "imp",
    ]


@pytest.mark.parametrize(
    "declarado, tipo",
    [
        (oracle.NUMBER(), "decimal(28,6)"),
        (oracle.NUMBER(10, 2), "decimal(28,6)"),
        (oracle.NUMBER(12, 4), "decimal(28,6)"),
        (oracle.NUMBER(30, 2), "decimal(34,6)"),
        (oracle.NUMBER(20, 8), "decimal(30,8)"),
        (oracle.NUMBER(38, 2), "decimal(38,6)"),
        (oracle.NUMBER(38, 38), "decimal(38,38)"),
        (oracle.NUMBER(38, 0), "entero"),
        (oracle.NUMBER(5, -2), "entero"),
        (sa.INTEGER(), "entero"),
        (oracle.FLOAT(), "double"),
        (oracle.BINARY_DOUBLE(), "double"),
        (oracle.DATE(), "fecha_hora"),
        (oracle.TIMESTAMP(), "fecha_hora"),
        (oracle.TIMESTAMP(timezone=True), "fecha_hora_utc"),
        (oracle.TIMESTAMP(local_timezone=True), "fecha_hora_utc"),
        (sa.VARCHAR(20), "texto"),
        (sa.CLOB(), "texto"),
        (oracle.RAW(16), "texto"),
        (sa.BLOB(), None),
        (oracle.INTERVAL(), None),
        (sa.types.NullType(), None),
    ],
)
def test_criterio_de_tipos(declarado, tipo):
    assert tipo_de(declarado) == tipo
