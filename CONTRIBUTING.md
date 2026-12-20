# Contribuir a go-notebook

Gracias por tu interés. El proyecto es pequeño y con una base de código
corta a propósito, así que estas reglas son pocas y estrictas.

## Reglas de oro

1. **Toda contribución pasa por PR a `main`.** Sin pushes directos, aunque
   seas el maintainer: el CI de GitHub Actions debe ver cada cambio.
2. **Los binarios no se commitean.** Ni `bin/`, ni `dist/`, ni runtimes
   descargados (`python/`, `bun/` bajo el directorio de datos).
3. **Sin dependencias nuevas sin justificación.** El `vendor/` ya pesa;
   añadir una dependencia requiere explicar en el PR por qué no vale algo
   de la biblioteca estándar.

## Requisitos de un PR

Un PR se revisa solo cuando cumple todo esto:

- `go vet ./...` limpio.
- `golangci-lint run ./...` sin hallazgos (config en `.golangci.yml`).
- `go test ./...` en verde, incluida la integración (`go test ./integration/...`).
- Código nuevo cubierto por tests: si tocas `internal/`, aporta el test que
  falle sin tu cambio. La cobertura global no debe bajar.
- Documentación afectada actualizada: si añades un flag o variable de
  entorno, va a la tabla del `README.md`.
- Commits atómicos con mensajes en el estilo habitual del repo
  (Conventional Commits: `feat:`, `fix:`, `docs:`, `chore:`, `test:`).

## Desarrollo local

```bash
# toolchain (usa la versión del go.mod)
go build ./cmd/server

# verificación completa antes de abrir el PR
go vet ./...
golangci-lint run ./...
go test ./... -count=1
```

`Taskfile.yml` envuelve lo mismo: `task build`, `task test`, `task lint`.

## Seguridad

Si encuentras una vulnerabilidad, no abras un issue público: abre un
[GitHub security advisory privado](https://github.com/aldan9610/go-notebook/security/advisories/new)
para que haya tiempo de coordinar el fix y el release antes de la
divulgación.
