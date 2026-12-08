# Imagen del API y del runner de migraciones (Sprint 9 · despliegue).
#
# Dos etapas: la de compilación trae el toolchain y compila estáticamente; la final solo lleva
# los binarios. `CGO_ENABLED=0` es lo que permite que el binario corra en alpine sin glibc, y
# `-trimpath` evita rutas del host dentro del artefacto publicado.
#
# No se copia `.env`, ni `web/`, ni `odd/`: la imagen no debe arrastrar secretos ni código que
# no ejecuta (D5).

FROM golang:1.26-alpine AS build

WORKDIR /src

# Las dependencias primero: mientras `go.mod` y `go.sum` no cambien, esta capa se reutiliza.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/maintenance ./cmd/maintenance

FROM alpine:3.21

# `ca-certificates` y `tzdata` para TLS y para las fechas de negocio; el cliente de PostgreSQL
# permite que `./maintenance backup|restore-verify` corra DENTRO de este contenedor contra el
# servicio `postgres` por la red de compose. La alternativa —montar el socket de Docker— daría
# al contenedor del API control del host.
RUN apk add --no-cache ca-certificates tzdata postgresql17-client \
 && adduser -D -u 10001 pos

WORKDIR /app

COPY --from=build /out/api /out/migrate /out/maintenance ./

# Los dos directorios escribibles que el proceso necesita: fotos (volumen `photos`) y respaldos
# (volumen `backups`). Se crean antes de cambiar de usuario.
RUN mkdir -p /app/data/photos /var/backups/pos && chown -R pos:pos /app /var/backups/pos

USER pos

EXPOSE 8080

# `/healthz` responde 200 sin tocar dependencias: es la sonda correcta para el contenedor.
# `/readyz` mide los pools y es asunto del balanceador y del runbook, no del reinicio del Docker.
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1

ENTRYPOINT ["./api"]
