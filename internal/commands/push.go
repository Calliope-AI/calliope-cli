package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Calliope-AI/calliope-cli/internal/appctx"
	"github.com/Calliope-AI/calliope-cli/internal/config"
	"github.com/Calliope-AI/calliope-cli/internal/output"
	"github.com/Calliope-AI/calliope-cli/internal/presenter"
	"github.com/Calliope-AI/calliope-cli/internal/sdk"
)

// pushPacing son los tiempos de una carga, separados para que los tests no
// esperen de verdad.
type pushPacing struct {
	retry            sdk.RetryPolicy
	pollMin, pollMax time.Duration
	cleanup          time.Duration // margen para cancelar la carga al abandonar
}

// NewDataCmd construye el grupo `data`. Invocado pelado muestra la ayuda
// (exit 0); con un subcomando que no existe, un error de uso (exit 2): ver
// groupRunE en args.go.
func NewDataCmd(d appctx.Deps) *cobra.Command {
	return newDataCmd(d, pushPacing{
		retry:   sdk.DefaultRetryPolicy(),
		pollMin: 2 * time.Second, pollMax: 15 * time.Second,
		cleanup: 15 * time.Second,
	})
}

func newDataCmd(d appctx.Deps, ritmo pushPacing) *cobra.Command {
	grupo := &cobra.Command{
		Use:   "data",
		Short: "Sube datos a las tablas de la organización",
		RunE:  groupRunE,
	}
	grupo.AddCommand(newDataPushCmd(d, ritmo))
	return grupo
}

const pushLong = `Sube un fichero, o todos los de una carpeta, a una tabla como una sola carga:
o entra todo o la tabla no cambia. Espera a que termine y dice cuántas filas
han entrado. Repetir el mismo comando es seguro: no duplica datos.

Formatos: Parquet, CSV con cabecera, .csv.gz y .csv.zst. De una carpeta se
suben los ficheros admitidos de su primer nivel, ordenados por nombre; las
subcarpetas no se recorren. Máximo: 1000 ficheros, 5 GB por fichero. Si los
tipos de las columnas pueden crecer, usa Parquet: un CSV no declara tipos.

Modos (--mode):
  append    añade las filas
  upsert    actualiza las filas cuya clave ya existe e inserta las demás
  replace   la tabla pasa a ser exactamente lo que subes

Columnas con datos personales (--no-samples):
  La columna SÍ se sube y se puede consultar. Lo que cambia es que Calliope no
  guarda ejemplos de sus valores ni los envía al modelo por su cuenta. Pero si
  una consulta del chat o de un agente lee esa columna, sus valores se muestran
  y llegan al modelo. Si no quieres ese riesgo, no subas la columna:
  quítala del fichero antes de subirlo.

Listas de columnas (--key, --no-samples, --allow-samples):
  Se separan con comas. Un nombre con comas o comillas va entre comillas
  dobles, con cada comilla suya escrita dos veces; en la shell, la lista
  entera entre comillas simples:
    --no-samples 'dni,"nombre, completo","dice ""hola"""'

Códigos de salida:
  0  cargado, o nada que hacer
  1  fallo temporal, desconocido o interrumpido: vuelve a lanzarlo
  2  uso incorrecto
  3  sin autorización
  4  no existe la organización o la carga
  5  demasiadas peticiones: vuelve a lanzarlo más tarde
  6  rechazado por los datos, la tabla o el plan: corrígelo antes de repetir
  7  se agotó --timeout: vuelve a lanzarlo`

const pushExample = `  calliope data push clientes.parquet --table clientes --mode replace
  calliope data push ./facturas/ --table facturas --mode upsert --key id_factura
  calliope data push log.csv --table eventos --mode append
  calliope data push ciudadanos.csv --table ciudadanos --mode replace --no-samples dni,email`

type pushFlags struct {
	table, mode, datasource      string
	key, noSamples, allowSamples []string
	timeout                      time.Duration
}

