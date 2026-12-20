-- Esquema LAB: datos inventados con los casos difíciles. Las sentencias se separan con «/».
DROP USER IF EXISTS lab CASCADE
/
DROP USER IF EXISTS lector CASCADE
/
CREATE USER lab IDENTIFIED BY solo_pruebas_1 QUOTA UNLIMITED ON users
/
CREATE TABLE lab.clientes (
  id            NUMBER(10)        CONSTRAINT clientes_pk PRIMARY KEY,
  nombre        VARCHAR2(60 CHAR) NOT NULL,
  dni           VARCHAR2(12),
  email         VARCHAR2(80),
  codigo        CHAR(6),
  hijos         NUMBER(2),
  saldo         NUMBER(10,2),
  imp_liq_def   NUMBER,
  "AÑO_ALTA"    NUMBER(4),
  foto          BLOB,
  fecha_alta    DATE,
  modificado    DATE
)
/
COMMENT ON TABLE lab.clientes IS 'Clientes con contrato en vigor (datos inventados)'
/
COMMENT ON COLUMN lab.clientes.imp_liq_def IS 'Importe líquido definitivo, en euros'
/
INSERT INTO lab.clientes
SELECT level, 'Cliente ' || level, 'SECRETO-' || level, 'persona' || level || '@ejemplo.invalid', 'C' || level,
       MOD(level, 4), level * 1.25, level / 8, 2000 + MOD(level, 25), HEXTORAW('CAFE'),
       DATE '2024-01-01' + level, DATE '2025-01-01' + level + 13/24 + 5/86400
FROM dual CONNECT BY level <= 200
/
UPDATE lab.clientes SET nombre = 'Íñigo Muñoz Güell · Ça va? «€» 漢字 😀', saldo = -99999999.99 WHERE id = 1
/
UPDATE lab.clientes SET dni = NULL, email = NULL, codigo = NULL, hijos = NULL, saldo = NULL, imp_liq_def = NULL,
       "AÑO_ALTA" = NULL, foto = NULL, fecha_alta = NULL, modificado = NULL WHERE id = 2
/
CREATE TABLE lab.movimientos (
  id          NUMBER(12) CONSTRAINT movimientos_pk PRIMARY KEY,
  cliente_id  NUMBER(10) CONSTRAINT movimientos_cliente_fk REFERENCES lab.clientes,
  fecha       TIMESTAMP(6) NOT NULL,
  importe     NUMBER(12,2)
)
/
CREATE INDEX lab.movimientos_fecha ON lab.movimientos (fecha)
/
INSERT INTO lab.movimientos
SELECT level, 1 + MOD(level, 199), TIMESTAMP '2025-01-01 00:00:00.123456' + NUMTODSINTERVAL(level, 'MINUTE'),
       ROUND(MOD(level * 7919, 100000) / 100 - 300, 2)
FROM dual CONNECT BY level <= 120000
/
CREATE TABLE lab.tarifas (
  id       NUMBER(5) CONSTRAINT tarifas_pk PRIMARY KEY,
  importe  NUMBER(38,6),
  cambio   NUMBER(30,12),
  vigente  DATE
)
/
INSERT INTO lab.tarifas VALUES (1, 12345678901234567890123456789012.123456, 0.123456789012, DATE '2026-01-01')
/
INSERT INTO lab.tarifas VALUES (2, -0.000001, 999999999999999999.999999999999, TO_DATE('2026-06-30 23:59:59', 'YYYY-MM-DD HH24:MI:SS'))
/
INSERT INTO lab.tarifas VALUES (3, NULL, NULL, NULL)
/
CREATE TABLE lab.tipos (
  id NUMBER(3), sin_precision NUMBER, con_escala NUMBER(*,2), miles NUMBER(5,-3), diminuto NUMBER(2,5),
  entero NUMBER(18), flotante FLOAT, doble BINARY_DOUBLE, dia DATE, instante TIMESTAMP(9),
  con_zona TIMESTAMP WITH TIME ZONE, local TIMESTAMP WITH LOCAL TIME ZONE, relleno CHAR(5), nacional NVARCHAR2(20),
  largo CLOB, guid RAW(16), binario BLOB, documento XMLTYPE
)
/
INSERT INTO lab.tipos VALUES (
  1, 1234567890123.123456, 1.25, 12000, 0.00012, 123456789012345678, 0.5, 0.1,
  TO_DATE('2024-02-29 13:14:15', 'YYYY-MM-DD HH24:MI:SS'), TIMESTAMP '2024-02-29 13:14:15.123456789',
  TIMESTAMP '2024-01-02 03:04:05 +05:00', TIMESTAMP '2024-01-02 03:04:05 +05:00', 'ab', N'ñandú',
  'texto largo con eñe', HEXTORAW('00FF'), HEXTORAW('00FF'), NULL)
/
INSERT INTO lab.tipos (id) VALUES (2)
/
-- El usuario de la plantilla, con lo mínimo: entrar y leer estas tablas.
CREATE USER lector IDENTIFIED BY solo_pruebas_1
/
GRANT CREATE SESSION TO lector
/
BEGIN
  FOR t IN (SELECT owner, table_name FROM all_tables WHERE owner IN ('HR', 'CO', 'LAB')) LOOP
    EXECUTE IMMEDIATE 'GRANT READ ON ' || t.owner || '.' || t.table_name || ' TO lector';
  END LOOP;
END;
