package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Calliope-AI/calliope-cli/internal/appctx"
	"github.com/Calliope-AI/calliope-cli/internal/output"
	"github.com/Calliope-AI/calliope-cli/internal/presenter"
	"github.com/Calliope-AI/calliope-cli/internal/sdk"
)

// docsPacing son los tiempos de una subida, separados para que los tests no
// esperen de verdad.
type docsPacing struct {
	retry            sdk.RetryPolicy
	pollMin, pollMax time.Duration
	// failedGrace es cuánto tiene que durar un FAILED para darlo por bueno: la
	// cola del backend reintenta sola, con pausas de 5 a 40 segundos, y entre
	// intentos el documento figura como FAILED.
	failedGrace time.Duration
	cleanup     time.Duration // margen para liberar una subida a medias
}

func defaultDocsPacing() docsPacing {
	return docsPacing{
		retry:   sdk.DefaultRetryPolicy(),
		pollMin: 2 * time.Second, pollMax: 10 * time.Second,
		failedGrace: 90 * time.Second,
		cleanup:     15 * time.Second,
	}
}

const docsAddLong = `Sube un documento, o todos los de una carpeta y sus subcarpetas, y espera a que
se procesen. Un fallo no detiene los demás, pero la salida no es 0.

Los documentos enteros se suben a Calliope, y su contenido puede llegar al
modelo: al procesarlos, al responder preguntas y al analizarlos con --discover.
No subas los que no deban salir de tu red.

Formatos: PDF, DOCX, Markdown, TXT y HTML; lo demás se lista como omitido. Los
ficheros y carpetas ocultos no se suben. Los enlaces, solo si llevan a un
documento de la misma carpeta.

Cada subcarpeta es una etiqueta: con "docs add ./documentacion/", el fichero
documentacion/manuales/padron.pdf lleva la etiqueta "manuales". Si hay varios
niveles, una por nivel. --tag añade otras a todos los documentos.

Repetir el mismo comando es seguro: no duplica documentos. Si uno ya existe, se
le añaden las etiquetas que le falten y nunca se le quita ninguna.

Análisis (--discover):
  Busca conceptos, sinónimos y definiciones en los documentos nuevos de esta
  ejecución. CONSUME CRÉDITOS, así que solo se hace si lo pides. No pregunta
  nada: antes de empezar dice cuántos documentos va a analizar. Los ya
  existentes no se analizan, para no pagarlos dos veces.
  El resultado va a la bandeja de Propuestas de Calliope: nada cambia hasta que
  una persona lo valida.
  Si se acaban los créditos, para y dice cuántos faltan; los documentos quedan
  subidos. Repetir el comando no analiza los que faltan: hazlo en la ficha de
  cada documento, en Calliope.

Códigos de salida:
  0  todo subido, o ya existía
  1  fallo temporal, desconocido o interrumpido: vuelve a lanzarlo
  2  uso incorrecto
  3  sin autorización
  4  no existe la organización
  5  demasiadas peticiones: vuelve a lanzarlo más tarde
  6  rechazado por el documento, el plan o los créditos: corrígelo antes de repetir
  7  se agotó --timeout: vuelve a lanzarlo
Si hay fallos de varias clases, sale el de repetir (7, 5 o 1) antes que 6 y 2.`

const docsAddExample = `  calliope docs add manual.pdf --tag padron
  calliope docs add ./documentacion/
  calliope docs add ./documentacion/ --tag 2026,interno --discover`

