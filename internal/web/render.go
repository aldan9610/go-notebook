package web

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/aldan9610/go-notebook/internal/ansi"
	"github.com/aldan9610/go-notebook/internal/filesrv"
	"github.com/aldan9610/go-notebook/internal/notebook"
	"github.com/aldan9610/go-notebook/internal/runtimes"
	"github.com/aldan9610/go-notebook/internal/sysinfo"
	"github.com/aldan9610/go-notebook/internal/zroksvc"
	"github.com/gofiber/fiber/v3"
)

// templates is the parsed set of server-rendered fragments.
type templates struct {
	t *template.Template
}

// recentOutputWindow is how long after an execution ends the activity
// poll keeps re-sending the output of a cell, so the final lines (which
// may arrive between two polls) are never missed.
const recentOutputWindow = 4 * time.Second

func parseTemplates() (*templates, error) {
	funcs := template.FuncMap{
		"ansi":        func(s string) template.HTML { return ansi.ToHTML(s) },
		"humanSize":   humanSize,
		"humanSizeU":  humanSizeU,
		"fmtTime":     fmtTime,
		"fmtClock":    fmtClock,
		"fmtDuration": fmtDuration,
		"lower":       func(v any) string { return strings.ToLower(fmt.Sprint(v)) },
		"pct":         func(p float64) string { return fmt.Sprintf("%.0f%%", p*100) },
		"add":         func(a, b int) int { return a + b },
	}
	t, err := template.New("").Funcs(funcs).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &templates{t: t}, nil
}

// execute renders a template as the HTML response.
func (tp *templates) execute(c fiber.Ctx, name string, data any) error {
	var buf bytes.Buffer
	if err := tp.t.ExecuteTemplate(&buf, name, data); err != nil {
		return fmt.Errorf("render %s: %w", name, err)
	}
	c.Set(fiber.HeaderContentType, "text/html; charset=utf-8")
	return c.Send(buf.Bytes())
}

// render returns a template as an HTML fragment (used inside OOB swaps).
func (tp *templates) render(name string, data any) (template.HTML, error) {
	var buf bytes.Buffer
	if err := tp.t.ExecuteTemplate(&buf, name, data); err != nil {
		return "", fmt.Errorf("render %s: %w", name, err)
	}
	return template.HTML(buf.Bytes()), nil
}

func humanSize(n int64) string {
	return humanSizeU(uint64(max(n, 0)))
}

// humanSizeU formats a byte count; templates use it for file sizes (int64)
// and filesystem capacity (uint64). Each division by 1024 moves one unit.
func humanSizeU(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n)
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	i := 0
	for i < len(units)-1 && v/unit >= 1024 {
		v /= unit
		i++
	}
	v /= unit
	return fmt.Sprintf("%.1f %s", v, units[i])
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("02/01/2006 15:04")
}

func fmtClock(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Local().Format("15:04:05")
}

func fmtDuration(d time.Duration) string {
	switch {
	case d < 0:
		return "—"
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%d min %02d s", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%d h %02d min", int(d.Hours()), int(d.Minutes())%60)
	}
}

// languageLabel is the name shown in the cell language selector.
func languageLabel(lang notebook.Language) string {
	switch lang {
	case notebook.LangPython:
		return "Python"
	case notebook.LangBun:
		return "JavaScript / TypeScript"
	}
	return "Bash"
}

// editorMode maps a cell to its CodeMirror mode.
func editorMode(kind notebook.CellKind, lang notebook.Language) string {
	if kind == notebook.KindText {
		return "markdown"
	}
	switch lang {
	case notebook.LangPython:
		return "python"
	case notebook.LangBun:
		return "javascript"
	}
	return "shell"
}

func statusLabel(st notebook.CellStatus) string {
	switch st {
	case notebook.CellRunning:
		return "Ejecutando…"
	case notebook.CellDone:
		return "Completado"
	case notebook.CellError:
		return "Error"
	case notebook.CellStopped:
		return "Detenida"
	}
	return "Pendiente"
}

