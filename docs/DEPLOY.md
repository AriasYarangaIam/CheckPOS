# DEPLOY — Despliegue en producción (VPS con Docker Compose y Caddy)

`docs/DEPLOY.md` es el runbook operativo del despliegue: cómo se lleva el proyecto completo
—backend y frontend— a un servidor con un solo origen. No fija arquitectura ni esquema
(`ARCHITECTURE.md` y `docs/DATABASE.md` mandan) y no agrega alcance de producto.

Origen de este documento: `odd/tasks/deploy-production.md` (specs S1–S6 verbatim y decisiones
D1–D5).

> **La regla que gobierna el despliegue.** El cliente llama rutas relativas y el servidor **no**
> emite CORS. PWA y API comparten origen por construcción (§2), o el producto no funciona por más
> que cada pieza esté sana por separado.

---

## 1. Topología

```
Internet ── :443 ──> caddy (TLS automático, origen único)
                       ├── /                       → estáticos de web/dist (SPA, fallback index.html)
                       ├── /auth/*, /sales, …       → api:8080
                       ├── /healthz, /readyz        → api:8080
                       └── /metrics                 → api:8080 solo desde METRICS_ALLOW_CIDR

api:8080  ──> postgres:5432  (red interna de compose, sin puerto publicado)
          └─ volúmenes: photos (/app/data/photos) y backups (/var/backups/pos)

migrate (job de una ejecución) ──> postgres   [corre ANTES del api]
```

| Pieza | Archivo | Qué garantiza |
| :--- | :--- | :--- |
| Imagen del API y del runner | `Dockerfile` | Binarios estáticos, usuario no root, `HEALTHCHECK` sobre `/healthz` |
| Imagen de la PWA | `web/Dockerfile` | `tsc --noEmit && vite build`, servida por Caddy |
| Origen único | `Caddyfile` | Prefijos del API al contenedor; SPA con fallback; `sw.js` sin caché |
| Pila completa | `docker-compose.prod.yml` | Orden postgres → migrate → api → caddy, volúmenes y secretos obligatorios |
| Plantilla de entorno | `docs/env.production.example` | Variables que el operador debe definir |
| Generador de secretos | `scripts/generate-secrets.sh` | `JWT_SECRET`, contraseña del dueño y `ROLES_PASSWORD` |

---

## 2. Requisitos del servidor

- Linux con Docker Engine 24+ y el plugin `docker compose` (`docker compose version`).
- **2 vCPU y 2 GB de RAM** como mínimo razonable: se compilan una imagen Go y una de Node en el
  propio servidor. Con 1 GB el build de Vite puede agotar la memoria.
- DNS: registro **A** (y **AAAA** si hay IPv6) del dominio apuntando al servidor, **antes** del
  primer arranque. Caddy pide el certificado en el primer `up`.
- Puertos **80** y **443** alcanzables desde internet (80 es obligatorio para el desafío ACME).
- Zona horaria del mostrador coherente (`TZ=America/Lima` por defecto en la plantilla): las
  fechas de negocio de cierre de caja y del dashboard se calculan con el reloj local.

---

## 3. Primer despliegue

```bash
# 1. Código y rama
git clone <repo> /opt/pos-system-saas && cd /opt/pos-system-saas
git checkout main          # el despliegue sale de `main`, nunca de una rama de trabajo

# 2. Secretos: nacen en el servidor y se quedan ahí
cp docs/env.production.example .env
sh scripts/generate-secrets.sh --write .env --force
# Editar SOLO DOMAIN (y METRICS_ALLOW_CIDR si aplica). El resto ya son valores generados.
nano .env
stat -c '%a %n' .env       # debe imprimir 600

# 3. Levantar la pila
docker compose -f docker-compose.prod.yml up -d --build

# 4. Verificar (no se declara desplegado hasta que los cuatro puntos pasan)
docker compose -f docker-compose.prod.yml ps
curl -fsS https://$DOMAIN/healthz          # 200
curl -fsS https://$DOMAIN/readyz           # 200: ambos pools de runtime responden
curl -fsS -o /dev/null -w '%{http_code}\n' https://$DOMAIN/   # 200: la SPA
```

Qué hace el arranque, en orden: `postgres` sano → `migrate up` aplica el esquema y **rota la
contraseña de los cuatro roles** con `ROLES_PASSWORD` → `api` espera a que el job termine con
éxito → `caddy` sirve. Si `migrate` falla, el `api` no arranca: es el comportamiento buscado.

### Por qué el `readyz` es el criterio

`/healthz` responde 200 sin tocar dependencias: sirve para el reinicio del contenedor.
`/readyz` responde 200 solo si `pos_app` y `pos_auth` conectan **con su rol exacto**. Un
despliegue que responde `/healthz` pero no `/readyz` está vivo y no puede atender: cada petición
terminaría en 401 o 503.

---

## 4. Secretos: qué se genera, dónde vive, cómo se rota

| Secreto | Lo genera | Quién lo usa | Rotación |
| :--- | :--- | :--- | :--- |
| `POSTGRES_PASSWORD` | `generate-secrets.sh` | dueño/migraciones | `ALTER ROLE` + `.env` + reinicio |
| `ROLES_PASSWORD` | `generate-secrets.sh` | los cuatro roles de runtime | relanzar el job `migrate` (§4.1) |
| `JWT_SECRET` | `generate-secrets.sh` | firma HS256 del access token | nuevo valor + reinicio del `api` (invalida los tokens vivos) |

