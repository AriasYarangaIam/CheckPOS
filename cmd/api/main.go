// Command api es el proceso único del backend. Sprint 2 expone sus dos sondeos de operación
// y `POST /auth/login`; el resto de la superficie de negocio llega en los sprints siguientes
// (docs/BACKEND.md §10).
//
//	go run ./cmd/api
//
// La configuración viene del entorno (internal/platform/config), con un `.env` del
// directorio de trabajo como comodidad de desarrollo. Los pools de datos son dos, uno por
// rol de la matriz de concesiones (docs/DATABASE.md §5.5): DATABASE_APP_URL (`pos_app`) para
// los datos de negocio bajo RLS de tenant y DATABASE_AUTH_URL (`pos_auth`) para la única
// lectura pre-auth del login. El DSN de migración (DATABASE_URL) no se abre acá: el proceso
// que atiende peticiones no se conecta con el rol dueño.
//
//	GET  /healthz      sondeo de vida: 200 sin consultar ninguna dependencia
//	GET  /readyz       sondeo de preparación: 200 si los dos pools responden, 503 si no
//	POST /auth/login   ruta pre-auth: 200 con el access token de empleado, 401 genérico
//	POST /auth/admin-login  ruta pre-auth del dueño: 200 con el token y el nombre del tenant,
//	                       401 genérico constante (Sprint 8, W8-BE-1)
//	POST /auth/device-bind  ruta autenticada: 200 con el dispositivo y su ventana offline,
//	                        401 si el access token falta o no verifica
//	GET  /products          rutas autenticadas del catálogo por tenant (Sprint 3, W3-BE-1)
//	POST /products          —la digitalización del catálogo vive en `products`, con uom
//	PATCH /products/{id}     columna tipada, stock inmutable por la superficie y LWW
//	GET  /gtin-lookup       mediación read-only del catálogo global (Sprint 3, W3-BE-2)
//	POST /sales             cierre de venta congelado y transaccional (Sprint 4, W4-BE-1)
//	POST /sales/{id}/void   anulación como evento compensatorio (Sprint 5, W5-BE-2)
//	POST /cash-closes       cierre de caja: proyección F8 por método (Sprint 5, W5-BE-1)
//	POST /photos            upload multipart: 200 con la URL del objeto, sin bytes en la
//	                        base (Sprint 3, W3-BE-3, docs/BACKEND.md §10.3)
//	GET  /fiado-accounts    cartera de deudores: saldo computado e historial firmado
//	                        (Sprint 7, W7-BE-1/W7-BE-3, docs/BACKEND.md §4.12)
//	POST /fiado-movements   cargo o abono firmado con upsert atómico del deudor dentro de la
//	                        transacción del claim (Sprint 7, W7-BE-2, §4.11)
//	POST /stock-adjustments merma con delta negativo y motivo exacto sobre el log del stock
//	                        (Sprint 8, W8-BE-2, §4.14)
//
// SIGINT y SIGTERM disparan un apagado ordenado: el servidor deja de aceptar conexiones
// y espera las peticiones en vuelo antes de cerrar los pools.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AriasYarangaIam/CheckPOS/internal/cashclose"
	"github.com/AriasYarangaIam/CheckPOS/internal/catalog"
	"github.com/AriasYarangaIam/CheckPOS/internal/fiado"
	"github.com/AriasYarangaIam/CheckPOS/internal/identity"
	"github.com/AriasYarangaIam/CheckPOS/internal/ledger"
	"github.com/AriasYarangaIam/CheckPOS/internal/photos"
	"github.com/AriasYarangaIam/CheckPOS/internal/platform/config"
	"github.com/AriasYarangaIam/CheckPOS/internal/platform/httpx"
	"github.com/AriasYarangaIam/CheckPOS/internal/platform/logging"
	"github.com/AriasYarangaIam/CheckPOS/internal/platform/metrics"
	"github.com/AriasYarangaIam/CheckPOS/internal/platform/postgres"
	"github.com/AriasYarangaIam/CheckPOS/internal/synccursor"
)

// shutdownTimeout es lo que se espera a las peticiones en vuelo antes de cerrar. Es
// mayor que el presupuesto de la venta más lenta (3 s, docs/BACKEND.md §8.1) y corto
// frente a cualquier orquestador.
const shutdownTimeout = 10 * time.Second

