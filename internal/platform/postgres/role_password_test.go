package postgres_test

import (
	"context"
	"database/sql"
	"net/url"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // driver pgx de database/sql, como en cmd/migrate

	"github.com/AriasYarangaIam/CheckPOS/internal/platform/config"
	"github.com/AriasYarangaIam/CheckPOS/internal/platform/postgres"
)

// Contraseña de los roles de runtime (spec S4 del despliegue).
//
// La migración 20261016000001 creó los cuatro roles con el valor de conveniencia local, que es
// público porque vive en el repositorio. Ese valor sirve para la base de desarrollo; en cualquier
// entorno publicado es una credencial filtrada. La rotación es la mitad que faltaba: un comando
// explícito, con el rol dueño, que deja cada rol con la contraseña del entorno y sin rastro del
// valor anterior.
//
// Las pruebas de rotación usan roles DEDICADOS de nombre único y los borran al terminar: las
// contraseñas de `pos_app` y sus tres hermanos son estado global del clúster, así que rotarlas
// aquí cambiaría la credencial de las demás suites y del entorno local.

func TestRuntimeRolesAreTheFourOfTheContract(t *testing.T) {
	want := []string{"pos_app", "pos_auth", "pos_platform", "pos_maintenance"}

	if len(postgres.RuntimeRoles) != len(want) {
		t.Fatalf("RuntimeRoles = %v, want the four roles of docs/DATABASE.md §5.5", postgres.RuntimeRoles)
	}

	for index, role := range want {
		if postgres.RuntimeRoles[index] != role {
			t.Fatalf("RuntimeRoles[%d] = %q, want %q", index, postgres.RuntimeRoles[index], role)
		}
	}
}

// Un valor vacío o corto es un error, no una contraseña débil aplicada en silencio.
func TestRotateRuntimeRolePasswordsRejectsAWeakPassword(t *testing.T) {
	for _, invalid := range []string{"", "   ", "corto123"} {
		_, err := postgres.RotateRuntimeRolePasswords(context.Background(), nil, postgres.RuntimeRoles, invalid)
		if err == nil {
			t.Fatalf("password %q was accepted, want a rejection", invalid)
		}
	}
}

// Rotar un rol que no está en la matriz es un error: la rotación no es un `ALTER ROLE` genérico.
func TestRotateRuntimeRolePasswordsRejectsARoleOutsideTheContract(t *testing.T) {
	_, err := postgres.RotateRuntimeRolePasswords(
		context.Background(),
		nil,
		[]string{"pos_app", "owner"},
		strings.Repeat("a", 32),
	)
	if err == nil {
		t.Fatal("a role outside the contract was accepted, want a rejection")
	}
}

// El camino real contra la base: la contraseña anterior deja de abrir sesión y la nueva abre.
func TestRotateRuntimeRolePasswordsReplacesTheCredential(t *testing.T) {
	owner := openOwner(t)

	suffix := randomRoleSuffix()
	role := "pos_test_rotate_" + suffix

	first := "primera-" + suffix
	second := "segunda-" + suffix

	if _, err := owner.ExecContext(context.Background(),
		`CREATE ROLE `+quoteIdentifier(role)+` LOGIN PASSWORD '`+first+`'`); err != nil {
		t.Fatalf("create the scratch role: %v", err)
	}
	t.Cleanup(func() {
		_, _ = owner.ExecContext(context.Background(), `DROP ROLE IF EXISTS `+quoteIdentifier(role))
	})

	rotated, err := postgres.RotateRuntimeRolePasswords(context.Background(), owner, []string{role}, second)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}

	if len(rotated) != 1 || rotated[0] != role {
		t.Fatalf("rotated = %v, want [%s]", rotated, role)
	}

	// La contraseña anterior ya no abre una sesión: la rotación es un reemplazo, no una suma.
	if err := canLogin(t, role, first); err == nil {
		t.Fatalf("%s still accepts the previous password", role)
	}

	if err := canLogin(t, role, second); err != nil {
		t.Fatalf("%s rejected the rotated password: %v", role, err)
	}
}

// openOwner abre la conexión de dueño contra la base de desarrollo. Se salta cuando no hay base:
// el repositorio no convierte la falta de infraestructura en un fallo de código (SPRINTS.md §8).
func openOwner(t *testing.T) *sql.DB {
	t.Helper()

	dsn := config.DatabaseURL()
	if strings.TrimSpace(dsn) == "" {
		t.Skip("DATABASE_URL is not set: no real database to rotate against")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		t.Skipf("the database is not reachable: %v", err)
	}

	return db
}

// canLogin intenta una sesión TCP real con el rol y su contraseña.
func canLogin(t *testing.T, role, password string) error {
	t.Helper()

	dsn, err := credentialsDSN(config.DatabaseURL(), role, password)
	if err != nil {
		t.Fatalf("build the dsn: %v", err)
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	return db.PingContext(ctx)
}

// credentialsDSN reemplaza las credenciales del DSN conservando host, puerto y base.
func credentialsDSN(raw, role, password string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}

	parsed.User = url.UserPassword(role, password)

	return parsed.String(), nil
}

func randomRoleSuffix() string {
	return strings.ToLower(time.Now().UTC().Format("150405.000000"))
}

// quoteIdentifier delimita un identificador ya validado por la prueba; el repositorio no usa
// interpolación de SQL en producción y esto es un ayudante de prueba.
func quoteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
