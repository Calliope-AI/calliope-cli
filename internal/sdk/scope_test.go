package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

// errorDelBackend devuelve lo que ve el usuario, en texto y en JSON, cuando el
// backend responde con ese status y ese cuerpo.
func errorDelBackend(t *testing.T, status int, cuerpo string) (err error, texto, enJSON string) {
	t.Helper()
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(cuerpo))
	})
	err = c.Do(context.Background(), http.MethodGet, "/x", nil, nil)
	if err == nil {
		t.Fatal("se esperaba error")
	}
	var a, b bytes.Buffer
	output.WriteError(&a, err, false)
	output.WriteError(&b, err, true)
	return err, a.String(), b.String()
}

func TestUnaClaveSinPermisoDiceCualFalta(t *testing.T) {
	casos := map[string]struct {
		cuerpo string
		texto  []string
		json   string
	}{
		"un permiso": {
			`{"error":"API_KEY_SCOPE_DENIED","message":"texto del servidor","details":{"requiredScopes":["data:read"]}}`,
			[]string{"le falta el permiso «Consultar datos y conocimiento» (data:read).",
				"Crea una clave con ese permiso en Configuración › Claves de API"},
			`{"requiredScopes":["data:read"]}`,
		},
		"basta uno de varios": {
			`{"error":"API_KEY_SCOPE_DENIED","details":{"requiredScopes":["data:read","docs:write"]}}`,
			[]string{"le falta uno de estos permisos: «Consultar datos y conocimiento» (data:read) o «Subir documentos» (docs:write).",
				"Crea una clave con uno de esos permisos en Configuración › Claves de API"},
			`{"requiredScopes":["data:read","docs:write"]}`,
		},
		"permiso que este CLI no conoce": {
			`{"error":"API_KEY_SCOPE_DENIED","details":{"requiredScopes":["rules:write"]}}`,
			[]string{"le falta el permiso rules:write."},
			`{"requiredScopes":["rules:write"]}`,
		},
	}
	for nombre, caso := range casos {
		t.Run(nombre, func(t *testing.T) {
			err, texto, enJSON := errorDelBackend(t, http.StatusForbidden, caso.cuerpo)
			for _, quiero := range caso.texto {
				if !strings.Contains(texto, quiero) {
					t.Errorf("falta %q en:\n%s", quiero, texto)
				}
			}
			comprobarJSON(t, enJSON, "API_KEY_SCOPE_DENIED", caso.json)
			if got := output.ExitCodeFor(err); got != 3 {
				t.Errorf("código de salida = %d, se esperaba 3", got)
			}
		})
	}
}

// Aquí la clave sí tiene el permiso: lo que ha cambiado es el rol de su dueño,
// así que otra clave de la misma persona tampoco serviría.
func TestSiElDuenoYaNoEsOwnerLoDice(t *testing.T) {
	err, texto, enJSON := errorDelBackend(t, http.StatusForbidden,
		`{"error":"API_KEY_OWNER_ROLE_REQUIRED","message":"x","details":{"scope":"schema:write"}}`)
	for _, quiero := range []string{
		"«Editar descripciones y claves primarias» (schema:write)",
		"su dueño no es Owner de la organización",
		"Un Owner tiene que crear una clave con ese permiso en Configuración › Claves de API",
	} {
		if !strings.Contains(texto, quiero) {
			t.Errorf("falta %q en:\n%s", quiero, texto)
		}
	}
	comprobarJSON(t, enJSON, "API_KEY_OWNER_ROLE_REQUIRED", `{"scope":"schema:write"}`)
	if got := output.ExitCodeFor(err); got != 3 {
		t.Errorf("código de salida = %d, se esperaba 3", got)
	}
}

func comprobarJSON(t *testing.T, enJSON, reason, details string) {
	t.Helper()
	var env struct {
		Error struct {
			Code    string          `json:"code"`
			Reason  string          `json:"reason"`
			Details json.RawMessage `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(enJSON), &env); err != nil {
		t.Fatal(err)
	}
	if env.Error.Code != "UNAUTHORIZED" || env.Error.Reason != reason || string(env.Error.Details) != details {
		t.Errorf("JSON inesperado: %s", enJSON)
	}
}

// Todo lo que no sea uno de esos dos casos, completo y bien formado, conserva
// el mensaje y el JSON de siempre, sin nada del cuerpo del backend.
func TestLosDemas401Y403NoCambian(t *testing.T) {
	const (
		texto  = "No autorizado para acceder a estos datos."
		pista  = "Comprueba tu credencial con: calliope auth status"
		enJSON = `{"ok":false,"error":{"code":"UNAUTHORIZED","message":"` + texto + `","hint":"` + pista + `"}}` + "\n"
	)
	casos := map[string]struct {
		status int
		cuerpo string
	}{
		"sin cuerpo":              {403, ``},
		"no es JSON":              {403, `<html>prohibido</html>`},
		"JSON que no es objeto":   {403, `["API_KEY_SCOPE_DENIED"]`},
		"otro código":             {403, `{"error":"FORBIDDEN","message":"interno","details":{"requiredScopes":["data:read"]}}`},
		"sin details":             {403, `{"error":"API_KEY_SCOPE_DENIED","message":"interno"}`},
		"sin requiredScopes":      {403, `{"error":"API_KEY_SCOPE_DENIED","details":{}}`},
		"requiredScopes vacío":    {403, `{"error":"API_KEY_SCOPE_DENIED","details":{"requiredScopes":[]}}`},
		"requiredScopes no lista": {403, `{"error":"API_KEY_SCOPE_DENIED","details":{"requiredScopes":"data:read"}}`},
		"permiso con escapes":     {403, `{"error":"API_KEY_SCOPE_DENIED","details":{"requiredScopes":["\u001b[31mdata"]}}`},
		"owner sin scope":         {403, `{"error":"API_KEY_OWNER_ROLE_REQUIRED","details":{}}`},
		"401":                     {401, `{"error":"UNAUTHORIZED","message":"interno"}`},
		"401 con código de permiso": {401,
			`{"error":"API_KEY_SCOPE_DENIED","details":{"requiredScopes":["data:read"]}}`},
	}
	for nombre, caso := range casos {
		t.Run(nombre, func(t *testing.T) {
			_, _, got := errorDelBackend(t, caso.status, caso.cuerpo)
			if got != enJSON {
				t.Errorf("JSON = %s, se esperaba %s", got, enJSON)
			}
		})
	}
}
