package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Calliope-AI/calliope-cli/internal/appctx"
	"github.com/Calliope-AI/calliope-cli/internal/auth"
	"github.com/Calliope-AI/calliope-cli/internal/output"
	"github.com/Calliope-AI/calliope-cli/internal/sdk"
)

const clavePush = "cal_live_inventada_456"

type resultadoPush struct {
	out, stderr string
	err         error
}

func (r resultadoPush) cli(t *testing.T) *output.CLIError {
	t.Helper()
	var e *output.CLIError
	if !errors.As(r.err, &e) {
		t.Fatalf("se esperaba *output.CLIError, fue %T: %v", r.err, r.err)
	}
	if e.Hint == "" {
		t.Errorf("el error %q no dice qué hacer", e.Message)
	}
	return e
}

func ritmoRapido() pushPacing {
	return pushPacing{
		retry:   sdk.RetryPolicy{Retries: 3, Base: time.Millisecond, Max: 2 * time.Millisecond},
		pollMin: time.Millisecond, pollMax: 4 * time.Millisecond, cleanup: 2 * time.Second,
	}
}

// push ejecuta `data push` como en un terminal interactivo.
func push(t *testing.T, s *servidorDeCargas, args ...string) resultadoPush {
	return pushCon(t, context.Background(), s, nil, args...)
}

func pushCon(t *testing.T, ctx context.Context, s *servidorDeCargas, ajusta func(*appctx.Deps), args ...string) resultadoPush {
	t.Helper()
	d, stdout, st := depsWithServer(t, s.ServeHTTP)
	if err := st.Save(auth.Credential{Kind: auth.KindAPIKey, Token: clavePush}); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	d.Stderr, d.IsTTY = &stderr, true
	if ajusta != nil {
		ajusta(&d)
	}
	root := testRoot(newDataCmd(d, ritmoRapido()), stdout)
	root.SetArgs(append([]string{"data", "push"}, args...))
	err := root.ExecuteContext(ctx)
	r := resultadoPush{stdout.String(), stderr.String(), err}

	var b bytes.Buffer
	output.WriteError(&b, err, true)
	if strings.Contains(r.out+r.stderr+b.String(), clavePush) {
		t.Errorf("la clave de API aparece en la salida")
	}
	return r
}

func csv1(t *testing.T) string { return fichero(t, t.TempDir(), "facturas.csv", "id,importe\n1,2\n") }

