package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Calliope-AI/calliope-cli/internal/output"
	"github.com/Calliope-AI/calliope-cli/internal/sdk"
)

// Límites del contrato de cargas. El servidor los comprueba igualmente; aquí
// evitan subir gigas para recibir un rechazo previsible.
const (
	maxPushFiles    = 1000
	maxPushFileSize = 5 << 30
)

const formatosAdmitidos = "Parquet (.parquet), CSV (.csv), .csv.gz y .csv.zst"

// pushFile es un fichero local tal como estaba al empezar: si cambia durante
// el proceso, lo subido no sería ni la versión antigua ni la nueva.
type pushFile struct {
	path    string
	name    string
	size    int64
	modTime time.Time
	sha256  string
}

// errFicheroCambiado indica que un fichero ya no es el que se midió.
var errFicheroCambiado = errors.New("el fichero ha cambiado")

func fileFormat(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".parquet"):
		return "parquet"
	case strings.HasSuffix(n, ".csv"), strings.HasSuffix(n, ".csv.gz"), strings.HasSuffix(n, ".csv.zst"):
		return "csv"
	}
	return ""
}

// collectPushFiles resuelve el argumento a la lista de ficheros que forman la
// carga, con los avisos de lo que se deja fuera. No toca la red.
func collectPushFiles(ruta string) ([]pushFile, []string, error) {
	info, err := os.Stat(ruta)
	if err != nil {
		motivo := "no se puede leer"
		if errors.Is(err, os.ErrNotExist) {
			motivo = "no existe"
		}
		return nil, nil, output.NewError(output.CodeUsage,
			fmt.Sprintf("%q %s.", ruta, motivo),
			"Comprueba la ruta y los permisos de lectura del fichero o la carpeta.")
	}

	var rutas, avisos []string
	if info.IsDir() {
		rutas, avisos, err = listPushDir(ruta)
		if err != nil {
			return nil, nil, err
		}
	} else {
		if fileFormat(ruta) == "" || !info.Mode().IsRegular() {
			return nil, nil, output.NewError(output.CodeUsage,
				fmt.Sprintf("%q no tiene un formato admitido.", ruta),
				"Formatos admitidos: "+formatosAdmitidos+".")
		}
		rutas = []string{ruta}
	}
	if len(rutas) > maxPushFiles {
		return nil, nil, output.NewError(output.CodeUsage,
			fmt.Sprintf("La carpeta tiene %d ficheros y una carga admite %d como máximo.", len(rutas), maxPushFiles),
			"Une los datos en menos ficheros. Si repartes la carga en varias, no uses --mode replace: cada una sustituiría a la anterior.")
	}

	ficheros := make([]pushFile, 0, len(rutas))
	formato := ""
	for _, r := range rutas {
		info, err := os.Stat(r)
		if err != nil {
			return nil, nil, output.NewError(output.CodeUsage,
				fmt.Sprintf("%q no se puede leer.", r), "Comprueba los permisos de lectura del fichero.")
		}
		f := pushFile{path: r, name: filepath.Base(r), size: info.Size(), modTime: info.ModTime()}
		switch {
		case sinControl(f.name) != f.name:
			return nil, nil, output.NewError(output.CodeUsage,
				fmt.Sprintf("El nombre de %q tiene caracteres de control.", r),
				"Cambia el nombre del fichero y vuelve a lanzar el comando.")
		case f.size == 0:
			return nil, nil, output.NewError(output.CodeRejected,
				fmt.Sprintf("%q está vacío (0 bytes).", r),
				"Comprueba el proceso que lo genera. Un CSV sin filas debe llevar al menos la cabecera.")
		case f.size > maxPushFileSize:
			return nil, nil, output.NewError(output.CodeUsage,
				fmt.Sprintf("%q supera el máximo de 5 GB por fichero.", r),
				"Divídelo en varios ficheros dentro de una carpeta y sube la carpeta: se cargan como uno solo.")
		case formato != "" && fileFormat(r) != formato:
			return nil, nil, output.NewError(output.CodeUsage,
				"La carpeta mezcla Parquet y CSV, y una carga solo admite uno de los dos.",
				"Deja un único formato en la carpeta, o sube cada fichero por separado.")
		}
		formato = fileFormat(r)
		ficheros = append(ficheros, f)
	}
	return ficheros, avisos, nil
}

