package commands

import (
	"errors"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

// explainTableLost reescribe el error TABLE_LOST: el servidor ya no tiene los
// datos de la tabla. Repetir un append o un upsert vuelve a fallar hasta que
// alguien la recupere, así que sale como rechazo aunque el servidor lo marque
// como reintentable. Un replace sí funciona. Los demás errores pasan intactos.
func explainTableLost(err error, cmd *cobra.Command, ruta, modo string) error {
	var e *output.CLIError
	if !errors.As(err, &e) || e.Reason != "TABLE_LOST" {
		return err
	}
	e.Code = output.CodeRejected
	e.Message = "Calliope ha perdido los datos de esta tabla. No se ha escrito nada de esta carga."
	e.Hint = "Avisa al administrador de Calliope para que la recupere: hasta entonces, repetir este comando volverá a fallar."
	if modo != "replace" {
		// Lo que se sube con append o upsert suele ser solo una parte: con
		// replace, la tabla se quedaría solo con eso.
		e.Hint += "\nO vuelve a subir la tabla entera. Solo si lo que has indicado contiene todas sus filas, y no solo las nuevas, usa:\n  " +
			replaceCommand(cmd, ruta)
	}
	return err
}

// replaceCommand es el comando que se lanzó, con --mode replace.
func replaceCommand(cmd *cobra.Command, ruta string) string {
	if strings.HasPrefix(ruta, "-") {
		ruta = "./" + ruta // que no se lea como una opción
	}
	partes := []string{"calliope data push", shellQuote(ruta)}
	cmd.Flags().Visit(func(f *pflag.Flag) {
		valor := f.Value.String()
		switch f.Value.Type() {
		case "bool":
			partes = append(partes, "--"+f.Name+"="+valor)
			if valor == "true" {
				partes[len(partes)-1] = "--" + f.Name
			}
			return
		case "strings": // columnas.String() pone la lista entre corchetes
			valor = strings.TrimSuffix(strings.TrimPrefix(valor, "["), "]")
		}
		if f.Name == "mode" {
			valor = "replace"
		}
		partes = append(partes, "--"+f.Name, shellQuote(valor))
	})
	return strings.Join(partes, " ")
}

var sinComillas = regexp.MustCompile(`^[A-Za-z0-9_./:,@%+=-]+$`)

// shellQuote escribe s como un solo argumento de una shell POSIX.
func shellQuote(s string) string {
	if sinComillas.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
