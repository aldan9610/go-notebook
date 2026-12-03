# go-notebook

Servidor de notebooks tipo Jupyter/Colab escrito en Go, con **ejecución
concurrente de celdas**, soporte multi-lenguaje y **terminal interactiva**
en el navegador.

## Características

- **Celdas concurrentes**: varias celdas del mismo notebook se ejecutan a
  la vez (goroutine + proceso OS por celda), a diferencia de Jupyter.
- **Multi-lenguaje por celda**:
  - `bash` (por defecto) — comandos de terminal reales con salida correcta
  - `python` — distribución standalone (no la del sistema), descargada y
    gestionada por la propia app
  - `bun` — runtime standalone de JS/TS
- **Terminal interactiva** en el navegador (PTY real vía WebSocket,
  xterm.js embebido) — pensada para que los comandos bash se sientan nativos.
- **tmux opcional por celda** (checkbox): la celda se ejecuta dentro de una
  sesión tmux gestionada con la librería [gomux].
- **zrok SDK**: al arrancar se puede exponer la interfaz al exterior con
  `-share public|private -zrok-token ...`; panel para crear/parar shares
  de cualquier servicio local.
- **Explorador de archivos** con CRUD completo (leer, crear, editar,
  subir, descargar, borrar, renombrar, copiar, carpetas).
- **Sin CDN**: HTMX, Alpine.js, DaisyUI, xterm.js y todo el CSS/JS van
  embebidos en el binario.

## Stack

| Capa | Tecnología |
| --- | --- |
| Servidor | Go 1.27 + Fiber v3 |
| Networking | HTMX + WebSocket (terminal) |
| Lógica navegador | Alpine.js (ligero, sin React/Angular) |
| CSS | DaisyUI (sobre Tailwind) |
| Terminal | xterm.js |
| tmux | gomux (wrapper Go) |
| Túneles | zrok SDK para Go |
| Build | [Taskfile](https://taskfile.dev) |

## Uso

```bash
# build completo (assets + binario), offline una vez hecho `task vendor`
task build

# arrancar
./bin/go-notebook -port 7400 -data ~/.go-notebook

# exponer al mundo vía zrok (share público o privado)
./bin/go-notebook -share public  -zrok-token <TU_TOKEN>
./bin/go-notebook -share private -zrok-token <TU_TOKEN>

# ejecutar celdas dentro de tmux por defecto
./bin/go-notebook -tmux
```

Flags principales: `-host`, `-port`, `-data`, `-tmux`, `-tmux-bin`,
`-share {public|private|off}`, `-zrok-token`. Equivalente por variables de
entorno: `NB_HOST`, `NB_PORT`, `NB_DATA_DIR`, `NB_TMUX`, `NB_TMUX_BIN`,
`NB_SHARE_MODE`, `NB_ZROK_TOKEN`.

## Desarrollo

```bash
task test               # tests unitarios
task test-integration   # arranca el binario real y prueba la API
task vendor             # vendorea dependencias Go (compile offline)
task release            # binarios linux/windows en dist/
```

## Estructura

```
cmd/server/          entrypoint + CLI flags
internal/config/     configuración (env + flags)
internal/notebook/    modelo de celdas, store JSON, motor concurrente
internal/runtimes/   gestión de python/bun standalone (descarga+extract)
internal/tmuxsrv/     runner de celdas vía gomux (tmux)
internal/terminal/    sesiones PTY para la terminal del navegador
internal/filesrv/     explorador de archivos sandboxeado (CRUD)
internal/zroksvc/     integración zrok (enable, shares, listener)
internal/web/         Fiber v3: API HTTP + assets embebidos (go:embed)
integration/          tests de integración (server real)
web/assets-src/       assets JS/CSS vendoreados en el repo
vendor/               dependencias Go vendoreadas
```

## Notas

- El runtime de python/bun se descarga la primera vez que se pide
  (botón/endpoint `/api/runtimes/install`); luego todo funciona offline.
- Las rutas del explorador de archivos están sandboxeadas al directorio
  `data/work` — no se puede escapar con `../`.
