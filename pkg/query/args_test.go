package query

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestASearchIsPlannedForEachText(t *testing.T) {
	params := []BindValue{TextBind("%tee%")}
	for _, sql := range []string{
		`SELECT 1 FROM t WHERE ("title" ILIKE $1)`,
		`SELECT 1 FROM t WHERE to_tsvector('simple', "title") @@ plainto_tsquery('simple', $1)`,
	} {
		require.Equal(t, []any{pgx.QueryExecModeCacheDescribe, "%tee%"}, ArgsFor(sql, params), sql)
	}
	require.Equal(t, []any{"%tee%"}, ArgsFor(`SELECT 1 FROM t WHERE "title" = $1`, params))
}
