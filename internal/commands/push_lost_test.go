package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

const textoTablaPerdida = "Calliope ha perdido los datos de esta tabla. No se ha escrito nada de esta carga."

// tablaPerdida es la respuesta del backend cuando faltan los datos de la tabla.
func tablaPerdida(t *testing.T, retryable bool) *servidorDeCargas {
	s := nuevoServidorDeCargas(t)
	s.estados = []string{enEstado("QUEUED"), fmt.Sprintf(`{"loadId":"load-1","status":"FAILED","table":"erp.facturas",
	 "error":{"code":"TABLE_LOST","message":"Mensaje del servidor.","retryable":%v}}`, retryable)}
	return s
}

// Repetir un append o un upsert vuelve a fallar hasta que se recupere la
// tabla: ni se reintenta ni se sale con un código que invite a hacerlo, diga
// lo que diga retryable.
func TestPushTablaPerdidaNoSeReintenta(t *testing.T) {
	for _, retryable := range []bool{true, false} {
		for _, modo := range []string{"append", "upsert"} {
			t.Run(fmt.Sprintf("%s retryable=%v", modo, retryable), func(t *testing.T) {
				s := tablaPerdida(t, retryable)
				ruta := csv1(t)
				r := push(t, s, ruta, "--table", "facturas", "--mode", modo)
				e := r.cli(t)
				if got, want := s.secuencia(), "orgs open files commit get get"; got != want {
					t.Errorf("pasos = %q, se esperaba %q", got, want)
				}
				if e.ExitCode() != 6 {
					t.Errorf("salida = %d, se esperaba 6", e.ExitCode())
				}
				if e.Message != textoTablaPerdida {
					t.Errorf("mensaje = %q", e.Message)
				}
				for _, quiero := range []string{
					"Avisa al administrador de Calliope",
					"tabla entera",
					"calliope data push " + ruta + " --mode replace --table facturas",
				} {
					if !strings.Contains(e.Hint, quiero) {
						t.Errorf("falta %q en la pista:\n%s", quiero, e.Hint)
					}
				}

				var b bytes.Buffer
				output.WriteError(&b, r.err, true)
				var env struct {
					Error struct {
						Code, Reason string
						Details      map[string]any
					}
				}
				if err := json.Unmarshal(b.Bytes(), &env); err != nil {
					t.Fatal(err)
				}
				if env.Error.Code != "REJECTED" || env.Error.Reason != "TABLE_LOST" || env.Error.Details["loadId"] != "load-1" {
					t.Errorf("JSON inesperado: %s", b.String())
				}
			})
		}
	}
}

// El comando propuesto conserva lo que escribió la persona y se puede pegar
// en un shell.
func TestPushTablaPerdidaConservaLosArgumentos(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "de l'any $HOME")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ruta := fichero(t, dir, "a.csv", "id\n1\n")
	e := push(t, tablaPerdida(t, true), ruta, "--table", "facturas", "--mode=upsert", "--org", "acme",
		"--key", "id,linea", "--no-samples", `dni,"nombre, completo"`, "--json").cli(t)
	quiero := "calliope data push '" + strings.ReplaceAll(ruta, "'", `'\''`) + "'" +
		` --json --key id,linea --mode replace --no-samples 'dni,"nombre, completo"' --org acme --table facturas`
	if !strings.HasSuffix(e.Hint, quiero) {
		t.Errorf("pista:\n%s\nse esperaba que acabara en:\n%s", e.Hint, quiero)
	}
}

// Con replace no se propone lo mismo que acaba de fallar.
func TestPushTablaPerdidaConReplaceSoloMandaAlAdministrador(t *testing.T) {
	e := push(t, tablaPerdida(t, true), csv1(t), "--table", "facturas", "--mode", "replace").cli(t)
	if e.Message != textoTablaPerdida || !strings.Contains(e.Hint, "administrador") || strings.Contains(e.Hint, "--mode") {
		t.Errorf("error = %+v", e)
	}
}