func newDataPushCmd(d appctx.Deps, ritmo pushPacing) *cobra.Command {
	var f pushFlags
	cmd := &cobra.Command{
		Use:     "push <fichero|carpeta>",
		Short:   "Sube un fichero o una carpeta a una tabla como una sola carga",
		Long:    pushLong,
		Example: pushExample,
		Args:    exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			peticion, err := f.request(cmd)
			if err != nil {
				return err
			}
			ficheros, avisos, err := collectPushFiles(args[0])
			if err != nil {
				return err
			}
			ctx, err := appctx.BuildWithoutOrg(cmd, d)
			if err != nil {
				return err
			}
			// Los avisos van siempre a stderr: stdout es solo el resultado.
			for _, a := range avisos {
				fmt.Fprintln(d.Stderr, a)
			}
			if len(peticion.NoSamples) > 0 {
				fmt.Fprintln(d.Stderr, noSamplesNotice(peticion.NoSamples))
			}
			avisaOrgDelProyecto(ctx)

			// La primera señal cancela con orden; al soltarla, una segunda
			// termina el proceso en el acto.
			senales, soltar := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer soltar()
			context.AfterFunc(senales, soltar)

			p := &pusher{cli: ctx.Client, ritmo: ritmo, avisos: d.Stderr, progreso: io.Discard}
			if !ctx.Present.IsMachineReadable() {
				p.progreso = d.Stderr
			}
			carga, err := p.run(senales, ctx.Org, peticion, ficheros, f.timeout)
			if err != nil {
				return err
			}
			return ctx.Render(pushResult(carga, f.mode, d.Stderr))
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.table, "table", "", "tabla de destino; si no existe, se crea (obligatorio)")
	fl.StringVar(&f.mode, "mode", "", "append, upsert o replace (obligatorio)")
	fl.Var(newColumnas(&f.key), "key", "columnas que identifican cada fila; se recuerdan. Con replace, \"\" olvida la clave guardada")
	fl.StringVar(&f.datasource, "datasource", "", "origen de datos que agrupa la tabla (por defecto, el mismo que las subidas de la web)")
	fl.Var(newColumnas(&f.noSamples), "no-samples", "columnas de las que Calliope no guarda ni envía ejemplos. Se suben igual: si una consulta las lee, sus valores llegan al modelo. Se recuerdan")
	fl.Var(newColumnas(&f.allowSamples), "allow-samples", "columnas que dejan de estar en --no-samples")
	fl.DurationVar(&f.timeout, "timeout", 30*time.Minute, "espera máxima una vez subidos los ficheros")
	return cmd
}

// avisaOrgDelProyecto dice a qué organización se sube cuando la elige el
// .calliope/config.json del proyecto: ese fichero viaja con el repositorio, y
// si es quien decide dónde se escribe, quien lanza el comando debe verlo.
func avisaOrgDelProyecto(ctx *appctx.Context) {
	switch ctx.Cfg.Get(config.KeyOrg).Source {
	case config.SourceProject, config.SourceRepo:
		fmt.Fprintf(ctx.Deps.Stderr, "Aviso: se sube a la organización %q, fijada en el .calliope/config.json de este proyecto. Para elegir otra: --org <nombre>\n", ctx.Org)
	}
}

func noSamplesNotice(columnas []string) string {
	return fmt.Sprintf("Aviso: las columnas de --no-samples (%s) se suben y se pueden consultar. Calliope no guarda ejemplos suyos, "+
		"pero si una consulta las lee, sus valores llegan al modelo. Para evitarlo, quítalas del fichero antes de subirlo.",
		entreComillas(columnas))
}

// entreComillas escribe cada nombre entre comillas angulares: así «a,b» se ve
// como una sola columna.
func entreComillas(nombres []string) string {
	partes := make([]string, len(nombres))
	for i, n := range nombres {
		partes[i] = "«" + sinControl(n) + "»"
	}
	return strings.Join(partes, ", ")
}

