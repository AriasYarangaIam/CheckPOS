package httpx

import (
	"net/http"
	"strings"
)

// corsMethods son los métodos que el contrato usa. `OPTIONS` no aparece: es el preflight, y el
// navegador no lo pide como método del recurso.
const corsMethods = "GET, POST, PATCH"

// corsAllowedHeaders son las cabeceras que un cliente real envía: el token en `Authorization`,
// el cuerpo en `Content-Type` y el identificador de correlación. Una lista abierta convertiría
// la allowlist de orígenes en la única defensa, y esa no es la idea.
const corsAllowedHeaders = "authorization, content-type, x-request-id"

// corsMaxAgeSeconds evita un preflight por cada venta. Diez minutos es corto a propósito: si un
// despliegue retira un origen, el navegador deja de usarlo pronto.
const corsMaxAgeSeconds = "600"

// WithCORS envuelve el handler del proceso con la política CORS del despliegue cruzado.
//
// Por qué existe: el cliente usa rutas relativas y el API no emitía ninguna cabecera CORS, así
// que la única topología posible era el origen único. Cuando la PWA vive en un host y el API en
// otro —el camino Vercel más PaaS— el navegador exige esta política.
//
// Reglas que no se negocian:
//
//   - Sin allowlist, no se emite ninguna cabecera. El despliegue de origen único se comporta
//     exactamente como antes; CORS es una decisión de despliegue, no un valor por defecto.
//   - La allowlist es de orígenes exactos. Un `*` se ignora: con `*` cualquier página podría
//     llamar al API con el token que tenga a mano.
//   - Nunca `Access-Control-Allow-Credentials`. El token viaja en `Authorization`, no en una
//     cookie, así que habilitar credenciales solo ampliaría la superficie.
func WithCORS(allowedOrigins []string, next http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		origin = strings.TrimSpace(origin)

		// `*` y los valores vacíos no entran: la lista tiene que nombrar cada origen.
		if origin == "" || origin == "*" {
			continue
		}

		allowed[origin] = struct{}{}
	}

	if len(allowed) == 0 {
		return next
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")

		// `Vary: Origin` se emite siempre que exista allowlist: si no, una caché intermedia
		// podría devolver a un origen la respuesta autorizada de otro.
		w.Header().Add("Vary", "Origin")

		_, originAllowed := allowed[origin]

		isPreflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""

		if isPreflight {
			if !originAllowed {
				// Un preflight fuera de la allowlist se rechaza explícitamente en lugar de
				// responder 204 sin cabeceras: el cliente ve el 403 en la consola.
				w.WriteHeader(http.StatusForbidden)

				return
			}

			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", corsMethods)
			w.Header().Set("Access-Control-Allow-Headers", corsAllowedHeaders)
			w.Header().Set("Access-Control-Max-Age", corsMaxAgeSeconds)
			w.WriteHeader(http.StatusNoContent)

			return
		}

		if originAllowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			// El cliente correlaciona un fallo con el log del servidor por esta cabecera; sin
			// exponerla, JavaScript no puede leerla aunque el servidor la envíe.
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id")
		}

		next.ServeHTTP(w, r)
	})
}

// ParseCORSOrigins convierte el valor de la variable de entorno —una lista separada por comas—
// en la allowlist del middleware. Los espacios se recortan y los elementos vacíos se descartan,
// de modo que una variable ausente y una vacía significan lo mismo: sin CORS.
func ParseCORSOrigins(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		origins = append(origins, part)
	}

	return origins
}
