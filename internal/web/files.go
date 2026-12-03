package web

import (
	"errors"
	"fmt"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/aldan9610/go-notebook/internal/filesrv"
	"github.com/gofiber/fiber/v3"
)

// registerFileRoutes wires the JSON API and the HTMX fragments of the
// file explorer.
func (s *Server) registerFileRoutes(app *fiber.App) {
	a := "/api/files"
	app.Get(a, s.apiListFiles)
	app.Get(a+"/entry", s.apiStatFile)
	app.Get(a+"/content", s.apiReadFile)
	app.Get(a+"/raw", s.apiRawFile)
	app.Get(a+"/download", s.apiDownload)
	app.Post(a, s.apiWriteFile)
	app.Post(a+"/mkdir", s.apiMkdir)
	app.Post(a+"/upload", s.apiUpload)
	app.Post(a+"/rename", s.apiRenameFile)
	app.Post(a+"/copy", s.apiCopyFile)
	app.Delete(a, s.apiDeleteFile)

	u := "/ui/files"
	app.Get(u, s.uiFiles)
	app.Get(u+"/view", s.uiFileView)
	app.Get(u+"/new", s.uiFileNew)
	app.Get(u+"/rename", s.uiFileRenameForm)
	app.Post(u+"/save", s.uiFileSave)
	app.Post(u+"/mkdir", s.uiMkdir)
	app.Post(u+"/new", s.uiFileCreate)
	app.Post(u+"/rename", s.uiFileRename)
	app.Post(u+"/upload", s.uiUpload)
	app.Delete(u, s.uiDeleteFile)
}

// fileError maps file service errors to HTTP statuses.
func fileError(err error) error {
	var nf *filesrv.ErrNotFound
	switch {
	case errors.As(err, &nf):
		return fiber.NewError(fiber.StatusNotFound, err.Error())
	case errors.Is(err, filesrv.ErrEscape), errors.Is(err, filesrv.ErrIsRoot):
		return fiber.NewError(fiber.StatusForbidden, err.Error())
	case os.IsNotExist(err):
		return fiber.NewError(fiber.StatusNotFound, "no existe el archivo o directorio")
	case os.IsPermission(err):
		return fiber.NewError(fiber.StatusForbidden, "permiso denegado por el sistema operativo")
	case errors.Is(err, os.ErrExist):
		return fiber.NewError(fiber.StatusConflict, "ya existe un archivo o directorio con ese nombre")
	}
	return fiber.NewError(fiber.StatusBadRequest, err.Error())
}

func (s *Server) listOptions(c fiber.Ctx) filesrv.ListOptions {
	return filesrv.ListOptions{Hidden: formBool(c.FormValue("hidden")), Sort: c.FormValue("sort")}
}

// ---- JSON API ----

func (s *Server) apiListFiles(c fiber.Ctx) error {
	l, err := s.files.List(c.Query("dir", s.cfg.WorkDir), s.listOptions(c))
	if err != nil {
		return fileError(err)
	}
	return c.JSON(l)
}

func (s *Server) apiStatFile(c fiber.Ctx) error {
	e, err := s.files.Stat(c.Query("path"))
	if err != nil {
		return fileError(err)
	}
	return c.JSON(e)
}

func (s *Server) apiReadFile(c fiber.Ctx) error {
	fc, err := s.files.Read(c.Query("path"))
	if err != nil {
		return fileError(err)
	}
	return c.JSON(fc)
}

// apiRawFile serves an image inline (the only file type the UI embeds).
// The response is sandboxed: even a misdetected file cannot run scripts
// in the notebook origin.
func (s *Server) apiRawFile(c fiber.Ctx) error {
	data, mimeType, err := s.files.ReadRaw(c.Query("path"))
	if err != nil {
		return fileError(err)
	}
	c.Set(fiber.HeaderContentType, mimeType)
	c.Set(fiber.HeaderCacheControl, "private, max-age=60")
	c.Set(fiber.HeaderContentSecurityPolicy, "sandbox; default-src 'none'")
	c.Set("X-Content-Type-Options", "nosniff")
	c.Set(fiber.HeaderContentDisposition, "inline")
	return c.Send(data)
}

// contentDisposition builds a Content-Disposition value that keeps
// non-ASCII file names intact (RFC 5987).
func contentDisposition(kind, name string) string {
	if mime.FormatMediaType(kind, map[string]string{"filename": name}) == "" {
		return mime.FormatMediaType(kind, map[string]string{"filename": "archivo"})
	}
	quoted := strings.ReplaceAll(name, `\`, `\\`)
	quoted = strings.ReplaceAll(quoted, `"`, `\"`)
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, kind, quoted, url.QueryEscape(name))
}

