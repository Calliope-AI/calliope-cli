package sdk

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Calliope-AI/calliope-cli/internal/auth"
)

const claveDePrueba = "cal_live_inventada_123"

func clienteDeSubida(t *testing.T, opts Options, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	opts.BaseURL = srv.URL
	opts.Credential = auth.Credential{Kind: auth.KindAPIKey, Token: claveDePrueba}
	return New(opts)
}

func parteDe(name, contenido string) *FilePart {
	return &FilePart{Field: "file", Name: name, Size: int64(len(contenido)),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(contenido)), nil }}
}

func TestSendConservaElCuerpoDelError(t *testing.T) {
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(409)
		w.Write([]byte(`{"error":"KEY_MISMATCH","message":"La clave es otra.","status":409,"details":{"currentKey":["id"]}}`))
	})
	err := c.Send(context.Background(), Request{Method: "POST", Path: "/x", Body: map[string]string{"a": "b"}}, nil)

	var api *APIError
	if !errors.As(err, &api) {
		t.Fatalf("se esperaba *APIError, fue %T: %v", err, err)
	}
	if api.Status != 409 || api.Code != "KEY_MISMATCH" || api.Message != "La clave es otra." || api.RetryAfter != 7*time.Second {
		t.Errorf("error = %+v", api)
	}
	if k, _ := api.Details["currentKey"].([]any); len(k) != 1 || k[0] != "id" {
		t.Errorf("details = %v", api.Details)
	}
}

// Un proxy intermedio responde HTML: no hay código, pero el status se conserva.
func TestSendAceptaErroresSinJSON(t *testing.T) {
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		w.Write([]byte("<html>Bad Gateway</html>"))
	})
	err := c.Send(context.Background(), Request{Method: "GET", Path: "/x"}, nil)
	var api *APIError
	if !errors.As(err, &api) || api.Status != 502 || api.Code != "" {
		t.Fatalf("error = %#v", err)
	}
	if strings.Contains(err.Error(), "html") {
		t.Errorf("el mensaje arrastra el cuerpo del proxy: %q", err)
	}
}

