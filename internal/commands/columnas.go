package commands

import (
	"encoding/csv"
	"strings"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

// columnas es una opción con una lista de nombres de columna, como
// StringSlice: se lee como CSV, con la coma de separador, y repetir la opción
// añade. Solo cambia el error, que explica cómo escribir un nombre con comas o
// comillas en vez de dar el del lector de CSV.
type columnas struct {
	v       *[]string
	changed bool
}

func newColumnas(v *[]string) *columnas { return &columnas{v: v} }

func (c *columnas) Set(s string) error {
	var lista []string
	if s != "" {
		r := csv.NewReader(strings.NewReader(s))
		var err error
		if lista, err = r.Read(); err != nil {
			return output.NewError(output.CodeUsage,
				"No se entiende la lista de columnas: un nombre con comillas o comas tiene que ir entre comillas dobles.",
				`Escribe cada comilla del nombre dos veces y pon el nombre entre comillas dobles; en la shell, todo entre comillas simples. Por ejemplo: 'dni,"nombre, completo","dice ""hola"""'`)
		}
	}
	if c.changed {
		*c.v = append(*c.v, lista...)
	} else {
		*c.v = lista
	}
	c.changed = true
	return nil
}

func (c *columnas) Type() string { return "strings" }

func (c *columnas) String() string {
	if c.v == nil || len(*c.v) == 0 {
		return "" // la ayuda no enseña un valor por defecto vacío
	}
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write(*c.v)
	w.Flush()
	return "[" + strings.TrimSuffix(b.String(), "\n") + "]"
}
