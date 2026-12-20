"""Backend HTTP de mentira para probar la plantilla con el binario real de «calliope».

Implementa las rutas del contrato que usa «data push» (docs/api/data-loads-api.md de
calliope-data), más /v1/organizations y /query. Aplica las cargas con calliope_simulado.py.
Que esto funcione demuestra que plantilla y CLI se entienden, no cómo se porta el backend real.
"""

import hashlib
import json
import re
import tempfile
import threading
import uuid
from argparse import Namespace
from email.parser import BytesParser
from email.policy import HTTP
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import duckdb

from calliope_simulado import Rechazo, cargar

ORG = {"id": "0197f3a2-0000-7000-8000-000000000001", "name": "pruebas", "displayName": "Pruebas"}
CLAVE = "clave-de-mentira"
EN_HTTP = {"KEY_REQUIRED": 400, "KEY_MISMATCH": 409, "TABLE_HAS_KEY": 409}


class Backend:
    """fallo: None, «atascada» (nunca termina de cargar) o «atascada+» (carga, pero no lo dice)."""

    def __init__(self, carpeta: Path):
        self.db = str(carpeta / "backend.duckdb")
        self.ficheros = Path(tempfile.mkdtemp(dir=carpeta))
        self.cargas: dict[str, dict] = {}
        self.fallo: str | None = None
        self.cerrojo = threading.Lock()
        backend = self

        class Peticion(_Peticion):
            b = backend

        self.servidor = ThreadingHTTPServer(("127.0.0.1", 0), Peticion)
        self.url = f"http://127.0.0.1:{self.servidor.server_port}"
        threading.Thread(target=self.servidor.serve_forever, daemon=True).start()

    def cerrar(self):
        self.servidor.shutdown()
        self.servidor.server_close()


class _Peticion(BaseHTTPRequestHandler):
    b: Backend
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def responder(self, estado, cuerpo=None):
        datos = b"" if cuerpo is None else json.dumps(cuerpo, default=str).encode()
        self.send_response(estado)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(datos)))
        self.end_headers()
        self.wfile.write(datos)

    def error(self, estado, codigo, mensaje=""):
        self.responder(estado, {"error": codigo, "message": mensaje or codigo, "status": estado})

    def cuerpo(self) -> bytes:
        if self.headers.get("Transfer-Encoding", "").lower() == "chunked":
            trozos = []
            while n := int(self.rfile.readline().split(b";")[0], 16):
                trozos.append(self.rfile.read(n))
                self.rfile.readline()
            self.rfile.readline()
            return b"".join(trozos)
        return self.rfile.read(int(self.headers.get("Content-Length") or 0))

    def atender(self):
        cuerpo = self.cuerpo()
        if CLAVE not in (self.headers.get("X-API-Key"), (self.headers.get("Authorization") or "").removeprefix("Bearer ")):
            return self.error(401, "UNAUTHORIZED")
        if self.path == "/v1/organizations":
            return self.responder(200, [ORG])
        m = re.fullmatch(r"/v1/organizations/([^/]+)(/.*)", self.path)
        if m and m[1] == ORG["name"] and m[2] == "/query":
            return self.consultar(json.loads(cuerpo)["sql"])
        if not m or m[1] != ORG["id"]:  # las cargas van por id, no por nombre
            return self.error(403, "FORBIDDEN")
        if (self.command, m[2]) == ("POST", "/data-loads"):
            return self.abrir(json.loads(cuerpo))
        r = re.fullmatch(r"/data-loads/([^/]+)(/files|/commit)?", m[2])
        carga = self.b.cargas.get(r[1]) if r else None
        if carga is None:
            return self.error(404, "DATA_LOAD_NOT_FOUND")
        accion = (self.command, r[2])
        if accion == ("GET", None):
            return self.responder(200, self.publica(carga))
        if accion == ("DELETE", None):
            if carga["status"] not in ("OPEN", "CANCELLED"):
                return self.error(409, "LOAD_NOT_OPEN")
            carga["status"] = "CANCELLED"
            return self.responder(204)
        if accion == ("POST", "/files"):
            return self.recibir(carga, cuerpo)
        if accion == ("POST", "/commit"):
            return self.cerrar_carga(carga, json.loads(cuerpo))
        return self.error(404, "NOT_FOUND")

    do_GET = do_POST = do_DELETE = atender

    def consultar(self, sql):
        with self.b.cerrojo, duckdb.connect(self.b.db) as con:
            try:
                r = con.execute(sql)
            except duckdb.Error as e:
                return self.error(400, "QUERY", str(e))
            nombres = [d[0] for d in r.description]
            return self.responder(200, {"success": True, "data": [dict(zip(nombres, f)) for f in r.fetchall()]})

    def abrir(self, p):
        carga = {"loadId": str(uuid.uuid4()), "status": "OPEN", "table": f"{p.get('datasource')}.{p['table']}",
                 "mode": p["mode"], "key": p.get("key"), "_peticion": p, "_ficheros": {}}
        self.b.cargas[carga["loadId"]] = carga
        self.responder(201, self.publica(carga))

    def recibir(self, carga, cuerpo):
        tipo = self.headers["Content-Type"]
        mensaje = BytesParser(policy=HTTP).parsebytes(b"Content-Type: " + tipo.encode() + b"\r\n\r\n" + cuerpo)
        parte = next(p for p in mensaje.iter_parts() if p.get_param("name", header="content-disposition") == "file")
        datos, nombre = parte.get_payload(decode=True), parte.get_filename()
        sha = hashlib.sha256(datos).hexdigest()
        ruta = self.b.ficheros / carga["loadId"] / nombre
        ruta.parent.mkdir(exist_ok=True)
        ruta.write_bytes(datos)
        carga["_ficheros"][nombre] = (ruta, sha)
        self.responder(201, {"fileId": str(uuid.uuid4()), "name": nombre, "sizeBytes": len(datos), "sha256": sha, "alreadyUploaded": False})

    def cerrar_carga(self, carga, pedido):
        if carga["status"] != "OPEN":
            return self.responder(200, self.publica(carga))
        if {f["name"]: f["sha256"] for f in pedido["files"]} != {n: s for n, (_, s) in carga["_ficheros"].items()}:
            return self.error(409, "FILES_MISMATCH")
        if self.b.fallo == "atascada":
            carga["status"] = "QUEUED"
            return self.responder(202, self.publica(carga))
        p = carga["_peticion"]
        a = Namespace(table=p["table"], mode=p["mode"], key=p.get("key"), datasource=p.get("datasource", "default-uploads"),
                      no_samples=p.get("noSamples", []), allow_samples=p.get("allowSamples", []))
        try:
            with self.b.cerrojo:
                carga.update(cargar(self.b.db, a, [r for r, _ in carga["_ficheros"].values()]))
        except Rechazo as e:
            if e.error in EN_HTTP:
                return self.error(EN_HTTP[e.error], e.error, e.mensaje)
            carga.update(status="FAILED", error={"code": e.error, "message": e.mensaje or e.error, "retryable": False})
        if self.b.fallo == "atascada+":
            carga["status"] = "LOADING"
        self.responder(202, self.publica(carga))

    @staticmethod
    def publica(carga):
        return {k: v for k, v in carga.items() if not k.startswith("_") and v is not None}