// request valida los flags y arma la petición de apertura. Solo comprueba lo
// que no depende de la tabla; las reglas de clave y modo son del servidor.
func (f *pushFlags) request(cmd *cobra.Command) (sdk.OpenLoadRequest, error) {
	var r sdk.OpenLoadRequest
	uso := func(msg, hint string) (sdk.OpenLoadRequest, error) {
		return r, output.NewError(output.CodeUsage, msg, hint)
	}
	if strings.TrimSpace(f.table) == "" {
		return uso("Falta la tabla de destino.", "Indícala con: --table <tabla>")
	}
	switch f.mode {
	case "append", "upsert", "replace":
	case "":
		return uso("Falta el modo de carga.", "Elige uno: --mode append (añade), --mode upsert (actualiza por clave) o --mode replace (sustituye la tabla)")
	default:
		return uso(fmt.Sprintf("%q no es un modo de carga.", f.mode), "Elige uno: --mode append, --mode upsert o --mode replace")
	}
	if f.timeout <= 0 {
		return uso("--timeout debe ser mayor que cero.", "Por ejemplo: --timeout 30m")
	}

	for _, l := range []struct {
		flag string
		cols []string
	}{{"key", f.key}, {"no-samples", f.noSamples}, {"allow-samples", f.allowSamples}} {
		for i := range l.cols {
			l.cols[i] = strings.TrimSpace(l.cols[i])
			if l.cols[i] == "" {
				return uso(fmt.Sprintf("--%s tiene una columna vacía.", l.flag), "Separa las columnas con comas: --"+l.flag+" col1,col2")
			}
		}
		// Una variable sin definir en un script (--no-samples "$COLS") no
		// puede pasar por «ninguna»: se subirían ejemplos sin saberlo.
		if l.flag != "key" && cmd.Flags().Changed(l.flag) && len(l.cols) == 0 {
			return uso(fmt.Sprintf("--%s está vacío.", l.flag), "Indica al menos una columna, o quita la opción.")
		}
	}
	for _, a := range f.noSamples {
		for _, b := range f.allowSamples {
			if strings.EqualFold(a, b) {
				return uso(fmt.Sprintf("La columna %q está en --no-samples y en --allow-samples.", a), "Déjala solo en una de las dos.")
			}
		}
	}

	r = sdk.OpenLoadRequest{Table: f.table, Datasource: f.datasource, Mode: f.mode, NoSamples: f.noSamples, AllowSamples: f.allowSamples}
	if cmd.Flags().Changed("key") {
		clave := append([]string{}, f.key...) // nunca nil: "" se envía como []
		r.Key = &clave
	}
	return r, nil
}

// pusher ejecuta una carga de principio a fin.
type pusher struct {
	cli              *sdk.Client
	ritmo            pushPacing
	avisos, progreso io.Writer

	orgID  string
	loadID string
	// enviado indica que se intentó el commit: desde ahí, solo el servidor
	// sabe si la carga sigue abierta.
	enviado bool
}

func (p *pusher) run(ctx context.Context, org string, req sdk.OpenLoadRequest, ficheros []pushFile, timeout time.Duration) (*sdk.DataLoad, error) {
	if err := p.resolveOrg(ctx, org); err != nil {
		return nil, p.stop(ctx, nil, err)
	}

	fmt.Fprintf(p.progreso, "Preparando %s…\n", pluralize(len(ficheros), "fichero", "ficheros"))
	for i := range ficheros {
		if err := ficheros[i].hash(ctx); err != nil {
			return nil, p.stop(ctx, nil, fileProblem(&ficheros[i], err))
		}
	}

	err := p.retry(ctx, func() error {
		l, err := p.cli.OpenDataLoad(ctx, p.orgID, req)
		if err == nil {
			p.loadID = l.LoadID
		}
		return err
	})
	if err == nil && p.loadID == "" {
		err = output.NewError(output.CodeGeneric, "La respuesta de Calliope Data no tiene el formato esperado.",
			"Comprueba la URL del servidor con: calliope config list")
	}
	if err != nil {
		return nil, p.stop(ctx, nil, err)
	}

	cerrar := make([]sdk.LoadFile, 0, len(ficheros))
	for i := range ficheros {
		f := &ficheros[i]
		fmt.Fprintf(p.progreso, "Subiendo %d/%d: %s (%s)\n", i+1, len(ficheros), f.name, tamano(f.size))
		nombre := ""
		err := p.retry(ctx, func() (err error) {
			nombre, err = p.cli.UploadLoadFile(ctx, p.orgID, p.loadID, f.part())
			return err
		})
		if err != nil {
			return nil, p.stop(ctx, nil, fileProblem(f, err))
		}
		cerrar = append(cerrar, sdk.LoadFile{Name: nombre, SHA256: f.sha256})
	}
	// Última comprobación antes de comprometer nada.
	for i := range ficheros {
		if err := ficheros[i].unchanged(); err != nil {
			return nil, p.stop(ctx, nil, fileProblem(&ficheros[i], err))
		}
	}

	espera, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	carga, err := p.commit(espera, cerrar)
	if err != nil {
		return nil, p.stop(ctx, espera, err)
	}
	fmt.Fprintf(p.progreso, "Cargando en %s…\n", sinControl(carga.Table))
	tabla := carga.Table
	carga, err = p.wait(espera, carga)
	if err != nil {
		return nil, p.stopCommitted(ctx, espera, tabla, err)
	}
	if carga.Status != sdk.LoadCompleted && carga.Status != sdk.LoadNoChanges {
		return nil, failedLoadError(carga)
	}
	return carga, nil
}