func newDocsAddCmd(d appctx.Deps, ritmo docsPacing) *cobra.Command {
	var (
		tags     []string
		discover bool
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:     "add <fichero|carpeta>",
		Short:   "Sube un documento o una carpeta de documentos",
		Long:    docsAddLong,
		Example: docsAddExample,
		Args:    exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if timeout <= 0 {
				return output.NewError(output.CodeUsage, "--timeout debe ser mayor que cero.", "Por ejemplo: --timeout 30m")
			}
			for _, t := range tags {
				if strings.TrimSpace(t) == "" || sinControl(t) != t {
					return output.NewError(output.CodeUsage, "--tag tiene una etiqueta vacía o con caracteres de control.",
						"Separa las etiquetas con comas: --tag manuales,2026")
				}
			}
			if cmd.Flags().Changed("tag") && len(tags) == 0 {
				return output.NewError(output.CodeUsage, "--tag está vacío.", "Indica al menos una etiqueta, o quita la opción.")
			}
			entradas, err := collectDocs(args[0], tags)
			if err != nil {
				return err
			}
			ctx, err := appctx.Build(cmd, d)
			if err != nil {
				return err
			}
			avisaOrgDelProyecto(ctx)

			// La primera señal para con orden; una segunda termina en el acto.
			senales, soltar := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer soltar()
			context.AfterFunc(senales, soltar)

			a := &docsAdder{cli: ctx.Client, org: ctx.Org, ritmo: ritmo, entradas: entradas,
				avisos: d.Stderr, progreso: io.Discard, porID: map[string]*docSubido{}}
			if !ctx.Present.IsMachineReadable() {
				a.progreso = d.Stderr
			}
			a.run(senales, timeout, discover)

			res := a.result()
			if e := a.failure(senales, res); e != nil {
				// En JSON, el detalle va dentro del error: stdout queda vacío,
				// como en cualquier otro fallo del CLI.
				if !ctx.Present.IsMachineReadable() {
					if err := res.write(d.Stdout); err != nil {
						return err
					}
				}
				return e
			}
			return ctx.Render(presenter.Result{
				Envelope: output.OKEnvelope(res, res.line(),
					output.Breadcrumb{Action: "buscar", Cmd: "calliope docs search \"<consulta>\""},
					output.Breadcrumb{Action: "listar", Cmd: "calliope docs list"}),
				Text:     res.write,
				Markdown: res.write,
			})
		},
	}
	fl := cmd.Flags()
	fl.StringSliceVar(&tags, "tag", nil, "etiquetas para todos los documentos, además de las de sus carpetas")
	fl.BoolVar(&discover, "discover", false, "analiza los documentos nuevos y deja propuestas de conceptos para que una persona las valide. Consume créditos")
	fl.DurationVar(&timeout, "timeout", 30*time.Minute, "espera máxima una vez subidos los ficheros, incluido el análisis")
	return cmd
}

// docSubido es un documento de Calliope al que han llevado una o más rutas:
// dos ficheros con el mismo contenido son el mismo documento.
type docSubido struct {
	id       string
	entradas []*docEntry
	nuevo    bool // creado en esta ejecución
	status   string
	fallando time.Time // desde cuándo figura como FAILED
}

type docsAdder struct {
	cli              *sdk.Client
	org              string
	ritmo            docsPacing
	avisos, progreso io.Writer
	entradas         []*docEntry

	docs  []*docSubido // en orden de subida
	porID map[string]*docSubido

	parada    *output.CLIError // lo que obligó a parar antes de terminar
	agotado   bool             // se agotó --timeout
	discovery *docsDiscovery
}

func (a *docsAdder) run(ctx context.Context, timeout time.Duration, discover bool) {
	a.uploadAll(ctx)
	espera, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if ctx.Err() == nil {
		a.wait(espera)
	}
	if discover {
		a.discoverAll(espera)
	}
	a.agotado = ctx.Err() == nil && espera.Err() != nil
}

func (a *docsAdder) retry(ctx context.Context, fn func() error) error {
	pol := a.ritmo.retry
	pol.OnRetry = func(err error, d time.Duration) {
		fmt.Fprintf(a.progreso, "%s Reintento en %s.\n", err, d)
	}
	return pol.Do(ctx, fn)
}

func (a *docsAdder) stop(err error) {
	if a.parada == nil {
		a.parada = docsError(err)
	}
}

// --- Subida ---

// uploadAll sube de uno en uno: el servidor limita las subidas simultáneas de
// la organización, y así no estorba a las de otras personas.
func (a *docsAdder) uploadAll(ctx context.Context) {
	var subir []*docEntry
	for _, e := range a.entradas {
		if e.Result == "" {
			e.Result = docNotAttempted
			subir = append(subir, e)
		}
	}
	seguidos := 0
	for i, e := range subir {
		fmt.Fprintf(a.progreso, "Subiendo %d/%d: %s (%s)\n", i+1, len(subir), sinControl(e.Path), tamano(e.file.size))
		err := a.upload(ctx, e)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			seguidos = 0
			continue
		}
		e.fail(docsError(fileProblem(&e.file, err)))
		// Tras agotar los reintentos dos veces seguidas, lo que falla es el
		// servidor o la red, no el documento.
		if !sdk.IsTemporary(err) {
			seguidos = 0
		} else if seguidos++; seguidos == 2 {
			a.stop(err)
			return
		}
		if detieneTodo(err) {
			a.stop(err)
			return
		}
	}
}