// cellView is everything a cell template needs.
type cellView struct {
	NotebookID    string
	ID            string
	Kind          notebook.CellKind
	Language      notebook.Language
	LanguageLabel string
	Mode          string
	Source        string
	UseTmux       bool
	Status        notebook.CellStatus
	StatusLabel   string
	Active        bool
	HasRun        bool
	ExecCount     int
	HasOutput     bool
	OutputHTML    template.HTML
	Truncated     bool
	ExitCode      int
	Duration      string
	FinishedClock string
	TmuxAvailable bool
	IsText        bool
	Bash          bool
	Python        bool
	Bun           bool
	Failed        bool
	// Fresh marks a cell whose output and footer are part of the response.
	Fresh bool
	// Missing marks a cell whose runtime is not installed.
	Missing bool
	// New marks a freshly created cell so the client focuses it.
	New bool
	// OOB selects the hx-swap-oob value for the whole cell section.
	OOB string
	// Part is non-empty when the cell parts carry hx-swap-oob.
	Part string
}

func (s *Server) cellView(nb *notebook.Notebook, c *notebook.Cell) cellView {
	sn := c.Snapshot()
	v := cellView{
		NotebookID:    nb.ID(),
		ID:            sn.ID,
		Kind:          sn.Kind,
		Language:      sn.Language,
		LanguageLabel: languageLabel(sn.Language),
		Mode:          editorMode(sn.Kind, sn.Language),
		Source:        sn.Source,
		UseTmux:       sn.UseTmux,
		Status:        sn.Status,
		StatusLabel:   statusLabel(sn.Status),
		Active:        sn.Status.Active(),
		HasRun:        sn.ExecCount > 0 || sn.Output != "",
		ExecCount:     sn.ExecCount,
		HasOutput:     sn.Output != "",
		OutputHTML:    ansi.ToHTML(sn.Output),
		Truncated:     sn.OutputTruncated,
		ExitCode:      sn.ExitCode,
		TmuxAvailable: s.tmuxOK,
		IsText:        sn.Kind == notebook.KindText,
		Bash:          sn.Language == notebook.LangBash,
		Python:        sn.Language == notebook.LangPython,
		Bun:           sn.Language == notebook.LangBun,
		Failed:        sn.Status == notebook.CellError,
	}
	if sn.StartedAt != nil {
		end := time.Now()
		if sn.FinishedAt != nil {
			end = *sn.FinishedAt
		}
		v.Duration = fmtDuration(end.Sub(*sn.StartedAt))
	}
	if sn.FinishedAt != nil {
		v.FinishedClock = fmtClock(sn.FinishedAt)
	}
	return v
}

// recent reports whether a cell finished recently enough that its output
// must still be refreshed by the activity poll.
func recent(c *notebook.Cell) bool {
	sn := c.Snapshot()
	if sn.Status.Active() {
		return true
	}
	return sn.FinishedAt != nil && time.Since(*sn.FinishedAt) < recentOutputWindow
}

func (s *Server) cellViews(nb *notebook.Notebook) []cellView {
	cells := nb.Cells()
	out := make([]cellView, 0, len(cells))
	for _, c := range cells {
		out = append(out, s.cellView(nb, c))
	}
	return out
}

// statsView drives the status line and the activity poll.
type statsView struct {
	NotebookID string
	Cells      int
	CodeCells  int
	Running    int
	// Busy is true while any cell runs or a sequential job is active.
	Busy bool
	// Interval is the poll period of the activity fragment in ms.
	Interval int
	// Views are the cells whose parts must be refreshed: gutter always,
	// output and footer while running or recently finished.
	Views []cellView
	// OOB marks the fragment as an out-of-band swap.
	OOB bool
}

func (s *Server) statsView(nb *notebook.Notebook, oob bool) statsView {
	v := statsView{NotebookID: nb.ID(), Interval: 2000, OOB: oob}
	for _, c := range nb.Cells() {
		v.Cells++
		if c.Kind() == notebook.KindCode {
			v.CodeCells++
		}
		if c.IsActive() {
			v.Running++
		}
		cv := s.cellView(nb, c)
		cv.Part = "true"
		cv.Fresh = recent(c)
		v.Views = append(v.Views, cv)
	}
	v.Busy = v.Running > 0 || s.sequentialRunning(nb.ID())
	if v.Busy {
		v.Interval = 500
	}
	return v
}

// runtimeView is a chip of the header showing a runtime state.
type runtimeView struct {
	Language   string
	Label      string
	Ready      bool
	Installing bool
	Progress   float64
	Error      string
	// Installable is false for the system shell, which is always there.
	Installable bool
	Mode        string
}