func fichero(t *testing.T, dir, name, contenido string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(contenido), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// --- Camino normal y salida ---

func TestPushSubeUnFicheroYResume(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.estados = []string{enEstado("QUEUED"), enEstado("LOADING"), completada}
	r := push(t, s, csv1(t), "--table", "facturas", "--mode", "upsert", "--key", "id, linea", "--datasource", "erp")
	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := "erp.facturas: 1200 filas recibidas (200 nuevas, 1000 actualizadas). Total: 45200.\n"; r.out != want {
		t.Errorf("salida = %q, se esperaba %q", r.out, want)
	}
	if got, want := s.secuencia(), "orgs open files commit get get get"; got != want {
		t.Errorf("pasos = %q, se esperaba %q", got, want)
	}
	for campo, want := range map[string]string{"table": `"facturas"`, "mode": `"upsert"`, "key": `["id","linea"]`, "datasource": `"erp"`} {
		if got := string(s.apertura[campo]); got != want {
			t.Errorf("%s = %s, se esperaba %s", campo, got, want)
		}
	}
	for _, campo := range []string{"noSamples", "allowSamples"} {
		if _, ok := s.apertura[campo]; ok {
			t.Errorf("%s se envió sin pedirlo", campo)
		}
	}
}

func TestPushDistingueClaveOmitidaDeClaveVacia(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	if r := push(t, s, csv1(t), "--table", "f", "--mode", "replace"); r.err != nil {
		t.Fatal(r.err)
	}
	if _, ok := s.apertura["key"]; ok {
		t.Error("sin --key no se debe enviar key")
	}
	s = nuevoServidorDeCargas(t)
	if r := push(t, s, csv1(t), "--table", "f", "--mode", "replace", "--key", ""); r.err != nil {
		t.Fatal(r.err)
	}
	if got := string(s.apertura["key"]); got != "[]" {
		t.Errorf(`--key "" envió key = %q, se esperaba []`, got)
	}
}

func TestPushTextoSegunElResultado(t *testing.T) {
	casos := map[string]struct{ cuerpo, want string }{
		"replace o append, aunque el servidor dé 0 actualizadas": {
			`{"loadId":"load-1","status":"COMPLETED","table":"erp.f","result":{"rowsReceived":20,"rowsInserted":20,"rowsUpdated":0,"rowsTotal":20}}`,
			"erp.f: 20 filas recibidas. Total: 20.\n"},
		"nada que hacer": {
			`{"loadId":"load-1","status":"NO_CHANGES","table":"erp.facturas","result":{"rowsReceived":0,"rowsTotal":45200}}`,
			"erp.facturas: nada que hacer. Total: 45200.\n"},
		"sin actualizadas fuera de upsert": {
			`{"loadId":"load-1","status":"COMPLETED","table":"erp.f","result":{"rowsReceived":1,"rowsInserted":1,"rowsTotal":1}}`,
			"erp.f: 1 fila recibida. Total: 1.\n"},
		"columnas y ficheros omitidos": {
			`{"loadId":"load-1","status":"COMPLETED","table":"erp.f","result":{"rowsReceived":2,"rowsInserted":2,"rowsTotal":3,"filesSkipped":1,"columnsAdded":["canal"],"columnsRemoved":["a","b"]}}`,
			"erp.f: 2 filas recibidas. Total: 3.\n1 fichero omitido: su contenido ya estaba cargado.\nColumnas añadidas: canal.\nColumnas eliminadas: a, b.\n"},
		"columnas ampliadas": {
			`{"loadId":"load-1","status":"COMPLETED","table":"erp.f","result":{"rowsReceived":2,"rowsInserted":2,"rowsTotal":3,"columnsWidened":[{"column":"importe","from":"DECIMAL(10,2)","to":"DECIMAL(12,2)"},{"column":"n","from":"INTEGER","to":"BIGINT"}]}}`,
			"erp.f: 2 filas recibidas. Total: 3.\nColumnas ampliadas: importe (de DECIMAL(10,2) a DECIMAL(12,2)), n (de INTEGER a BIGINT).\n"},
	}
	for nombre, caso := range casos {
		for _, modo := range []string{"append", "replace"} {
			t.Run(nombre+"/"+modo, func(t *testing.T) {
				s := nuevoServidorDeCargas(t)
				s.estados = []string{caso.cuerpo}
				r := push(t, s, csv1(t), "--table", "f", "--mode", modo)
				if r.err != nil || r.out != caso.want {
					t.Errorf("salida = %q (%v), se esperaba %q", r.out, r.err, caso.want)
				}
			})
		}
	}
	// En upsert sí se distinguen las nuevas de las actualizadas.
	s := nuevoServidorDeCargas(t)
	s.estados = []string{`{"loadId":"load-1","status":"COMPLETED","table":"erp.f","result":{"rowsReceived":1,"rowsInserted":1,"rowsTotal":1}}`}
	if r := push(t, s, csv1(t), "--table", "f", "--mode", "upsert", "--key", "id"); r.out != "erp.f: 1 fila recibida (1 nueva). Total: 1.\n" {
		t.Errorf("upsert: salida = %q (%v)", r.out, r.err)
	}
}

// Las listas de columnas son CSV: la coma separa, y un nombre con comas o
// comillas va entre comillas dobles, con las suyas duplicadas.
func TestPushListasDeColumnasConComasYComillas(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	r := push(t, s, csv1(t), "--table", "f", "--mode", "upsert",
		"--key", "id", "--key", `"linea, n"`,
		"--no-samples", `dni,"nombre ""raro""; -- ñ"`, "--allow-samples", ` ciudad `)
	if r.err != nil {
		t.Fatal(r.err)
	}
	for campo, want := range map[string]string{
		"key": `["id","linea, n"]`, "noSamples": `["dni","nombre \"raro\"; -- ñ"]`, "allowSamples": `["ciudad"]`,
	} {
		if got := string(s.apertura[campo]); got != want {
			t.Errorf("%s = %s, se esperaba %s", campo, got, want)
		}
	}

	for _, flag := range []string{"--key", "--no-samples", "--allow-samples"} {
		s := nuevoServidorDeCargas(t)
		e := push(t, s, csv1(t), "--table", "f", "--mode", "upsert", flag, `nombre "raro"`).cli(t)
		if e.ExitCode() != 2 || s.secuencia() != "" {
			t.Errorf("%s: salida %d, pasos %q", flag, e.ExitCode(), s.secuencia())
		}
		if strings.Contains(e.Message, "bare") || !strings.Contains(e.Message, "comillas") || !strings.Contains(e.Hint, `""`) {
			t.Errorf("%s: mensaje %q, pista %q", flag, e.Message, e.Hint)
		}
	}
}

// Cada columna del aviso va entre comillas: «a,b» es una sola.
func TestPushAvisoDeNoSamplesConComillas(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	r := push(t, s, csv1(t), "--table", "f", "--mode", "append", "--no-samples", `"a,b","dice ""hola""",dni`)
	if r.err != nil {
		t.Fatal(r.err)
	}
	contiene(t, r.stderr, `las columnas de --no-samples («a,b», «dice "hola"», «dni») se suben`)
}

func TestPushLaAyudaExplicaLasComillas(t *testing.T) {
	var ayuda bytes.Buffer
	cmd := newDataPushCmd(appctx.Deps{}, ritmoRapido())
	cmd.SetOut(&ayuda)
	if err := cmd.Help(); err != nil || strings.Contains(ayuda.String(), "(default [])") {
		t.Errorf("la ayuda enseña un valor por defecto vacío (%v)", err)
	}
	for _, x := range []string{"comas o comillas", `--no-samples 'dni,"nombre, completo","dice ""hola"""'`} {
		if !strings.Contains(pushLong, x) {
			t.Errorf("la ayuda no dice %q", x)
		}
	}
}

func TestPushJSONEsElCuerpoDelGET(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	r := push(t, s, csv1(t), "--table", "f", "--mode", "upsert", "--no-samples", "dni", "--json")
	if r.err != nil {
		t.Fatal(r.err)
	}
	var env struct {
		OK      bool
		Summary string
		Data    map[string]any
	}
	if err := json.Unmarshal([]byte(r.out), &env); err != nil {
		t.Fatalf("stdout no es JSON: %v\n%s", err, r.out)
	}
	var want map[string]any
	json.Unmarshal([]byte(completada), &want)
	got, _ := json.Marshal(env.Data)
	esperado, _ := json.Marshal(want)
	if !env.OK || string(got) != string(esperado) {
		t.Errorf("data = %s\nse esperaba %s", got, esperado)
	}
}

func TestPushEnseñaLosAvisosDelServidor(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.estados = []string{`{"loadId":"load-1","status":"COMPLETED","table":"t","result":{"rowsTotal":1},"warnings":[{"code":"USER_DESCRIPTION_KEPT","message":"Revisa la descripción de dni."}]}`}
	r := push(t, s, csv1(t), "--table", "f", "--mode", "append")
	if !strings.Contains(r.stderr, "Aviso: Revisa la descripción de dni.") {
		t.Errorf("stderr = %q", r.stderr)
	}
}

// --- Columnas sin muestras ---

func TestPushNoSamplesSeEnviaYAvisaDeSuLimite(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	r := push(t, s, csv1(t), "--table", "f", "--mode", "append", "--no-samples", "dni,email", "--allow-samples", "ciudad")
	if r.err != nil {
		t.Fatal(r.err)
	}
	if string(s.apertura["noSamples"]) != `["dni","email"]` || string(s.apertura["allowSamples"]) != `["ciudad"]` {
		t.Errorf("apertura = %s", s.apertura)
	}
	for _, frase := range []string{"«dni», «email»", "se suben", "llegan al modelo", "quítalas del fichero"} {
		if !strings.Contains(r.stderr, frase) {
			t.Errorf("el aviso no dice %q: %q", frase, r.stderr)
		}
	}

	r = push(t, nuevoServidorDeCargas(t), csv1(t), "--table", "f", "--mode", "append")
	if strings.Contains(r.stderr, "modelo") {
		t.Errorf("aviso sin usar la opción: %q", r.stderr)
	}
}

func TestLaAyudaDePushExplicaElLimiteDeNoSamples(t *testing.T) {
	var out bytes.Buffer
	root := testRoot(newDataCmd(emptyDeps(), ritmoRapido()), &out)
	root.SetArgs([]string{"data", "push", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, frase := range []string{"SÍ se sube", "llegan al modelo", "quítala del fichero"} {
		if !strings.Contains(out.String(), frase) {
			t.Errorf("la ayuda no dice %q", frase)
		}
	}
}

// --- Uso incorrecto: salida 2 sin tocar la red ---

func TestPushRechazaElUsoIncorrectoSinTocarLaRed(t *testing.T) {
	dir := t.TempDir()
	ok := fichero(t, dir, "a.csv", "x\n1\n")
	txt := fichero(t, dir, "notas.txt", "x")
	mezcla := t.TempDir()
	fichero(t, mezcla, "a.csv", "x\n1\n")
	fichero(t, mezcla, "b.parquet", "PAR1")
	casos := map[string][]string{
		"sin tabla":              {ok, "--mode", "append"},
		"sin modo":               {ok, "--table", "t"},
		"modo desconocido":       {ok, "--table", "t", "--mode", "merge"},
		"sin fichero":            {"--table", "t", "--mode", "append"},
		"no existe":              {filepath.Join(dir, "nada.csv"), "--table", "t", "--mode", "append"},
		"formato no admitido":    {txt, "--table", "t", "--mode", "append"},
		"carpeta vacía":          {t.TempDir(), "--table", "t", "--mode", "append"},
		"parquet con csv":        {mezcla, "--table", "t", "--mode", "append"},
		"columna en ambas":       {ok, "--table", "t", "--mode", "append", "--no-samples", "DNI", "--allow-samples", "dni"},
		"no-samples vacío":       {ok, "--table", "t", "--mode", "append", "--no-samples", ""},
		"columna vacía en clave": {ok, "--table", "t", "--mode", "upsert", "--key", "a,,b"},
		"timeout cero":           {ok, "--table", "t", "--mode", "append", "--timeout", "0s"},
	}
	for nombre, args := range casos {
		t.Run(nombre, func(t *testing.T) {
			s := nuevoServidorDeCargas(t)
			r := push(t, s, args...)
			if e := r.cli(t); e.ExitCode() != 2 {
				t.Errorf("salida = %d (%s), se esperaba 2", e.ExitCode(), e.Message)
			}
			if s.secuencia() != "" {
				t.Errorf("tocó la red: %s", s.secuencia())
			}
		})
	}
}

func TestPushRechazaFicherosFueraDeLimite(t *testing.T) {
	dir := t.TempDir()
	vacio := fichero(t, dir, "vacio.csv", "")
	enorme := fichero(t, dir, "enorme.parquet", "")
	if err := os.Truncate(enorme, 5<<30+1); err != nil {
		t.Skipf("sin ficheros dispersos: %v", err)
	}
	for p, salida := range map[string]int{vacio: 6, enorme: 2} {
		s := nuevoServidorDeCargas(t)
		if e := push(t, s, p, "--table", "t", "--mode", "append").cli(t); e.ExitCode() != salida || s.secuencia() != "" {
			t.Errorf("%s: salida %d, pasos %q", filepath.Base(p), e.ExitCode(), s.secuencia())
		}
	}
}

// --- Carpetas ---

func TestPushCarpetaSubeElPrimerNivelPorNombre(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"c.CSV", "a.csv.gz", "b.csv.zst", ".oculto.csv", "leeme.txt"} {
		fichero(t, dir, n, n)
	}
	os.Mkdir(filepath.Join(dir, "2025"), 0o755)
	os.Mkdir(filepath.Join(dir, ".git"), 0o755)
	s := nuevoServidorDeCargas(t)
	r := push(t, s, dir, "--table", "t", "--mode", "replace")
	if r.err != nil {
		t.Fatal(r.err)
	}
	var nombres []string
	for _, f := range s.commit {
		nombres = append(nombres, f["name"])
	}
	if got := strings.Join(nombres, " "); got != "a.csv.gz b.csv.zst c.CSV" {
		t.Errorf("ficheros = %q", got)
	}
	if !strings.Contains(r.stderr, "leeme.txt") || !strings.Contains(r.stderr, "2025") ||
		strings.Contains(r.stderr, ".oculto") || strings.Contains(r.stderr, ".git") {
		t.Errorf("avisos = %q", r.stderr)
	}
}

// --- Organización y credencial ---

func TestPushOrganizacionInexistente(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append", "--org", "nadie").cli(t)
	if e.ExitCode() != 4 || !strings.Contains(e.Hint, "acme") || s.secuencia() != "orgs" {
		t.Errorf("salida=%d hint=%q pasos=%q", e.ExitCode(), e.Hint, s.secuencia())
	}
}

func TestPushSinOrganizacionElegida(t *testing.T) {
	sinOrg := func(d *appctx.Deps) {
		anterior := d.Env
		d.Env = func(k string) string {
			if k == "CALLIOPE_ORG" {
				return ""
			}
			return anterior(k)
		}
	}
	// Con varias no se adivina en cuál escribir.
	s := nuevoServidorDeCargas(t)
	if e := pushCon(t, context.Background(), s, sinOrg, csv1(t), "--table", "t", "--mode", "append").cli(t); e.ExitCode() != 2 || s.cuantas("open") != 0 {
		t.Errorf("con varias organizaciones: salida=%d", e.ExitCode())
	}
	// Con una sola se usa, y un corte temporal se reintenta en vez de
	// confundirse con «no hay organización».
	s = nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso != "orgs" {
			return false
		}
		if n == 1 {
			w.WriteHeader(503)
			return true
		}
		io.WriteString(w, `[{"id":"11111111-aaaa-bbbb-cccc-000000000001","name":"acme"}]`)
		return true
	}
	if r := pushCon(t, context.Background(), s, sinOrg, csv1(t), "--table", "t", "--mode", "append"); r.err != nil {
		t.Errorf("con una sola organización: %v", r.err)
	}
}

// --- Errores del servidor ---

func TestPushTraduceLosRechazosHTTP(t *testing.T) {
	casos := []struct {
		status, salida int
		code, details  string
		enLaPista      string
	}{
		{400, 2, "INVALID_TABLE_NAME", `{"name":"1x"}`, "letra"},
		{400, 2, "INVALID_MODE", `{"allowed":["append"]}`, "--mode"},
		{400, 2, "KEY_REQUIRED", `{}`, "--key"},
		{400, 2, "KEY_NOT_ALLOWED", `{}`, "upsert"},
		{400, 2, "SAMPLES_CONFLICT", `{"columns":["dni"]}`, "dni"},
		{409, 6, "KEY_MISMATCH", `{"currentKey":["id_factura"],"definedByOwner":false}`, "id_factura"},
		{409, 6, "KEY_MISMATCH", `{"currentKey":["id_factura"],"definedByOwner":true}`, "Owner"},
		{409, 6, "TABLE_HAS_KEY", `{"currentKey":["id_factura"]}`, "--mode upsert"},
		{409, 6, "TABLE_NAME_CONFLICT", `{"existingTable":"a_b"}`, "a_b"},
		{409, 6, "DATASOURCE_NOT_FILE", `{"datasource":"pg"}`, "--datasource"},
		{409, 6, "TABLE_NOT_WRITABLE", `{}`, "Calliope"},
		{400, 2, "UNSUPPORTED_FILE_TYPE", `{}`, "Parquet"},
		{400, 2, "MIXED_FILE_TYPES", `{}`, "Parquet"},
		{400, 6, "EMPTY_FILE", `{"name":"a"}`, "bytes"},
		{400, 2, "TOO_MANY_FILES", `{"max":1000}`, "1000"},
		{413, 2, "FILE_TOO_LARGE", `{}`, "5 GB"},
		{409, 6, "FILE_NAME_CONFLICT", `{}`, "cambi"},
		{409, 1, "FILES_MISMATCH", `{"different":["a.csv"]}`, "a.csv"},
		{409, 1, "LOAD_NOT_OPEN", `{"status":"EXPIRED"}`, "lanzar"},
		{404, 4, "DATA_LOAD_NOT_FOUND", `{}`, "organización"},
		{409, 6, "PLAN_LIMIT_EXCEEDED", `{}`, "plan"},
		{402, 6, "TRIAL_EXPIRED", `{}`, "suscripción"},
		{402, 6, "SUBSCRIPTION_SUSPENDED", `{}`, "suscripción"},
		{403, 3, "FORBIDDEN", `{}`, "auth status"},
		{401, 3, "", `{}`, "auth status"},
		{429, 5, "", `{}`, "más tarde"},
		{503, 1, "", `{}`, "reint"},
		{418, 1, "COSA_NUEVA", `{}`, "doctor"},
	}
	for _, caso := range casos {
		t.Run(caso.code, func(t *testing.T) {
			s := nuevoServidorDeCargas(t)
			s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
				if paso == "open" {
					errorHTTP(w, caso.status, caso.code, caso.details)
				}
				return paso == "open"
			}
			e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t)
			if e.ExitCode() != caso.salida {
				t.Errorf("salida = %d, se esperaba %d", e.ExitCode(), caso.salida)
			}
			if !strings.Contains(e.Hint, caso.enLaPista) {
				t.Errorf("la pista %q no menciona %q", e.Hint, caso.enLaPista)
			}
			if e.Reason != caso.code {
				t.Errorf("reason = %q, se esperaba %q", e.Reason, caso.code)
			}
			if caso.code != "" && e.Message != "Mensaje del servidor." {
				t.Errorf("mensaje = %q", e.Message)
			}
		})
	}
}