func (s *Server) apiDownload(c fiber.Ctx) error {
	f, size, err := s.files.OpenDownload(c.Query("path"))
	if err != nil {
		return fileError(err)
	}
	defer f.Close()
	c.Set(fiber.HeaderContentType, "application/octet-stream")
	c.Set(fiber.HeaderContentDisposition, contentDisposition("attachment", filepath.Base(f.Name())))
	return c.SendStream(f, int(size))
}

type writeFileBody struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	CreateDirs bool   `json:"createDirs"`
}

func (s *Server) apiWriteFile(c fiber.Ctx) error {
	var b writeFileBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if b.Path == "" {
		return fiber.NewError(fiber.StatusBadRequest, "path es obligatorio")
	}
	if err := s.files.Write(b.Path, []byte(b.Content), b.CreateDirs); err != nil {
		return fileError(err)
	}
	return c.JSON(fiber.Map{"ok": true, "path": s.abs(b.Path)})
}

type pathBody struct {
	Path string `json:"path"`
	From string `json:"from"`
	To   string `json:"to"`
	Dir  string `json:"dir"`
	Name string `json:"name"`
}

func (s *Server) apiMkdir(c fiber.Ctx) error {
	var b pathBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if b.Path == "" {
		return fiber.NewError(fiber.StatusBadRequest, "path es obligatorio")
	}
	if err := s.files.Mkdir(b.Path); err != nil {
		return fileError(err)
	}
	return c.JSON(fiber.Map{"ok": true, "path": b.Path})
}

func (s *Server) apiUpload(c fiber.Ctx) error {
	fh, err := c.FormFile("file")
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, "adjunta un archivo en el campo file")
	}
	src, err := fh.Open()
	if err != nil {
		return fileError(err)
	}
	defer src.Close()
	dir := c.FormValue("dir")
	if dir == "" {
		dir = s.cfg.WorkDir
	}
	n, err := s.files.SaveUpload(dir, fh.Filename, src)
	if err != nil {
		return fileError(err)
	}
	return c.JSON(fiber.Map{"ok": true, "dir": dir, "name": filepath.Base(fh.Filename), "size": n})
}

func (s *Server) apiRenameFile(c fiber.Ctx) error {
	var b pathBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if b.From == "" || b.To == "" {
		return fiber.NewError(fiber.StatusBadRequest, "from y to son obligatorios")
	}
	if err := s.files.Rename(b.From, b.To); err != nil {
		return fileError(err)
	}
	return c.JSON(fiber.Map{"ok": true, "from": b.From, "to": b.To})
}

func (s *Server) apiCopyFile(c fiber.Ctx) error {
	var b pathBody
	if err := decodeBody(c, &b); err != nil {
		return err
	}
	if b.From == "" || b.To == "" {
		return fiber.NewError(fiber.StatusBadRequest, "from y to son obligatorios")
	}
	if err := s.files.Copy(b.From, b.To); err != nil {
		return fileError(err)
	}
	return c.JSON(fiber.Map{"ok": true, "from": b.From, "to": b.To})
}