func TestSendOcultaLaClaveSiElServidorLaRepite(t *testing.T) {
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"X","message":"clave ` + r.Header.Get("X-API-Key") + `","details":{"k":"` + r.Header.Get("X-API-Key") + `"}}`))
	})
	err := c.Send(context.Background(), Request{Method: "GET", Path: "/x"}, nil)
	var api *APIError
	if !errors.As(err, &api) {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(api.Message, claveDePrueba) || strings.Contains(api.Details["k"].(string), claveDePrueba) {
		t.Errorf("la clave aparece en el error: %+v", api)
	}
}

// http.Client reenvía X-API-Key al seguir una redirección a otro servidor
// (solo retira Authorization), así que Send no las sigue.
func TestSendNoEnviaLaClaveAOtroServidor(t *testing.T) {
	var visitas atomic.Int32
	otro := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { visitas.Add(1) }))
	defer otro.Close()
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otro.URL, http.StatusTemporaryRedirect)
	})
	err := c.Send(context.Background(), Request{Method: "GET", Path: "/x"}, nil)
	var api *APIError
	if !errors.As(err, &api) || api.Status != 307 {
		t.Errorf("error = %v, se esperaba un *APIError 307", err)
	}
	if visitas.Load() != 0 {
		t.Error("se siguió la redirección con la clave puesta")
	}
}

func TestSendSubeElFicheroComoMultipart(t *testing.T) {
	var nombre, contenido, clave string
	var largo int64
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		largo, clave = r.ContentLength, r.Header.Get("X-API-Key")
		f, h, err := r.FormFile("file")
		if err != nil {
			t.Errorf("FormFile: %v", err)
			return
		}
		b, _ := io.ReadAll(f)
		nombre, contenido = h.Filename, string(b)
		w.Write([]byte(`{"name":"ok"}`))
	})
	var out struct{ Name string }
	if err := c.Send(context.Background(), Request{Method: "POST", Path: "/f", File: parteDe("año 1.csv", "a,b\n1,2\n")}, &out); err != nil {
		t.Fatal(err)
	}
	if nombre != "año 1.csv" || contenido != "a,b\n1,2\n" || out.Name != "ok" || clave != claveDePrueba {
		t.Errorf("nombre=%q contenido=%q out=%+v", nombre, contenido, out)
	}
	if largo <= int64(len(contenido)) {
		t.Errorf("Content-Length = %d: debe conocerse de antemano", largo)
	}
}

// Los documentos se suben con el fichero como cuerpo, y cada reintento vuelve a
// leerlo entero.
func TestSendSubeElFicheroSinEnvoltura(t *testing.T) {
	var intentos int
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		intentos++
		b, _ := io.ReadAll(r.Body)
		if string(b) != "# Título" || r.ContentLength != int64(len("# Título")) || r.Header.Get("Content-Type") != "text/markdown" {
			t.Errorf("cuerpo=%q largo=%d tipo=%q", b, r.ContentLength, r.Header.Get("Content-Type"))
		}
		if intentos == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	})
	f := parteDe("a.md", "# Título")
	f.ContentType = "text/markdown"
	err := RetryPolicy{Retries: 1, Base: time.Millisecond, Max: time.Millisecond}.Do(context.Background(), func() error {
		return c.UploadDocumentContent(context.Background(), "mi org", "d/1", *f)
	})
	if err != nil || intentos != 2 {
		t.Errorf("err=%v intentos=%d", err, intentos)
	}
}

// lento entrega n bytes con una pausa antes de cada uno.
type lento struct {
	n     int
	pausa time.Duration
}

func (l *lento) Read(p []byte) (int, error) {
	if l.n == 0 {
		return 0, io.EOF
	}
	time.Sleep(l.pausa)
	l.n--
	p[0] = 'x'
	return 1, nil
}

func TestUnaSubidaLargaNoLaCortaElTimeoutGlobal(t *testing.T) {
	c := clienteDeSubida(t, Options{Timeout: 100 * time.Millisecond, UploadStallTimeout: 300 * time.Millisecond}, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Write([]byte(`{}`))
	})
	parte := &FilePart{Field: "file", Name: "a.csv", Size: 10,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(&lento{n: 10, pausa: 50 * time.Millisecond}), nil }}
	if err := c.Send(context.Background(), Request{Method: "POST", Path: "/f", File: parte}, nil); err != nil {
		t.Errorf("la subida tardó más que Timeout pero avanzaba: %v", err)
	}
}

// Sin límite total hace falta otro: una conexión muerta no puede dejar un
// cron colgado para siempre.
func TestUnaSubidaParadaSeCorta(t *testing.T) {
	fin := make(chan struct{})
	c := clienteDeSubida(t, Options{UploadStallTimeout: 100 * time.Millisecond}, func(w http.ResponseWriter, r *http.Request) { <-fin })
	defer close(fin)
	const size = 64 << 20
	parte := &FilePart{Field: "file", Name: "a.csv", Size: size,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(io.LimitReader(ceros{}, size)), nil }}
	err := c.Send(context.Background(), Request{Method: "POST", Path: "/f", File: parte}, nil)
	var tr *TransportError
	if !errors.As(err, &tr) || !IsTemporary(err) {
		t.Errorf("error = %v, se esperaba un *TransportError temporal", err)
	}
}

func TestSendCortaUnaPeticionJSONQueNoResponde(t *testing.T) {
	fin := make(chan struct{})
	c := clienteDeSubida(t, Options{Timeout: 50 * time.Millisecond}, func(w http.ResponseWriter, r *http.Request) { <-fin })
	defer close(fin)
	err := c.Send(context.Background(), Request{Method: "GET", Path: "/x"}, nil)
	var tr *TransportError
	if !errors.As(err, &tr) || !tr.Timeout {
		t.Errorf("error = %v, se esperaba un *TransportError por tiempo", err)
	}
}

type ceros struct{}

func (ceros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestLaSubidaNoCargaElFicheroEnMemoria(t *testing.T) {
	const size = 128 << 20
	var recibido atomic.Int64
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		recibido.Store(n)
		w.Write([]byte(`{}`))
	})
	parte := &FilePart{Field: "file", Name: "a.csv", Size: size,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(io.LimitReader(ceros{}, size)), nil }}

	var antes, despues runtime.MemStats
	runtime.ReadMemStats(&antes)
	if err := c.Send(context.Background(), Request{Method: "POST", Path: "/f", File: parte}, nil); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&despues)
	if recibido.Load() < size {
		t.Fatalf("llegaron %d bytes", recibido.Load())
	}
	if n := despues.TotalAlloc - antes.TotalAlloc; n > 16<<20 {
		t.Errorf("subir 128 MiB reservó %d MiB", n>>20)
	}
}

// Un fichero ilegible no es un fallo de red: reintentarlo no lo arregla.
func TestUnFalloDeLecturaLocalNoEsTemporal(t *testing.T) {
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) })
	casos := map[string]*FilePart{
		"no se abre": {Field: "file", Name: "a", Size: 1, Open: func() (io.ReadCloser, error) { return nil, os.ErrPermission }},
		"más corto":  {Field: "file", Name: "a", Size: 99, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("x")), nil }},
	}
	for nombre, parte := range casos {
		t.Run(nombre, func(t *testing.T) {
			err := c.Send(context.Background(), Request{Method: "POST", Path: "/f", File: parte}, nil)
			var local *FileError
			if !errors.As(err, &local) || IsTemporary(err) {
				t.Errorf("error = %T %v, se esperaba *FileError no temporal", err, err)
			}
		})
	}
}

func TestSendDevuelveLaCancelacionTalCual(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := clienteDeSubida(t, Options{}, func(w http.ResponseWriter, r *http.Request) { cancel(); <-r.Context().Done() })
	err := c.Send(ctx, Request{Method: "GET", Path: "/x"}, nil)
	if !errors.Is(err, context.Canceled) || IsTemporary(err) {
		t.Errorf("error = %v: una cancelación no se reintenta", err)
	}
}

func TestLosErroresDeRedNoEnseñanLaURL(t *testing.T) {
	c := New(Options{BaseURL: "http://usuario:secreto@127.0.0.1:1", Credential: auth.Credential{Kind: auth.KindAPIKey, Token: claveDePrueba}})
	err := c.Send(context.Background(), Request{Method: "GET", Path: "/x"}, nil)
	if err == nil || strings.Contains(err.Error(), "secreto") || !IsTemporary(err) {
		t.Errorf("error = %v", err)
	}
}

// --- Reintentos ---

func TestRetryReintentaSoloLoTemporal(t *testing.T) {
	casos := []struct {
		err      error
		llamadas int
	}{
		{&TransportError{}, 4},
		{&APIError{Status: 429}, 4}, {&APIError{Status: 502}, 4}, {&APIError{Status: 503}, 4}, {&APIError{Status: 504}, 4},
		{&APIError{Status: 500}, 1}, {&APIError{Status: 409}, 1}, {&APIError{Status: 401}, 1},
		{&FileError{}, 1},
	}
	for _, caso := range casos {
		n := 0
		p := RetryPolicy{Retries: 3, Base: time.Microsecond, Max: time.Millisecond}
		err := p.Do(context.Background(), func() error { n++; return caso.err })
		if n != caso.llamadas || err != caso.err {
			t.Errorf("%#v: %d llamadas y error %v, se esperaban %d", caso.err, n, err, caso.llamadas)
		}
	}
}

func TestRetryEsperaCadaVezMas(t *testing.T) {
	var esperas []time.Duration
	p := RetryPolicy{Retries: 4, Base: time.Millisecond, Max: 5 * time.Millisecond,
		OnRetry: func(_ error, d time.Duration) { esperas = append(esperas, d) }}
	p.Do(context.Background(), func() error { return &TransportError{} })
	quiero := []time.Duration{1, 2, 4, 5}
	for i := range quiero {
		if len(esperas) != 4 || esperas[i] != quiero[i]*time.Millisecond {
			t.Fatalf("esperas = %v, se esperaba %v ms", esperas, quiero)
		}
	}
}

func TestRetryRespetaRetryAfterYLaCancelacion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var espera time.Duration
	p := RetryPolicy{Retries: 4, Base: time.Millisecond, Max: time.Millisecond,
		OnRetry: func(_ error, d time.Duration) { espera = d; cancel() }}
	n := 0
	err := p.Do(ctx, func() error { n++; return &APIError{Status: 429, RetryAfter: 20 * time.Second} })
	if espera != 20*time.Second || n != 1 || !errors.Is(err, context.Canceled) {
		t.Errorf("espera=%v llamadas=%d err=%v", espera, n, err)
	}
}
