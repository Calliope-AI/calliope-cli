package sdk

import (
	"context"
	"net/http"
	"net/url"
)

// Subida de documentos: /v1/organizations/{nombre}/documents (DocumentController
// de calliope-data). A diferencia de las cargas de datos, aquí la organización
// va por nombre. Cada método hace un solo intento.

// Estados de un documento que el CLI distingue; el resto son «en proceso».
const (
	DocumentReady    = "READY"
	DocumentFailed   = "FAILED"   // fallo del sistema: la cola puede reintentarlo
	DocumentRejected = "REJECTED" // el fichero no sirve: definitivo
	DocumentDeleted  = "DELETED"
)

// UploadIntentRequest anuncia un documento antes de enviar su contenido.
type UploadIntentRequest struct {
	Filename     string   `json:"filename"`
	SizeBytes    int64    `json:"sizeBytes"`
	DeclaredMime string   `json:"declaredMime"`
	Tags         []string `json:"tags"`
}

// CompletedUpload es la respuesta al cerrar una subida. Con Deduplicated,
// DocumentID es el de un documento que ya existía con el mismo contenido, y
// el que se acaba de subir deja de existir.
type CompletedUpload struct {
	DocumentID   string `json:"documentId"`
	Status       string `json:"status"`
	Deduplicated bool   `json:"deduplicated"`
}

// DocumentStatus es el estado del procesamiento de un documento.
type DocumentStatus struct {
	Status        string `json:"status"`
	RejectionCode string `json:"rejectionCode"`
	FailureDetail string `json:"failureDetail"`
}

// KnowledgeRun es un análisis de un documento en busca de conceptos.
type KnowledgeRun struct {
	RunID            string `json:"runId"`
	Status           string `json:"status"` // queued, running, done, failed
	ProposalsCreated int    `json:"proposalsCreated"`
	Result           struct {
		SkippedReason string `json:"skippedReason"`
	} `json:"result"`
}

func (c *Client) documentPath(org, id, suffix string) string {
	return c.OrgPath(org, "/documents/"+url.PathEscape(id)+suffix)
}

// CreateUploadIntent registra un documento pendiente de contenido y devuelve su id.
func (c *Client) CreateUploadIntent(ctx context.Context, org string, r UploadIntentRequest) (string, error) {
	if r.Tags == nil {
		r.Tags = []string{} // la API no admite null
	}
	var out struct {
		DocumentID string `json:"documentId"`
	}
	err := c.Send(ctx, Request{Method: http.MethodPost, Path: c.OrgPath(org, "/documents/upload-intent"), Body: r}, &out)
	return out.DocumentID, err
}

// UploadDocumentContent envía los bytes del fichero, sin envoltura. f debe
// llevar ContentType.
func (c *Client) UploadDocumentContent(ctx context.Context, org, id string, f FilePart) error {
	return c.Send(ctx, Request{Method: http.MethodPut, Path: c.documentPath(org, id, "/content"), File: &f}, nil)
}

// CompleteUpload cierra la subida y encola el procesamiento.
func (c *Client) CompleteUpload(ctx context.Context, org, id string) (CompletedUpload, error) {
	var out CompletedUpload
	err := c.Send(ctx, Request{Method: http.MethodPost, Path: c.documentPath(org, id, "/complete")}, &out)
	return out, err
}

// DeleteDocument borra un documento; aquí, una subida que no se va a cerrar.
func (c *Client) DeleteDocument(ctx context.Context, org, id string) error {
	return c.Send(ctx, Request{Method: http.MethodDelete, Path: c.documentPath(org, id, "")}, nil)
}

// DocumentStatus consulta el procesamiento de un documento.
func (c *Client) DocumentStatus(ctx context.Context, org, id string) (DocumentStatus, error) {
	var out DocumentStatus
	err := c.Send(ctx, Request{Method: http.MethodGet, Path: c.documentPath(org, id, "/status")}, &out)
	return out, err
}

// DocumentTags devuelve las etiquetas de un documento.
func (c *Client) DocumentTags(ctx context.Context, org, id string) ([]string, error) {
	var out struct {
		Tags []string `json:"tags"`
	}
	err := c.Send(ctx, Request{Method: http.MethodGet, Path: c.documentPath(org, id, "")}, &out)
	return out.Tags, err
}

// SetDocumentTags sustituye la lista ENTERA de etiquetas: para añadir hay que
// leer antes las que tiene.
func (c *Client) SetDocumentTags(ctx context.Context, org, id string, tags []string) error {
	return c.Send(ctx, Request{Method: http.MethodPatch, Path: c.documentPath(org, id, ""),
		Body: map[string]any{"tags": tags}}, nil)
}

// LaunchKnowledgeDiscovery encola el análisis de un documento. Gasta créditos,
// así que repetirlo a ciegas puede pagarlo dos veces: antes, consulta
// LatestKnowledgeRun. Si ya había uno en marcha, el servidor responde 409 sin
// código de error.
func (c *Client) LaunchKnowledgeDiscovery(ctx context.Context, org, id string) (*KnowledgeRun, error) {
	var out KnowledgeRun
	if err := c.Send(ctx, Request{Method: http.MethodPost, Path: c.documentPath(org, id, "/knowledge-candidates")}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LatestKnowledgeRun devuelve el último análisis del documento, o nil si nunca
// se ha analizado.
func (c *Client) LatestKnowledgeRun(ctx context.Context, org, id string) (*KnowledgeRun, error) {
	var out struct {
		LatestRun *KnowledgeRun `json:"latestRun"`
	}
	err := c.Send(ctx, Request{Method: http.MethodGet, Path: c.documentPath(org, id, "/knowledge-candidates/status")}, &out)
	return out.LatestRun, err
}

// GetKnowledgeRun consulta un análisis concreto.
func (c *Client) GetKnowledgeRun(ctx context.Context, org, id, runID string) (*KnowledgeRun, error) {
	var out KnowledgeRun
	err := c.Send(ctx, Request{Method: http.MethodGet,
		Path: c.documentPath(org, id, "/knowledge-candidates/runs/"+url.PathEscape(runID))}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}
