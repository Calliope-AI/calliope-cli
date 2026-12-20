package commands

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

// docsAddResult es el `data` de la salida JSON; si algo falla, va en
// `error.details`, con la misma forma.
type docsAddResult struct {
	Summary   docsAddCounts  `json:"summary"`
	Files     []*docEntry    `json:"files"`
	Discovery *docsDiscovery `json:"discovery,omitempty"`
}

type docsAddCounts struct {
	Uploaded     int `json:"uploaded"`
	Existing     int `json:"existing"`
	Skipped      int `json:"skipped"`
	Failed       int `json:"failed"`
	Pending      int `json:"pending"`
	NotAttempted int `json:"notAttempted"`
}

func (a *docsAdder) result() *docsAddResult {
	r := &docsAddResult{Files: a.entradas, Discovery: a.discovery}
	for _, e := range a.entradas {
		switch e.Result {
		case docUploaded:
			r.Summary.Uploaded++
		case docExisting:
			r.Summary.Existing++
		case docSkipped:
			r.Summary.Skipped++
		case docFailed:
			r.Summary.Failed++
		case docPending:
			r.Summary.Pending++
		case docNotAttempted:
			r.Summary.NotAttempted++
		}
	}
	return r
}

// line es el resumen en una línea. Lo que no se ha terminado solo sale si lo hay.
func (r *docsAddResult) line() string {
	s := r.Summary
	out := fmt.Sprintf("Subidos: %d. Ya existentes: %d. Omitidos: %d. Fallidos: %d.", s.Uploaded, s.Existing, s.Skipped, s.Failed)
	if s.Pending > 0 {
		out += fmt.Sprintf(" Subidos sin terminar de procesar: %d.", s.Pending)
	}
	if s.NotAttempted > 0 {
		out += fmt.Sprintf(" Sin subir: %d.", s.NotAttempted)
	}
	return out
}

