"""Pruebas contra el Oracle de pruebas/oracle.sh, con un «calliope» simulado."""

import json
import shutil
from collections import Counter

import pyarrow.parquet as pq

import comun
import pytest
from plantilla import configuracion
from plantilla.configuracion import normalizar

CLIENTES = """
[[tablas]]
origen = "LAB.CLIENTES"
modo = "upsert"
clave = ["ID"]
columna_fecha = "MODIFICADO"
no_extraer = ["DNI"]
subir_sin_ejemplos = ["EMAIL"]
"""
MOVIMIENTOS = '[[tablas]]\norigen = "LAB.MOVIMIENTOS"\nmodo = "append"\ncolumna_fecha = "FECHA"\n'
TARIFAS = '[[tablas]]\norigen = "LAB.TARIFAS"\nmodo = "replace"\nclave = ["ID"]\n'
TIPOS = '[[tablas]]\norigen = "LAB.TIPOS"\nmodo = "replace"\n'


def parquets(banco, destino):
    return sorted((banco.trabajo / "cargas" / destino).glob("*"))


def esquema(banco, destino):
    return {f.name: str(f.type) for f in pq.read_schema(parquets(banco, destino)[0])}


def restos(banco):
    """Ficheros con datos que queden en la carpeta de trabajo."""
    return [f for f in banco.trabajo.rglob("*") if f.is_file() and f.suffix == ".parquet"]


# --- Fidelidad ---------------------------------------------------------------------------------


def test_todas_las_tablas_coinciden_fila_a_fila(banco, lab, oracle_disponible, monkeypatch):
    """Cada valor de cada Parquet, contra Oracle leído por otro camino."""
    monkeypatch.setenv("DATA_WRITER__FILE_MAX_BYTES", str(300_000))  # obliga a partir en varios ficheros
    shutil.copy(comun.PRUEBAS / "tablas.pruebas.toml", banco.tmp / "tablas.toml")
    assert banco.lanzar("--solo-extraer") == 0

    total = 0
    for t in configuracion.leer(banco.tmp / "tablas.toml").tablas:
        columnas = [
            (c, tipo) for c, tipo in comun.columnas_oracle(oracle_disponible, t.origen)
            if comun.familia(tipo) and c not in t.no_extraer
        ]
        tabla = pq.read_table(parquets(banco, t.destino))
        assert tabla.column_names == [normalizar(c) for c, _ in columnas], t.origen
        en_parquet = Counter(
            zip(*([comun.canonico(v, comun.familia(tipo)) for v in tabla[normalizar(c)].to_pylist()] for c, tipo in columnas))
        )
        en_oracle = Counter(comun.filas_oracle(oracle_disponible, t.origen, columnas))
        assert en_parquet == en_oracle, t.origen
        assert en_oracle, f"{t.origen} no tiene filas: no prueba nada"
        total += tabla.num_rows
    assert total > 120_000
    assert len(parquets(banco, "movimientos")) > 1, "la tabla grande debía salir en varios ficheros"


def test_casos_dificiles(banco, lab):
    banco.configurar(CLIENTES + TARIFAS + TIPOS)
    assert banco.lanzar("--completa") == 0
    nombre, saldo = banco.consultar("SELECT nombre, saldo FROM erp.clientes WHERE id = 1")[0]
    assert nombre == "Íñigo Muñoz Güell · Ça va? «€» 漢字 😀"
    assert str(saldo) == "-99999999.990000"
    assert str(banco.consultar("SELECT importe FROM erp.tarifas WHERE id = 1")[0][0]) == "12345678901234567890123456789012.123456"
    fila = dict(zip(("dia", "zona", "relleno", "guid"), banco.consultar(
        "SELECT strftime(dia, '%Y-%m-%d %H:%M:%S'), strftime(con_zona AT TIME ZONE 'UTC', '%Y-%m-%d %H:%M:%S'), relleno, guid FROM erp.tipos WHERE id = 1")[0]))
    assert fila == {"dia": "2024-02-29 13:14:15", "zona": "2024-01-01 22:04:05", "relleno": "ab", "guid": "00FF"}