func (a *docsAdder) upload(ctx context.Context, e *docEntry) error {
	for intento := 1; ; intento++ {
		res, err := a.uploadOnce(ctx, e)
		if err == nil {
			a.register(e, res)
			return nil
		}
		// Se empieza de cero si la subida ha caducado, o si el documento ya no
		// está. Esto último pasa al repetir un cierre cuya respuesta se perdió:
		// el servidor lo reconoció como repetido y borró la copia nueva.
		var api *sdk.APIError
		if !errors.As(err, &api) || intento == 3 ||
			api.Code != "DOCUMENT_NOT_FOUND" && api.Code != "UPLOAD_INCOMPLETE" {
			return err
		}
	}
}

func (a *docsAdder) uploadOnce(ctx context.Context, e *docEntry) (res sdk.CompletedUpload, err error) {
	var id string
	err = a.retry(ctx, func() (err error) {
		id, err = a.cli.CreateUploadIntent(ctx, a.org, sdk.UploadIntentRequest{
			Filename: e.file.name, SizeBytes: e.file.size, DeclaredMime: e.mime, Tags: e.Tags})
		return err
	})
	if err == nil && id == "" {
		err = formatoInesperado()
	}
	if err != nil {
		return res, err
	}
	// Una subida a medias ocupa durante un día una de las pocas plazas que tiene
	// la organización: si no se llega a cerrar, se libera. Desde que se pide el
	// cierre ya no, porque el documento puede ser bueno aunque falle la respuesta.
	cerrando := false
	defer func() {
		if !cerrando {
			limpia, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.ritmo.cleanup)
			defer cancel()
			_ = a.cli.DeleteDocument(limpia, a.org, id) // si falla, caduca sola
		}
	}()
	parte := e.file.part()
	parte.ContentType = e.mime
	if err = a.retry(ctx, func() error { return a.cli.UploadDocumentContent(ctx, a.org, id, parte) }); err != nil {
		return res, err
	}
	// Si cambió mientras se leía, lo subido es una mezcla: no se cierra.
	if err = e.file.unchanged(); err != nil {
		return res, err
	}
	cerrando = true
	err = a.retry(ctx, func() (err error) {
		res, err = a.cli.CompleteUpload(ctx, a.org, id)
		return err
	})
	if err == nil && res.DocumentID == "" {
		err = formatoInesperado()
	}
	return res, err
}

func formatoInesperado() error {
	return output.NewError(output.CodeGeneric, "La respuesta de Calliope Data no tiene el formato esperado.",
		"Comprueba la URL del servidor con: calliope config list")
}

func (a *docsAdder) register(e *docEntry, res sdk.CompletedUpload) {
	e.DocumentID, e.Result = res.DocumentID, docPending
	d := a.porID[res.DocumentID]
	if d == nil {
		d = &docSubido{id: res.DocumentID, nuevo: !res.Deduplicated}
		a.porID[d.id] = d
		a.docs = append(a.docs, d)
	}
	d.status = res.Status
	d.entradas = append(d.entradas, e)
}

// --- Espera ---

// wait consulta los documentos hasta que todos terminen de procesarse.
func (a *docsAdder) wait(ctx context.Context) {
	pendientes := slices.Clone(a.docs)
	if len(pendientes) > 0 {
		fmt.Fprintf(a.progreso, "Procesando %s…\n", pluralize(len(pendientes), "documento", "documentos"))
	}
	for pausa := a.ritmo.pollMin; ; pausa = min(pausa*3/2, a.ritmo.pollMax) {
		antes := len(pendientes)
		var quedan []*docSubido
		for _, d := range pendientes {
			fin, err := a.check(ctx, d)
			if err != nil {
				if ctx.Err() == nil {
					a.stop(err)
				}
				return
			}
			if !fin {
				quedan = append(quedan, d)
			}
		}
		if pendientes = quedan; len(pendientes) == 0 {
			return
		}
		if len(pendientes) < antes {
			pausa = a.ritmo.pollMin
			fmt.Fprintf(a.progreso, "Quedan %d.\n", len(pendientes))
		}
		if sdk.Sleep(ctx, pausa) != nil {
			return
		}
	}
}