// El spec prohíbe enseñar el cuerpo de un 500: puede traer internals.
func TestPushNoEnseñaElMensajeDeUn500(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "open" {
			w.WriteHeader(500)
			io.WriteString(w, `{"error":"INTERNAL","message":"NPE en /srv/app/Carga.kt"}`)
		}
		return paso == "open"
	}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t)
	if e.ExitCode() != 1 || strings.Contains(e.Message, "srv") || !strings.Contains(e.Message, "500") || s.cuantas("open") != 1 {
		t.Errorf("salida=%d mensaje=%q intentos=%d", e.ExitCode(), e.Message, s.cuantas("open"))
	}
}

func TestPushTraduceLasCargasFallidas(t *testing.T) {
	casos := []struct {
		code      string
		retryable bool
		details   string
		salida    int
		enLaPista string
	}{
		{"INVALID_FILE", false, `{"file":"a.csv","line":7}`, 6, "línea 7"},
		{"EMPTY_LOAD", false, `{}`, 6, "filas"},
		{"INCOMPATIBLE_TYPE", false, `{"column":"importe"}`, 6, "importe"},
		{"COLUMNS_MISSING", false, `{"columns":["iva"]}`, 6, "iva"},
		{"KEY_COLUMN_NOT_FOUND", false, `{"columns":["x"],"available":["id","iva"]}`, 6, "id, iva"},
		{"KEY_HAS_NULLS", false, `{"rows":3}`, 6, "3 filas"},
		{"KEY_HAS_DUPLICATES", false, `{"rows":1}`, 6, "1 fila"},
		{"KEY_NOT_UNIQUE_IN_TABLE", false, `{"nullRows":1,"duplicateRows":2}`, 6, "replace"},
		{"SAMPLES_COLUMN_NOT_FOUND", false, `{"columns":["x"],"available":["dni"]}`, 6, "dni"},
		{"QUEUE_TIMEOUT", true, `{}`, 1, "lanzar"},
		{"LOAD_INTERRUPTED", true, `{}`, 1, "lanzar"},
		{"LOAD_ERROR", true, `{}`, 1, "lanzar"},
		{"FUTURO_REINTENTABLE", true, `{}`, 1, "lanzar"},
		{"FUTURO_DEFINITIVO", false, `{}`, 6, "load-1"},
	}
	for _, caso := range casos {
		t.Run(caso.code, func(t *testing.T) {
			s := nuevoServidorDeCargas(t)
			s.estados = []string{fallida(caso.code, caso.retryable, caso.details)}
			e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t)
			if e.ExitCode() != caso.salida || e.Reason != caso.code || e.Message != "Mensaje del servidor." {
				t.Errorf("error = %+v, se esperaba salida %d", e, caso.salida)
			}
			if !strings.Contains(e.Hint, caso.enLaPista) {
				t.Errorf("la pista %q no menciona %q", e.Hint, caso.enLaPista)
			}
			if e.Details["loadId"] != "load-1" {
				t.Errorf("details = %v: falta loadId", e.Details)
			}
		})
	}
}

