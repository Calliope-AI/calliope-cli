package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Calliope-AI/calliope-cli/internal/appctx"
	"github.com/Calliope-AI/calliope-cli/internal/auth"
	"github.com/Calliope-AI/calliope-cli/internal/output"
	"github.com/Calliope-AI/calliope-cli/internal/sdk"
)

func ritmoDeDocs() docsPacing {
	return docsPacing{
		retry:   sdk.RetryPolicy{Retries: 3, Base: time.Millisecond, Max: 2 * time.Millisecond},
		pollMin: time.Millisecond, pollMax: 4 * time.Millisecond, failedGrace: 30 * time.Millisecond,
		cleanup: 2 * time.Second,
	}
}

func docsAdd(t *testing.T, s *servidorDeDocs, args ...string) resultadoPush {
	return docsAddCon(t, context.Background(), s, nil, args...)
}

func docsAddCon(t *testing.T, ctx context.Context, s *servidorDeDocs, ajusta func(*appctx.Deps), args ...string) resultadoPush {
	t.Helper()
	d, stdout, st := depsWithServer(t, s.ServeHTTP)
	if err := st.Save(auth.Credential{Kind: auth.KindAPIKey, Token: clavePush}); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	d.Stderr, d.IsTTY = &stderr, true
	if ajusta != nil {
		ajusta(&d)
	}
	root := testRoot(newDocsCmd(d, ritmoDeDocs()), stdout)
	root.SetArgs(append([]string{"docs", "add"}, args...))
	err := root.ExecuteContext(ctx)
	r := resultadoPush{stdout.String(), stderr.String(), err}
	var b bytes.Buffer
	output.WriteError(&b, err, true)
	if strings.Contains(r.out+r.stderr+b.String(), clavePush) {
		t.Error("la clave de API aparece en la salida")
	}
	return r
}

