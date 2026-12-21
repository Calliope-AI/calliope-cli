package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

// Este fichero es la otra forma de hablar con el backend, junto a Client.Do:
// Send conserva el error estructurado que devuelve la API, sube ficheros en
// streaming y distingue los fallos que merece la pena reintentar (RetryPolicy).
// La usan los comandos que escriben; los de lectura siguen con Do.

// Request es una petición de Send. Lleva Body (JSON), File (un fichero) o nada.
type Request struct {
	Method string
	Path   string
	Body   any
	File   *FilePart
}

// FilePart es un fichero que se sube en streaming. Open se llama en cada
// intento, porque un reintento tiene que volver a leer desde el principio.
//
// Va en una envoltura multipart (Field y Name), salvo que tenga ContentType:
// entonces el fichero es el cuerpo entero de la petición.
type FilePart struct {
	Field       string
	Name        string
	ContentType string
	Size        int64
	Open        func() (io.ReadCloser, error)
}

// APIError es una respuesta de error del backend. Error() no incluye el texto
// del servidor: decidir qué se enseña es cosa de quien conoce el endpoint.
type APIError struct {
	Status     int
	Code       string
	Message    string
	Details    map[string]any
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Calliope Data respondió HTTP %d (%s).", e.Status, e.Code)
	}
	return fmt.Sprintf("Calliope Data respondió HTTP %d.", e.Status)
}

// TransportError es un fallo de red: no llegó una respuesta completa.
type TransportError struct {
	Timeout bool
	cause   error
}

// Error no incluye la causa: la de net/http lleva la URL completa.
func (e *TransportError) Error() string {
	if e.Timeout {
		return "Calliope Data no respondió a tiempo."
	}
	return "No se pudo contactar con Calliope Data."
}

func (e *TransportError) Unwrap() error { return e.cause }

// FileError es un fallo al leer el fichero local durante la subida.
type FileError struct{ cause error }

func (e *FileError) Error() string { return "No se pudo leer el fichero que se estaba subiendo." }
func (e *FileError) Unwrap() error { return e.cause }

