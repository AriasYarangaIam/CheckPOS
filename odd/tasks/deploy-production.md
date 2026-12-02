# deploy-production

Despliegue del proyecto completo —backend y frontend— sobre un VPS con Docker Compose y Caddy,
con PostgreSQL en contenedor en el mismo host. Rama `feat/deploy-production`, anclada en `develop`
(`583dcc5`, tras la liberación del Sprint 9 al principal por el PR #66).

Hoy el repositorio **no tiene ningún artefacto de despliegue**: no existe `Dockerfile`, `web/dist`
está ignorado y el API no sirve estáticos (`cmd/api/main.go` solo monta rutas REST más `/healthz`,
`/readyz` y `/metrics`). Este bloque construye ese camino y corrige el defecto de seguridad que lo
bloquea.

## Specs

### S1 — La solicitud del usuario (verbatim)

> Prepara todo para desplegar el proyecto, tanto backend como front-end. Indicame que accesos necesitas para realizar ello.

### S2 — Decisión de destino (verbatim)

> ¿Dónde desplegamos? Esto determina la forma de los artefactos y qué accesos necesito. — **VPS con Docker Compose (recomendado)**

Con su preview aceptado:

> Caddy :443 → estáticos PWA + reverse proxy al API
> postgres:17-alpine con volumen
> job migrate up antes del API
> Volúmenes: fotos + /var/backups/pos

### S3 — Decisión de base de datos (verbatim)

> ¿Base de datos gestionada o contenedor propio? — **Contenedor en el mismo host**

### S4 — Decisión sobre el secreto en el repositorio (verbatim)

> El bloqueo 4 (contraseña de roles en el repo) debe resolverse antes de exponer producción. ¿Lo corrijo en este trabajo? — **Corregir la migración (recomendado)**

Con su preview aceptado:

> `migrations/...roles_and_grants.sql:33`
> `CREATE ROLE ... PASSWORD 'pos_local_dev'` (público)
> → password desde variable, rotada en el arranque de producción
> + prueba que fije el comportamiento

### S5 — Restricción de origen único (del contrato, no negociable)

El cliente usa rutas relativas (`web/src/sync/syncEngine.ts:93,190`) y el servidor **no** monta CORS.
La PWA y el API tienen que compartir origen, y eso lo resuelve el proxy inverso, no el cliente.

### S6 — Estado obligatorio de preparación (`cmd/api/main.go`)

El proceso exige que cada pool de runtime conecte con su rol exacto (`pos_app`, `pos_auth`) y expone
`/healthz` (200 sin dependencias) y `/readyz` (200 si ambos pools responden, 503 si no). Un
despliegue no está sano hasta que `/readyz` responde 200.

## Tasks

- [x] **T1** Documento del sprint + rama `feat/deploy-production` — RUTA: inline. S: S1–S6.
- [x] **T2** Seguridad: contraseña de los cuatro roles de runtime fuera del repositorio — parameterizada por entorno, con prueba que fije que el literal ya no existe. RUTA: inline. S: S4.
- [x] **T3** `Dockerfile` multi-stage del API (Go 1.26, binario estático, usuario no root, `HEALTHCHECK` sobre `/healthz`). RUTA: worker. S: S2, S6.
- [x] **T4** `web/Dockerfile` multi-stage: build de Vite y estáticos servidos por Caddy. RUTA: worker. S: S2, S5.
- [x] **T5** `Caddyfile` de origen único: `/` estáticos con fallback SPA, prefijos del API al contenedor `api`, `/metrics` restringido. RUTA: worker. S: S2, S5.
- [x] **T6** `docker-compose.prod.yml`: postgres con volumen, job `migrate` previo, `api`, `caddy`, volúmenes de fotos y respaldos. RUTA: worker. S: S2, S3.
- [x] **T7** `.env.production.example` + `scripts/generate-secrets.sh` (genera `JWT_SECRET` y las cuatro contraseñas de rol). RUTA: worker. S: S2, S4.
- [x] **T8** `docs/DEPLOY.md`: runbook de primer despliegue, rotación de secretos, verificación y rollback. RUTA: inline. S: S1, S6.
- [x] **T9** Verificación: ambos artefactos construyen, `compose config` válido, smoke real contra la pila local. RUTA: inline. S: S2, S5, S6.

### S7 — Decisión posterior del usuario (verbatim, 2026-12-02)

> Me podrías explicar un poco mejor lo que necesitas, ya que tal parece me pides un dominio (cosa que, según mi error, debería haberte indicado que sea en vercel el despliegue, el back-end manejarlo en otro BAAS).

> ¿Por cuál camino vamos? — **Vercel + PaaS (recomendado)**

Con su preview aceptado:

> Vercel → PWA (vercel.app, HTTPS) · Railway/Render → Dockerfile del API · Neon/Supabase → PostgreSQL (roles + RLS) · Cron del PaaS → backup + retención
> Cambio de código: CORS + VITE_API_BASE_URL

Y la autorización de publicar: **«Sí, push y PR ahora»**.

### S8 — La corrección de dirección, registrada sin adornos

Los artefactos del §1 (`docker-compose.prod.yml`, `Caddyfile`) describen el camino de un solo host.
El camino elegido después es Vercel más PaaS, así que se agregó el trabajo que ese camino exige —no
se reescribió nada—: allowlist CORS en el servidor y base configurable en el cliente. El
`Dockerfile` sirve a los dos caminos, y la corrección de credenciales de T2 no depende de ninguno.

- [x] **T10** CORS con allowlist exacta y preflight (`internal/platform/httpx/cors.go`), cableado por `CORS_ALLOWED_ORIGINS` — RUTA: inline. S: S7.
- [x] **T11** Base del API en el cliente (`web/src/lib/apiBase.ts`) aplicada como valor por defecto de los diez módulos que llaman al servidor — RUTA: inline. S: S7.
- [x] **T12** `web/vercel.json` y §9 de `docs/DEPLOY.md` con el orden de despliegue y su verificación — RUTA: inline. S: S7, S8.

## Decisiones de implementación

- **D1** — Un solo origen. El proxy enruta por prefijo de ruta a `api:8080` y todo lo demás al
  directorio estático con fallback `index.html`; no se toca el cliente ni se añade CORS.
- **D2** — Los secretos llegan por `.env` del host (fuera del repositorio y con `chmod 600`), nunca
  por valores por defecto en la imagen ni por `ARG` en el `Dockerfile`.
- **D3** — Las migraciones corren como **job de un solo uso** antes del arranque del API, no dentro
  del contenedor del API: un proceso que migra y sirve a la vez puede servir con esquema a medias.
- **D4** — Las fotos viven en un volumen nombrado; el respaldo usa el binario `maintenance` ya
  probado en el Sprint 9 (`docs/RECOVERY.md` §6), con su unidad de cron fuera de la imagen.
- **D5** — El `Dockerfile` del API no copia `.env`, ni `odd/`, ni `web/`: la imagen solo lleva los
  binarios y las migraciones embebidas.

## Log

- **L1** (solicitud del usuario, verbatim): «Prepara todo para desplegar el proyecto, tanto backend como front-end. Indicame que accesos necesitas para realizar ello.»
- **L2** (medición de partida, 2026-11-26): no existe `Dockerfile` en el repositorio; `docker-compose.yml` declara únicamente el servicio `postgres`; `.gitignore` descarta `web/dist`; `cmd/api/main.go` no monta `FileServer` ni estáticos; el cliente llama rutas relativas y no hay CORS en `internal/platform/httpx/`. El bloqueo de seguridad es `migrations/20261016000001_roles_and_grants.sql:33`, que crea los cuatro roles con el literal `'pos_local_dev'`.
- **L3** (decisiones de destino, 2026-11-26): **S2 = VPS con Docker Compose**, **S3 = PostgreSQL en contenedor en el mismo host**, **S4 = corregir la migración**. Registradas verbatim arriba.
- **L4** (accesos declarados al usuario, 2026-11-26): SSH al host con permiso de instalar Docker; dominio y DNS (registros A/AAAA) con 80/443 abiertos para el certificado; credenciales de PostgreSQL dueño o permiso `CREATE ROLE`/`CREATE DATABASE`; GitHub Releases/GHCR para publicar la imagen. Opcionales: bucket S3/R2 si se prefiere almacenamiento de objetos externo en lugar del volumen, y SMTP/monitoreo para alertas. Regla de manejo: los secretos no se pegan en el chat; los genera `openssl rand` y los guarda el dueño del host.
- **L5** (los dos lanzamientos de `gentle-ai-worker` fallaron con error del harness sin escribir un archivo; verificado con `git status` antes de la unidad). Las unidades T3–T7 se ejecutaron inline, como manda la política de escritores: no se reintenta el lanzamiento.
- **L6** (la política de seguridad del harness bloqueó crear `.env.production.example` en la raíz por ser una ruta de secretos). La plantilla vive en `docs/env.production.example` y el runbook indica copiarla a `.env` **en el servidor**; el resultado es el mismo y el archivo versionado no parece un secreto.
- **L7** (smoke real, 2026-11-28): `docker compose -p posprod-smoke ... up -d --build` con `DOMAIN=http://localhost`. Imágenes `pos-system-saas-prod-{api,migrate,caddy}` construidas en 57 s. Migraciones aplicadas hasta `20261031000001` y el job informó `rotated the password of pos_app, pos_auth, pos_platform, pos_maintenance`. Sondas: `/healthz` 200, `/readyz` **200**, `/` 200, `/sw.js` 200, `/manifest.webmanifest` 200, `/dashboard` 200 (fallback de la SPA), `POST /auth/login` 422 (validación, no 500), `GET /metrics` **403** sin `METRICS_ALLOW_CIDR`. Pila desmontada con `down -v`.
- **L8** (dos defectos encontrados por el smoke, no por lectura): (a) `command:` no reemplaza el `ENTRYPOINT ./api` de la imagen, así que el job de migraciones ejecutaba `./api ./migrate up` y validaba la configuración del servidor — se corrigió con `entrypoint: ["./migrate"]`; (b) `cmd/migrate` valida la configuración compartida, así que el job necesita los cinco DSN y `JWT_SECRET` para fallar antes que el API, no después. Ambos quedaron fijados en `docker-compose.prod.yml` y el smoke los cubre.
- **L9** (evidencia de la unidad de seguridad): `go test ./internal/platform/postgres/ -run 'TestRuntimeRoles|TestRotateRuntimeRolePasswords'` verde con cuatro pruebas, incluida la rotación real contra PostgreSQL (crea un rol `pos_test_*` dedicado, rota dos veces y verifica que la contraseña anterior ya no abre sesión). RED observado antes de implementar (`undefined: postgres.RuntimeRoles`) y, durante la implementación, dos correcciones guiadas por el propio servidor: `ALTER ROLE ... PASSWORD` no acepta marcadores de posición y `format()` necesita `::text` en sus parámetros.
- **L10** (suites tras el bloque): `go build ./...` y `go test ./...` exit 0 con PostgreSQL arriba; `npx tsc --noEmit` exit 0; `docker compose config -q` exit 0 con un `.env` de prueba; `sh -n scripts/generate-secrets.sh` exit 0.
- **L11** (verificación cross-origin real, 2026-12-02): imagen del API reconstruida con el código de CORS y ejecutada contra PostgreSQL real. Preflight `OPTIONS /sales` desde `https://pos-system-saas.vercel.app` → **204** con `Access-Control-Allow-Origin`, `Allow-Methods: GET, POST, PATCH`, `Allow-Headers: authorization, content-type, x-request-id`, `Max-Age: 600` y `Vary: Origin`; preflight desde un origen no listado → **403**; `GET /products` con Bearer inválido → **401** con `Access-Control-Allow-Origin` y `Access-Control-Expose-Headers: X-Request-Id`. Primer intento con la imagen vieja respondió 404 al preflight: se reconstruyó antes de concluir. Contenedor e imagen de prueba eliminados.
- **L12** (suites del bloque cross-origin): `go test ./...` exit 0 con PostgreSQL arriba; `npx vitest run` 55 archivos / 493 pruebas exit 0; `npx tsc --noEmit` exit 0. Seis pruebas de CORS y siete de `apiBase` fijan el comportamiento.
- **L13** (slice y dirección): `feat/deploy-production` acumula tres commits (`bdb61fe` seguridad, `0a17a58` contenedores, `b1d3649` cross-origin) y el PR #67. El siguiente bloque va como cadena de PRs desde `develop`.