def test_columna_no_extraida_no_sale_de_oracle(banco, lab, oracle_disponible, caplog):
    banco.configurar(CLIENTES)
    assert banco.lanzar("--solo-extraer") == 0
    for f in parquets(banco, "clientes"):
        assert "dni" not in pq.read_schema(f).names
        assert b"SECRETO" not in f.read_bytes()
        assert "SECRETO" not in str(pq.read_table(f).to_pylist())  # también descomprimido
    with oracle_disponible.cursor() as cur:  # ni siquiera está en la consulta
        cur.execute("SELECT sql_text FROM v$sql WHERE UPPER(sql_text) LIKE 'SELECT%LAB.CLIENTES%' AND parsing_schema_name = 'LECTOR'")
        consultas = [f[0].upper() for f in cur]
    assert consultas and not any("DNI" in c for c in consultas)
    assert any("FOTO (BLOB) no se sube" in m for m in caplog.messages)


# --- Cargas sucesivas --------------------------------------------------------------------------


def test_dos_ejecuciones_sin_cambios(banco, lab):
    banco.configurar(CLIENTES + MOVIMIENTOS + TARIFAS)
    consulta = "SELECT (SELECT count(*) FROM erp.clientes), (SELECT count(*) FROM erp.movimientos), (SELECT count(*) FROM erp.tarifas)"
    assert banco.lanzar("--completa") == 0
    for _ in range(2):
        assert banco.lanzar() == 0
        assert banco.consultar(consulta) == [(200, 120_000, 3)]
    assert restos(banco) == []


def test_fila_modificada_nueva_y_borrada(banco, lab):
    banco.configurar(CLIENTES + TARIFAS)
    assert banco.lanzar() == 0
    lab(
        "UPDATE lab.clientes SET saldo = 7.77, modificado = SYSDATE WHERE id = 10",
        "INSERT INTO lab.clientes (id, nombre, modificado) VALUES (201, 'Nueva', SYSDATE)",
        "DELETE FROM lab.clientes WHERE id = 200",
        "DELETE FROM lab.tarifas WHERE id = 3",
    )
    assert banco.lanzar() == 0
    assert str(banco.consultar("SELECT saldo FROM erp.clientes WHERE id = 10")[0][0]) == "7.770000"
    assert banco.consultar("SELECT nombre FROM erp.clientes WHERE id = 201") == [("Nueva",)]
    assert banco.consultar("SELECT count(*) FROM erp.tarifas") == [(2,)]  # replace recoge el borrado
    assert banco.consultar("SELECT count(*) FROM erp.clientes WHERE id = 200") == [(1,)]  # upsert, no
    assert banco.lanzar("--completa", "clientes") == 0
    assert banco.consultar("SELECT count(*), count(*) FILTER (id = 200) FROM erp.clientes") == [(200, 0)]
    assert banco.lanzar() == 0  # y después el upsert de cada noche sigue funcionando


def test_solo_se_extrae_lo_nuevo(banco, lab, caplog):
    banco.configurar(CLIENTES)
    assert banco.lanzar() == 0
    caplog.clear()
    lab("UPDATE lab.clientes SET modificado = SYSDATE WHERE id = 10")
    assert banco.lanzar() == 0
    # La modificada, la última de la carga anterior (margen) y la que no tiene fecha.
    assert any("clientes: 3 filas extraídas" in m for m in caplog.messages), caplog.messages


def test_la_consulta_usa_el_indice_de_la_fecha(lab, oracle_disponible):
    """Con FECHA NOT NULL e índice, extraer lo nuevo no debe leer la tabla entera."""
    from datetime import datetime

    from plantilla import origen

    engine = origen.conectar()
    o = origen.examinar(engine, configuracion.Tabla("LAB.MOVIMIENTOS", "m", "upsert", ("ID",), "FECHA"))
    with engine.connect() as con:
        assert len(con.execute(origen.consulta(o, datetime(2025, 3, 25, 7, 50), None)).fetchall()) == 11
    engine.dispose()  # una sesión abierta impediría recrear el usuario en la prueba siguiente
    with oracle_disponible.cursor() as cur:
        cur.execute(
            "SELECT p.operation || ' ' || p.options FROM v$sql s JOIN v$sql_plan p ON p.sql_id = s.sql_id "
            "AND p.child_number = s.child_number WHERE s.parsing_schema_name = 'LECTOR' "
            "AND UPPER(s.sql_text) LIKE 'SELECT%LAB.MOVIMIENTOS%' ORDER BY s.last_active_time, p.id"
        )
        plan = [f[0] for f in cur]
    assert any(x.startswith("INDEX RANGE SCAN") for x in plan), plan