// check mira un documento una vez. Solo devuelve error si afecta a todos.
func (a *docsAdder) check(ctx context.Context, d *docSubido) (fin bool, err error) {
	st := sdk.DocumentStatus{Status: d.status}
	if d.status != sdk.DocumentReady {
		err := a.retry(ctx, func() (err error) {
			st, err = a.cli.DocumentStatus(ctx, a.org, d.id)
			return err
		})
		if err != nil {
			return a.failDoc(ctx, d.entradas, err)
		}
		d.status = st.Status
	}

	switch st.Status {
	case sdk.DocumentReady:
		return a.ready(ctx, d)
	case sdk.DocumentRejected:
		d.fail(rejectedDocError(st))
		return true, nil
	case sdk.DocumentDeleted:
		d.fail(output.NewError(output.CodeGeneric, "Alguien lo ha borrado mientras se procesaba.", pistaRelanzar))
		return true, nil
	case sdk.DocumentFailed:
		if d.fallando.IsZero() {
			d.fallando = time.Now()
		}
		if time.Since(d.fallando) < a.ritmo.failedGrace {
			return false, nil
		}
		// Código 6 y no 1: relanzar encuentra este mismo documento, así que
		// repetir no lo arregla. El detalle es texto interno: no se enseña.
		e := output.NewError(output.CodeRejected, "Está subido, pero Calliope no ha podido procesarlo.", pistaReprocesar)
		e.Reason = "PROCESSING_FAILED"
		d.fail(e)
		return true, nil
	}
	d.fallando = time.Time{}
	return false, nil
}

func (d *docSubido) fail(err *output.CLIError) {
	for _, e := range d.entradas {
		e.fail(err)
	}
}

// failDoc reparte un fallo: si es general se devuelve; si no, es de esas rutas.
func (a *docsAdder) failDoc(ctx context.Context, entradas []*docEntry, err error) (bool, error) {
	if ctx.Err() != nil || sdk.IsTemporary(err) || detieneTodo(err) {
		return false, err
	}
	for _, e := range entradas {
		e.fail(docsError(err))
	}
	return true, nil
}

// ready cierra un documento procesado. El servidor ignora las etiquetas de una
// subida repetida, así que se añaden aparte, y solo ahora: mientras procesa el
// documento, el servidor reescribe su ficha entera y podría perderlas.
func (a *docsAdder) ready(ctx context.Context, d *docSubido) (bool, error) {
	for i, e := range d.entradas {
		if i == 0 && d.nuevo {
			e.Result = docUploaded
			continue
		}
		if err := a.retry(ctx, func() error { return a.addTags(ctx, d.id, e.Tags) }); err != nil {
			if _, err := a.failDoc(ctx, []*docEntry{e}, err); err != nil {
				return false, err
			}
			continue
		}
		e.Result = docExisting
	}
	return true, nil
}

func (a *docsAdder) addTags(ctx context.Context, id string, tags []string) error {
	if len(tags) == 0 {
		return nil
	}
	actuales, err := a.cli.DocumentTags(ctx, a.org, id)
	if err != nil {
		return err
	}
	conocidas := cleanTags(actuales)
	todas := slices.Clone(actuales)
	for _, t := range tags {
		if !slices.Contains(conocidas, t) {
			todas = append(todas, t)
		}
	}
	if len(todas) == len(actuales) {
		return nil
	}
	return a.cli.SetDocumentTags(ctx, a.org, id, todas)
}

// --- Análisis (--discover) ---

// docsDiscovery es el resultado del análisis. Pending son los documentos nuevos
// que se quedan sin analizar.
type docsDiscovery struct {
	Analyzed   int    `json:"analyzed"`
	Failed     int    `json:"failed"`
	InProgress int    `json:"inProgress"`
	Pending    int    `json:"pending"`
	Proposals  int    `json:"proposalsCreated"`
	StopReason string `json:"stopReason,omitempty"`
}