// carpeta crea ficheros a partir de pares ruta, contenido.
func carpeta(t *testing.T, pares ...string) string {
	t.Helper()
	dir := t.TempDir()
	for i := 0; i < len(pares); i += 2 {
		p := filepath.Join(dir, filepath.FromSlash(pares[i]))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(pares[i+1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func enlaza(t *testing.T, destino, enlace string) {
	t.Helper()
	if err := os.Symlink(destino, enlace); err != nil {
		t.Skip("no se pueden crear enlaces:", err)
	}
}

func esperaSalida(t *testing.T, r resultadoPush, code output.Code) *output.CLIError {
	t.Helper()
	e := r.cli(t)
	if e.Code != code {
		t.Errorf("código = %v, se esperaba %v (%s)", e.Code, code, e.Message)
	}
	return e
}

// --- Carpeta y etiquetas ---

func TestDocsAddSubeLaCarpetaConEtiquetas(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	dir := carpeta(t, "raiz.pdf", "a", "manuales/padron.PDF", "b", "manuales/2026/alta.docx", "c",
		"web/x.html", "d", "web/y.htm", "e", "web/z.markdown", "f", "web/w.txt", "g",
		"datos.csv", "1", ".oculto.md", "x", ".git/y.md", "y", "~$alta.docx", "z")
	r := docsAdd(t, s, dir, "--tag", "interno, 2026")
	if r.err != nil {
		t.Fatal(r.err)
	}
	for nombre, want := range map[string][]string{
		"raiz.pdf": {"interno", "2026"}, "padron.PDF": {"manuales", "interno", "2026"},
		"alta.docx": {"manuales", "2026", "interno"}, "w.txt": {"web", "interno", "2026"},
	} {
		if d := s.doc(nombre); !slices.Equal(d.tags, want) || d.estado != "READY" {
			t.Errorf("%s: tags=%v estado=%s, se esperaba %v", nombre, d.tags, d.estado, want)
		}
	}
	if s.vivos() != 7 {
		t.Errorf("subidos = %d, se esperaban 7", s.vivos())
	}
	contiene(t, r.out, "datos.csv — Formato no admitido.", "Subidos: 7. Ya existentes: 0. Omitidos: 1. Fallidos: 0.")
	if strings.Contains(r.out, "oculto") || s.cuantas("discover") != 0 {
		t.Error("lista lo oculto, o analiza sin --discover")
	}
}

func TestDocsAddUnSoloFichero(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	r := docsAdd(t, s, filepath.Join(carpeta(t, "manuales/a.md", "x"), "manuales", "a.md"))
	if r.err != nil || len(s.doc("a.md").tags) != 0 {
		t.Errorf("err=%v tags=%v", r.err, s.doc("a.md").tags)
	}
}

func TestDocsAddNormalizaLosAcentosDeLasCarpetas(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	r := docsAdd(t, s, carpeta(t, "Gestio\u0301n/a.md", "x"), "--tag", "Gesti\u00f3n")
	if r.err != nil || !slices.Equal(s.doc("a.md").tags, []string{"Gesti\u00f3n"}) {
		t.Errorf("err=%v tags=%q", r.err, s.doc("a.md").tags)
	}
}

func TestDocsAddEnlaces(t *testing.T) {
	fuera := fichero(t, t.TempDir(), "secreto.md", "secreto")
	dir := carpeta(t, "a.md", "x", ".oculto.md", "y", "sub/b.md", "z", "varios/.k", "")
	for enlace, destino := range map[string]string{
		"varios/fuera.md": fuera, "varios/carpeta": filepath.Dir(fuera), "varios/sub": filepath.Join(dir, "sub"),
		"varios/oculto.md": filepath.Join(dir, ".oculto.md"), "varios/roto.md": filepath.Join(dir, "nada.md"),
		"varios/dentro.md": filepath.Join(dir, "a.md"),
	} {
		enlaza(t, destino, filepath.Join(dir, filepath.FromSlash(enlace)))
	}
	// Con la ruta relativa los enlaces absolutos tienen que dar lo mismo.
	t.Chdir(filepath.Dir(dir))
	for _, ruta := range []string{dir, filepath.Base(dir)} {
		s := nuevoServidorDeDocs(t)
		r := docsAdd(t, s, ruta, "--json")
		if r.err != nil {
			t.Fatal(r.err)
		}
		var sobre struct{ Data docsAddResult }
		if err := json.Unmarshal([]byte(r.out), &sobre); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, e := range sobre.Data.Files {
			got[e.Path] = e.Result + e.Reason
		}
		want := map[string]string{"a.md": "uploaded", "sub/b.md": "uploaded", "varios/dentro.md": "existing",
			"varios/fuera.md": "skippedLINK_OUTSIDE", "varios/carpeta": "skippedLINK_OUTSIDE",
			"varios/sub": "skippedLINK_TO_FOLDER", "varios/oculto.md": "skippedLINK_TO_HIDDEN", "varios/roto.md": "skippedBROKEN_LINK"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", ruta, got, want)
		}
		if s.vivos() != 2 || !slices.Equal(s.docs[0].tags, []string{"varios"}) {
			t.Errorf("%s: documentos=%d tags=%v", ruta, s.vivos(), s.docs[0].tags)
		}
	}
}

// Un enlace nombrado a propósito se sigue, aunque salga de su carpeta, pero no
// puede hacer pasar por documento un fichero oculto o de otro formato.
func TestDocsAddUnSoloFicheroQueEsUnEnlace(t *testing.T) {
	dir := carpeta(t, "real.md", "x", "clave", "inventada", ".oculto.md", "y")
	for destino, sube := range map[string]bool{"real.md": true, "clave": false, ".oculto.md": false} {
		t.Run(destino, func(t *testing.T) {
			enlace := filepath.Join(t.TempDir(), "notas.md")
			enlaza(t, filepath.Join(dir, destino), enlace)
			s := nuevoServidorDeDocs(t)
			r := docsAdd(t, s, enlace)
			if sube {
				if r.err != nil || s.vivos() != 1 {
					t.Errorf("err=%v vivos=%d", r.err, s.vivos())
				}
				return
			}
			if r.err == nil || len(s.pasos) != 0 {
				t.Fatalf("err=%v pasos=%v", r.err, s.pasos)
			}
			esperaSalida(t, r, output.CodeUsage)
		})
	}
}

func TestDocsAddUsoIncorrectoNoTocaLaRed(t *testing.T) {
	buena := carpeta(t, "a.md", "x")
	for nombre, args := range map[string][]string{
		"sin ruta": {}, "no existe": {filepath.Join(buena, "nada")}, "carpeta sin documentos": {carpeta(t, "a.csv", "x")},
		"formato": {fichero(t, t.TempDir(), "a.csv", "x")}, "timeout": {buena, "--timeout", "0s"},
		"tag vacía": {buena, "--tag", ""}, "tag en blanco": {buena, "--tag", "a, ,b"}, "tag con control": {buena, "--tag", "a\x1bb"},
	} {
		t.Run(nombre, func(t *testing.T) {
			s := nuevoServidorDeDocs(t)
			esperaSalida(t, docsAdd(t, s, args...), output.CodeUsage)
			if len(s.pasos) != 0 {
				t.Errorf("pasos = %v", s.pasos)
			}
		})
	}
}

// --- Repetir ---

func TestDocsAddRepetirNoDuplicaNiQuitaEtiquetas(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	dir := carpeta(t, "manuales/a.md", "x", "manuales/b.md", "y")
	if r := docsAdd(t, s, dir); r.err != nil {
		t.Fatal(r.err)
	}
	s.doc("a.md").tags = []string{"de una persona", "manuales"}
	s.doc("b.md").tags = []string{"otra"}
	r := docsAdd(t, s, dir)
	if r.err != nil || s.vivos() != 2 {
		t.Fatalf("err=%v documentos=%d", r.err, s.vivos())
	}
	contiene(t, r.out, "Subidos: 0. Ya existentes: 2.")
	if got := s.doc("a.md").tags; !slices.Equal(got, []string{"de una persona", "manuales"}) {
		t.Errorf("a.md tags = %v", got)
	}
	if got := s.doc("b.md").tags; !slices.Equal(got, []string{"otra", "manuales"}) {
		t.Errorf("b.md tags = %v", got)
	}
	if s.cuantas("patch") != 1 {
		t.Errorf("patch = %d: solo hace falta cuando falta una etiqueta", s.cuantas("patch"))
	}
}

func TestDocsAddMismoContenidoEnDosCarpetas(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	r := docsAdd(t, s, carpeta(t, "a/x.md", "igual", "b/y.md", "igual"), "--discover")
	if r.err != nil || s.vivos() != 1 || !slices.Equal(s.doc("x.md").tags, []string{"a", "b"}) {
		t.Errorf("err=%v documentos=%d tags=%v", r.err, s.vivos(), s.doc("x.md").tags)
	}
	contiene(t, r.out, "Subidos: 1. Ya existentes: 1.")
	if s.cuantas("discover") != 1 {
		t.Errorf("análisis = %d, se esperaba 1", s.cuantas("discover"))
	}
}

// --- Fallos ---

func TestDocsAddUnFalloNoDetieneLosDemas(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	s.estados["a.pdf"] = []string{"PROCESSING", "REJECTED"}
	s.detalle["a.pdf"] = [2]string{"NO_TEXT_LAYER", "Es un escaneo."}
	s.estados["b.pdf"] = []string{"FAILED"}
	s.detalle["b.pdf"] = [2]string{"", "java.lang.Interno"}
	s.estados["c.pdf"] = []string{"FAILED", "PROCESSING", "READY"} // la cola lo reintentó
	dir := carpeta(t, "a.pdf", "1", "b.pdf", "2", "c.pdf", "3", "d.pdf", "4", "vacio.pdf", "")
	r := docsAdd(t, s, dir)
	e := esperaSalida(t, r, output.CodeRejected)
	contiene(t, e.Message, "Han fallado 3 documentos.")
	contiene(t, r.out, "a.pdf — Es un escaneo.", "OCR", "b.pdf — Está subido", "Reprocesar", "vacio.pdf — ", "Subidos: 2. Ya existentes: 0. Omitidos: 0. Fallidos: 3.")
	if strings.Contains(r.out+e.Message, "java.lang") {
		t.Error("enseña el detalle interno del servidor")
	}
}

func TestDocsAddErroresDelServidor(t *testing.T) {
	casos := map[string]struct {
		status   int
		codigo   string
		want     output.Code
		intentos int // peticiones de intent con tres documentos
	}{
		"demasiado grande": {400, "DOCUMENT_TOO_LARGE", output.CodeUsage, 3},
		"almacenamiento":   {409, "PLAN_LIMIT_EXCEEDED", output.CodeRejected, 3},
		"fallo interno":    {500, "INTERNAL_ERROR", output.CodeGeneric, 3},
		"cuota":            {400, "DOCUMENT_QUOTA_EXCEEDED", output.CodeRejected, 1},
		"prueba caducada":  {402, "TRIAL_EXPIRED", output.CodeRejected, 1},
		"sin credencial":   {401, "", output.CodeUnauthorized, 1},
		"prohibido":        {403, "FORBIDDEN", output.CodeUnauthorized, 1},
		"sin organización": {404, "", output.CodeNotFound, 1},
		"muchas subidas":   {429, "TOO_MANY_CONCURRENT_UPLOADS", output.CodeRateLimited, 4},
		"servidor caído":   {503, "", output.CodeGeneric, 8},
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			s := nuevoServidorDeDocs(t)
			s.intercepta = func(paso string, _ int, w http.ResponseWriter, _ *http.Request) bool {
				if paso != "intent" {
					return false
				}
				if c.codigo == "" {
					w.WriteHeader(c.status)
				} else {
					errorHTTP(w, c.status, c.codigo, `{}`)
				}
				return true
			}
			esperaSalida(t, docsAdd(t, s, carpeta(t, "a.md", "x", "b.md", "y", "c.md", "z")), c.want)
			if got := s.cuantas("intent"); got != c.intentos {
				t.Errorf("intentos = %d, se esperaban %d", got, c.intentos)
			}
		})
	}
}

// Una subida a medias ocupa durante un día una de las diez plazas de la
// organización: si el contenido no llega, se libera.
func TestDocsAddLiberaLaSubidaQueNoTermina(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, _ *http.Request) bool {
		if paso == "content" && n == 1 {
			errorHTTP(w, 500, "INTERNAL_ERROR", `{}`)
			return true
		}
		return false
	}
	e := esperaSalida(t, docsAdd(t, s, carpeta(t, "a.md", "x", "b.md", "y")), output.CodeGeneric)
	contiene(t, e.Message, "a.md")
	if s.cuantas("delete") != 1 || s.vivos() != 1 || s.doc("b.md").estado != "READY" {
		t.Errorf("delete=%d vivos=%d", s.cuantas("delete"), s.vivos())
	}
}

func TestDocsAddFicheroQueCambiaDuranteLaSubida(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	dir := carpeta(t, "a.md", "x")
	s.intercepta = func(paso string, _ int, _ http.ResponseWriter, _ *http.Request) bool {
		if paso == "content" {
			fichero(t, dir, "a.md", "otro contenido")
		}
		return false
	}
	esperaSalida(t, docsAdd(t, s, dir), output.CodeGeneric)
	if s.cuantas("complete") != 0 || s.vivos() != 0 {
		t.Errorf("complete=%d vivos=%d", s.cuantas("complete"), s.vivos())
	}
}

// Si se pierde la respuesta de un paso, repetirlo no duplica ni falla.
func TestDocsAddRespuestasPerdidas(t *testing.T) {
	for _, paso := range []string{"content", "complete", "status", "get", "patch"} {
		t.Run(paso, func(t *testing.T) {
			s := nuevoServidorDeDocs(t)
			s.existente("y", "READY", "previa")
			s.pierde = func(p string, n int) bool { return p == paso && n == 1 }
			r := docsAdd(t, s, carpeta(t, "m/a.md", "x", "m/b.md", "y"))
			if r.err != nil || s.vivos() != 2 || !slices.Equal(s.doc("previo.md").tags, []string{"previa", "m"}) {
				t.Errorf("err=%v vivos=%d tags=%v", r.err, s.vivos(), s.doc("previo.md").tags)
			}
		})
	}
	// Cerrar un repetido borra la copia: el reintento recibe un 404 y empieza de cero.
	t.Run("complete de un repetido", func(t *testing.T) {
		s := nuevoServidorDeDocs(t)
		s.existente("y", "READY")
		s.pierde = func(p string, n int) bool { return p == "complete" && n == 1 }
		r := docsAdd(t, s, carpeta(t, "b.md", "y"))
		if r.err != nil || s.vivos() != 1 {
			t.Errorf("err=%v vivos=%d", r.err, s.vivos())
		}
	})
}

func TestDocsAddTimeoutEInterrupcion(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	s.estados["a.md"] = []string{"PROCESSING"}
	r := docsAdd(t, s, carpeta(t, "a.md", "x"), "--timeout", "50ms", "--discover")
	e := esperaSalida(t, r, output.CodeTimeout)
	contiene(t, r.out, "Subidos sin terminar de procesar: 1.")
	contiene(t, e.Message, "Falta 1 documento nuevo por analizar.")

	// Uno que ya existía y sigue procesándose no cuenta como pendiente de analizar.
	s = nuevoServidorDeDocs(t)
	s.existente("x", "PROCESSING")
	s.estados["previo.md"] = []string{"PROCESSING"}
	r = docsAdd(t, s, carpeta(t, "a.md", "x"), "--timeout", "50ms", "--discover")
	if e := esperaSalida(t, r, output.CodeTimeout); strings.Contains(e.Message, "por analizar") {
		t.Errorf("mensaje = %q", e.Message)
	}

	s = nuevoServidorDeDocs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.intercepta = func(paso string, n int, _ http.ResponseWriter, r *http.Request) bool {
		if paso == "content" && n == 2 {
			io.Copy(io.Discard, r.Body) // sin leerlo, net/http no ve la desconexión
			cancel()
			<-r.Context().Done()
			return true
		}
		return false
	}
	r = docsAddCon(t, ctx, s, nil, carpeta(t, "a.md", "x", "b.md", "y"))
	if e := esperaSalida(t, r, output.CodeGeneric); e.Reason != "INTERRUPTED" {
		t.Errorf("reason = %q", e.Reason)
	}
	contiene(t, r.out, "Sin subir: 1.")
	if s.vivos() != 1 {
		t.Errorf("vivos = %d: la subida interrumpida se tiene que liberar", s.vivos())
	}
}

// --- Salida JSON ---

func TestDocsAddJSON(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	s.estados["b.md"] = []string{"REJECTED"}
	s.detalle["b.md"] = [2]string{"ENCRYPTED", "Tiene contraseña."}
	tuberia := func(d *appctx.Deps) { d.IsTTY = false }

	r := docsAddCon(t, context.Background(), s, tuberia, carpeta(t, "a.md", "x"), "--discover")
	var bien struct {
		OK   bool
		Data docsAddResult
	}
	if err := json.Unmarshal([]byte(r.out), &bien); err != nil || !bien.OK || bien.Data.Summary.Uploaded != 1 || bien.Data.Discovery.Proposals != 2 {
		t.Errorf("err=%v salida=%s", err, r.out)
	}
	if strings.Contains(r.stderr, "Subiendo") {
		t.Errorf("progreso en modo máquina: %s", r.stderr)
	}
	contiene(t, r.stderr, "Se va a analizar 1 documento nuevo. El análisis consume créditos.")

	r = docsAddCon(t, context.Background(), s, tuberia, carpeta(t, "b.md", "y"))
	e := esperaSalida(t, r, output.CodeRejected)
	if r.out != "" || e.Reason != "ENCRYPTED" || e.Details["summary"].(docsAddCounts).Failed != 1 {
		t.Errorf("out=%q error=%+v", r.out, e)
	}
}

// --- Análisis ---

func TestDocsAddDiscoverSoloLosNuevos(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	previo := s.existente("y", "READY")
	s.estados["c.md"] = []string{"REJECTED"}
	r := docsAdd(t, s, carpeta(t, "a.md", "x", "b.md", "y", "c.md", "z"), "--discover")
	esperaSalida(t, r, output.CodeRejected)
	if previo.runs != 0 || s.doc("a.md").runs != 1 || s.cuantas("discover") != 1 {
		t.Errorf("previo=%d nuevo=%d total=%d", previo.runs, s.doc("a.md").runs, s.cuantas("discover"))
	}
	contiene(t, r.stderr, "Se va a analizar 1 documento nuevo.", "bandeja de Propuestas")
	contiene(t, r.out, "Analizados: 1. Propuestas nuevas: 2;")

	s = nuevoServidorDeDocs(t)
	s.existente("y", "READY")
	r = docsAdd(t, s, carpeta(t, "b.md", "y"), "--discover")
	if r.err != nil || s.cuantas("discover") != 0 {
		t.Errorf("err=%v análisis=%d", r.err, s.cuantas("discover"))
	}
	contiene(t, r.stderr, "No hay documentos nuevos que analizar")
}

func TestDocsAddDiscoverSinCreditos(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	s.creditos = 1
	r := docsAdd(t, s, carpeta(t, "a.md", "x", "b.md", "y", "c.md", "z"), "--discover")
	e := esperaSalida(t, r, output.CodeRejected)
	if e.Reason != "CREDITS_EXHAUSTED" || s.cuantas("discover") != 2 {
		t.Errorf("reason=%q análisis=%d", e.Reason, s.cuantas("discover"))
	}
	contiene(t, e.Message, "los documentos ya están subidos", "Faltan 2 documentos nuevos por analizar.")
	contiene(t, r.out, "Subidos: 3.", "Analizados: 1.")
	contiene(t, r.stderr, "Se van a analizar 3 documentos nuevos.")
}

func TestDocsAddDiscoverNoPagaDosVeces(t *testing.T) {
	s := nuevoServidorDeDocs(t)
	s.pierde = func(p string, n int) bool { return p == "discover" && n == 1 }
	r := docsAdd(t, s, carpeta(t, "a.md", "x"), "--discover")
	if r.err != nil || s.doc("a.md").runs != 1 || s.cuantas("discover") != 1 {
		t.Errorf("err=%v runs=%d lanzamientos=%d", r.err, s.doc("a.md").runs, s.cuantas("discover"))
	}

	// Alguien lo ha lanzado desde la web: se espera a ese.
	s = nuevoServidorDeDocs(t)
	s.intercepta = func(paso string, n int, _ http.ResponseWriter, _ *http.Request) bool {
		if paso == "discover" {
			d := s.doc("a.md")
			d.activo, d.runs = true, 1
		}
		return false
	}
	r = docsAdd(t, s, carpeta(t, "a.md", "x"), "--discover")
	if r.err != nil || s.doc("a.md").runs != 1 {
		t.Errorf("err=%v runs=%d", r.err, s.doc("a.md").runs)
	}
}

func TestDocsAddDiscoverQueNoAnaliza(t *testing.T) {
	for nombre, c := range map[string]struct {
		resultado, reason string
		lanzados          int
		mensaje           string
	}{
		"desactivado": {`"status":"done","proposalsCreated":0,"result":{"skippedReason":"disabled"}`, "DISABLED", 1, "Faltan 2"},
		"bandeja llena": {`"status":"done","proposalsCreated":0,"result":{"skippedReason":"pending_proposal_limit"}`,
			"PENDING_PROPOSAL_LIMIT", 1, "Faltan 2"},
		"fallidos": {`"status":"failed","proposalsCreated":0,"error":"interno","result":null`, "DISCOVERY_INCOMPLETE", 2, "Ha fallado el análisis de 2"},
	} {
		t.Run(nombre, func(t *testing.T) {
			s := nuevoServidorDeDocs(t)
			s.resultado = c.resultado
			e := esperaSalida(t, docsAdd(t, s, carpeta(t, "a.md", "x", "b.md", "y"), "--discover"), output.CodeRejected)
			if e.Reason != c.reason || s.cuantas("discover") != c.lanzados {
				t.Errorf("reason=%q lanzados=%d", e.Reason, s.cuantas("discover"))
			}
			contiene(t, e.Message, c.mensaje)
		})
	}
}

func TestDocsAddLaAyudaAvisa(t *testing.T) {
	contiene(t, docsAddLong, "documentos enteros se suben a Calliope", "puede llegar al\nmodelo", "CONSUME CRÉDITOS", "bandeja de Propuestas")
}
