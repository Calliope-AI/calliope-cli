package commands

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/Calliope-AI/calliope-cli/internal/output"
	"github.com/Calliope-AI/calliope-cli/internal/sdk"
)

const pistaReprocesar = "Ábrelo en Calliope, en Documentos, y pulsa Reprocesar. Volver a lanzar el comando no lo repite."

// docsErrors son los códigos propios de la API de documentos
// (DocumentExceptions.kt); los comunes a toda la API están en pushErrors.
var docsErrors = map[string]struct {
	code output.Code
	hint func(d map[string]any) string
}{
	"UNSUPPORTED_DOCUMENT_TYPE": {output.CodeUsage, pista("Formatos admitidos: " + documentosAdmitidos + ".")},
	"TABULAR_DATA_REDIRECT":     {output.CodeUsage, pista("Las tablas se suben con: calliope data push")},
	"DOCUMENT_TOO_LARGE": {output.CodeUsage, func(d map[string]any) string {
		limite := ""
		if n := numero(d, "maxBytes"); n > 0 {
			limite = " (máximo: " + tamano(int64(n)) + ")"
		}
		return "Divide el documento en partes más pequeñas" + limite + "."
	}},
	"DOCUMENT_QUOTA_EXCEEDED":     {output.CodeRejected, pista("Se ha alcanzado el máximo de documentos de la organización. Borra en Calliope los que no hagan falta.")},
	"TOO_MANY_CONCURRENT_UPLOADS": {output.CodeRateLimited, pista("Hay demasiadas subidas a medias en la organización. Espera a que acaben las que estén en marcha; las abandonadas caducan en un día.")},
	"INVALID_DOCUMENT_STATE":      {output.CodeGeneric, pista(pistaRelanzar)},
	"UPLOAD_INCOMPLETE":           {output.CodeGeneric, pista(pistaRelanzar)},
	"DOCUMENT_NOT_FOUND":          {output.CodeGeneric, pista("Puede que alguien lo haya borrado mientras tanto. " + pistaRelanzar)},
	"PLAN_LIMIT_EXCEEDED":         {output.CodeRejected, pista("No cabe en el almacenamiento de tu plan. Borra datos o documentos, o amplía el plan en Calliope.")},
	"TRIAL_EXPIRED":               {output.CodeRejected, pista("La suscripción no permite subir documentos. Revísala en Calliope.")},
	"SUBSCRIPTION_SUSPENDED":      {output.CodeRejected, pista("La suscripción no permite subir documentos. Revísala en Calliope.")},
	"CREDITS_EXHAUSTED":           {output.CodeRejected, pista("Amplía los créditos en Calliope o espera al siguiente periodo.")},
}

// docsError traduce cualquier fallo de una petición de documentos.
func docsError(err error) *output.CLIError {
	e := pushError(err)
	var api *sdk.APIError
	if !errors.As(err, &api) {
		return e
	}
	if t, ok := docsErrors[api.Code]; ok {
		e.Code, e.Hint = t.code, t.hint(api.Details)
		return e
	}
	if _, ok := pushErrors[api.Code]; ok {
		return e
	}
	switch api.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		e.Message = "No autorizado para subir documentos a esta organización."
	case http.StatusNotFound:
		e.Message = "Calliope Data no encuentra la organización o sus documentos."
		e.Hint = "Comprueba la organización y la URL con: calliope config list"
	case http.StatusPaymentRequired:
		e.Hint = "La suscripción no permite subir documentos. Revísala en Calliope."
	case http.StatusRequestEntityTooLarge:
		e.Hint = "El documento es demasiado grande para el servidor. Divídelo en partes más pequeñas."
	}
	return e
}

// detieneTodo indica si un fallo afectará igual a los demás documentos, y por
// tanto no tiene sentido seguir probando uno a uno.
func detieneTodo(err error) bool {
	var api *sdk.APIError
	if !errors.As(err, &api) {
		return false
	}
	if api.Code == "DOCUMENT_QUOTA_EXCEEDED" {
		return true
	}
	switch api.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusPaymentRequired, http.StatusTooManyRequests:
		return true
	case http.StatusNotFound:
		return api.Code == "" // sin código: no existe la organización
	}
	return api.Status < 400
}

// rejectedDocError explica un documento que Calliope no puede procesar.
func rejectedDocError(st sdk.DocumentStatus) *output.CLIError {
	pistas := map[string]string{
		"ENCRYPTED":      "Guárdalo sin contraseña.",
		"NO_TEXT_LAYER":  "Es un escaneo sin texto: pásale un OCR antes de subirlo.",
		"TOO_LARGE":      "Divídelo en partes más pequeñas.",
		"TOO_MANY_PAGES": "Divídelo en partes más pequeñas.",
		"TOO_MANY_CHARS": "Divídelo en partes más pequeñas.",
		"MIME_MISMATCH":  "Comprueba que su extensión corresponde a su contenido.",
		"TABULAR_DATA":   "Las tablas se suben con: calliope data push.",
	}
	pista := pistas[st.RejectionCode]
	if pista == "" {
		pista = "Corrige el documento."
	}
	mensaje := sinControl(st.FailureDetail)
	if mensaje == "" {
		mensaje = fmt.Sprintf("Calliope no puede procesar este documento (%s).", sinControl(st.RejectionCode))
	}
	e := output.NewError(output.CodeRejected, mensaje, pista+" Si no hace falta, sácalo de la carpeta.")
	e.Reason = st.RejectionCode
	return e
}
