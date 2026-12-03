package web

import (
	"github.com/aldan9610/go-notebook/internal/notebook"
)

// welcomeID is the id of the notebook created on the first start.
const welcomeID = "welcome"

// ensureWelcome seeds the welcome notebook when the store holds no
// notebook yet. It returns the notebook to open.
func (s *Server) ensureWelcome() *notebook.Notebook {
	if nb, err := s.registry.Get(welcomeID); err == nil {
		return nb
	}
	if nbs := s.registry.List(); len(nbs) > 0 {
		return nbs[0]
	}
	nb := notebook.NewNotebook(welcomeID, "Bienvenida a go-notebook")
	add := func(c *notebook.Cell) { nb.InsertCellAfter("", c) }

	t1 := notebook.NewTextCell("w-text-1")
	t1.SetSource(`# Bienvenida a go-notebook

Este cuaderno ejecuta código **en el servidor donde corre la aplicación**. Cada celda elige su lenguaje: **Bash** (el predeterminado), **Python** o **JavaScript/TypeScript** con Bun, y varias celdas pueden ejecutarse **al mismo tiempo**.

Abre el panel lateral (el botón **Archivos** de la cabecera) para explorar el sistema de archivos del servidor: nace en la carpeta desde la que se inició la aplicación.`)
	add(t1)

	c1 := notebook.NewCell("w-code-1", notebook.LangBash)
	c1.SetSource(`echo "Hola desde bash, en $(hostname)"
echo "Sistema: $(uname -srm)   Usuario: $(whoami)"
echo "Carpeta de trabajo: $(pwd)"`)
	add(c1)

	t2 := notebook.NewTextCell("w-text-2")
	t2.SetSource(`## Celdas concurrentes

Ejecuta las tres celdas siguientes una detrás de otra **sin esperar** a que termine la anterior, o pulsa **Ejecutar todo** en la barra de herramientas. Python y Bun se descargan la primera vez desde los indicadores de la cabecera.`)
	add(t2)

	c2 := notebook.NewCell("w-code-2", notebook.LangBash)
	c2.SetSource(`for i in 1 2 3; do echo "bash: paso $i"; sleep 1; done`)
	add(c2)

	c3 := notebook.NewCell("w-code-3", notebook.LangPython)
	c3.SetSource(`import platform, sys

print(f"Python {sys.version.split()[0]} en {platform.system()}")
for i in range(3):
    print("python:", i)`)
	add(c3)

	c4 := notebook.NewCell("w-code-4", notebook.LangBun)
	c4.SetSource(`const fib = [0, 1];
for (let i = 0; i < 12; i++) fib.push(fib[i] + fib[i + 1]);
console.log("Bun", Bun.version, "· Fibonacci:", fib.join(", "));`)
	add(c4)

	c5 := notebook.NewCell("w-code-5", notebook.LangBash)
	c5.SetSource(`# la salida conserva los colores del terminal
printf '\033[1;34mazul\033[0m \033[32mverde\033[0m \033[33mamarillo\033[0m \033[31mrojo\033[0m\n'
ls --color=always -la | head -n 15`)
	add(c5)

	t3 := notebook.NewTextCell("w-text-3")
	t3.SetSource(`## Atajos

- **Ctrl+Enter** ejecuta la celda y se queda en ella; **Shift+Enter** la ejecuta y pasa a la siguiente.
- **Alt+Enter** ejecuta la celda e inserta una nueva debajo; **Ctrl+M A** / **Ctrl+M B** añaden una celda debajo o encima.
- El botón **Terminal** de la cabecera abre una terminal interactiva del servidor, y **tmux** (en cada celda) ejecuta el código dentro de una sesión de tmux.`)
	add(t3)

	s.registry.Save(nb)
	s.persist(nb)
	return nb
}
