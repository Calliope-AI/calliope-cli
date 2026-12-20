package commands

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/Calliope-AI/calliope-cli/internal/output"
	"github.com/Calliope-AI/calliope-cli/internal/sdk"
)

const pistaRelanzar = "Vuelve a lanzar el mismo comando: es seguro, no duplica datos."

// pushErrors traduce los códigos de la API de cargas (§7 del contrato): qué
// clase de fallo es, y por tanto con qué código se sale, y qué puede hacer
// quien lo lanzó. El mensaje lo pone el servidor.
var pushErrors = map[string]struct {
	code output.Code
	hint func(d map[string]any) string
}{
	// Rechazos HTTP.
	"INVALID_TABLE_NAME": {output.CodeUsage, pista("--table y --datasource empiezan por letra y solo admiten letras sin acento, números y _ (100 como máximo).")},
	"INVALID_MODE":       {output.CodeUsage, pista("Usa --mode append, --mode upsert o --mode replace.")},
	"KEY_REQUIRED":       {output.CodeUsage, pista("Indica las columnas que identifican cada fila con: --key <columna>[,<columna>]")},
	"KEY_NOT_ALLOWED":    {output.CodeUsage, pista("Quita --key, o usa --mode upsert para actualizar las filas que ya existan.")},
	"SAMPLES_CONFLICT": {output.CodeUsage, func(d map[string]any) string {
		return "Deja cada columna en una sola de las dos opciones, --no-samples o --allow-samples" + entreParentesis(d, "columns") + "."
	}},
	"KEY_MISMATCH": {output.CodeRejected, func(d map[string]any) string {
		if owner, _ := d["definedByOwner"].(bool); owner {
			return "La clave" + entreParentesis(d, "currentKey") + " la definió un Owner en Calliope y es la que manda: omite --key, o pídele que la cambie."
		}
		return "Omite --key para usar la clave guardada" + entreParentesis(d, "currentKey") + ", o cámbiala sustituyendo la tabla entera con --mode replace."
	}},
	"TABLE_HAS_KEY": {output.CodeRejected, func(d map[string]any) string {
		return "La tabla tiene clave" + entreParentesis(d, "currentKey") + " y append repetiría filas. Usa --mode upsert."
	}},
	"TABLE_NAME_CONFLICT": {output.CodeRejected, func(d map[string]any) string {
		return "Elige otro nombre en --table: ese ya lo ocupa otra tabla" + entreParentesis(d, "existingTable") + "."
	}},
	"DATASOURCE_NOT_FILE":    {output.CodeRejected, pista("Ese origen no es de ficheros. Elige otro nombre en --datasource, u omítelo.")},
	"TABLE_NOT_WRITABLE":     {output.CodeRejected, pista("Reactiva la conexión o la tabla en Calliope y vuelve a lanzar el comando.")},
	"UNSUPPORTED_FILE_TYPE":  {output.CodeUsage, pista("Formatos admitidos: " + formatosAdmitidos + ".")},
	"MIXED_FILE_TYPES":       {output.CodeUsage, pista("Sube Parquet y CSV en cargas distintas.")},
	"EMPTY_FILE":             {output.CodeRejected, pista("El fichero tiene 0 bytes. Comprueba el proceso que lo genera.")},
	"TOO_MANY_FILES":         {output.CodeUsage, pista("Une los datos en menos ficheros: el máximo es 1000 por carga.")},
	"FILE_TOO_LARGE":         {output.CodeUsage, pista("Divide el fichero en partes de menos de 5 GB dentro de una carpeta y sube la carpeta.")},
	"FILE_NAME_CONFLICT":     {output.CodeRejected, pista("Un fichero cambió mientras se subía. Espera a que termine el proceso que lo escribe y vuelve a lanzar el comando.")},
	"FILES_MISMATCH":         {output.CodeGeneric, hintFilesMismatch},
	"LOAD_NOT_OPEN":          {output.CodeGeneric, pista(pistaRelanzar)},
	"DATA_LOAD_NOT_FOUND":    {output.CodeNotFound, pista("Comprueba la organización activa con: calliope config list")},
	"PLAN_LIMIT_EXCEEDED":    {output.CodeRejected, pista("Se ha alcanzado el almacenamiento de tu plan. Borra datos o amplía el plan en Calliope.")},
	"TRIAL_EXPIRED":          {output.CodeRejected, pista("La suscripción no permite cargar datos. Revísala en Calliope.")},
	"SUBSCRIPTION_SUSPENDED": {output.CodeRejected, pista("La suscripción no permite cargar datos. Revísala en Calliope.")},
	"FORBIDDEN":              {output.CodeUnauthorized, pista(pistaCredencial)},

	// Motivos de una carga en FAILED.
	"INVALID_FILE": {output.CodeRejected, func(d map[string]any) string {
		donde := ""
		if f := lista(d, "file"); f != "" {
			donde = " " + f
			if l := numero(d, "line"); l > 0 {
				donde += fmt.Sprintf(" (línea %d)", l)
			}
		}
		return "Corrige el fichero" + donde + " y vuelve a lanzar el comando. No se ha cargado ninguna fila."
	}},
	"EMPTY_LOAD": {output.CodeRejected, pista("Los ficheros no traen filas y replace vaciaría la tabla. Comprueba la extracción.")},
	"INCOMPATIBLE_TYPE": {output.CodeRejected, func(d map[string]any) string {
		return "Corrige el tipo de la columna" + entreParentesis(d, "column") + " en el origen. Para cambiarlo a propósito, borra la tabla en Calliope y vuelve a cargarla."
	}},
	"COLUMNS_MISSING": {output.CodeRejected, func(d map[string]any) string {
		return "upsert necesita todas las columnas de la tabla. Añade a los ficheros las que faltan" + entreParentesis(d, "columns") + "."
	}},
	"KEY_COLUMN_NOT_FOUND": {output.CodeRejected, func(d map[string]any) string {
		return "Corrige --key. Columnas disponibles: " + lista(d, "available") + "."
	}},
	"KEY_HAS_NULLS": {output.CodeRejected, func(d map[string]any) string {
		return "Corrige los nulos de la clave en el origen" + filasEntreParentesis(d, "rows") + ", o elige otra en --key."
	}},
	"KEY_HAS_DUPLICATES": {output.CodeRejected, func(d map[string]any) string {
		return "Envía una sola versión de cada fila por carga" + filasDeMas(d) + ", o añade a --key las columnas que falten para distinguirlas."
	}},
	"KEY_NOT_UNIQUE_IN_TABLE": {output.CodeRejected, pista("La tabla ya tenía claves nulas o repetidas. Elige otra clave, o sustituye la tabla entera con --mode replace.")},
	"SAMPLES_COLUMN_NOT_FOUND": {output.CodeRejected, func(d map[string]any) string {
		return "Corrige --no-samples o --allow-samples. Columnas disponibles: " + lista(d, "available") + "."
	}},
	"QUEUE_TIMEOUT":    {output.CodeGeneric, pista(pistaRelanzar)},
	"LOAD_INTERRUPTED": {output.CodeGeneric, pista(pistaRelanzar)},
	"LOAD_ERROR":       {output.CodeGeneric, pista(pistaRelanzar)},
}