def test_una_fecha_futura_no_oculta_cambios_posteriores(banco, lab):
    lab("UPDATE lab.clientes SET modificado = DATE '2099-01-01' WHERE id = 5")
    banco.configurar(CLIENTES)
    assert banco.lanzar() == 0
    lab("UPDATE lab.clientes SET saldo = 1, modificado = SYSDATE WHERE id = 6")
    assert banco.lanzar() == 0
    assert banco.consultar("SELECT saldo = 1 FROM erp.clientes WHERE id = 6") == [(True,)]


def test_append_espera_el_margen(banco, lab):
    """Una transacción larga puede confirmar filas con fecha anterior a la última leída."""
    banco.configurar(MOVIMIENTOS)
    lab("INSERT INTO lab.movimientos VALUES (900001, 1, LOCALTIMESTAMP, 1)",
        "INSERT INTO lab.movimientos VALUES (900002, 1, CAST(SYSDATE - 1/12 AS TIMESTAMP), 1)")
    assert banco.lanzar("--completa") == 0
    assert banco.consultar("SELECT id FROM erp.movimientos WHERE id > 900000") == [(900002,)]


# --- Fallos ------------------------------------------------------------------------------------


@pytest.mark.parametrize("codigo", [1, 2, 3, 4, 5, 6, 7])
def test_si_falla_la_subida_se_reenvian_las_filas(banco, lab, codigo):
    banco.configurar(CLIENTES)
    assert banco.lanzar() == 0
    antes = (banco.trabajo / "estado" / "clientes.json").read_text()
    lab("UPDATE lab.clientes SET saldo = 7.77, modificado = SYSDATE WHERE id = 10")
    assert banco.lanzar(fallo=str(codigo)) == codigo
    assert (banco.trabajo / "estado" / "clientes.json").read_text() == antes
    assert banco.consultar("SELECT saldo = 7.77 FROM erp.clientes WHERE id = 10") == [(False,)]
    assert restos(banco) == []
    assert banco.lanzar() == 0
    assert banco.consultar("SELECT saldo = 7.77 FROM erp.clientes WHERE id = 10") == [(True,)]


@pytest.mark.parametrize("fallo", ["1", "6", "7", "1+", "7+"])
def test_append_no_pierde_ni_duplica_tras_un_fallo(banco, lab, fallo):
    """Con «+» la carga se aplicó aunque el comando fallara, como al agotarse --timeout."""
    banco.configurar(MOVIMIENTOS)
    assert banco.lanzar("--completa") == 0
    lab("INSERT INTO lab.movimientos VALUES (900001, 1, CAST(SYSDATE - 1/12 AS TIMESTAMP), 5)")
    # La marca guardada es «ahora menos el margen»: se atrasa para que la fila entre en la ventana.
    estado = banco.trabajo / "estado" / "movimientos.json"
    datos = json.loads(estado.read_text()) | {"marca": "2026-01-01T00:00:00"}
    estado.write_text(json.dumps(datos))
    assert banco.lanzar(fallo=fallo) == int(fallo[0])
    assert json.loads(estado.read_text())["marca"] == "2026-01-01T00:00:00"
    lab("INSERT INTO lab.movimientos VALUES (900002, 1, CAST(SYSDATE - 1/13 AS TIMESTAMP), 5)")
    assert banco.lanzar() == 0
    ids = [f[0] for f in banco.consultar("SELECT id FROM erp.movimientos WHERE id > 900000 ORDER BY id")]
    assert ids.count(900001) == 1
    assert banco.consultar("SELECT count(*) = count(DISTINCT id) FROM erp.movimientos") == [(True,)]
    assert restos(banco) == [] and not list((banco.trabajo / "estado").glob("*.pendiente.json"))


def test_append_completa_dudosa_no_duplica(banco, lab):
    banco.configurar(MOVIMIENTOS)
    assert banco.lanzar("--completa") == 0
    assert banco.lanzar("--completa", fallo="7+") == 7
    assert banco.lanzar() == 0
    assert banco.consultar("SELECT count(*) FROM erp.movimientos") == [(120_000,)]


def test_append_exige_una_primera_carga_completa(banco, lab, caplog):
    banco.configurar(MOVIMIENTOS)
    assert banco.lanzar() == 2
    assert "--completa movimientos" in caplog.text


