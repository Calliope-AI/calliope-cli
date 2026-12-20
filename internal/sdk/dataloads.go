package sdk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// Cargas de datos: POST /v1/organizations/{id}/data-loads y siguientes. El
// contrato es docs/api/data-loads-api.md de calliope-data. A diferencia del
// resto del CLI, aquí la organización va por id, no por nombre.
//
// Cada método hace un solo intento; todos se pueden repetir con RetryPolicy.

// Estados finales de una carga.
const (
	LoadCompleted = "COMPLETED"
	LoadNoChanges = "NO_CHANGES"
	LoadFailed    = "FAILED"
	LoadCancelled = "CANCELLED"
	LoadExpired   = "EXPIRED"
)

// OpenLoadRequest abre una carga. Key es un puntero porque el contrato
// distingue «sin clave» (se conserva la guardada) de «clave vacía» (se olvida).
type OpenLoadRequest struct {
	Table        string    `json:"table"`
	Datasource   string    `json:"datasource,omitempty"`
	Mode         string    `json:"mode"`
	Key          *[]string `json:"key,omitempty"`
	NoSamples    []string  `json:"noSamples,omitempty"`
	AllowSamples []string  `json:"allowSamples,omitempty"`
}

// LoadFile identifica un fichero en el commit.
type LoadFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// DataLoad es el estado de una carga. Raw es el cuerpo tal como llegó, con los
// campos que esta versión del CLI no conozca.
type DataLoad struct {
	LoadID   string        `json:"loadId"`
	Status   string        `json:"status"`
	Table    string        `json:"table"`
	Result   LoadResult    `json:"result"`
	Warnings []LoadWarning `json:"warnings"`
	Error    *LoadError    `json:"error"`

	Raw json.RawMessage `json:"-"`
}

// UnmarshalJSON conserva además el cuerpo original en Raw.
func (l *DataLoad) UnmarshalJSON(b []byte) error {
	type plano DataLoad
	if err := json.Unmarshal(b, (*plano)(l)); err != nil {
		return err
	}
	l.Raw = append(json.RawMessage(nil), b...)
	return nil
}

// Final indica si la carga ya no va a cambiar de estado.
func (l *DataLoad) Final() bool {
	switch l.Status {
	case LoadCompleted, LoadNoChanges, LoadFailed, LoadCancelled, LoadExpired:
		return true
	}
	return false
}

// LoadResult son los recuentos de una carga terminada.
type LoadResult struct {
	RowsReceived   int64           `json:"rowsReceived"`
	RowsInserted   int64           `json:"rowsInserted"`
	RowsUpdated    *int64          `json:"rowsUpdated"` // solo en upsert
	RowsTotal      int64           `json:"rowsTotal"`
	FilesSkipped   int             `json:"filesSkipped"`
	ColumnsAdded   []string        `json:"columnsAdded"`
	ColumnsRemoved []string        `json:"columnsRemoved"`
	ColumnsWidened []WidenedColumn `json:"columnsWidened"`
}

// WidenedColumn es una columna cuyo tipo se amplió sin pérdida.
type WidenedColumn struct {
	Column string `json:"column"`
	From   string `json:"from"`
	To     string `json:"to"`
}

// LoadWarning es un aviso de una carga que sí terminó.
type LoadWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// LoadError es el motivo de una carga en FAILED.
type LoadError struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details"`
}

func (c *Client) loadPath(orgID, loadID, suffix string) string {
	p := c.OrgPath(orgID, "/data-loads")
	if loadID != "" {
		p += "/" + url.PathEscape(loadID)
	}
	return p + suffix
}

// OpenDataLoad abre una carga. No toca la tabla.
func (c *Client) OpenDataLoad(ctx context.Context, orgID string, r OpenLoadRequest) (*DataLoad, error) {
	return c.sendLoad(ctx, Request{Method: http.MethodPost, Path: c.loadPath(orgID, "", ""), Body: r})
}

// UploadLoadFile sube un fichero y devuelve el nombre con el que el servidor
// lo ha registrado, que es el que hay que citar en el commit.
func (c *Client) UploadLoadFile(ctx context.Context, orgID, loadID string, f FilePart) (string, error) {
	f.Field = "file"
	var out struct {
		Name string `json:"name"`
	}
	err := c.Send(ctx, Request{Method: http.MethodPost, Path: c.loadPath(orgID, loadID, "/files"), File: &f}, &out)
	if err != nil {
		return "", err
	}
	if out.Name == "" {
		return f.Name, nil
	}
	return out.Name, nil
}

// CommitDataLoad cierra la carga con la lista completa de ficheros y la encola.
func (c *Client) CommitDataLoad(ctx context.Context, orgID, loadID string, files []LoadFile) (*DataLoad, error) {
	return c.sendLoad(ctx, Request{Method: http.MethodPost, Path: c.loadPath(orgID, loadID, "/commit"),
		Body: map[string]any{"files": files}})
}

// GetDataLoad consulta el estado de una carga.
func (c *Client) GetDataLoad(ctx context.Context, orgID, loadID string) (*DataLoad, error) {
	return c.sendLoad(ctx, Request{Method: http.MethodGet, Path: c.loadPath(orgID, loadID, "")})
}

// CancelDataLoad abandona una carga abierta.
func (c *Client) CancelDataLoad(ctx context.Context, orgID, loadID string) error {
	return c.Send(ctx, Request{Method: http.MethodDelete, Path: c.loadPath(orgID, loadID, "")}, nil)
}

func (c *Client) sendLoad(ctx context.Context, r Request) (*DataLoad, error) {
	var out DataLoad
	if err := c.Send(ctx, r, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