const pistaCredencial = "Comprueba tu credencial y la organización con: calliope auth status"

func pista(s string) func(map[string]any) string {
	return func(map[string]any) string { return s }
}

func hintFilesMismatch(d map[string]any) string {
	var nombres []string
	for _, k := range []string{"different", "missing", "unexpected"} {
		if v := lista(d, k); v != "" {
			nombres = append(nombres, v)
		}
	}
	quienes := ""
	if len(nombres) > 0 {
		quienes = " (" + strings.Join(nombres, ", ") + ")"
	}
	return "Los ficheros cambiaron durante la subida" + quienes + ". " + pistaRelanzar
}

// pushError traduce cualquier fallo de una petición de carga a un CLIError.
func pushError(err error) *output.CLIError {
	var cli *output.CLIError
	if errors.As(err, &cli) {
		return cli
	}

	var local *sdk.FileError
	if errors.Is(err, errFicheroCambiado) || errors.As(err, &local) {
		return output.NewError(output.CodeGeneric,
			"Un fichero ha cambiado o ha dejado de poder leerse durante el proceso.",
			"Espera a que termine el proceso que lo escribe. "+pistaRelanzar)
	}

	var api *sdk.APIError
	if !errors.As(err, &api) {
		return output.NewError(output.CodeGeneric, err.Error(),
			"Comprueba tu conexión con: calliope doctor   Se ha reintentado varias veces; puedes volver a lanzar el comando sin duplicar datos.")
	}

	e := output.NewError(output.CodeGeneric, api.Error(), "Diagnostica la conexión con: calliope doctor")
	if t, ok := pushErrors[api.Code]; ok {
		e.Code, e.Hint = t.code, t.hint(api.Details)
	} else {
		switch {
		case api.Status == http.StatusUnauthorized || api.Status == http.StatusForbidden:
			e.Code, e.Message, e.Hint = output.CodeUnauthorized, "No autorizado para cargar datos en esta organización.", pistaCredencial
		case api.Status == http.StatusNotFound:
			e.Code, e.Message = output.CodeNotFound, "Calliope Data no ofrece cargas de datos para esta organización."
			e.Hint = "Puede que el servidor todavía no admita este comando. Comprueba la organización y la URL con: calliope config list"
		case api.Status == http.StatusPaymentRequired:
			e.Code, e.Hint = output.CodeRejected, "La suscripción no permite cargar datos. Revísala en Calliope."
		case api.Status == http.StatusRequestEntityTooLarge:
			e.Code, e.Hint = output.CodeUsage, "El fichero es demasiado grande para el servidor. Divídelo dentro de una carpeta y sube la carpeta."
		case api.Status == http.StatusTooManyRequests:
			e.Code, e.Message = output.CodeRateLimited, "Se ha superado el límite de solicitudes."
			e.Hint = "Vuelve a lanzar el comando más tarde: es seguro, no duplica datos."
		case sdk.IsTemporary(api):
			e.Hint = "El servidor no está disponible y ya se ha reintentado varias veces. " + pistaRelanzar
		case api.Status < 400:
			e.Hint = "El servidor redirige a otra dirección. Corrige base_url; mira su valor con: calliope config list"
		}
	}
	// El mensaje de un 5xx puede traer internals del servidor; el de un
	// rechazo con código está escrito para quien usa el CLI.
	if api.Code != "" && api.Message != "" && api.Status < 500 {
		e.Message = sinControl(api.Message)
	}
	e.Reason, e.Details = api.Code, api.Details
	return e
}