func (p *pusher) retry(ctx context.Context, fn func() error) error {
	pol := p.ritmo.retry
	pol.OnRetry = func(err error, d time.Duration) {
		fmt.Fprintf(p.progreso, "%s Reintento en %s.\n", err, d)
	}
	return pol.Do(ctx, fn)
}

// resolveOrg traduce el nombre de la organización al id que pide la API. Vale
// también el id, por si es lo que hay en la configuración.
func (p *pusher) resolveOrg(ctx context.Context, org string) error {
	var orgs []sdk.Organization
	err := p.retry(ctx, func() error {
		return p.cli.Send(ctx, sdk.Request{Method: "GET", Path: "/v1/organizations"}, &orgs)
	})
	if err != nil {
		return err
	}
	nombres := make([]string, 0, len(orgs))
	for _, o := range orgs {
		if o.ID != "" && (o.Name == org || o.ID == org) || org == "" && len(orgs) == 1 {
			p.orgID = o.ID
			return nil
		}
		nombres = append(nombres, o.Name)
	}
	disponibles := strings.Join(nombres, ", ")
	if org == "" {
		return appctx.NoOrgError(disponibles)
	}
	hint := "Comprueba a qué organizaciones llega tu credencial con: calliope orgs list"
	if disponibles != "" {
		hint = "Elige una con --org <nombre>. Disponibles: " + disponibles
	}
	return output.NewError(output.CodeNotFound,
		fmt.Sprintf("Tu credencial no tiene acceso a ninguna organización llamada %q.", org), hint)
}

// commit cierra la carga. Si otra carga de la misma tabla está en marcha,
// espera y lo repite: los ficheros ya subidos siguen valiendo.
func (p *pusher) commit(ctx context.Context, ficheros []sdk.LoadFile) (*sdk.DataLoad, error) {
	p.enviado = true
	for pausa, avisado := p.ritmo.pollMin, false; ; pausa = p.next(pausa) {
		var carga *sdk.DataLoad
		err := p.retry(ctx, func() (err error) {
			carga, err = p.cli.CommitDataLoad(ctx, p.orgID, p.loadID, ficheros)
			return err
		})
		var api *sdk.APIError
		if !errors.As(err, &api) || api.Code != "TABLE_LOAD_IN_PROGRESS" {
			return carga, err
		}
		if !avisado {
			fmt.Fprintln(p.avisos, "Aviso: hay otra carga en marcha para esta tabla; esperando a que termine.")
			avisado = true
		}
		if err := sdk.Sleep(ctx, pausa); err != nil {
			return nil, err
		}
	}
}