func runtimeViews(statuses []runtimes.RuntimeStatus) []runtimeView {
	out := []runtimeView{
		{Language: "bash", Label: "Bash", Ready: true, Mode: "shell"},
	}
	for _, st := range statuses {
		out = append(out, runtimeView{
			Language:    st.Language,
			Label:       languageLabel(notebook.Language(st.Language)),
			Ready:       st.Ready,
			Installing:  st.Installing,
			Progress:    st.Progress,
			Error:       st.Error,
			Installable: true,
			Mode:        editorMode(notebook.KindCode, notebook.Language(st.Language)),
		})
	}
	return out
}

func (s *Server) runtimeViews() []runtimeView {
	return runtimeViews(s.rt.Status())
}

type runtimeChipsView struct {
	Runtimes   []runtimeView
	Installing bool
	OOB        bool
}

type crumb struct {
	Name string
	Path string
}

type filesPanelData struct {
	Dir     string
	Crumbs  []crumb
	Listing *filesrv.Listing
	Hidden  bool
	Sort    string
	Error   string
	// Root describes the scope of the explorer ("Todo el sistema de archivos" or the jail).
	Root   string
	Jailed bool
	Home   string
	Cwd    string
	OOB    bool
}

func breadcrumbs(dir string) []crumb {
	if dir == "/" {
		return []crumb{{Name: "/", Path: "/"}}
	}
	parts := strings.Split(strings.Trim(dir, "/"), "/")
	out := []crumb{{Name: "/", Path: "/"}}
	cur := ""
	for _, p := range parts {
		cur += "/" + p
		out = append(out, crumb{Name: p, Path: cur})
	}
	return out
}

type fileModalData struct {
	Content *filesrv.FileContent
	Dir     string
	// TextEscaped is unused; the template escapes the content itself.
}

type zrokStatus struct {
	Enabled    bool
	Shares     []zroksvc.ShareInfo
	Mode       string
	Configured bool
	Error      string
	LocalAddr  string
	OOB        bool
}

func (s *Server) zrokStatus(oob bool) zrokStatus {
	st := zrokStatus{
		Enabled:    s.zrok.Enabled(),
		Shares:     s.zrok.ListShares(),
		Mode:       s.cfg.ShareMode,
		Configured: s.cfg.ZrokToken != "",
		LocalAddr:  "127.0.0.1:" + fmt.Sprint(s.cfg.Port),
		OOB:        oob,
	}
	return st
}

type notebookLink struct {
	ID      string
	Name    string
	Current bool
	Cells   int
}

// indexData is the data of the full page.
type indexData struct {
	Version    string
	System     sysinfo.Info
	Notebooks  []notebookLink
	Notebook   *notebook.Notebook
	Cells      []cellView
	Runtimes   []runtimeView
	Stats      statsView
	Zrok       zrokStatus
	Files      filesPanelData
	Tmux       bool
	FilesScope string
	Chips      runtimeChipsView
}

func (s *Server) latestNotebook() *notebook.Notebook {
	if id, err := s.store.LatestID(); err == nil && id != "" {
		if nb, err := s.registry.Get(id); err == nil {
			return nb
		}
	}
	if all := s.registry.List(); len(all) > 0 {
		return all[0]
	}
	return nil
}

func (s *Server) indexData(nb *notebook.Notebook) indexData {
	d := indexData{
		Version:  s.version,
		Notebook: nb,
		Cells:    s.cellViews(nb),
		Stats:    s.statsView(nb, false),
		Runtimes: s.runtimeViews(),
		Zrok:     s.zrokStatus(false),
		Tmux:     s.tmuxOK,
		Chips:    s.chipsView(false),
	}
	d.System = sysinfo.Collect(s.cfg.WorkDir, s.files.Root(), s.files.Jailed())
	for _, n := range s.registry.List() {
		d.Notebooks = append(d.Notebooks, notebookLink{ID: n.ID(), Name: n.Name(), Current: n.ID() == nb.ID(), Cells: len(n.Cells())})
	}
	d.Files = s.filesPanelData(s.cfg.WorkDir, filesrv.ListOptions{Sort: "name"}, false)
	if s.files.Jailed() {
		d.FilesScope = s.files.Root()
	} else {
		d.FilesScope = "todo el sistema de archivos"
	}
	return d
}
