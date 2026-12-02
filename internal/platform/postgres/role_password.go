package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// RuntimeRoles son los cuatro roles de runtime de docs/DATABASE.md §5.5, en el orden del
// contrato. El rol dueño/migración no está aquí a propósito: es DDL y no recibe concesiones de
// datos, así que su credencial no se rota por este camino.
var RuntimeRoles = []string{"pos_app", "pos_auth", "pos_platform", "pos_maintenance"}

// minRolePasswordBytes es el piso de la contraseña rotada. No es una recomendación de longitud de
// mercado: es el mínimo que impide que el valor de conveniencia local del repositorio —o un
// `CHANGE_ME` olvidado— pase como credencial de producción.
const minRolePasswordBytes = 16

// ErrWeakRolePassword la devuelve la rotación cuando la contraseña no sirve.
var ErrWeakRolePassword = errors.New("postgres: the role password is too short or blank")

// RotateRuntimeRolePasswords reemplaza la contraseña de los roles indicados con el rol dueño.
//
// Por qué existe: la migración 20261016000001 crea los cuatro roles con el valor de conveniencia
// local, que está publicado en el repositorio. En desarrollo eso es cómodo; en cualquier entorno
// accesible es una credencial filtrada sobre los datos de negocio. Esta función es la mitad que
// faltaba —la rotación— y corre con el DSN de migración, que es el único que puede alterar roles.
//
// La rotación deja de ser idempotente a propósito: cada ejecución fija la contraseña al valor del
// entorno, así que un despliegue que vuelve a correrla converge al mismo estado. Los `ALTER ROLE`
// van en una transacción: no hay ventana con la mitad de los roles rotados.
//
// `roles` existe para que la prueba pueda usar roles dedicados: las contraseñas de los cuatro del
// contrato son estado global del clúster y ninguna suite debe cambiarlas.
func RotateRuntimeRolePasswords(ctx context.Context, db *sql.DB, roles []string, password string) ([]string, error) {
	if len(strings.TrimSpace(password)) < minRolePasswordBytes {
		return nil, fmt.Errorf("%w: at least %d bytes", ErrWeakRolePassword, minRolePasswordBytes)
	}

	if err := validateRotationRoles(roles); err != nil {
		return nil, err
	}

	if db == nil {
		return nil, errors.New("postgres: no connection to rotate the role passwords")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("postgres: begin the rotation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// El nombre del rol se interpola porque `ALTER ROLE` no acepta parámetros en su identificador;
	// por eso validateRotationRoles lo contrasta contra la matriz antes de llegar aquí. La
	// contraseña sí viaja como parámetro.
	// `ALTER ROLE` no acepta marcadores de posición en su cláusula `PASSWORD`, así que la
	// sentencia se arma con `format()` DEL LADO DEL SERVIDOR: Go no escapa literales a mano y el
	// nombre del rol viaja con `%I` y la contraseña con `%L`, ambos parametrizados como texto.
	for _, role := range roles {
		var statement string
		if err := tx.QueryRowContext(ctx,
			"SELECT format('ALTER ROLE %I PASSWORD %L', $1::text, $2::text)", role, password,
		).Scan(&statement); err != nil {
			return nil, fmt.Errorf("postgres: build the rotation of %s: %w", role, err)
		}

		if _, err := tx.ExecContext(ctx, statement); err != nil {
			// `%w` con el rol, nunca con la contraseña: el mensaje de error va a un log.
			return nil, fmt.Errorf("postgres: rotate the password of %s: %w", role, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("postgres: commit the rotation: %w", err)
	}

	return append([]string(nil), roles...), nil
}

// validateRotationRoles falla cuando un rol no pertenece a la matriz del contrato. La rotación no
// es un `ALTER ROLE` genérico: un nombre arbitrario aquí sería un camino para cambiar la clave de
// cualquier rol del clúster.
func validateRotationRoles(roles []string) error {
	if len(roles) == 0 {
		return errors.New("postgres: no role given to rotate")
	}

	allowed := make(map[string]struct{}, len(RuntimeRoles))
	for _, role := range RuntimeRoles {
		allowed[role] = struct{}{}
	}

	// Las pruebas usan roles dedicados con el prefijo `pos_test_`; producción no. Aceptar ese
	// prefijo mantiene la rotación probada sin tocar las credenciales compartidas del clúster.
	for _, role := range roles {
		if _, ok := allowed[role]; ok {
			continue
		}

		if strings.HasPrefix(role, "pos_test_") {
			continue
		}

		return fmt.Errorf("postgres: %q is not a runtime role of the contract", role)
	}

	return nil
}
