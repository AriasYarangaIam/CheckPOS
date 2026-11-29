# Imagen de la PWA: compila los estáticos y los sirve Caddy con el mismo Caddyfile del origen
# único. La PWA y el API comparten host porque el cliente llama rutas relativas y el servidor no
# emite CORS (decisión D1 del documento de despliegue).

FROM node:22-alpine AS build

WORKDIR /src/web

# `package.json` y el lockfile primero: sin cambios en dependencias, esta capa se reutiliza.
COPY web/package.json web/package-lock.json ./
RUN npm ci

COPY web/ ./

# `tsc --noEmit && vite build`: el build falla con error de tipos, a propósito.
RUN npm run build

FROM caddy:2-alpine

COPY Caddyfile /etc/caddy/Caddyfile
COPY --from=build /src/web/dist /srv

EXPOSE 80 443