def test_cambiar_la_configuracion_exige_una_carga_completa(banco, lab, caplog):
    banco.configurar(CLIENTES)
    assert banco.lanzar() == 0
    banco.configurar(CLIENTES.replace('"MODIFICADO"', '"FECHA_ALTA"'))
    assert banco.lanzar() == 2
    assert "--completa clientes" in caplog.text
    assert banco.lanzar("--completa") == 0
    assert banco.lanzar() == 0


def test_una_tabla_que_falla_no_impide_las_demas(banco, lab):
    banco.configurar('[[tablas]]\norigen = "LAB.NO_EXISTE"\nmodo = "replace"\n' + TARIFAS)
    assert banco.lanzar() == 2
    assert banco.consultar("SELECT count(*) FROM erp.tarifas") == [(3,)]


def test_una_errata_en_columnas_sensibles_no_sube_nada(banco, lab):
    banco.configurar(CLIENTES.replace('["DNI"]', '["DNIS"]'))
    assert banco.lanzar() == 2
    assert not banco.llamadas_.exists()


def test_oracle_inaccesible(banco, lab, monkeypatch):
    banco.configurar(CLIENTES)
    monkeypatch.setenv("ORACLE_DSN", "127.0.0.1:1/NADA")
    assert banco.lanzar() == 1


# --- Tipos -------------------------------------------------------------------------------------

AMPLIACIONES = {
    "VARCHAR2 más largo": ("nombre VARCHAR2(200 CHAR)", "nombre", "REPEAT", "string", "string"),
    "NUMBER(10,2) a NUMBER(12,2)": ("saldo NUMBER(12,2)", "saldo", "9999999999.99", "decimal128(28, 6)", "decimal128(28, 6)"),
    "NUMBER(10,2) a NUMBER(12,4)": ("saldo NUMBER(12,4)", "saldo", "12345678.1234", "decimal128(28, 6)", "decimal128(28, 6)"),
    "NUMBER(10,2) a NUMBER": ("saldo NUMBER", "saldo", "12345678.123456", "decimal128(28, 6)", "decimal128(28, 6)"),
    "entero más grande": ("hijos NUMBER(15)", "hijos", "123456789012345", "int64", "int64"),
    # Estos dos cambian el tipo del Parquet; Calliope amplía la columna.
    "entero que pasa a tener decimales": ("hijos NUMBER(12,2)", "hijos", "1.5", "int64", "decimal128(28, 6)"),
    "más de seis decimales": ("saldo NUMBER(20,10)", "saldo", "1.0123456789", "decimal128(28, 6)", "decimal128(32, 10)"),
}


@pytest.mark.parametrize("caso", AMPLIACIONES)
def test_ampliar_una_columna_en_oracle(banco, lab, caso):
    ddl, columna, valor, antes, despues = AMPLIACIONES[caso]
    banco.configurar(CLIENTES)
    assert banco.lanzar("--solo-extraer") == 0
    assert esquema(banco, "clientes")[columna] == antes
    assert banco.lanzar() == 0
    lab(f"ALTER TABLE lab.clientes MODIFY ({ddl})")
    literal = "RPAD('x', 200, 'ñ')" if valor == "REPEAT" else valor
    lab(f"UPDATE lab.clientes SET {columna} = {literal}, modificado = SYSDATE WHERE id = 10")
    assert banco.lanzar("--solo-extraer") == 0
    assert esquema(banco, "clientes")[columna] == despues
    assert banco.lanzar() == 0
    leido = banco.consultar(f"SELECT {columna}::VARCHAR FROM erp.clientes WHERE id = 10")[0][0]
    if valor == "REPEAT":
        assert leido == "x" + "ñ" * 199
    else:
        assert comun.canonico(leido, "numero") == valor


def test_entero_sin_nulos_y_luego_con_nulos(banco, lab):
    lab("UPDATE lab.clientes SET hijos = 0 WHERE hijos IS NULL")
    banco.configurar(CLIENTES)
    assert banco.lanzar("--solo-extraer") == 0
    primera = esquema(banco, "clientes")
    assert banco.lanzar() == 0
    lab("UPDATE lab.clientes SET hijos = NULL, modificado = SYSDATE")
    assert banco.lanzar("--solo-extraer") == 0
    assert pq.read_table(parquets(banco, "clientes"))["hijos"].null_count == 200
    assert esquema(banco, "clientes") == primera
    assert primera["hijos"] == "int64"
    assert banco.lanzar() == 0