// dependencies es el sondeo de preparación del proceso: los dos pools de datos que la API
// necesita para responder.
//
// El ping es la EXCEPCIÓN documentada a «ninguna consulta corre fuera del helper de tenant»:
// no consulta filas de ningún tenant, pregunta si la conexión existe. Por eso vive sobre el
// pool crudo y no sobre el envoltorio de transacción de tenant, que no expone ninguna forma
// de consultar sin contexto (docs/BACKEND.md §7.7).
type dependencies struct {
	app  *pgxpool.Pool
	auth *pgxpool.Pool
}

// Ping informa si los dos pools responden. El primer fallo corta: el nombre del pool viaja en
// el error para el log del operador, nunca al cliente (httpx.NotReady arma un mensaje
// genérico).
func (d dependencies) Ping(ctx context.Context) error {
	if err := d.app.Ping(ctx); err != nil {
		return fmt.Errorf("the application pool: %w", err)
	}
	if err := d.auth.Ping(ctx); err != nil {
		return fmt.Errorf("the authentication pool: %w", err)
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "api: %v\n", err)
		os.Exit(1)
	}
}

// run arma el proceso y bloquea hasta que llegue una señal de apagado o el servidor
// falle. Devuelve el error en lugar de llamar a os.Exit para que main sea el único lugar
// que decide el código de salida.
func run() error {
	config.DotEnv(".env")

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	logger := logging.New(cfg.LogLevel, os.Stdout)

	// El contexto se cancela con SIGINT o SIGTERM y es lo único que hace terminar a run.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.New(ctx, cfg.AppDatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	// El rol detrás del DSN es una precondición de TODO el aislamiento del sprint, y su único
	// modo de falla es silencioso: `pos` —el POSTGRES_USER del contenedor de desarrollo— tiene
	// `rolsuper` y `rolbypassrls`, y FORCE RLS no liga a un superusuario. Con ese DSN cada
	// consulta devolvería las filas de todos los tenants sin un solo error, y nada más lo
	// detecta: los tests de integración arman sus propios pools y nunca pasan por acá.
	//
	// Se evalúa antes de armar el servidor, y una base que no responde también es un rechazo de
	// arranque: la aserción es una precondición de corrección, no un sondeo de salud —para eso
	// está /readyz— y un proceso que no puede probar con qué rol habla no atiende.
	if err := postgres.AssertLeastPrivilegeRole(ctx, pool, "DATABASE_APP_URL"); err != nil {
		return err
	}

	// El privilegio mínimo no basta: un DSN válido y poco privilegiado puede ser el DSN
	// EQUIVOCADO. Cada pool acredita su rol exacto de la matriz de concesiones, así que un
	// DSN intercambiado o mal escrito detiene el arranque en vez de terminar en la caída
	// silenciosa de autenticación que describe W1: /readyz en 200 y 401 en cada endpoint
	// para siempre.
	if err := postgres.AssertExpectedRole(ctx, pool, "DATABASE_APP_URL", "pos_app"); err != nil {
		return err
	}

	// El pool pre-auth es distinto a propósito: `pos_auth` tiene `SELECT` sobre `users` y
	// sobre ninguna otra tabla, y su política permisiva es lo que permite resolver el
	// teléfono del login antes de que exista un JWT (docs/BACKEND.md §4.2, §5.4).
	authPool, err := postgres.New(ctx, cfg.AuthDatabaseURL)
	if err != nil {
		return err
	}
	defer authPool.Close()

	// La misma aserción sobre el segundo DSN: `pos_auth` es un rol de la matriz de concesiones
	// y un error de tipeo puede apuntarlo al DSN dueño tan fácilmente como al primero.
	if err := postgres.AssertLeastPrivilegeRole(ctx, authPool, "DATABASE_AUTH_URL"); err != nil {
		return err
	}

	// La misma pareja sobre el segundo pool, con su rol esperado: acá un tipeo puede
	// apuntar el DSN pre-auth a cualquier otro DSN válido del clúster.
	if err := postgres.AssertExpectedRole(ctx, authPool, "DATABASE_AUTH_URL", "pos_auth"); err != nil {
		return err
	}

	// El tercer pool (Sprint 3, W3-BE-2): `pos_platform` existe para UNA forma de consulta,
	// la mediación read-only del catálogo global. Es un pool CRUDO a propósito —las tablas
	// globales no tienen RLS de tenant y no reciben contexto que no existe (docs/DATABASE.md
	// §5.6)—, y sus dos aserciones de arranque valen lo mismo que las de los otros dos DSN.
	platformPool, err := postgres.New(ctx, cfg.PlatformDatabaseURL)
	if err != nil {
		return err
	}
	defer platformPool.Close()

	if err := postgres.AssertLeastPrivilegeRole(ctx, platformPool, "DATABASE_PLATFORM_URL"); err != nil {
		return err
	}

	if err := postgres.AssertExpectedRole(ctx, platformPool, "DATABASE_PLATFORM_URL", "pos_platform"); err != nil {
		return err
	}

	readiness := dependencies{app: pool, auth: authPool}

	if err := readiness.Ping(ctx); err != nil {
		// Un fallo al arrancar no impide servir: /readyz reporta 503 hasta que la base
		// responda, y el proceso se recupera solo cuando vuelva. Se avisa para que el
		// operador no tenga que adivinar por qué el sondeo está en rojo.
		logger.Warn("the database is not reachable yet; /readyz will report 503", "error", err)
	} else {
		logger.Info("connected to the database")
	}

	issuer, err := identity.NewTokenIssuer(cfg.JWTSecret, cfg.JWTTTL)
	if err != nil {
		return err
	}

	login, err := identity.NewLoginHandler(identity.NewPostgresUserDirectory(authPool), issuer, logger)
	if err != nil {
		return err
	}

	// El login de administrador (Sprint 8, W8-BE-1) es la SEGUNDA credencial del proceso: la
	// misma lectura pre-auth resuelve el teléfono, y lo que se verifica es la contraseña maestra
	// del tenant con el rol `pos_auth` —cuya concesión es por columna—. El token lleva el claim
	// `role:"admin"`, el único marcador administrativo del contrato (docs/BACKEND.md §4.4).
	adminLogin, err := identity.NewAdminLoginHandler(
		identity.NewPostgresUserDirectory(authPool),
		identity.NewPostgresTenantDirectory(authPool),
		issuer,
		logger,
	)
	if err != nil {
		return err
	}

	// El pool de datos entra al helper de transacción de tenant, que es la disciplina de TIPOS
	// de la ruta de datos de negocio: `TenantPool` no ofrece ninguna forma de consultar sin
	// contexto (internal/platform/postgres/tenant.go), y `POST /auth/device-bind` es su primer
	// consumidor de producción (docs/BACKEND.md §7.7). No es la única ruta de datos de la
	// aplicación, ni puede serlo: la lectura pre-auth del login corre contra `users` fuera de
	// `WithTenant` —no hay token todavía, así que no hay contexto que fijar, y así lo manda
	// docs/DATABASE.md §5.4— y el ping de /readyz vive sobre el pool crudo porque no es una
	// consulta de tenant.
	deviceBind, err := identity.NewDeviceBindHandler(identity.NewPostgresDeviceBinder(postgres.NewTenantPool(pool)), logger)
	if err != nil {
		return err
	}

	// El catálogo por tenant (Sprint 3, W3-BE-1) corre sobre el MISMO pool de negocio
	// (pos_app + WithTenant). El store es el único camino de datos de `products`.
	products, err := catalog.NewProductsHandler(catalog.NewPostgresProductStore(postgres.NewTenantPool(pool)), logger)
	if err != nil {
		return err
	}

	// La mediación del catálogo global (Sprint 3, W3-BE-2) corre sobre el pool de
	// `pos_platform`, que es el ÚNICO rol con concesiones de lectura sobre las tablas
	// globales: este handler es su único consumidor de producción (docs/DATABASE.md §5.6).
	gtinLookup, err := catalog.NewGtinLookupHandler(catalog.NewPlatformGtinLookup(platformPool), logger)
	if err != nil {
		return err
	}

	// El cierre de venta (Sprint 4, W4-BE-1) corre sobre el MISMO pool de negocio: la
	// venta apendiza `sales` + `sale_lines` + `stock_adjustments` dentro de una sola
	// transacción de tenant (docs/BACKEND.md §4.9). El store es el único camino de datos
	// de `sales`.
	saleStore := ledger.NewPostgresSaleStore(postgres.NewTenantPool(pool))

	sales, err := ledger.NewSalesHandler(saleStore, logger)
	if err != nil {
		return err
	}

	// La anulación (Sprint 5, W5-BE-2) es el MISMO camino de datos de `sales`: una fila
	// compensatoria `kind = 'void'` más la reversa de stock por Catalog, en una sola
	// transacción de tenant (docs/BACKEND.md §4.10).
	salesVoid, err := ledger.NewSaleVoidHandler(saleStore, logger)
	if err != nil {
		return err
	}

	// El cierre de caja (Sprint 5, W5-BE-1) corre sobre el MISMO pool de negocio: proyecta
	// `sales` con F8 y escribe sus dos tablas dentro de una sola transacción de tenant
	// (docs/BACKEND.md §4.13). El store es el único camino de datos del cierre.
	cashCloses, err := cashclose.NewCashCloseHandler(cashclose.NewPostgresCashCloseStore(postgres.NewTenantPool(pool)), logger)
	if err != nil {
		return err
	}

	// El pull por cursor (Sprint 6, W6-BE-3) compone las dos lecturas mutables del
	// dispositivo —`products` por Catalog y `fiado_accounts` por Fiado— sobre el MISMO pool
	// de negocio: el cursor solo transporta ediciones de catálogo y registro de deudores,
	// nunca dinero ni stock (docs/DATABASE.md §7.3, docs/BACKEND.md §4.8).
	syncCursor, err := synccursor.NewCursorHandler(
		catalog.NewPostgresProductStore(postgres.NewTenantPool(pool)),
		fiado.NewPostgresAccountStore(postgres.NewTenantPool(pool)),
		logger,
	)
	if err != nil {
		return err
	}

	// El módulo Fiado (Sprint 7, W7-BE-1/W7-BE-2): la cartera con saldo COMPUTADO y el
	// movimiento firmado con el upsert atómico del deudor dentro de la transacción del claim.
	// Las dos superficies corren sobre el MISMO pool de negocio: el saldo no es un dato de la
	// cuenta, es la suma del ledger que el RLS deja ver (docs/BACKEND.md §4.12;
	// docs/DATABASE.md §7.8).
	fiadoMovements, err := fiado.NewFiadoMovementHandler(
		fiado.NewPostgresMovementStore(postgres.NewTenantPool(pool)), logger)
	if err != nil {
		return err
	}

	// La cartera de deudores (Sprint 7, W7-BE-1/W7-BE-3): las cuentas del tenant con su saldo
	// COMPUTADO y el historial firmado completo, que es también la ruta de restauración tras
	// reinstalar. El saldo no es un dato de la cuenta: es la suma del ledger que el RLS deja
	// ver (docs/BACKEND.md §4.12).
	fiadoAccounts, err := fiado.NewFiadoAccountsHandler(
		fiado.NewPostgresAccountsStore(postgres.NewTenantPool(pool)), logger)
	if err != nil {
		return err
	}

	// El registro de merma (Sprint 8, W8-BE-2): un delta firmado negativo sobre el log del stock,
	// con `source = 'manual'` y uno de los tres motivos exactos. Corre sobre el pool de negocio
	// porque la tabla es del módulo Catalog y el RLS decide qué producto existe para el tenant
	// (docs/BACKEND.md §4.14; docs/DATABASE.md §4 `stock_adjustments`).
	stockAdjustments, err := catalog.NewStockAdjustmentHandler(
		catalog.NewPostgresStockAdjustmentStore(postgres.NewTenantPool(pool)), logger)
	if err != nil {
		return err
	}

	// El almacenamiento de objetos de las fotos (Sprint 3, W3-BE-3, docs/BACKEND.md §10.3):
	// el store local es la caja fuerte del contrato y el handler NO toca la base —la URL
	// que devuelve es la única pieza que el cliente mandará después en photo_url.
	photoStore, err := photos.NewLocalStore(cfg.ObjectStorageDir, cfg.ObjectStorageURL)
	if err != nil {
		return err
	}

	photosHandler, err := photos.NewPhotosHandler(photoStore, logger)
	if err != nil {
		return err
	}

	// El registro de latencias del proceso (Sprint 9, W9-BE-1). Es una ruta de operación, no de
	// negocio: `GET /metrics` se suma a /healthz y /readyz fuera de docs/BACKEND.md §4.
	requestMetrics := metrics.NewRegistry(metrics.DefaultSampleCapacity)

	router := httpx.NewRouterWithMetrics(logger, readiness, requestMetrics, httpx.WithMetrics(requestMetrics), httpx.WithRoutes(func(mux *http.ServeMux) {
		mux.Handle("POST /auth/login", login)
		// Y la ruta pre-auth del dueño: contraseña maestra del tenant, sin middleware.
		mux.Handle("POST /auth/admin-login", adminLogin)
		// El middleware de token es el único camino por el que este handler se entera de su
		// tenant: leerlo del cuerpo o de un encabezado no existe en el contrato
		// (ARCHITECTURE.md:23).
		mux.Handle("POST /auth/device-bind", identity.RequireAccessToken(issuer, deviceBind))
		// El catálogo por tenant: las tres rutas de /products detrás del MISMO middleware,
		// y el tenant y el usuario salen de los claims del token para las tres.
		mux.Handle("GET /products", identity.RequireAccessToken(issuer, products))
		mux.Handle("POST /products", identity.RequireAccessToken(issuer, products))
		mux.Handle("PATCH /products/{id}", identity.RequireAccessToken(issuer, products))
		// La mediación read-only del catálogo global: autenticada como el resto, y
		// respondiendo a lo sumo UN producto por gtin (docs/DATABASE.md §5.6).
		mux.Handle("GET /gtin-lookup", identity.RequireAccessToken(issuer, gtinLookup))
		// El cierre de venta: tenant y usuario SOLO por los claims del token (§4.9).
		mux.Handle("POST /sales", identity.RequireAccessToken(issuer, sales))
		// La anulación: el `{id}` de la ruta es la venta ORIGINAL; el id de la fila
		// compensatoria viaja en el cuerpo junto con la fecha de negocio del original.
		mux.Handle("POST /sales/{id}/void", identity.RequireAccessToken(issuer, salesVoid))
		// El cierre de caja: proyección del ledger por método y conteo del operador
		// (§4.13), con el duplicado de fecha como no-op silencioso (§6.9).
		mux.Handle("POST /cash-closes", identity.RequireAccessToken(issuer, cashCloses))
		// El pull incremental del dispositivo: catálogo y cuentas con `updated_at`
		// posterior al cursor, tombstones incluidos, y un cursor que avanza solo al
		// máximo realmente entregado (docs/BACKEND.md §4.8; docs/DATABASE.md §7.3).
		mux.Handle("GET /sync/cursor", identity.RequireAccessToken(issuer, syncCursor))
		// El upload de fotos: multipart, 200 con la URL pública del objeto y NINGÚN byte
		// en la base (docs/BACKEND.md §10.3).
		mux.Handle("POST /photos", identity.RequireAccessToken(issuer, photosHandler))
		// La cartera de deudores y el movimiento de fiado: el tenant sale SOLO de los
		// claims del token, y el saldo que viaja es el computado, nunca una columna
		// (docs/BACKEND.md §4.11, §4.12).
		mux.Handle("GET /fiado-accounts", identity.RequireAccessToken(issuer, fiadoAccounts))
		// La merma del rol Admin: delta negativo, motivo exacto y stock aditivo (Sprint 8,
		// W8-BE-2, docs/BACKEND.md §4.14). Uno de los seis POST encolables.
		mux.Handle("POST /stock-adjustments", identity.RequireAccessToken(issuer, stockAdjustments))
		mux.Handle("POST /fiado-movements", identity.RequireAccessToken(issuer, fiadoMovements))
	}))

	// CORS es una decisión de despliegue, no un valor por defecto: con la PWA y el API en el
	// mismo origen —el camino de un solo host— la variable está vacía y el router se sirve tal
	// cual. Con la PWA en Vercel y el API en un PaaS, la lista nombra ese origen exacto
	// (`CORS_ALLOWED_ORIGINS=https://pos.vercel.app`).
	corsOrigins := httpx.ParseCORSOrigins(os.Getenv("CORS_ALLOWED_ORIGINS"))
	if len(corsOrigins) > 0 {
		// Los nombres de origen no son secretos y saberlos es lo que permite diagnosticar un
		// preflight rechazado; el token y los DSN nunca se registran.
		logger.Info("cors enabled", "origins", strings.Join(corsOrigins, ","))
	}

	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpx.WithCORS(corsOrigins, router),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// El servidor corre en su propia goroutine para que el hilo principal pueda esperar
	// la señal de apagado. El canal tiene buffer 1 para que esa goroutine nunca se
	// quede bloqueada si nadie lee.
	serverErr := make(chan error, 1)
	go func() {
		logger.Info("the API is listening", "addr", cfg.HTTPAddr)

		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
			return
		}
		serverErr <- nil
	}()

	select {
	case err := <-serverErr:
		return err
	case <-ctx.Done():
	}

	// Desde acá el contexto ya está cancelado, así que el apagado ordenado necesita uno
	// propio con su propio plazo.
	logger.Info("shutting down: waiting for in-flight requests")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	<-serverErr

	logger.Info("shutdown complete")
	return nil
}