// discoverAll analiza los documentos nuevos de uno en uno: así, cuando se
// acaban los créditos, no hay otros veinte análisis ya lanzados.
func (a *docsAdder) discoverAll(ctx context.Context) {
	r := &docsDiscovery{}
	a.discovery = r
	var listos []*docSubido
	for _, d := range a.docs {
		if !d.nuevo {
			continue
		}
		switch d.entradas[0].Result {
		case docUploaded:
			listos = append(listos, d)
		case docPending:
			r.Pending++
		}
	}
	r.Pending += len(listos)
	if ctx.Err() != nil || a.parada != nil {
		return
	}
	if len(listos) == 0 {
		fmt.Fprintln(a.avisos, "No hay documentos nuevos que analizar: los ya existentes no se analizan, para no gastar créditos dos veces.")
		return
	}
	fmt.Fprintf(a.avisos, "%s. El análisis consume créditos. "+
		"El resultado va a la bandeja de Propuestas de Calliope, para que una persona lo valide.\n",
		numeral(len(listos), "Se va a analizar %d documento nuevo", "Se van a analizar %d documentos nuevos"))

	for i, d := range listos {
		fmt.Fprintf(a.progreso, "Analizando %d/%d: %s\n", i+1, len(listos), sinControl(d.entradas[0].Path))
		run, err := a.launch(ctx, d.id)
		if err == nil {
			r.Pending--
			r.InProgress++
			run, err = a.waitRun(ctx, d.id, run)
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if api := (*sdk.APIError)(nil); errors.As(err, &api) && api.Status == http.StatusPaymentRequired {
				r.StopReason = api.Code
				return
			}
			if sdk.IsTemporary(err) || detieneTodo(err) {
				a.stop(err)
				return
			}
			if r.InProgress > 0 {
				r.InProgress--
			} else {
				r.Pending--
			}
			r.Failed++
			continue
		}
		r.InProgress--
		switch motivo := run.Result.SkippedReason; {
		case motivo == "disabled" || motivo == "pending_proposal_limit":
			// No se ha analizado, y a los demás les pasaría lo mismo.
			r.Pending++
			r.StopReason = strings.ToUpper(motivo)
			return
		case run.Status == "failed" || motivo != "" && motivo != "no_document_content":
			r.Failed++
		default:
			r.Analyzed++
			r.Proposals += run.ProposalsCreated
		}
	}
}

// launch encola el análisis sin arriesgarse a pagarlo dos veces: si un intento
// anterior pudo llegar al servidor, primero mira si ya está lanzado. Cualquier
// análisis de un documento recién creado es el nuestro.
func (a *docsAdder) launch(ctx context.Context, id string) (run *sdk.KnowledgeRun, err error) {
	repetido := false
	err = a.retry(ctx, func() (err error) {
		if repetido {
			if run, err = a.cli.LatestKnowledgeRun(ctx, a.org, id); err != nil || run != nil {
				return err
			}
		}
		repetido = true
		run, err = a.cli.LaunchKnowledgeDiscovery(ctx, a.org, id)
		var api *sdk.APIError
		if errors.As(err, &api) && api.Status == http.StatusConflict && api.Code == "" {
			run, err = a.cli.LatestKnowledgeRun(ctx, a.org, id)
		}
		return err
	})
	if err == nil && (run == nil || run.RunID == "") {
		err = formatoInesperado()
	}
	return run, err
}

func (a *docsAdder) waitRun(ctx context.Context, id string, run *sdk.KnowledgeRun) (*sdk.KnowledgeRun, error) {
	for pausa := a.ritmo.pollMin; run.Status != "done" && run.Status != "failed"; pausa = min(pausa*3/2, a.ritmo.pollMax) {
		if err := sdk.Sleep(ctx, pausa); err != nil {
			return nil, err
		}
		err := a.retry(ctx, func() error {
			r, err := a.cli.GetKnowledgeRun(ctx, a.org, id, run.RunID)
			if err == nil {
				run = r
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return run, nil
}