**Reglas.** El `.env` vive en el servidor con modo 600 y nunca se commitea (`.gitignore`). Los
secretos no se pegan en el chat, ni se pasan por `ARG` al `Dockerfile`, ni aparecen en logs: la
rotación imprime **solo nombres de rol**.

### 4.1 Rotación de la contraseña de los roles

```bash
sh scripts/generate-secrets.sh            # imprime valores nuevos
# Editar ROLES_PASSWORD y los cuatro DSN *_APP/_AUTH/_PLATFORM/_MAINTENANCE con la misma clave
docker compose -f docker-compose.prod.yml run --rm migrate   # ./migrate up rota los cuatro roles
docker compose -f docker-compose.prod.yml up -d api          # el api toma los DSN nuevos
```

El paso del job es obligatorio: cambiar solo el `.env` deja los roles con la contraseña vieja y
el `api` no puede autenticar. Este mecanismo es el reemplazo del valor de conveniencia que la
migración usa en desarrollo; el repositorio nunca contiene la contraseña de producción.

---

## 5. Respaldo y ensayo de restauración

Los comandos del Sprint 9 corren **dentro del contenedor del `api`**, que lleva el cliente de
PostgreSQL por eso mismo. Nunca se monta el socket de Docker.

```bash
# Instantánea + manifiesto en el volumen `backups`
docker compose -f docker-compose.prod.yml exec api \
  ./maintenance backup --dir /var/backups/pos

# Ensayo real contra una base desechable (borra lo que crea, incluso si falla)
docker compose -f docker-compose.prod.yml exec api \
  ./maintenance restore-verify --file /var/backups/pos/<archivo>.manifest.json \
  --scratch pos_restore_pilot_$(date -u +%Y%m%d)
```

Agenda diaria sugerida en el host (`crontab -e`, 03:15 del servidor):

```
15 3 * * * cd /opt/pos-system-saas && docker compose -f docker-compose.prod.yml exec -T api ./maintenance backup --dir /var/backups/pos >> /var/log/pos-backup.log 2>&1
```

El registro del ensayo se anota con el formato de `docs/RECOVERY.md` §6.6 y, durante el piloto,
en la bitácora de `docs/PILOT.md` §5. Un respaldo sin ensayo de restauración no cuenta como
respaldo (`SPRINTS.md`, Sprint 9, `W9-DB-1`).

**Copiar fuera del host.** El volumen protege contra la recreación del contenedor, no contra la
pérdida del servidor: sincronizar `/var/lib/docker/volumes/pos-system-saas-prod_backups` a
almacenamiento externo es parte del despliegue, no un extra.

---

## 6. Operación

| Necesidad | Comando |
| :--- | :--- |
| Estado de los servicios | `docker compose -f docker-compose.prod.yml ps` |
| Logs del API | `docker compose -f docker-compose.prod.yml logs -f api` |
| Percentiles del servidor | `curl -fsS -H 'X-Forwarded-For: <ip permitida>' https://$DOMAIN/metrics` |
| Migraciones aplicadas | `docker compose -f docker-compose.prod.yml run --rm migrate status` |
| Reiniciar solo el API | `docker compose -f docker-compose.prod.yml up -d --force-recreate api` |

`GET /metrics` es una **ruta de operación**, fuera de la superficie de negocio de
`docs/BACKEND.md` §4, igual que `/healthz` y `/readyz`. Con `METRICS_ALLOW_CIDR` vacío responde
403 a todo el mundo, que es el valor correcto hasta que exista una red de administración.

---

## 7. Actualizar a una versión nueva

```bash
cd /opt/pos-system-saas
git fetch --tags && git checkout <tag-o-main> && git pull --ff-only
docker compose -f docker-compose.prod.yml run --rm migrate     # esquema primero
docker compose -f docker-compose.prod.yml up -d --build        # luego los servicios
curl -fsS https://$DOMAIN/readyz
```

El orden importa: un `up --build` sin las migraciones deja el `api` nuevo esperando columnas que
todavía no existen. Las migraciones son idempotentes y versionadas por goose: correr el job dos
veces no rompe nada.

### Rollback

```bash
git checkout <tag-anterior>
docker compose -f docker-compose.prod.yml up -d --build
```

**Advertencia honesta:** el esquema **no** se revierte solo. `./migrate down` existe y es
destructivo (`down` sin argumento revierte todo el esquema). Un rollback de código sobre un
esquema más nuevo funciona solo cuando la versión anterior no depende de lo que cambió; si la
migración agregó una columna obligatoria, el rollback de código no alcanza. El respaldo del §5 es
la salida real, y por eso se ejecuta antes de cada actualización mayor.

---

## 8. Lo que este despliegue NO hace

- **No configura `archive_mode` ni PITR.** Es capacidad de infraestructura declarada
  (`docs/RECOVERY.md` §6.4); aquí hay respaldo lógico verificado y ensayo de restauración.
- **No pone TLS en la base.** Postgres no publica puerto y solo habla por la red de compose; el
  tráfico TLS de la base dentro del host no aporta y complica el arranque.
- **No escala horizontalmente.** Un `api`, un `caddy`, una base. La cola de sincronización y el
  ledger están diseñados para la escala del piloto (10 bodegas, `docs/DATABASE.md` §7.2).
- **No usa almacenamiento de objetos externo.** Las fotos viven en el volumen `photos` y
  `OBJECT_STORAGE_URL` es el dominio público. Migrar a S3/R2 es cambiar el módulo de fotos, no
  este runbook.
- **No reemplaza el ensayo en campo.** El piloto —alta cronometrada, siete días, percentiles— se
  registra en `docs/PILOT.md`, no aquí.
