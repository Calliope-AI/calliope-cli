package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/Calliope-AI/calliope-cli/internal/output"
)

const documentosAdmitidos = "PDF, DOCX, Markdown (.md, .markdown), TXT y HTML (.html, .htm)"

// Qué ha pasado con cada ruta de la carpeta.
const (
	docUploaded     = "uploaded"     // nuevo y listo
	docExisting     = "existing"     // su contenido ya estaba en Calliope
	docSkipped      = "skipped"      // no se sube: formato, enlace…
	docFailed       = "failed"       // debía subirse y no ha podido ser
	docPending      = "pending"      // subido, pero sin terminar de procesarse
	docNotAttempted = "notAttempted" // el comando paró antes de llegar a él
)

// docEntry es una ruta de la carpeta y su resultado. Los campos exportados son
// parte de la salida JSON.
type docEntry struct {
	Path       string   `json:"path"`
	Result     string   `json:"result"`
	DocumentID string   `json:"documentId,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Message    string   `json:"message,omitempty"`
	Hint       string   `json:"hint,omitempty"`

	file pushFile
	mime string
	code output.Code // clase del fallo, si Result es docFailed
}

func (e *docEntry) fail(err *output.CLIError) {
	e.Result, e.code = docFailed, err.Code
	e.Reason, e.Message, e.Hint = err.Reason, err.Message, err.Hint
}

func documentMime(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".pdf":
		return "application/pdf"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".md", ".markdown":
		return "text/markdown"
	case ".txt":
		return "text/plain"
	case ".html", ".htm":
		return "text/html"
	}
	return ""
}

// oculto incluye los ~$ que Office deja al lado de un documento abierto: tienen
// su misma extensión y no son documentos.
func oculto(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~$")
}

// cleanTags normaliza y quita repetidas, conservando el orden. macOS puede dar
// los nombres con los acentos descompuestos: sin normalizar, «Gestión» de una
// carpeta y «Gestión» escrita en la web serían dos etiquetas.
func cleanTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		t = norm.NFC.String(strings.TrimSpace(t))
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// collectDocs resuelve el argumento a la lista de rutas, con las que no se van
// a subir ya marcadas. No toca la red.
func collectDocs(ruta string, tags []string) ([]*docEntry, error) {
	info, err := os.Stat(ruta)
	if err != nil {
		motivo := "no se puede leer"
		if errors.Is(err, os.ErrNotExist) {
			motivo = "no existe"
		}
		return nil, output.NewError(output.CodeUsage, fmt.Sprintf("%q %s.", ruta, motivo),
			"Comprueba la ruta y los permisos de lectura del fichero o la carpeta.")
	}
	if !info.IsDir() {
		if documentMime(ruta) == "" || !info.Mode().IsRegular() {
			return nil, output.NewError(output.CodeUsage, fmt.Sprintf("%q no tiene un formato admitido.", ruta),
				"Formatos admitidos: "+documentosAdmitidos+". Para tablas (CSV, Parquet), usa: calliope data push")
		}
		// Un enlace nombrado a propósito se sigue, pero no puede disfrazar de
		// documento un fichero que no lo es.
		if l, err := os.Lstat(ruta); err == nil && l.Mode()&os.ModeSymlink != 0 {
			destino, err := filepath.EvalSymlinks(ruta)
			if err != nil || oculto(filepath.Base(destino)) || documentMime(destino) != documentMime(ruta) {
				return nil, output.NewError(output.CodeUsage,
					fmt.Sprintf("%q es un enlace a un fichero oculto o de otro formato.", ruta),
					"Si quieres subir ese fichero, indica su ruta real.")
			}
		}
		return []*docEntry{newDocEntry(filepath.Base(ruta), ruta, info, tags)}, nil
	}

	// Con la raíz absoluta y ya resuelta se puede comprobar si un enlace sale de ella.
	raiz, err := filepath.Abs(ruta)
	if err == nil {
		raiz, err = filepath.EvalSymlinks(raiz)
	}
	if err != nil {
		return nil, output.NewError(output.CodeUsage, fmt.Sprintf("%q no se puede leer.", ruta),
			"Comprueba los permisos de lectura de la carpeta.")
	}
	c := docCollector{raiz: raiz, tags: tags}
	c.dir("")
	if !slices.ContainsFunc(c.entradas, func(e *docEntry) bool { return e.Result != docSkipped }) {
		return nil, output.NewError(output.CodeUsage,
			fmt.Sprintf("La carpeta %q no tiene ningún documento admitido.", ruta),
			"Formatos admitidos: "+documentosAdmitidos+". Los ficheros y carpetas ocultos no se suben.")
	}
	return c.entradas, nil
}

type docCollector struct {
	raiz     string
	tags     []string
	entradas []*docEntry
}

func (c *docCollector) skip(rel, reason, message string) {
	c.entradas = append(c.entradas, &docEntry{Path: filepath.ToSlash(rel), Result: docSkipped, Reason: reason, Message: message})
}

// dir recorre una subcarpeta, en orden alfabético.
func (c *docCollector) dir(rel string) {
	hijos, err := os.ReadDir(filepath.Join(c.raiz, rel))
	if err != nil {
		// Las demás carpetas siguen, pero esto no es una omisión: puede haber
		// documentos que debían subirse.
		e := &docEntry{Path: filepath.ToSlash(rel) + "/"}
		e.fail(output.NewError(output.CodeGeneric, "No se puede leer la carpeta.", "Comprueba sus permisos de lectura."))
		c.entradas = append(c.entradas, e)
		return
	}
	for _, h := range hijos {
		if oculto(h.Name()) {
			continue
		}
		hijo := filepath.Join(rel, h.Name())
		switch {
		case h.Type()&os.ModeSymlink != 0:
			c.link(hijo)
		case h.IsDir():
			c.dir(hijo)
		default:
			c.file(hijo, filepath.Join(c.raiz, hijo))
		}
	}
}

// link admite solo los enlaces a un documento visible de la propia carpeta: un
// enlace es una forma de subir sin querer un fichero de otro sitio.
func (c *docCollector) link(rel string) {
	destino, err := filepath.EvalSymlinks(filepath.Join(c.raiz, rel))
	if err != nil {
		c.skip(rel, "BROKEN_LINK", "Es un enlace que no lleva a ningún sitio.")
		return
	}
	dentro, err := filepath.Rel(c.raiz, destino)
	partes := strings.Split(dentro, string(filepath.Separator))
	if err != nil || filepath.IsAbs(dentro) || partes[0] == ".." {
		c.skip(rel, "LINK_OUTSIDE", "Es un enlace que sale de la carpeta.")
		return
	}
	info, err := os.Stat(destino)
	switch {
	case err == nil && info.IsDir():
		c.skip(rel, "LINK_TO_FOLDER", "Es un enlace a una carpeta, y no se recorren.")
	case dentro != "." && slices.ContainsFunc(partes, oculto):
		c.skip(rel, "LINK_TO_HIDDEN", "Es un enlace a un fichero oculto.")
	case documentMime(destino) != documentMime(rel):
		c.skip(rel, "UNSUPPORTED_FORMAT", "Es un enlace a un fichero de otro formato.")
	default:
		c.file(rel, destino)
	}
}

// file añade el fichero real, con las etiquetas de la ruta rel.
func (c *docCollector) file(rel, real string) {
	if documentMime(rel) == "" {
		c.skip(rel, "UNSUPPORTED_FORMAT", "Formato no admitido.")
		return
	}
	info, err := os.Stat(real)
	if err == nil && !info.Mode().IsRegular() {
		c.skip(rel, "NOT_A_FILE", "No es un fichero normal.")
		return
	}
	if err != nil {
		e := &docEntry{Path: filepath.ToSlash(rel)}
		e.fail(output.NewError(output.CodeGeneric, "No se puede leer el fichero.", "Comprueba sus permisos de lectura."))
		c.entradas = append(c.entradas, e)
		return
	}
	var tags []string
	if carpeta := filepath.Dir(rel); carpeta != "." {
		tags = strings.Split(carpeta, string(filepath.Separator))
	}
	c.entradas = append(c.entradas, newDocEntry(filepath.ToSlash(rel), real, info, append(tags, c.tags...)))
}

func newDocEntry(rel, real string, info os.FileInfo, tags []string) *docEntry {
	e := &docEntry{
		Path: rel, Tags: cleanTags(tags), mime: documentMime(rel),
		file: pushFile{path: real, name: norm.NFC.String(filepath.Base(filepath.FromSlash(rel))), size: info.Size(), modTime: info.ModTime()},
	}
	switch {
	case sinControl(rel) != rel:
		e.fail(output.NewError(output.CodeUsage, "El nombre del fichero o de su carpeta tiene caracteres de control.",
			"Cambia el nombre y vuelve a lanzar el comando."))
	case info.Size() == 0:
		e.fail(output.NewError(output.CodeRejected, "El fichero está vacío (0 bytes).",
			"Comprueba el proceso que lo genera, o sácalo de la carpeta."))
	}
	return e
}
