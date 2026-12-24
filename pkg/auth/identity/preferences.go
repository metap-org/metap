// Per-user platform preferences — today just locale, the backend half of i18n: which language a
// user's UI chrome should render in. Stored server-side (not just client localStorage) so it
// follows the user across devices/logins, same reasoning as user_roles living in Postgres rather
// than on the JWT.
package identity

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const DefaultLocale = "en"

// GetLocale is the user's locale, or DefaultLocale when the user never chose one.
func GetLocale(ctx context.Context, db DBTX, tenantID, userID uuid.UUID) (string, error) {
	locale, chosen, err := ChosenLocale(ctx, db, userID)
	if err != nil || chosen {
		return locale, err
	}
	return DefaultLocale, nil
}

// ChosenLocale is the locale the user saved. chosen is false when there is none, so that a UI can
// follow the browser instead.
func ChosenLocale(
	ctx context.Context,
	db DBTX,
	userID uuid.UUID,
) (locale string, chosen bool, err error) {
	err = db.QueryRow(ctx, "SELECT locale FROM meta_user_preferences WHERE user_id = $1",
		userID).Scan(&locale)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return locale, true, nil
}

func SetLocale(ctx context.Context, db DBTX, tenantID, userID uuid.UUID, locale string) error {
	_, err := db.Exec(ctx,
		`INSERT INTO meta_user_preferences (user_id, locale, updated_at) VALUES ($1, $2, now())
		 ON CONFLICT (user_id) DO UPDATE SET locale = $2, updated_at = now()`,
		userID, locale,
	)
	return err
}