func TestPushCargaCanceladaOCaducadaPorOtro(t *testing.T) {
	for _, estado := range []string{"CANCELLED", "EXPIRED"} {
		s := nuevoServidorDeCargas(t)
		s.estados = []string{enEstado(estado)}
		if e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t); e.ExitCode() != 1 {
			t.Errorf("%s: salida = %d, se esperaba 1", estado, e.ExitCode())
		}
	}
}

// Un rechazo antes de cerrar deja la carga abierta: se cancela para no ocupar
// almacenamiento hasta que caduque.
func TestPushCancelaLaCargaSiUnFicheroSeRechaza(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "files" {
			errorHTTP(w, 409, "PLAN_LIMIT_EXCEEDED", `{}`)
		}
		return paso == "files"
	}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t)
	if e.ExitCode() != 6 || s.secuencia() != "orgs open files delete" {
		t.Errorf("salida=%d pasos=%q", e.ExitCode(), s.secuencia())
	}
}

// --- Reintentos ---

func TestPushReintentaCadaPasoYNoDuplica(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		switch n {
		case 1:
			w.WriteHeader(map[string]int{"orgs": 502, "open": 503, "files": 504, "commit": 429, "get": 502}[paso])
			return true
		case 2: // corte de red a mitad
			io.CopyN(io.Discard, r.Body, 10)
			panic(http.ErrAbortHandler)
		}
		return false
	}
	r := push(t, s, csv1(t), "--table", "t", "--mode", "append")
	if r.err != nil {
		t.Fatal(r.err)
	}
	for _, paso := range []string{"orgs", "open", "files", "commit", "get"} {
		if n := s.cuantas(paso); n != 3 {
			t.Errorf("%s: %d intentos, se esperaban 3", paso, n)
		}
	}
}