func (r *docsAddResult) write(w io.Writer) error {
	var b strings.Builder
	for _, grupo := range []struct{ result, titulo string }{{docSkipped, "Omitidos"}, {docFailed, "Fallidos"}} {
		titulo := grupo.titulo + ":\n"
		for _, e := range r.Files {
			if e.Result != grupo.result {
				continue
			}
			fmt.Fprintf(&b, "%s  %s — %s", titulo, sinControl(e.Path), e.Message)
			if e.Hint != "" {
				b.WriteString(" " + e.Hint)
			}
			b.WriteString("\n")
			titulo = ""
		}
	}
	b.WriteString(r.line() + "\n")
	if d := r.Discovery; d != nil && d.Analyzed > 0 {
		fmt.Fprintf(&b, "Analizados: %d. Propuestas nuevas: %d; están en la bandeja de Propuestas de Calliope, para que una persona las valide.\n",
			d.Analyzed, d.Proposals)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// prioridadDeSalida ordena los fallos cuando hay varios: primero lo que impide
// todo, luego lo que se arregla repitiendo (para que un cron lo repita) y al
// final lo que hay que corregir a mano.
var prioridadDeSalida = []output.Code{
	output.CodeUnauthorized, output.CodeNotFound, output.CodeTimeout, output.CodeRateLimited,
	output.CodeGeneric, output.CodeRejected, output.CodeUsage,
}

// failure resume en un solo error todo lo que no ha ido bien, o nil.
func (a *docsAdder) failure(ctx context.Context, r *docsAddResult) *output.CLIError {
	var causas []*output.CLIError
	switch {
	case ctx.Err() != nil:
		e := output.NewError(output.CodeGeneric, "Interrumpido.", "Los documentos ya subidos se siguen procesando. "+pistaRelanzar)
		e.Reason = "INTERRUPTED"
		causas = append(causas, e)
	case a.parada != nil:
		causas = append(causas, a.parada)
	case a.agotado:
		causas = append(causas, output.NewError(output.CodeTimeout, "Se agotó --timeout.",
			"Los documentos ya subidos se siguen procesando. "+pistaRelanzar+" Si tardan en procesarse, sube --timeout."))
	}

	var fallidos []*docEntry
	for _, e := range r.Files {
		if e.Result == docFailed {
			fallidos = append(fallidos, e)
		}
	}
	switch {
	case len(fallidos) == 1:
		f := fallidos[0]
		e := output.NewError(f.code, sinControl(f.Path)+": "+f.Message, f.Hint)
		e.Reason = f.Reason
		causas = append(causas, e)
	case len(fallidos) > 1:
		e := output.NewError(output.CodeUsage, fmt.Sprintf("Han fallado %d documentos.", len(fallidos)),
			"El motivo y la solución de cada uno están en la lista de fallidos (en JSON, error.details.files).")
		for _, f := range fallidos {
			if urgencia(f.code) < urgencia(e.Code) {
				e.Code = f.code
			}
		}
		causas = append(causas, e)
	}
	if e := a.discovery.failure(); e != nil {
		causas = append(causas, e)
	}
	if len(causas) == 0 {
		return nil
	}

	// El error que sale es el más urgente, con los mensajes de todos.
	principal := *slices.MinFunc(causas, func(x, y *output.CLIError) int { return urgencia(x.Code) - urgencia(y.Code) })
	var mensajes, pistas []string
	for _, c := range causas {
		if !slices.Contains(mensajes, c.Message) {
			mensajes = append(mensajes, c.Message)
		}
		if !slices.Contains(pistas, c.Hint) {
			pistas = append(pistas, c.Hint)
		}
	}
	principal.Message, principal.Hint = strings.Join(mensajes, " "), strings.Join(pistas, " ")
	principal.Details = map[string]any{"summary": r.Summary, "files": r.Files}
	if r.Discovery != nil {
		principal.Details["discovery"] = r.Discovery
	}
	return &principal
}

func urgencia(c output.Code) int { return slices.Index(prioridadDeSalida, c) }

// failure explica un análisis incompleto, o nil si no hay nada que decir. Sale
// con 6 y no con 1 porque relanzar el comando no lo completa: para entonces
// esos documentos ya existen, y los existentes no se analizan.
func (d *docsDiscovery) failure() *output.CLIError {
	if d == nil || d.Pending+d.Failed+d.InProgress == 0 {
		return nil
	}
	var partes []string
	pista := "Volver a lanzar el comando no analiza los que faltan: pídelo en la ficha de cada documento, en Calliope."
	switch d.StopReason {
	case "":
	case "CREDITS_EXHAUSTED":
		partes = append(partes, "Se han agotado los créditos; los documentos ya están subidos.")
		pista = "Amplía los créditos en Calliope o espera al siguiente periodo. " + pista
	case "PENDING_PROPOSAL_LIMIT":
		partes = append(partes, "Hay demasiadas propuestas sin revisar y Calliope no analiza más; los documentos ya están subidos.")
		pista = "Revisa la bandeja de Propuestas. " + pista
	case "DISABLED":
		partes = append(partes, "El análisis de documentos está desactivado en este servidor; los documentos ya están subidos.")
		pista = "Pide a quien administra el servidor que lo active, o quita --discover."
	default:
		partes = append(partes, "El plan no permite seguir analizando; los documentos ya están subidos.")
		pista = "Revisa la suscripción en Calliope. " + pista
	}
	if d.Pending > 0 {
		partes = append(partes, numeral(d.Pending, "Falta %d documento nuevo por analizar.", "Faltan %d documentos nuevos por analizar."))
	}
	if d.InProgress > 0 {
		partes = append(partes, fmt.Sprintf("Sigue en marcha en el servidor el análisis de %s.", pluralize(d.InProgress, "documento", "documentos")))
	}
	if d.Failed > 0 {
		partes = append(partes, fmt.Sprintf("Ha fallado el análisis de %s.", pluralize(d.Failed, "documento", "documentos")))
	}
	e := output.NewError(output.CodeRejected, strings.Join(partes, " "), pista)
	e.Reason = d.StopReason
	if e.Reason == "" {
		e.Reason = "DISCOVERY_INCOMPLETE"
	}
	return e
}

// numeral es como pluralize, para frases en las que también cambia el verbo.
func numeral(n int, uno, varios string) string {
	if n == 1 {
		return fmt.Sprintf(uno, n)
	}
	return fmt.Sprintf(varios, n)
}
