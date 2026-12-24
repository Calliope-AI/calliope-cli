package sdk

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

// scopeNames es cómo llama la web a cada permiso al crear una clave
// (docs/api/api-key-scopes-api.md de calliope-data).
var scopeNames = map[string]string{
	"data:read":    "Consultar datos y conocimiento",
	"data:write":   "Subir datos",
	"docs:write":   "Subir documentos",
	"schema:write": "Editar descripciones y claves primarias",
}

// scopeFormat es la forma de un permiso. Lo que no encaje no se muestra: es
// texto del servidor, y en un terminal podría traer secuencias de escape.
var scopeFormat = regexp.MustCompile(`^[a-z][a-z0-9_-]*(:[a-z][a-z0-9_-]*)*$`)

// readScopeError busca en el cuerpo de un 403 un permiso que falta. Devuelve
// nil si no es ese caso o el cuerpo no se entiende.
func readScopeError(cuerpo io.Reader) *output.CLIError {
	var c struct {
		Error   string         `json:"error"`
		Details map[string]any `json:"details"`
	}
	if json.NewDecoder(io.LimitReader(cuerpo, 64<<10)).Decode(&c) != nil {
		return nil
	}
	return ScopeError(c.Error, c.Details)
}

// ScopeError explica qué permiso le falta a una clave de API, a partir del
// código y los detalles de un 403. Devuelve nil si el código es otro o si los
// detalles no dicen el permiso. El texto es propio: del backend solo salen el
// código y los permisos.
func ScopeError(code string, details map[string]any) *output.CLIError {
	var e *output.CLIError
	switch code {
	case "API_KEY_SCOPE_DENIED":
		crudos, _ := details["requiredScopes"].([]any)
		scopes := make([]string, 0, len(crudos))
		nombres := make([]string, 0, len(crudos))
		for _, x := range crudos {
			s, ok := x.(string)
			if !ok || !scopeFormat.MatchString(s) {
				return nil
			}
			scopes = append(scopes, s)
			nombres = append(nombres, scopeName(s))
		}
		switch len(scopes) {
		case 0:
			return nil
		case 1:
			e = output.NewError(output.CodeUnauthorized,
				"A esta clave de API le falta el permiso "+nombres[0]+".",
				"Crea una clave con ese permiso en Configuración › Claves de API y guárdala con: calliope auth login")
		default:
			// Con cualquiera de ellos basta.
			e = output.NewError(output.CodeUnauthorized,
				"A esta clave de API le falta uno de estos permisos: "+strings.Join(nombres, " o ")+".",
				"Crea una clave con uno de esos permisos en Configuración › Claves de API y guárdala con: calliope auth login")
		}
		e.Details = map[string]any{"requiredScopes": scopes}

	case "API_KEY_OWNER_ROLE_REQUIRED":
		s, _ := details["scope"].(string)
		if !scopeFormat.MatchString(s) {
			return nil
		}
		e = output.NewError(output.CodeUnauthorized,
			"El permiso "+scopeName(s)+" de esta clave de API no vale: su dueño no es Owner de la organización.",
			"Un Owner tiene que crear una clave con ese permiso en Configuración › Claves de API. Guárdala con: calliope auth login")
		e.Details = map[string]any{"scope": s}

	default:
		return nil
	}
	e.Reason = code
	return e
}

func scopeName(s string) string {
	if n, ok := scopeNames[s]; ok {
		return "«" + n + "» (" + s + ")"
	}
	return s
}