// El commit llegó pero su respuesta se perdió: repetirlo devuelve el estado.
func TestPushRepiteUnCommitCuyaRespuestaSePerdio(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "commit" && n == 1 {
			s.mu.Lock()
			s.estado = "QUEUED"
			s.mu.Unlock()
			panic(http.ErrAbortHandler)
		}
		return false
	}
	if r := push(t, s, csv1(t), "--table", "t", "--mode", "append"); r.err != nil || s.cuantas("commit") != 2 {
		t.Errorf("err=%v commits=%d", r.err, s.cuantas("commit"))
	}
}

func TestPushSiElServidorCaeTrasElCommitDaElID(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "get" {
			w.WriteHeader(503)
		}
		return paso == "get"
	}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t)
	if e.ExitCode() != 1 || !strings.Contains(e.Hint, "load-1") || !strings.Contains(e.Hint, "sigue") || s.cuantas("delete") != 0 {
		t.Errorf("salida=%d hint=%q", e.ExitCode(), e.Hint)
	}
}

// Si la clave deja de valer después del commit, la carga sigue en el servidor:
// se sale con 3, pero sin dar a entender que no se ha cargado nada.
func TestPushClaveRevocadaTrasElCommit(t *testing.T) {
	for _, status := range []int{401, 403} {
		s := nuevoServidorDeCargas(t)
		s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
			if paso == "get" {
				w.WriteHeader(status)
			}
			return paso == "get"
		}
		e := push(t, s, csv1(t), "--table", "facturas", "--mode", "append").cli(t)
		if e.ExitCode() != 3 || s.cuantas("delete") != 0 {
			t.Errorf("%d: salida=%d delete=%d", status, e.ExitCode(), s.cuantas("delete"))
		}
		contiene(t, e.Message, "ya estaba enviada", "load-1", "puede terminar en el servidor")
		contiene(t, e.Hint, "otra clave", `calliope query "SELECT COUNT(*) FROM erp.facturas"`,
			"/v1/organizations/11111111-aaaa-bbbb-cccc-000000000001/data-loads/load-1")
	}
}