def test_mismos_tipos_sin_filas(banco, lab):
    banco.configurar(TIPOS)
    assert banco.lanzar("--solo-extraer") == 0
    con_filas = esquema(banco, "tipos")
    lab("DELETE FROM lab.tipos")
    assert banco.lanzar("--solo-extraer") == 0
    assert esquema(banco, "tipos") == con_filas


@pytest.mark.parametrize(
    "tipos, fila",
    [
        ('SALDO = "entero"', "saldo = 1.9"),  # PyArrow lo truncaría a 1 sin avisar
        ("", "imp_liq_def = 0.1234567"),  # más de seis decimales
        ("", "imp_liq_def = 1e25"),  # más de 22 cifras enteras
        ('IMP_LIQ_DEF = "entero"', "imp_liq_def = 9223372036854775808"),  # no cabe en 64 bits
    ],
)
def test_un_valor_que_no_cabe_falla_sin_subir_nada(banco, lab, caplog, tipos, fila):
    lab("UPDATE lab.clientes SET saldo = 1, imp_liq_def = 1", f"UPDATE lab.clientes SET {fila} WHERE id = 10")
    banco.configurar(CLIENTES + f"tipos = {{ {tipos} }}\n")
    assert banco.lanzar() == 6
    assert "sin perder precisión" in caplog.text and fila.split()[0].upper() in caplog.text
    assert not banco.llamadas_.exists()


def test_fijar_un_tipo_resuelve_el_caso_anterior(banco, lab):
    banco.configurar(CLIENTES)
    assert banco.lanzar() == 0
    lab("UPDATE lab.clientes SET imp_liq_def = 0.1234567891, modificado = SYSDATE WHERE id = 10")
    assert banco.lanzar() == 6
    banco.configurar(CLIENTES + 'tipos = { IMP_LIQ_DEF = "decimal(32,10)" }\n')
    assert banco.lanzar() == 0  # sin borrar la tabla en Calliope
    assert str(banco.consultar("SELECT imp_liq_def FROM erp.clientes WHERE id = 10")[0][0]) == "0.1234567891"


def test_fijar_double(banco, lab):
    banco.configurar(CLIENTES + 'tipos = { IMP_LIQ_DEF = "double" }\n')
    assert banco.lanzar() == 0
    assert banco.consultar("SELECT imp_liq_def, typeof(imp_liq_def) FROM erp.clientes WHERE id = 1") == [(0.125, "DOUBLE")]


# --- Llamada y metadatos -----------------------------------------------------------------------


def test_argumentos_y_entorno_de_la_llamada(banco, lab):
    banco.configurar(CLIENTES + MOVIMIENTOS)
    assert banco.lanzar("--completa") == 0
    assert banco.lanzar() == 0
    ordenes = [c["argv"] for c in banco.llamadas()]
    sin_ruta = [o[:2] + o[3:] for o in ordenes]
    base = ["data", "push", "--table", "clientes", "--mode"]
    resto = ["--datasource", "erp", "--key", "id", "--no-samples", "email"]
    movimientos = ["data", "push", "--table", "movimientos", "--mode"]
    assert sin_ruta == [
        base + ["replace"] + resto,
        movimientos + ["replace", "--datasource", "erp", "--key", ""],
        base + ["upsert"] + resto,
        movimientos + ["append", "--datasource", "erp"],
    ]
    assert not any(v.startswith("ORACLE_") for c in banco.llamadas() for v in c["entorno"])


def test_metadatos(banco, lab):
    banco.configurar(CLIENTES + MOVIMIENTOS)
    assert banco.lanzar("--comprobar") == 0
    assert not banco.llamadas_.exists()
    datos = {t["tabla"]: t for t in json.loads((banco.trabajo / "metadatos.json").read_text())["tablas"]}
    clientes = datos["clientes"]
    assert clientes["comentario"] == "Clientes con contrato en vigor (datos inventados)"
    assert clientes["clave_primaria"] == ["id"]
    columnas = {c["nombre"]: c for c in clientes["columnas"]}
    assert columnas["imp_liq_def"]["comentario"] == "Importe líquido definitivo, en euros"
    assert columnas["ano_alta"]["origen"] == "AÑO_ALTA"
    assert [c for c, d in columnas.items() if not d["subida"]] == ["dni", "foto"]
    assert datos["movimientos"]["claves_foraneas"] == [
        {
            "columnas": ["cliente_id"],
            "origen_referenciado": "LAB.CLIENTES",
            "tabla_referenciada": "clientes",
            "columnas_referenciadas": ["id"],
        }
    ]