// wait consulta la carga hasta un estado final, cada vez más despacio.
func (p *pusher) wait(ctx context.Context, carga *sdk.DataLoad) (*sdk.DataLoad, error) {
	for pausa := p.ritmo.pollMin; !carga.Final(); pausa = p.next(pausa) {
		if err := sdk.Sleep(ctx, pausa); err != nil {
			return nil, err
		}
		err := p.retry(ctx, func() error {
			l, err := p.cli.GetDataLoad(ctx, p.orgID, p.loadID)
			if err == nil {
				carga = l
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return carga, nil
}

func (p *pusher) next(d time.Duration) time.Duration {
	return min(d*3/2, p.ritmo.pollMax)
}

// --- Abandonar una carga ---

// reason dice por qué se abandona, según los contextos que hayan terminado.
func (p *pusher) reason(ctx, espera context.Context, err error) *output.CLIError {
	switch {
	case ctx.Err() != nil:
		e := output.NewError(output.CodeGeneric, "Interrumpido.", pistaRelanzar)
		e.Reason = "INTERRUPTED"
		return e
	case espera != nil && espera.Err() != nil:
		return output.NewError(output.CodeTimeout, "Se agotó --timeout.",
			"Vuelve a lanzar el mismo comando: es seguro, no duplica datos. Si la tabla tarda en cargarse, sube --timeout.")
	}
	return pushError(err)
}

// stop abandona antes de saber que el commit se aceptó: cancela la carga
// abierta y cuenta en qué estado queda.
func (p *pusher) stop(ctx, espera context.Context, err error) error {
	e := p.reason(ctx, espera, err)
	propio := e.Reason == "INTERRUPTED" || e.Code == output.CodeTimeout
	if p.loadID == "" {
		if propio {
			e.Message += " La tabla no ha cambiado."
		}
		return e
	}
	withLoadID(e, p.loadID)

	aceptada, cancelErr := p.cancel(ctx)
	switch {
	case aceptada:
		p.stillRunning(e, propio)
	case cancelErr == nil && propio:
		e.Message += " La carga se ha cancelado y la tabla no ha cambiado."
	case cancelErr != nil && p.enviado && (propio || sdk.IsTemporary(err)):
		// El servidor pudo aceptar el commit sin que llegara la respuesta.
		e.Message += fmt.Sprintf(" No se ha podido confirmar si el servidor aceptó la carga %s.", p.loadID)
	case cancelErr != nil && propio:
		e.Message += fmt.Sprintf(" La tabla no ha cambiado. No se ha podido cancelar la carga %s: caduca sola a las 24 horas.", p.loadID)
	}
	return e
}

// stopCommitted abandona cuando la carga ya está en el servidor: no se puede
// ni se debe cancelar.
func (p *pusher) stopCommitted(ctx, espera context.Context, tabla string, err error) error {
	e := withLoadID(p.reason(ctx, espera, err), p.loadID)
	propio := e.Reason == "INTERRUPTED" || e.Code == output.CodeTimeout
	switch {
	case propio || sdk.IsTemporary(err):
		p.stillRunning(e, propio)
	case e.Code == output.CodeUnauthorized:
		// La clave dejó de valer, pero el servidor ya tiene la carga: que no
		// parezca que no se ha cargado nada.
		e.Message += fmt.Sprintf(" La carga %s ya estaba enviada y puede terminar en el servidor.", p.loadID)
		comprobar := "consulta la tabla"
		if identificadorSQL.MatchString(tabla) {
			comprobar = fmt.Sprintf("consulta la tabla con: calliope query \"SELECT COUNT(*) FROM %s\"", tabla)
		}
		e.Hint = fmt.Sprintf("Para saber si terminó, con otra clave válida %s, o mira la carga en la API: GET /v1/organizations/%s/data-loads/%s. Si no terminó, vuelve a lanzar el comando: no duplica datos. ",
			comprobar, p.orgID, p.loadID) + e.Hint
	}
	return e
}

func (p *pusher) stillRunning(e *output.CLIError, propio bool) {
	sigue := fmt.Sprintf("La carga %s sigue en el servidor y puede terminar sola.", p.loadID)
	if propio {
		e.Message += " " + sigue
		return
	}
	e.Hint = sigue + " " + e.Hint
}

// cancel envía el DELETE aunque ctx haya terminado. aceptada indica que la
// carga ya no estaba abierta porque el servidor había aceptado el commit.
func (p *pusher) cancel(ctx context.Context) (aceptada bool, err error) {
	limpieza, fin := context.WithTimeout(context.WithoutCancel(ctx), p.ritmo.cleanup)
	defer fin()
	err = p.ritmo.retry.Do(limpieza, func() error { return p.cli.CancelDataLoad(limpieza, p.orgID, p.loadID) })
	var api *sdk.APIError
	if errors.As(err, &api) && api.Code == "LOAD_NOT_OPEN" {
		switch api.Details["status"] {
		case sdk.LoadCancelled, sdk.LoadExpired:
			return false, nil
		}
		return true, nil
	}
	return false, err
}

// fileProblem pone nombre al fichero que falla al leerlo o al subirlo. Un
// fallo de red o del servidor pasa intacto.
func fileProblem(f *pushFile, err error) error {
	var local *sdk.FileError
	var ruta *os.PathError
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, errFicheroCambiado):
		return output.NewError(output.CodeGeneric,
			fmt.Sprintf("%q ha cambiado mientras se subía.", f.path),
			"Espera a que termine el proceso que lo escribe. "+pistaRelanzar)
	case errors.As(err, &local), errors.As(err, &ruta):
		return output.NewError(output.CodeGeneric,
			fmt.Sprintf("No se pudo leer %q.", f.path),
			"Comprueba que el fichero sigue ahí y sus permisos de lectura. "+pistaRelanzar)
	}
	return err
}

// --- Resultado ---

// identificadorSQL es un nombre de tabla que se puede pegar en un shell: la
// pista es un comando, y el nombre viene del servidor.
var identificadorSQL = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

func pushResult(l *sdk.DataLoad, modo string, avisos io.Writer) presenter.Result {
	tabla := sinControl(l.Table)
	resumen := pushSummary(tabla, modo, l)
	texto := func(w io.Writer) error {
		for _, a := range l.Warnings {
			if a.Message != "" {
				fmt.Fprintln(avisos, "Aviso: "+sinControl(a.Message))
			}
		}
		_, err := fmt.Fprintln(w, strings.Join(append([]string{resumen}, pushExtras(l)...), "\n"))
		return err
	}
	pistas := []output.Breadcrumb{{Action: "esquema", Cmd: "calliope schema"}}
	if identificadorSQL.MatchString(l.Table) {
		// COUNT y no SELECT *: un agente que siga la pista no debe traerse
		// filas que nadie ha pedido.
		pistas = append([]output.Breadcrumb{{Action: "comprobar",
			Cmd: fmt.Sprintf("calliope query \"SELECT COUNT(*) FROM %s\"", l.Table)}}, pistas...)
	}
	return presenter.Result{
		Envelope: output.OKEnvelope(l.Raw, resumen, pistas...),
		Text:     texto,
		Markdown: texto,
	}
}

// pushSummary resume la carga. Solo upsert distingue las filas nuevas de las
// actualizadas: en append y replace todas entran como nuevas.
func pushSummary(tabla, modo string, l *sdk.DataLoad) string {
	r := l.Result
	if l.Status == sdk.LoadNoChanges {
		return fmt.Sprintf("%s: nada que hacer. Total: %d.", tabla, r.RowsTotal)
	}
	recibidas := pluralize(int(r.RowsReceived), "fila recibida", "filas recibidas")
	if modo != "upsert" {
		return fmt.Sprintf("%s: %s. Total: %d.", tabla, recibidas, r.RowsTotal)
	}
	detalle := pluralize(int(r.RowsInserted), "nueva", "nuevas")
	if r.RowsUpdated != nil {
		detalle += ", " + pluralize(int(*r.RowsUpdated), "actualizada", "actualizadas")
	}
	return fmt.Sprintf("%s: %s (%s). Total: %d.", tabla, recibidas, detalle, r.RowsTotal)
}

// pushExtras son las líneas que solo salen si hay algo que contar.
func pushExtras(l *sdk.DataLoad) []string {
	r := l.Result
	var out []string
	if l.Status == sdk.LoadCompleted && r.FilesSkipped > 0 {
		out = append(out, pluralize(r.FilesSkipped, "fichero omitido: su contenido", "ficheros omitidos: su contenido")+" ya estaba cargado.")
	}
	if len(r.ColumnsAdded) > 0 {
		out = append(out, "Columnas añadidas: "+sinControl(strings.Join(r.ColumnsAdded, ", "))+".")
	}
	if len(r.ColumnsRemoved) > 0 {
		out = append(out, "Columnas eliminadas: "+sinControl(strings.Join(r.ColumnsRemoved, ", "))+".")
	}
	if len(r.ColumnsWidened) > 0 {
		partes := make([]string, 0, len(r.ColumnsWidened))
		for _, c := range r.ColumnsWidened {
			partes = append(partes, fmt.Sprintf("%s (de %s a %s)", c.Column, c.From, c.To))
		}
		out = append(out, "Columnas ampliadas: "+sinControl(strings.Join(partes, ", "))+".")
	}
	return out
}

// tamano formatea bytes para una persona, con coma decimal.
func tamano(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	v, u := float64(n)/1000, "kB"
	for _, sig := range []string{"MB", "GB"} {
		if v < 1000 {
			break
		}
		v, u = v/1000, sig
	}
	return strings.Replace(fmt.Sprintf("%.1f %s", v, u), ".", ",", 1)
}
