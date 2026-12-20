package commands

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Calliope-AI/calliope-cli/internal/auth"
)

// servidorDeDocs simula /documents según DocumentController, DocumentUploadService
// y DocumentKnowledgeRunService de calliope-data: estados, deduplicación por
// contenido, etiquetas que se sustituyen enteras y análisis con créditos.
type servidorDeDocs struct {
	t  *testing.T
	mu sync.Mutex

	// intercepta, si devuelve true, ha respondido ella. n cuenta desde 1 las
	// peticiones de ese paso: intent, content, complete, status, get, patch,
	// delete, discover, latest o run.
	intercepta func(paso string, n int, w http.ResponseWriter, r *http.Request) bool
	// pierde hace el trabajo, pero responde 503: la respuesta no llegó.
	pierde func(paso string, n int) bool
	// estados son los que da sucesivamente /status, por nombre de fichero; el
	// último se repite. Sin entrada: PROCESSING y READY.
	estados map[string][]string
	// detalle es el rechazo de un documento, por nombre de fichero.
	detalle map[string][2]string
	// creditos son los análisis que se pueden lanzar; negativo, sin límite.
	creditos int
	// resultado es el cuerpo de un análisis terminado.
	resultado string

	docs  []*docFalso
	veces map[string]int
	pasos []string
}

type docFalso struct {
	id, nombre, mime, contenido, hash, estado string
	declarado                                 int64
	tags                                      []string
	consultas, runs                           int
	activo                                    bool
}

const baseDocs = "/v1/organizations/acme/documents"

func nuevoServidorDeDocs(t *testing.T) *servidorDeDocs {
	return &servidorDeDocs{t: t, veces: map[string]int{}, estados: map[string][]string{},
		detalle: map[string][2]string{}, creditos: -1,
		resultado: `"status":"done","proposalsCreated":2,"result":{"proposalsCreated":2,"skippedReason":null}`}
}

func (s *servidorDeDocs) cuantas(paso string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.veces[paso]
}

// existente da de alta un documento que ya estaba en Calliope.
func (s *servidorDeDocs) existente(contenido, estado string, tags ...string) *docFalso {
	d := &docFalso{id: fmt.Sprintf("previo-%d", len(s.docs)+1), nombre: "previo.md", contenido: contenido,
		hash: huella(contenido), estado: estado, tags: tags}
	s.docs = append(s.docs, d)
	return d
}

// doc busca por nombre un documento vivo.
func (s *servidorDeDocs) doc(nombre string) *docFalso {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.docs {
		if d.nombre == nombre && d.estado != "DELETED" {
			return d
		}
	}
	s.t.Fatalf("no está subido %q", nombre)
	return nil
}

func (s *servidorDeDocs) vivos() (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.docs {
		if d.estado != "DELETED" {
			n++
		}
	}
	return n
}