// listPushDir devuelve los ficheros admitidos del primer nivel, ordenados por
// nombre, y los avisos de lo que se ignora. Lo oculto se ignora sin avisar.
func listPushDir(dir string) (rutas, avisos []string, err error) {
	entradas, err := os.ReadDir(dir) // ya vienen ordenadas por nombre
	if err != nil {
		return nil, nil, output.NewError(output.CodeUsage,
			fmt.Sprintf("%q no se puede leer.", dir), "Comprueba los permisos de lectura de la carpeta.")
	}
	raiz, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, nil, output.NewError(output.CodeUsage,
			fmt.Sprintf("%q no se puede leer.", dir), "Comprueba los permisos de lectura de la carpeta.")
	}
	var subcarpetas, ignorados []string
	for _, e := range entradas {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		r := filepath.Join(dir, e.Name())
		// Stat y no e.Info: un enlace simbólico cuenta como su destino.
		info, err := os.Stat(r)
		switch {
		case err == nil && info.IsDir():
			subcarpetas = append(subcarpetas, e.Name())
		case err != nil || !info.Mode().IsRegular() || fileFormat(e.Name()) == "":
			ignorados = append(ignorados, e.Name())
		case e.Type()&os.ModeSymlink != 0 && !insideDir(raiz, r):
			// Podría apuntar a cualquier fichero del equipo. No basta con
			// omitirlo: con replace, un fichero de menos borra filas.
			return nil, nil, output.NewError(output.CodeUsage,
				fmt.Sprintf("%q es un enlace a un fichero de fuera de la carpeta.", r),
				"Copia el fichero a la carpeta, o quita el enlace si no querías subirlo.")
		default:
			rutas = append(rutas, r)
		}
	}
	if len(ignorados) > 0 {
		avisos = append(avisos, "Aviso: no se suben, por no ser un fichero de un formato admitido: "+sinControl(strings.Join(ignorados, ", "))+".")
	}
	if len(subcarpetas) > 0 {
		avisos = append(avisos, "Aviso: las subcarpetas no se recorren: "+sinControl(strings.Join(subcarpetas, ", "))+".")
	}
	if len(rutas) == 0 {
		return nil, nil, output.NewError(output.CodeUsage,
			fmt.Sprintf("La carpeta %q no tiene ningún fichero admitido en su primer nivel.", dir),
			"Formatos admitidos: "+formatosAdmitidos+". Las subcarpetas no se recorren.")
	}
	return rutas, avisos, nil
}

// insideDir indica si el destino real de ruta está dentro de raiz, que ya
// viene sin enlaces.
func insideDir(raiz, ruta string) bool {
	destino, err := filepath.EvalSymlinks(ruta)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(raiz, destino)
	return err == nil && filepath.IsLocal(rel)
}

// hash calcula el SHA-256 del fichero leyéndolo por trozos.
func (f *pushFile) hash(ctx context.Context) error {
	r, err := f.open()
	if err != nil {
		return err
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, lectorCancelable{ctx, r}); err != nil {
		return err
	}
	f.sha256 = hex.EncodeToString(h.Sum(nil))
	return f.unchanged()
}

func (f *pushFile) unchanged() error {
	info, err := os.Stat(f.path)
	if err != nil {
		return err
	}
	if info.Size() != f.size || !info.ModTime().Equal(f.modTime) {
		return errFicheroCambiado
	}
	return nil
}

func (f *pushFile) open() (io.ReadCloser, error) {
	if err := f.unchanged(); err != nil {
		return nil, err
	}
	return os.Open(f.path)
}

func (f *pushFile) part() sdk.FilePart {
	return sdk.FilePart{Name: f.name, Size: f.size, Open: f.open}
}

// lectorCancelable deja que Ctrl+C corte la lectura de un fichero grande.
type lectorCancelable struct {
	ctx context.Context
	r   io.Reader
}

func (l lectorCancelable) Read(p []byte) (int, error) {
	if err := l.ctx.Err(); err != nil {
		return 0, err
	}
	return l.r.Read(p)
}
