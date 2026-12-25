# go-notebook

[![Go Report Card](https://goreportcard.com/badge/github.com/aldan9610/go-notebook)](https://goreportcard.com/report/github.com/aldan9610/go-notebook)

Cuaderno de código al estilo de Jupyter/Colab que corre en tu propio servidor, escrito en Go. La diferencia principal es que **las celdas se ejecutan en paralelo**: cada celda elige su lenguaje y puedes lanzar varias a la vez sin esperar a que termine la anterior.

## Características

- **Bash** (lenguaje por defecto), con salida en vivo pensada para la terminal: colores, líneas largas y actualización mientras el comando sigue corriendo.
- **Python** y **JavaScript/TypeScript (bun)** con runtimes independientes, no los del sistema. Se descargan en el directorio de datos la primera vez que se usan (o al pulsar «Instalar» en la celda); la descarga verifica la suma SHA-256 del archivo contra un valor fijado en el código, así que una versión nueva del runtime requiere actualizar `internal/runtimes/` a propósito.
- **Terminal interactiva** en el navegador (PTY real sobre WebSocket, con xterm.js embebido) sobre el servidor donde corre la aplicación, con varias pestañas. Se abre con el botón «Terminal» o con <kbd>Ctrl</kbd>+<kbd>`</kbd>.
- **tmux**: cada celda puede ejecutarse dentro de una sesión de tmux (casilla «tmux» en la celda), o todas por defecto con `-tmux`.
- **Explorador de archivos del servidor**: navegar, crear carpetas, subir, ver, editar, renombrar o mover y borrar archivos de todo el sistema de archivos del servidor.
- **zrok**: compartir la interfaz (pública o privada) al arrancar y exponer servicios locales desde el panel «Compartir».
- **Servidor MCP** en `POST /mcp`: agentes de IA crean y editan cuadernos, ejecutan celdas, leen la salida y operan el explorador de archivos (JSON-RPC 2.0, 12 herramientas).
- **Sin CDN**: HTMX, Alpine.js, CodeMirror, xterm.js y el CSS van embebidos en el binario. Las dependencias Go están en `vendor/`.

## Capturas

La interfaz con el cuaderno de bienvenida tras ejecutar la primera celda; a la izquierda, el explorador de archivos del servidor con su tarjeta de sistema:

![Cuaderno de bienvenida con la primera celda ejecutada y el explorador de archivos](docs/img/notebook.png)

La salida de las celdas conserva los colores del terminal (código ANSI), como `ls --color` o cualquier programa que pinte en el terminal:

![Celda bash con salida coloreada](docs/img/celdas-colores.png)

El botón «Terminal» abre una terminal interactiva del servidor (PTY real sobre WebSocket, con varias pestañas):

![Terminal interactiva del servidor sobre WebSocket](docs/img/terminal.png)

## Puesta en marcha

Descarga el archivo de tu plataforma desde la página de [releases](https://github.com/aldan9610/go-notebook/releases) (hay builds para Ubuntu 22.04 y Windows), descomprímelo y ejecuta el binario:

```bash
./go-notebook                      # Linux
go-notebook.exe                    # Windows
```

Abre <http://127.0.0.1:7400>. La aplicación crea un cuaderno de bienvenida la primera vez.

Ejemplos:

```bash
# escuchar en todas las interfaces, en otro puerto y con otro directorio de trabajo
./go-notebook -host 0.0.0.0 -port 8080 -work-dir /srv/proyecto

# ejecutar las celdas dentro de tmux por defecto
./go-notebook -tmux

# compartir la interfaz con zrok (pública o privada)
./go-notebook -share public  -zrok-token <TOKEN_DE_CUENTA_ZROK>
./go-notebook -share private -zrok-token <TOKEN_DE_CUENTA_ZROK>

# limitar el explorador de archivos a una sola carpeta
./go-notebook -files-root /srv/proyecto
```

## Flags y variables de entorno

| Flag | Variable | Por defecto | Descripción |
| --- | --- | --- | --- |
| `-host` | `NB_HOST` | `127.0.0.1` | Dirección de escucha HTTP. |
| `-port` | `NB_PORT` | `7400` | Puerto HTTP. |
| `-data` | `NB_DATA_DIR` | — | Directorio de datos: cuadernos, runtimes y sockets de tmux. |
| `-work-dir` | `NB_WORK_DIR` | Directorio actual | Directorio de trabajo de las celdas y las terminales; carpeta inicial del explorador. |
| `-files-root` | `NB_FILES_ROOT` | Todo el sistema de archivos | Limita el explorador de archivos a esta carpeta. |
| `-tmux` | `NB_TMUX` | `off` | Ejecutar las celdas dentro de tmux por defecto. |
| `-tmux-bin` | `NB_TMUX_BIN` | `tmux` del `PATH` | Ruta del binario de tmux. |
| `-share` | `NB_SHARE_MODE` | `off` | Compartir la interfaz con zrok al arrancar: `public`, `private` u `off`. |
| `-zrok-token` | `NB_ZROK_TOKEN` | — | Token de cuenta de zrok usado para habilitar el entorno. |
| `-zrok-root` | `NB_ZROK_ROOT` | `~/.zrok2` | Directorio del entorno de zrok. |
| `-auto-download` | `NB_AUTO_DL` | `off` | Descargar sin preguntar los runtimes de Python y bun que falten. |
| `-auth-token` | `NB_AUTH_TOKEN` | — | Exige este token en cada petición (cabecera `Authorization: Bearer …`, cabecera `NB-Token` o parámetro `?token=`). |

Otras variables: `NB_SHELL` (shell de las celdas Bash y de la terminal), `NB_PYTHON_ROOT` y `NB_BUN_ROOT` (dónde se instalan los runtimes independientes).

## Uso del cuaderno

- **Ejecutar una celda**: botón ▶ de la celda o <kbd>Ctrl</kbd>+<kbd>Enter</kbd>. El código del editor se guarda antes de ejecutarlo.
- **Ejecutar todo**: «▶ Ejecutar todo» lanza todas las celdas de código a la vez; en el menú ▾ está la ejecución en orden y «Detener todo».
- **Lenguaje y tmux**: el selector de cada celda cambia entre Bash, Python y JavaScript/TypeScript; la casilla «tmux» ejecuta esa celda dentro de una sesión de tmux.
- **Insertar celdas**: «+ Código» y «+ Texto» al final del cuaderno (<kbd>Ctrl</kbd>+<kbd>M</kbd> <kbd>A</kbd> para una celda de código) o desde el menú de cada celda, que también permite moverla, convertirla de código a texto, limpiar su salida o borrarla.
- **Celdas de texto**: Markdown. El lápiz o un doble clic sobre el texto abren el editor.
- **Explorador de archivos**: en la pestaña «Archivos» del panel lateral. Muestra el servidor donde corre la aplicación (nombre, sistema, usuario y espacio libre) y abre el directorio de trabajo; con los accesos rápidos `/`, `Inicio` y el proyecto se llega al resto del sistema de archivos.

## Seguridad

Las celdas, la terminal y el explorador de archivos trabajan con los permisos del usuario que ejecuta la aplicación. La interfaz no tiene inicio de sesión: si escuchas en otra dirección que `127.0.0.1`, o compartes la interfaz con zrok en modo público, el servidor exige que configures `-auth-token` (o `NB_AUTH_TOKEN`) y rechaza arrancar sin él — con el token configurado, toda petición debe llevarlo (`Authorization: Bearer …`, cabecera `NB-Token` o `?token=`). Aun así usa `-share private` o `-files-root` para reducir el alcance.

## Servidor MCP (agentes IA)

La aplicación incluye un servidor [MCP](https://modelcontextprotocol.io) (Model Context Protocol) en `POST /mcp`, con transporte «Streamable HTTP» sin estado: cada petición es un mensaje JSON-RPC 2.0 y la respuesta vuelve como `application/json`. Así, un agente de IA puede usar el cuaderno como una herramienta más: crear cuadernos, escribir celdas, ejecutarlas, esperar la salida y trabajar con los archivos del servidor.

Herramientas expuestas (12): `list_notebooks`, `get_notebook`, `create_notebook`, `delete_notebook`, `add_cell`, `update_cell`, `delete_cell`, `run_cell` (espera a que la celda termine y devuelve salida y código de salida), `list_files`, `read_file`, `write_file` y `server_status`.

Configuración de ejemplo para un cliente MCP (formato habitual de Claude Desktop y otros):

```json
{
  "mcpServers": {
    "go-notebook": {
      "type": "http",
      "url": "http://127.0.0.1:7400/mcp",
      "headers": { "Authorization": "Bearer TU_NB_AUTH_TOKEN" }
    }
  }
}
```

El endpoint pasa por los mismos middlewares que el resto de la aplicación: si configuras `-auth-token`, los agentes deben llevar el token en `Authorization: Bearer …`, en la cabecera `NB-Token` o en `?token=`. Sin token configurado, el MCP solo es alcanzable desde la máquina donde corre el binario (escucha en `127.0.0.1` por defecto).

Prueba rápida sin cliente MCP:

```bash
# 1) handshake
curl -s http://127.0.0.1:7400/mcp -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"0"}}}'

# 2) listar los cuadernos del servidor
curl -s http://127.0.0.1:7400/mcp -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_notebooks","arguments":{}}}'
```

## Compilación

Requiere Go 1.27 o posterior. Las dependencias Go están en `vendor/`, así que el binario se compila sin red:

```bash
go build -o go-notebook ./cmd/server
```

Con [Task](https://taskfile.dev):

| Tarea | Qué hace |
| --- | --- |
| `task build-web` | Vuelve a generar el CSS a partir de `web/src/` (necesita Node.js; el resultado ya está incluido en el repositorio). |
| `task build` | Compila el binario con la versión indicada. |
| `task test` | Tests unitarios. |
| `task test-race` | Tests unitarios con el detector de carreras (necesita `CGO_ENABLED=1`). |
| `task release` | Archivos para Linux y Windows en `dist/`. |

Los tests de integración (`go test ./integration/`) compilan el binario real, lo arrancan y lo prueban por HTTP. El proyecto no usa CI en la nube: la verificación (`go vet ./...` + `go test ./...`) se hace en local antes de cada push.

## Licencia

[MIT](LICENSE). Para contribuir, lee [CONTRIBUTING.md](CONTRIBUTING.md).

## Estructura

```
cmd/server/          punto de entrada y flags
internal/config/     configuración (variables de entorno + flags)
internal/notebook/   modelo de celdas, almacén JSON y motor de ejecución concurrente
internal/runtimes/   descarga y gestión de los runtimes independientes de Python y bun
internal/tmuxsrv/    ejecución de celdas dentro de tmux
internal/terminal/   sesiones PTY de la terminal del navegador
internal/filesrv/    operaciones sobre el sistema de archivos
internal/zroksvc/    integración con el SDK de zrok
internal/web/        Fiber v3: interfaz, API, endpoint MCP y recursos estáticos embebidos
internal/sysinfo/    datos del servidor mostrados en el panel
docs/img/            capturas del README
web/                 fuentes del CSS y herramientas de compilación
integration/         tests de integración
vendor/              dependencias Go vendoreadas
```