func huella(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func (s *servidorDeDocs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	partes := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, baseDocs), "/"), "/")
	id, resto := partes[0], strings.Join(partes[1:], "/")
	paso := map[string]string{
		"PUT content": "content", "POST complete": "complete", "GET status": "status", "GET ": "get",
		"PATCH ": "patch", "DELETE ": "delete", "POST knowledge-candidates": "discover",
		"GET knowledge-candidates/status": "latest",
	}[r.Method+" "+resto]
	if r.Method == "POST" && id == "upload-intent" && resto == "" {
		paso = "intent"
	} else if r.Method == "GET" && strings.HasPrefix(resto, "knowledge-candidates/runs/") {
		paso = "run"
	}
	if paso == "" || !strings.HasPrefix(r.URL.Path, baseDocs+"/") || !tieneClave(r) {
		s.t.Errorf("petición fuera del contrato: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(404)
		return
	}
	s.mu.Lock()
	s.veces[paso]++
	n := s.veces[paso]
	s.pasos = append(s.pasos, paso)
	s.mu.Unlock()
	if s.intercepta != nil && s.intercepta(paso, n, w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pierde != nil && s.pierde(paso, n) {
		s.atiende(paso, id, httptest.NewRecorder(), r)
		w.WriteHeader(503)
		return
	}
	s.atiende(paso, id, w, r)
}

func (s *servidorDeDocs) atiende(paso, id string, w http.ResponseWriter, r *http.Request) {
	if paso == "intent" {
		s.intent(w, r)
		return
	}
	i := slices.IndexFunc(s.docs, func(d *docFalso) bool { return d.id == id })
	if i < 0 {
		errorHTTP(w, 404, "DOCUMENT_NOT_FOUND", `{}`)
		return
	}
	d := s.docs[i]
	switch paso {
	case "content":
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Type") != d.mime {
			s.t.Errorf("Content-Type = %q, se esperaba %q", r.Header.Get("Content-Type"), d.mime)
		}
		if d.estado != "AWAITING_UPLOAD" {
			errorHTTP(w, 409, "INVALID_DOCUMENT_STATE", `{}`)
			return
		}
		if int64(len(b)) > d.declarado {
			errorHTTP(w, 409, "UPLOAD_INCOMPLETE", `{}`)
			return
		}
		d.contenido = string(b)
		w.WriteHeader(204)
	case "complete":
		if d.estado != "AWAITING_UPLOAD" {
			fmt.Fprintf(w, `{"documentId":%q,"status":%q,"deduplicated":false}`, d.id, d.estado)
			return
		}
		if int64(len(d.contenido)) != d.declarado {
			errorHTTP(w, 409, "UPLOAD_INCOMPLETE", `{}`)
			return
		}
		hash := huella(d.contenido)
		for _, otro := range s.docs {
			if otro.hash == hash && otro.estado != "DELETED" {
				s.docs = slices.Delete(s.docs, i, i+1)
				fmt.Fprintf(w, `{"documentId":%q,"status":%q,"deduplicated":true}`, otro.id, otro.estado)
				return
			}
		}
		d.hash, d.estado = hash, "QUEUED"
		fmt.Fprintf(w, `{"documentId":%q,"status":"QUEUED","deduplicated":false}`, d.id)
	case "status":
		if serie := s.estados[d.nombre]; d.estado != "READY" && d.estado != "DELETED" {
			if serie == nil {
				serie = []string{"PROCESSING", "READY"}
			}
			d.estado = serie[min(d.consultas, len(serie)-1)]
			d.consultas++
		}
		det := s.detalle[d.nombre]
		json.NewEncoder(w).Encode(map[string]any{"documentId": d.id, "status": d.estado,
			"rejectionCode": nulo(det[0]), "failureDetail": nulo(det[1]), "stages": []any{}})
	case "get":
		json.NewEncoder(w).Encode(map[string]any{"id": d.id, "filename": d.nombre, "status": d.estado, "tags": d.tags})
	case "patch":
		var c struct {
			Title *string
			Tags  []string
		}
		json.NewDecoder(r.Body).Decode(&c)
		if c.Title != nil {
			s.t.Error("no debe cambiar el título")
		}
		if d.estado != "READY" {
			s.t.Errorf("etiquetas cambiadas con el documento en %s", d.estado)
		}
		if c.Tags != nil {
			d.tags = c.Tags
		}
		io.WriteString(w, `{}`)
	case "delete":
		if d.estado != "AWAITING_UPLOAD" {
			s.t.Errorf("se borra un documento en %s", d.estado)
		}
		d.estado = "DELETED"
		w.WriteHeader(204)
	case "discover":
		if s.creditos == 0 {
			errorHTTP(w, 402, "CREDITS_EXHAUSTED", `{"granted":1,"consumed":1,"periodEnd":"2026-12-31"}`)
			return
		}
		if d.estado != "READY" {
			errorHTTP(w, 409, "INVALID_DOCUMENT_STATE", `{}`)
			return
		}
		if d.activo {
			w.WriteHeader(409) // sin «error»: es la respuesta normal con otro status
			fmt.Fprintf(w, `{"runId":"run-%s","documentId":%q,"status":"queued","pollUrl":"x","alreadyRunning":true}`, d.id, d.id)
			return
		}
		s.creditos--
		d.runs++
		d.activo = true
		w.WriteHeader(202)
		fmt.Fprintf(w, `{"runId":"run-%s","documentId":%q,"status":"queued","pollUrl":"x","alreadyRunning":false}`, d.id, d.id)
	case "latest":
		if d.runs == 0 {
			fmt.Fprintf(w, `{"documentId":%q,"hasRun":false,"latestRun":null}`, d.id)
			return
		}
		fmt.Fprintf(w, `{"documentId":%q,"hasRun":true,"latestRun":{"runId":"run-%s","status":"running","proposalsCreated":0,"result":null}}`, d.id, d.id)
	case "run":
		d.activo = false
		fmt.Fprintf(w, `{"runId":"run-%s","documentId":%q,%s}`, d.id, d.id, s.resultado)
	}
}

func nulo(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *servidorDeDocs) intent(w http.ResponseWriter, r *http.Request) {
	var c struct {
		Filename, DeclaredMime string
		SizeBytes              int64
		Tags                   *[]string
	}
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil || c.Tags == nil {
		s.t.Errorf("intent: cuerpo no válido (%v, tags=%v)", err, c.Tags)
		w.WriteHeader(400)
		return
	}
	mimes := map[string]string{".pdf": "application/pdf", ".md": "text/markdown", ".markdown": "text/markdown",
		".txt": "text/plain", ".html": "text/html", ".htm": "text/html",
		".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document"}
	if want := mimes[strings.ToLower(filepath.Ext(c.Filename))]; c.DeclaredMime != want {
		s.t.Errorf("%s: declaredMime = %q, se esperaba %q", c.Filename, c.DeclaredMime, want)
	}
	if c.SizeBytes > 100<<20 {
		errorHTTP(w, 400, "DOCUMENT_TOO_LARGE", `{"maxBytes":104857600}`)
		return
	}
	abiertas := 0
	for _, d := range s.docs {
		if d.estado == "AWAITING_UPLOAD" {
			abiertas++
		}
	}
	if abiertas >= 10 {
		errorHTTP(w, 429, "TOO_MANY_CONCURRENT_UPLOADS", `{"limit":10}`)
		return
	}
	id := fmt.Sprintf("doc-%d", s.veces["intent"])
	s.docs = append(s.docs, &docFalso{id: id, nombre: c.Filename, mime: c.DeclaredMime, declarado: c.SizeBytes,
		tags: *c.Tags, estado: "AWAITING_UPLOAD"})
	fmt.Fprintf(w, `{"documentId":%q,"uploadUrl":"%s/%s/content","uploadExpiresAt":"2026-12-22T09:15:00Z","requiredHeaders":{"Content-Type":%q}}`,
		id, baseDocs, id, c.DeclaredMime)
}

func tieneClave(r *http.Request) bool {
	k, v := auth.Credential{Kind: auth.KindAPIKey, Token: clavePush}.Header()
	return r.Header.Get(k) == v
}
