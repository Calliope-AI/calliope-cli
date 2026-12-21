package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
)

// servidorDeCargas simula /data-loads según docs/api/data-loads-api.md de
// calliope-data: estados, validación del commit contra lo subido y repetición
// segura de cada paso. Lo que varía por test entra por los campos.
type servidorDeCargas struct {
	t  *testing.T
	mu sync.Mutex

	// intercepta, si devuelve true, ha respondido ella. paso es "orgs",
	// "open", "files", "commit", "get" o "delete"; n cuenta desde 1.
	intercepta func(paso string, n int, w http.ResponseWriter, r *http.Request) bool
	// estados son las respuestas sucesivas del GET; la última se repite.
	estados []string

	veces    map[string]int
	pasos    []string
	apertura map[string]json.RawMessage // cuerpo del último open
	subidos  map[string]string          // nombre → sha256
	commit   []map[string]string
	estado   string
}

const basePush = "/v1/organizations/11111111-aaaa-bbbb-cccc-000000000001/data-loads"

const completada = `{"loadId":"load-1","status":"COMPLETED","table":"erp.facturas","mode":"upsert","key":["id"],
 "result":{"rowsReceived":1200,"rowsInserted":200,"rowsUpdated":1000,"rowsTotal":45200,"filesLoaded":1,"filesSkipped":0},
 "warnings":[{"code":"OTRO","message":"m","details":{"a":1}}],
 "campoFuturo":{"x":[1]}}`

func enEstado(s string) string {
	return fmt.Sprintf(`{"loadId":"load-1","status":%q,"table":"erp.facturas","mode":"upsert"}`, s)
}

func fallida(code string, retryable bool, details string) string {
	return fmt.Sprintf(`{"loadId":"load-1","status":"FAILED","table":"erp.facturas","mode":"upsert",
	 "error":{"code":%q,"message":"Mensaje del servidor.","retryable":%v,"details":%s}}`, code, retryable, details)
}

func errorHTTP(w http.ResponseWriter, status int, code, details string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":%q,"message":"Mensaje del servidor.","status":%d,"details":%s}`, code, status, details)
}

func nuevoServidorDeCargas(t *testing.T) *servidorDeCargas {
	return &servidorDeCargas{t: t, veces: map[string]int{}, subidos: map[string]string{}, estados: []string{completada}}
}

func (s *servidorDeCargas) cuantas(paso string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.veces[paso]
}

func (s *servidorDeCargas) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	paso := map[string]string{
		"GET /v1/organizations":               "orgs",
		"POST " + basePush:                    "open",
		"POST " + basePush + "/load-1/files":  "files",
		"POST " + basePush + "/load-1/commit": "commit",
		"GET " + basePush + "/load-1":         "get",
		"DELETE " + basePush + "/load-1":      "delete",
	}[r.Method+" "+path.Clean(r.URL.Path)]
	if paso == "" {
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
	switch paso {
	case "orgs":
		io.WriteString(w, `[{"id":"22222222-aaaa-bbbb-cccc-000000000002","name":"otra"},{"id":"11111111-aaaa-bbbb-cccc-000000000001","name":"acme"}]`)
	case "open":
		s.apertura = nil
		if err := json.NewDecoder(r.Body).Decode(&s.apertura); err != nil {
			s.t.Errorf("open: %v", err)
		}
		s.estado = "OPEN"
		w.WriteHeader(201)
		io.WriteString(w, `{"loadId":"load-1","status":"OPEN","table":"erp.facturas","tableExists":true,"mode":"upsert","expiresAt":"2026-12-22T09:15:00Z"}`)
	case "files":
		mr, err := r.MultipartReader()
		if err != nil {
			s.t.Errorf("files: %v", err)
			return
		}
		p, err := mr.NextPart()
		if err != nil || p.FormName() != "file" {
			s.t.Errorf("files: se esperaba el campo «file» (%v)", err)
			return
		}
		h := sha256.New()
		size, _ := io.Copy(h, p)
		sha := hex.EncodeToString(h.Sum(nil))
		if previo, ok := s.subidos[p.FileName()]; ok {
			if previo != sha {
				errorHTTP(w, 409, "FILE_NAME_CONFLICT", `{}`)
				return
			}
		} else {
			s.subidos[p.FileName()] = sha
			w.WriteHeader(201)
		}
		json.NewEncoder(w).Encode(map[string]any{"fileId": "f", "name": p.FileName(), "sizeBytes": size, "sha256": sha})
	case "commit":
		var c struct{ Files []map[string]string }
		json.NewDecoder(r.Body).Decode(&c)
		s.commit = c.Files
		if s.estado == "OPEN" {
			if len(c.Files) != len(s.subidos) {
				errorHTTP(w, 409, "FILES_MISMATCH", `{}`)
				return
			}
			for _, f := range c.Files {
				if s.subidos[f["name"]] != f["sha256"] {
					errorHTTP(w, 409, "FILES_MISMATCH", `{"different":["`+f["name"]+`"]}`)
					return
				}
			}
			s.estado = "QUEUED"
			w.WriteHeader(202)
		}
		io.WriteString(w, enEstado("QUEUED"))
	case "get":
		io.WriteString(w, s.estados[min(n, len(s.estados))-1])
	case "delete":
		if s.estado != "OPEN" && s.estado != "CANCELLED" {
			errorHTTP(w, 409, "LOAD_NOT_OPEN", fmt.Sprintf(`{"status":%q}`, s.estado))
			return
		}
		s.estado = "CANCELLED"
		w.WriteHeader(204)
	}
}

func (s *servidorDeCargas) secuencia() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.pasos, " ")
}