// IsTemporary indica si repetir la misma petición puede funcionar.
func IsTemporary(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		switch api.Status {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var tr *TransportError
	return errors.As(err, &tr)
}

// maxErrorBody acota lo que se lee de una respuesta de error.
const maxErrorBody = 1 << 20

var (
	errStalled = errors.New("sdk: la conexión dejó de avanzar")
	errShort   = errors.New("sdk: el fichero es más corto de lo esperado")
)

// Send ejecuta una petición una sola vez y decodifica la respuesta en out (si
// no es nil). Devuelve *APIError, *TransportError o *FileError; si ctx termina,
// devuelve su error tal cual.
func (c *Client) Send(ctx context.Context, r Request, out any) error {
	// El reloj corta por inactividad. En una petición JSON no se rearma nunca,
	// así que equivale al límite total de Do; en una subida se rearma con cada
	// lectura del fichero.
	limite := c.timeout
	if r.File != nil {
		limite = c.uploadStall
	}
	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	reloj := time.AfterFunc(limite, func() { cancel(errStalled) })
	defer reloj.Stop()

	var (
		cuerpo      io.Reader
		contentType string
		largo       int64
		fichero     *fileReader
	)
	switch {
	case r.File != nil:
		f, err := r.File.Open()
		if err != nil {
			return &FileError{cause: err}
		}
		defer f.Close()
		fichero = &fileReader{r: f, falta: r.File.Size,
			avance: func() { reloj.Reset(c.uploadStall) },
			fin:    func() { reloj.Reset(c.uploadResponse) }}

		if r.File.ContentType != "" {
			cuerpo, largo, contentType = fichero, r.File.Size, r.File.ContentType
			break
		}
		// La envoltura multipart se genera aparte para conocer el tamaño
		// total de antemano: sin él se enviaría «chunked» y el servidor no
		// podría rechazar un fichero demasiado grande antes de recibirlo.
		var sobre bytes.Buffer
		mw := multipart.NewWriter(&sobre)
		if _, err := mw.CreateFormFile(r.File.Field, r.File.Name); err != nil {
			return err
		}
		corte := sobre.Len()
		if err := mw.Close(); err != nil {
			return err
		}
		antes, despues := sobre.Bytes()[:corte], sobre.Bytes()[corte:]
		cuerpo = io.MultiReader(bytes.NewReader(antes), fichero, bytes.NewReader(despues))
		largo = int64(sobre.Len()) + r.File.Size
		contentType = mw.FormDataContentType()
	case r.Body != nil:
		b, err := json.Marshal(r.Body)
		if err != nil {
			return err
		}
		cuerpo, largo, contentType = bytes.NewReader(b), int64(len(b)), "application/json"
	}

	req, err := c.newRequest(rctx, r.Method, r.Path, cuerpo, contentType)
	if err != nil {
		return err
	}
	req.ContentLength = largo

	falloDeRed := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if fichero != nil {
			if e := fichero.error(); e != nil {
				return &FileError{cause: e}
			}
		}
		return &TransportError{Timeout: context.Cause(rctx) == errStalled || isTimeout(err), cause: err}
	}

	resp, err := c.send.Do(req)
	if err != nil {
		return falloDeRed(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		// Si el cuerpo del error se corta, el status ya dice lo importante.
		crudo, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return c.apiError(resp, crudo)
	}
	crudo, err := io.ReadAll(resp.Body)
	if err != nil {
		return falloDeRed(err)
	}
	if out == nil || len(bytes.TrimSpace(crudo)) == 0 {
		return nil
	}
	if err := json.Unmarshal(c.redact(crudo), out); err != nil {
		return output.NewError(output.CodeGeneric,
			"La respuesta de Calliope Data no tiene el formato esperado.",
			"Comprueba la conectividad y la versión del backend con: calliope doctor")
	}
	return nil
}

func (c *Client) apiError(resp *http.Response, crudo []byte) *APIError {
	e := &APIError{Status: resp.StatusCode}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	var cuerpo struct {
		Error   string         `json:"error"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	}
	if json.Unmarshal(c.redact(crudo), &cuerpo) == nil {
		e.Code, e.Message, e.Details = cuerpo.Error, cuerpo.Message, cuerpo.Details
	}
	return e
}

// redact retira la credencial de una respuesta, por si el servidor la repite.
// Un token de pocos caracteres (solo en tests) coincidiría con texto normal.
func (c *Client) redact(b []byte) []byte {
	if len(c.cred.Token) < 8 {
		return b
	}
	return bytes.ReplaceAll(b, []byte(c.cred.Token), []byte("[clave oculta]"))
}

// fileReader vigila la lectura del fichero local: avisa de cada avance y
// recuerda el fallo de lectura, que net/http devolvería mezclado con los de red.
type fileReader struct {
	r           io.Reader
	falta       int64
	avance, fin func()

	mu    sync.Mutex
	fallo error
}

func (f *fileReader) Read(p []byte) (int, error) {
	if f.falta == 0 {
		// Lo que se haya añadido al fichero después de medirlo no se envía:
		// ya no cabe en el tamaño anunciado.
		f.fin()
		return 0, io.EOF
	}
	if int64(len(p)) > f.falta {
		p = p[:f.falta]
	}
	n, err := f.r.Read(p)
	f.falta -= int64(n)
	f.avance()
	if err == io.EOF {
		if f.falta == 0 {
			err = nil // el EOF llega en la siguiente lectura
		} else {
			err = errShort
		}
	}
	// Si el servidor responde antes de tiempo, net/http cierra el fichero a
	// media lectura: eso no es un fallo del fichero.
	if err != nil && !errors.Is(err, os.ErrClosed) {
		f.mu.Lock()
		f.fallo = err
		f.mu.Unlock()
	}
	return n, err
}

func (f *fileReader) error() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fallo
}

// maxRetryAfter acota la espera que puede pedir el servidor en Retry-After.
const maxRetryAfter = 2 * time.Minute

// RetryPolicy repite una petición mientras el fallo sea temporal, doblando la
// espera desde Base hasta Max. Úsala solo con operaciones que se pueden repetir.
type RetryPolicy struct {
	Retries   int
	Base, Max time.Duration
	// OnRetry, si no es nil, se llama antes de cada espera.
	OnRetry func(err error, wait time.Duration)
}

// DefaultRetryPolicy aguanta alrededor de un minuto y medio: lo bastante para
// un reinicio del backend, no tanto como para que un cron parezca colgado.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{Retries: 8, Base: time.Second, Max: 15 * time.Second}
}

// Do llama a fn hasta que funcione, falle de forma definitiva, se agoten los
// reintentos (devuelve el último error) o termine ctx (devuelve su error).
func (p RetryPolicy) Do(ctx context.Context, fn func() error) error {
	espera := p.Base
	for intento := 0; ; intento++ {
		err := fn()
		if err == nil || !IsTemporary(err) || intento >= p.Retries {
			return err
		}
		esta := espera
		var api *APIError
		if errors.As(err, &api) && api.RetryAfter > esta {
			esta = min(api.RetryAfter, maxRetryAfter)
		}
		if p.OnRetry != nil {
			p.OnRetry(err, esta)
		}
		if err := Sleep(ctx, esta); err != nil {
			return err
		}
		espera = min(espera*2, p.Max)
	}
}

// Sleep espera d, o menos si ctx termina antes; en ese caso devuelve su error.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return ctx.Err()
	}
}