// Si ni el commit ni el DELETE obtienen respuesta, no se puede afirmar nada.
func TestPushSinRespuestaAlCommitNoAfirmaQueLaTablaSigaIgual(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "commit" || paso == "delete" {
			w.WriteHeader(503)
			return true
		}
		return false
	}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t)
	if e.ExitCode() != 1 || !strings.Contains(e.Message, "No se ha podido confirmar") || !strings.Contains(e.Message, "load-1") {
		t.Errorf("salida=%d mensaje=%q", e.ExitCode(), e.Message)
	}
}

func TestPushNoDiceQueSigueUnaCargaQueElServidorNoEncuentra(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "get" {
			errorHTTP(w, 404, "DATA_LOAD_NOT_FOUND", `{}`)
		}
		return paso == "get"
	}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append").cli(t)
	if e.ExitCode() != 4 || strings.Contains(e.Message+e.Hint, "sigue") {
		t.Errorf("salida=%d %q %q", e.ExitCode(), e.Message, e.Hint)
	}
}

// --- Cambios en disco ---

func TestPushDetectaQueUnFicheroCambiaDuranteElProceso(t *testing.T) {
	p := csv1(t)
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "open" {
			if err := os.WriteFile(p, []byte("id,importe\n1,2\n3,4\n"), 0o600); err != nil {
				t.Error(err)
			}
		}
		return false
	}
	e := push(t, s, p, "--table", "t", "--mode", "append").cli(t)
	if e.ExitCode() != 1 || !strings.Contains(e.Message, "facturas.csv") || s.cuantas("commit") != 0 || s.cuantas("delete") != 1 {
		t.Errorf("salida=%d mensaje=%q pasos=%q", e.ExitCode(), e.Message, s.secuencia())
	}
}

