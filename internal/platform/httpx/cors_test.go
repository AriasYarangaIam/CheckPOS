package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AriasYarangaIam/CheckPOS/internal/platform/httpx"
)

// CORS del despliegue (PR de despliegue, camino Vercel + PaaS).
//
// Con la PWA en un origen y el API en otro, el navegador exige CORS. La regla que fijan estas
// pruebas: una allowlist explícita, nunca `*`, nunca credenciales por cookie —el token viaja en
// `Authorization`— y una respuesta de preflight que nombra solo lo que el contrato usa.

func corsHandler(t *testing.T, origins []string) http.Handler {
	t.Helper()

	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	return httpx.WithCORS(origins, next)
}

func TestCORSOmitsEveryHeaderWithoutAnAllowlist(t *testing.T) {
	handler := corsHandler(t, nil)

	request := httptest.NewRequest(http.MethodGet, "/products", nil)
	request.Header.Set("Origin", "https://pos.example.com")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want empty: without an allowlist the same-origin path is unchanged", got)
	}
}

func TestCORSAllowsAnExactOriginAndVariesOnIt(t *testing.T) {
	handler := corsHandler(t, []string{"https://pos.vercel.app"})

	request := httptest.NewRequest(http.MethodGet, "/products", nil)
	request.Header.Set("Origin", "https://pos.vercel.app")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "https://pos.vercel.app" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want the exact allowed origin", got)
	}

	// Sin `Vary: Origin` una caché intermedia serviría la respuesta de un origen a otro.
	if got := recorder.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("Vary = %q, want it to name Origin", got)
	}

	// El cliente lee `X-Request-Id` para correlacionar un fallo con el log del servidor.
	if got := recorder.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(strings.ToLower(got), "x-request-id") {
		t.Fatalf("Access-Control-Expose-Headers = %q, want x-request-id exposed", got)
	}
}

func TestCORSRefusesAnOriginOutsideTheAllowlist(t *testing.T) {
	handler := corsHandler(t, []string{"https://pos.vercel.app"})

	request := httptest.NewRequest(http.MethodGet, "/products", nil)
	request.Header.Set("Origin", "https://evil.example.com")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want empty for an origin outside the allowlist", got)
	}
}

func TestCORSAnswersPreflightWithoutReachingTheHandler(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})

	handler := httpx.WithCORS([]string{"https://pos.vercel.app"}, next)

	request := httptest.NewRequest(http.MethodOptions, "/sales", nil)
	request.Header.Set("Origin", "https://pos.vercel.app")
	request.Header.Set("Access-Control-Request-Method", http.MethodPost)
	request.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if reached {
		t.Fatal("the preflight reached the business handler, want it answered by the middleware")
	}
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}

	methods := recorder.Header().Get("Access-Control-Allow-Methods")
	for _, want := range []string{"GET", "POST", "PATCH"} {
		if !strings.Contains(methods, want) {
			t.Fatalf("Access-Control-Allow-Methods = %q, want it to include %s", methods, want)
		}
	}

	headers := strings.ToLower(recorder.Header().Get("Access-Control-Allow-Headers"))
	for _, want := range []string{"authorization", "content-type"} {
		if !strings.Contains(headers, want) {
			t.Fatalf("Access-Control-Allow-Headers = %q, want it to include %s", headers, want)
		}
	}

	// El token viaja en una cabecera, así que el navegador no necesita credenciales de cookie.
	if got := recorder.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("Access-Control-Allow-Credentials = %q, want it absent: no cookie is involved", got)
	}
}

func TestCORSRejectsAPreflightFromAnUnlistedOrigin(t *testing.T) {
	handler := corsHandler(t, []string{"https://pos.vercel.app"})

	request := httptest.NewRequest(http.MethodOptions, "/sales", nil)
	request.Header.Set("Origin", "https://evil.example.com")
	request.Header.Set("Access-Control-Request-Method", http.MethodPost)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d for a preflight outside the allowlist", recorder.Code, http.StatusForbidden)
	}
}

func TestCORSRejectsAWildcardAllowlist(t *testing.T) {
	handler := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/products", nil)

	// `*` desactivaría la allowlist sin que nadie lo note en un archivo de configuración.
	httpx.WithCORS([]string{"*"}, http.NotFoundHandler()).ServeHTTP(handler, request)

	if got := handler.Header().Get("Access-Control-Allow-Origin"); got == "*" {
		t.Fatal("a wildcard allowlist was honoured, want it ignored")
	}
}