// failedLoadError traduce una carga que terminó sin aplicarse.
func failedLoadError(l *sdk.DataLoad) *output.CLIError {
	var e *output.CLIError
	switch {
	case l.Status == sdk.LoadCancelled:
		e = output.NewError(output.CodeGeneric, "La carga se canceló desde otro sitio. La tabla no ha cambiado.", pistaRelanzar)
		e.Reason = l.Status
	case l.Status == sdk.LoadExpired:
		e = output.NewError(output.CodeGeneric, "La carga caducó antes de cerrarse. La tabla no ha cambiado.", pistaRelanzar)
		e.Reason = l.Status
	case l.Error == nil:
		e = output.NewError(output.CodeGeneric, "La carga ha fallado. La tabla no ha cambiado.", pistaRelanzar)
	default:
		e = output.NewError(output.CodeGeneric, sinControl(l.Error.Message), pistaRelanzar)
		if t, ok := pushErrors[l.Error.Code]; ok {
			e.Code, e.Hint = t.code, t.hint(l.Error.Details)
		} else if !l.Error.Retryable {
			e.Code = output.CodeRejected
			e.Hint = "Corrige los datos antes de repetir la carga. Si no ves la causa, indica a soporte la carga " + l.LoadID + "."
		}
		if e.Message == "" {
			e.Message = "La carga ha fallado (" + l.Error.Code + "). La tabla no ha cambiado."
		}
		e.Reason, e.Details = l.Error.Code, l.Error.Details
	}
	return withLoadID(e, l.LoadID)
}

// withLoadID añade el id de la carga a los detalles, sin tocar el mapa original.
func withLoadID(e *output.CLIError, id string) *output.CLIError {
	d := map[string]any{}
	maps.Copy(d, e.Details)
	d["loadId"] = id
	e.Details = d
	return e
}

// lista formatea un detalle que puede ser un texto o una lista de textos.
func lista(d map[string]any, k string) string {
	switch v := d[k].(type) {
	case string:
		return sinControl(v)
	case []any:
		partes := make([]string, 0, len(v))
		for _, x := range v {
			partes = append(partes, sinControl(fmt.Sprint(x)))
		}
		return strings.Join(partes, ", ")
	}
	return ""
}

func numero(d map[string]any, k string) int {
	n, _ := d[k].(float64)
	return int(n)
}

func entreParentesis(d map[string]any, k string) string {
	if v := lista(d, k); v != "" {
		return " (" + v + ")"
	}
	return ""
}

func filasEntreParentesis(d map[string]any, k string) string {
	if n := numero(d, k); n > 0 {
		return " (" + pluralize(n, "fila", "filas") + ")"
	}
	return ""
}

func filasDeMas(d map[string]any) string {
	if n := numero(d, "rows"); n > 0 {
		return " (sobra" + map[bool]string{true: "", false: "n"}[n == 1] + " " + pluralize(n, "fila", "filas") + ")"
	}
	return ""
}

// sinControl quita los caracteres de control de un texto del servidor: puede
// citar nombres de columna o de fichero, y en un terminal serían secuencias
// de escape.
func sinControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return ' '
		}
		return r
	}, s)
}