// --- Esperas, --timeout y Ctrl+C ---

func TestPushEsperaSiHayOtraCargaDeLaTabla(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "commit" && n < 6 {
			errorHTTP(w, 409, "TABLE_LOAD_IN_PROGRESS", `{"loadId":"load-0"}`)
			return true
		}
		return false
	}
	r := push(t, s, csv1(t), "--table", "t", "--mode", "append")
	if r.err != nil {
		t.Fatal(r.err)
	}
	if s.cuantas("files") != 1 || s.cuantas("commit") != 6 {
		t.Errorf("pasos = %q", s.secuencia())
	}
	if strings.Count(r.stderr, "otra carga") != 1 {
		t.Errorf("se esperaba un único aviso de espera: %q", r.stderr)
	}
}

func TestPushTimeoutAntesDelCommitCancela(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "commit" {
			errorHTTP(w, 409, "TABLE_LOAD_IN_PROGRESS", `{}`)
		}
		return paso == "commit"
	}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append", "--timeout", "60ms").cli(t)
	if e.ExitCode() != 7 || s.cuantas("delete") != 1 || !strings.Contains(e.Message, "no ha cambiado") {
		t.Errorf("salida=%d mensaje=%q pasos=%q", e.ExitCode(), e.Message, s.secuencia())
	}
}

func TestPushTimeoutDespuesDelCommitDejaSeguirLaCarga(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.estados = []string{enEstado("LOADING")}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append", "--timeout", "60ms").cli(t)
	if e.ExitCode() != 7 || s.cuantas("delete") != 0 || !strings.Contains(e.Message, "load-1") || !strings.Contains(e.Message, "sigue") {
		t.Errorf("salida=%d mensaje=%q pasos=%q", e.ExitCode(), e.Message, s.secuencia())
	}
}

// El commit se aceptó pero la respuesta no llegó a tiempo: el DELETE lo
// descubre, y decir «cancelada» sería mentira.
func TestPushTimeoutConCommitEnVueloNoDiceQueCancelo(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "commit" {
			io.Copy(io.Discard, r.Body)
			s.mu.Lock()
			s.estado = "QUEUED"
			s.mu.Unlock()
			<-r.Context().Done()
			return true
		}
		return false
	}
	e := push(t, s, csv1(t), "--table", "t", "--mode", "append", "--timeout", "60ms").cli(t)
	if e.ExitCode() != 7 || !strings.Contains(e.Message, "sigue") || !strings.Contains(e.Message, "load-1") {
		t.Errorf("salida=%d mensaje=%q", e.ExitCode(), e.Message)
	}
}

// --timeout limita la espera, no la subida: un fichero grande por una línea
// lenta no es un motivo para abandonar.
func TestPushTimeoutNoCuentaLaSubida(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		if paso == "files" {
			time.Sleep(700 * time.Millisecond)
		}
		return false
	}
	if r := push(t, s, csv1(t), "--table", "t", "--mode", "append", "--timeout", "500ms"); r.err != nil {
		t.Error(r.err)
	}
}

func TestPushCtrlC(t *testing.T) {
	casos := []struct {
		en      string
		deletes int
		dice    string
	}{
		{"open", 0, "no ha cambiado"},
		{"files", 1, "no ha cambiado"},
		{"get", 0, "load-1"},
	}
	for _, caso := range casos {
		t.Run(caso.en, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := nuevoServidorDeCargas(t)
			s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
				if paso == caso.en {
					io.Copy(io.Discard, r.Body)
					cancel()
					<-r.Context().Done()
					return true
				}
				return false
			}
			e := pushCon(t, ctx, s, nil, csv1(t), "--table", "t", "--mode", "append").cli(t)
			if e.ExitCode() != 1 || e.Reason != "INTERRUPTED" || s.cuantas("delete") != caso.deletes || !strings.Contains(e.Message, caso.dice) {
				t.Errorf("error=%+v pasos=%q", e, s.secuencia())
			}
		})
	}
}

func TestPushSiNoSePuedeCancelarLoDice(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := nuevoServidorDeCargas(t)
	s.intercepta = func(paso string, n int, w http.ResponseWriter, r *http.Request) bool {
		switch paso {
		case "files":
			io.Copy(io.Discard, r.Body)
			cancel()
			<-r.Context().Done()
			return true
		case "delete":
			w.WriteHeader(503)
			return true
		}
		return false
	}
	e := pushCon(t, ctx, s, nil, csv1(t), "--table", "t", "--mode", "append").cli(t)
	if !strings.Contains(e.Message, "load-1") || !strings.Contains(e.Message, "24 horas") {
		t.Errorf("mensaje = %q", e.Message)
	}
}

// Fuera de un terminal no hay progreso: cron manda un correo por cada línea.
func TestPushSinTerminalNoEscribeProgreso(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	r := pushCon(t, context.Background(), s, func(d *appctx.Deps) { d.IsTTY = false }, csv1(t), "--table", "t", "--mode", "append")
	if r.err != nil || r.stderr != "" || !json.Valid([]byte(r.out)) {
		t.Errorf("err=%v stderr=%q out=%q", r.err, r.stderr, r.out)
	}
	r = push(t, nuevoServidorDeCargas(t), csv1(t), "--table", "t", "--mode", "append")
	if !strings.Contains(r.stderr, "facturas.csv") {
		t.Errorf("en un terminal se esperaba ver qué se sube: %q", r.stderr)
	}
}