func (s *Server) apiDeleteFile(c fiber.Ctx) error {
	path := c.Query("path")
	if path == "" {
		return fiber.NewError(fiber.StatusBadRequest, "path es obligatorio")
	}
	if err := s.files.Delete(path); err != nil {
		return fileError(err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ---- HTMX fragments ----

// abs resolves a user path to its absolute form (best effort).
func (s *Server) abs(path string) string {
	abs, err := s.files.Resolve(path)
	if err != nil {
		return path
	}
	return abs
}

// filesPanelData builds the data of the explorer panel for a directory.
func (s *Server) filesPanelData(dir string, opt filesrv.ListOptions, oob bool) filesPanelData {
	if dir == "" {
		dir = s.cfg.WorkDir
	}
	d := filesPanelData{
		Dir:    dir,
		Hidden: opt.Hidden,
		Sort:   opt.Sort,
		OOB:    oob,
		Root:   s.files.Root(),
		Jailed: s.files.Jailed(),
		Home:   filesrv.Home(),
		Cwd:    s.cfg.WorkDir,
	}
	l, err := s.files.List(dir, opt)
	if err != nil {
		d.Error = err.Error()
		return d
	}
	d.Dir = l.Path
	d.Listing = l
	d.Crumbs = breadcrumbs(l.Path)
	return d
}

// uiFiles renders the listing of a directory into the sidebar panel.
func (s *Server) uiFiles(c fiber.Ctx) error {
	data := s.filesPanelData(c.FormValue("dir"), s.listOptions(c), false)
	return s.tmpl.execute(c, "filesPanel", data)
}

// filesOOB answers a file mutation with the refreshed listing of dir as
// an out-of-band swap of the panel.
func (s *Server) filesOOB(c fiber.Ctx, dir string, opt filesrv.ListOptions, msg string) error {
	if msg != "" {
		toast(c, msg)
	}
	return s.tmpl.execute(c, "filesPanel", s.filesPanelData(dir, opt, true))
}

func (s *Server) uiFileView(c fiber.Ctx) error {
	fc, err := s.files.Read(c.Query("path"))
	if err != nil {
		return fileError(err)
	}
	return s.tmpl.execute(c, "fileView", fiber.Map{"Content": fc})
}

func (s *Server) uiFileSave(c fiber.Ctx) error {
	path := c.FormValue("path")
	if path == "" {
		return fiber.NewError(fiber.StatusBadRequest, "path es obligatorio")
	}
	if err := s.files.Write(path, []byte(c.FormValue("content")), false); err != nil {
		return fileError(err)
	}
	return s.filesOOB(c, s.files.Parent(s.abs(path)), filesrv.ListOptions{Sort: "name"}, "Archivo guardado")
}

func (s *Server) uiMkdir(c fiber.Ctx) error {
	dir, name := c.FormValue("dir"), strings.TrimSpace(c.FormValue("name"))
	if name == "" {
		return fiber.NewError(fiber.StatusBadRequest, "escribe un nombre para la carpeta")
	}
	if err := s.files.Mkdir(filepath.Join(dir, name)); err != nil {
		return fileError(err)
	}
	return s.filesOOB(c, dir, filesrv.ListOptions{Sort: "name"}, "Carpeta creada")
}

func (s *Server) uiFileCreate(c fiber.Ctx) error {
	dir, name := c.FormValue("dir"), strings.TrimSpace(c.FormValue("name"))
	if name == "" {
		return fiber.NewError(fiber.StatusBadRequest, "escribe un nombre para el archivo")
	}
	path := filepath.Join(dir, name)
	if err := s.files.Write(path, nil, false); err != nil {
		return fileError(err)
	}
	return s.filesOOB(c, dir, filesrv.ListOptions{Sort: "name"}, "Archivo creado")
}

// uiFileNew renders the "new file / folder" dialog for a directory.
func (s *Server) uiFileNew(c fiber.Ctx) error {
	return s.tmpl.execute(c, "fileNew", fiber.Map{
		"Dir":  c.FormValue("dir"),
		"Kind": c.FormValue("kind"),
	})
}

// uiFileRenameForm renders the rename dialog of a path.
func (s *Server) uiFileRenameForm(c fiber.Ctx) error {
	path := c.FormValue("path")
	if path == "" {
		return fiber.NewError(fiber.StatusBadRequest, "path es obligatorio")
	}
	return s.tmpl.execute(c, "fileRename", fiber.Map{"Path": path, "Name": filepath.Base(s.abs(path))})
}

func (s *Server) uiFileRename(c fiber.Ctx) error {
	from := c.FormValue("from")
	name := strings.TrimSpace(c.FormValue("name"))
	if from == "" || name == "" {
		return fiber.NewError(fiber.StatusBadRequest, "indica el archivo y el nombre nuevo")
	}
	// A plain name renames in place; an absolute name moves the entry.
	to := filepath.Join(s.files.Parent(s.abs(from)), name)
	if filepath.IsAbs(name) {
		to = name
	}
	if err := s.files.Rename(from, to); err != nil {
		return fileError(err)
	}
	return s.filesOOB(c, s.files.Parent(to), filesrv.ListOptions{Sort: "name"}, "Renombrado")
}

func (s *Server) uiUpload(c fiber.Ctx) error {
	fh, err := c.FormFile("file")
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, "adjunta un archivo en el campo file")
	}
	dir := c.FormValue("dir")
	if dir == "" {
		dir = s.cfg.WorkDir
	}
	src, err := fh.Open()
	if err != nil {
		return fileError(err)
	}
	defer src.Close()
	n, err := s.files.SaveUpload(dir, fh.Filename, src)
	if err != nil {
		return fileError(err)
	}
	return s.filesOOB(c, dir, s.listOptions(c), fmt.Sprintf("%s subido (%s)", filepath.Base(fh.Filename), humanSize(n)))
}

func (s *Server) uiDeleteFile(c fiber.Ctx) error {
	path := c.Query("path")
	if path == "" {
		return fiber.NewError(fiber.StatusBadRequest, "path es obligatorio")
	}
	dir := s.files.Parent(s.abs(path))
	if err := s.files.Delete(path); err != nil {
		return fileError(err)
	}
	return s.filesOOB(c, dir, filesrv.ListOptions{Sort: "name"}, "Eliminado")
}