// --- Entradas que no controla quien lanza el comando ---

// La pista es un comando que alguien puede pegar en su shell: solo se arma con
// un nombre de tabla que sea un identificador.
func TestPushNoSugiereUnComandoConUnNombreDeTablaExtraño(t *testing.T) {
	for tabla, sugiere := range map[string]bool{"erp.facturas_2": true, "t$(touch x)": false, "t; DROP": false, "a.b.c": false} {
		s := nuevoServidorDeCargas(t)
		s.estados = []string{`{"loadId":"load-1","status":"COMPLETED","table":"` + tabla + `","result":{"rowsTotal":1}}`}
		r := push(t, s, csv1(t), "--table", "t", "--mode", "append", "--jq", ".breadcrumbs[].cmd")
		if r.err != nil {
			t.Fatal(r.err)
		}
		if got := strings.Contains(r.out, "COUNT(*)"); got != sugiere {
			t.Errorf("%q: sugiere=%v, se esperaba %v: %s", tabla, got, sugiere, r.out)
		}
	}
}

// Un enlace puede llevar a un fichero de fuera, o a uno oculto o de otro formato
// de la propia carpeta. Se rechaza en vez de omitirse: con replace, un fichero
// de menos borraría filas.
func TestPushRechazaLosEnlacesDeUnaCarpeta(t *testing.T) {
	fuera := fichero(t, t.TempDir(), "secreto.txt", "no subir")
	for nombre, destino := range map[string]string{"de fuera": fuera, "oculto": ".env", "vecino": "a.csv"} {
		t.Run(nombre, func(t *testing.T) {
			dir := t.TempDir()
			fichero(t, dir, "a.csv", "x\n1\n")
			fichero(t, dir, ".env", "no subir")
			if err := os.Symlink(destino, filepath.Join(dir, "b.csv")); err != nil {
				t.Skipf("sin enlaces simbólicos: %v", err)
			}
			s := nuevoServidorDeCargas(t)
			e := push(t, s, dir, "--table", "t", "--mode", "replace").cli(t)
			if e.ExitCode() != 2 || !strings.Contains(e.Message, "b.csv") || s.secuencia() != "" {
				t.Errorf("salida=%d mensaje=%q pasos=%q", e.ExitCode(), e.Message, s.secuencia())
			}
		})
	}
}

func TestPushNoEscribeSecuenciasDeEscapeDeLosNombres(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "b\x1b[2J.txt"), []byte("x"), 0o600); err != nil {
		t.Skipf("el sistema no admite ese nombre: %v", err)
	}
	fichero(t, dir, "a.csv", "x\n1\n")
	os.Mkdir(filepath.Join(dir, "c\x1b[2J"), 0o755)
	r := push(t, nuevoServidorDeCargas(t), dir, "--table", "t", "--mode", "append")
	if r.err != nil || strings.Contains(r.stderr, "\x1b") || !strings.Contains(r.stderr, "[2J.txt") {
		t.Errorf("err=%v stderr=%q", r.err, r.stderr)
	}

	// Un fichero que sí se subiría daría una cabecera multipart inválida.
	fichero(t, dir, "a\x1b[2J.csv", "x\n1\n")
	s := nuevoServidorDeCargas(t)
	e := push(t, s, dir, "--table", "t", "--mode", "append").cli(t)
	if e.ExitCode() != 2 || strings.Contains(e.Message, "\x1b") || s.secuencia() != "" {
		t.Errorf("salida=%d mensaje=%q pasos=%q", e.ExitCode(), e.Message, s.secuencia())
	}
}

// Un .calliope/config.json viaja con el repositorio: si es quien elige dónde se
// escribe, se dice siempre, también fuera de un terminal.
func TestPushDiceLaOrganizacionSiLaEligeElProyecto(t *testing.T) {
	s := nuevoServidorDeCargas(t)
	r := pushCon(t, context.Background(), s, func(d *appctx.Deps) {
		d.IsTTY = false
		anterior := d.Env
		d.Env = func(k string) string {
			if k == "CALLIOPE_ORG" {
				return ""
			}
			return anterior(k)
		}
		os.Mkdir(filepath.Join(d.Cwd, ".calliope"), 0o755)
		fichero(t, filepath.Join(d.Cwd, ".calliope"), "config.json", `{"org":"acme"}`)
	}, csv1(t), "--table", "t", "--mode", "append")
	if r.err != nil || !strings.Contains(r.stderr, `"acme"`) || !strings.Contains(r.stderr, "--org") {
		t.Errorf("err=%v stderr=%q", r.err, r.stderr)
	}
}

func contiene(t *testing.T, texto string, trozos ...string) {
	t.Helper()
	for _, x := range trozos {
		if !strings.Contains(texto, x) {
			t.Errorf("falta %q en:\n%s", x, texto)
		}
	}
}
