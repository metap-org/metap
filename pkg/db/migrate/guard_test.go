package migrate

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// described is what effectsOf found, "?" marking what cannot be counted.
func described(script string) []string {
	var out []string
	for _, e := range effectsOf(script) {
		if e.count == "" {
			out = append(out, "? "+e.what)
			continue
		}
		out = append(out, e.what)
	}
	return out
}

func TestEffectsOfFindsWhatARollbackDestroys(t *testing.T) {
	for script, want := range map[string][]string{
		`-- DELETES DATA: the table.
DROP TABLE IF EXISTS "waf"."waf_zones";`: {`table "waf"."waf_zones"`},
		`drop table a, public.b`: {"table a", "table public.b"},
		`ALTER TABLE "waf"."waf_accounts" DROP COLUMN IF EXISTS "changeControl";`:                  {`column "waf"."waf_accounts"."changeControl"`},
		`ALTER TABLE t DROP COLUMN a, DROP b, DROP CONSTRAINT c, ADD COLUMN d int DEFAULT f(1, 2)`: {"column t.a", "column t.b"},
		`TRUNCATE TABLE ONLY a RESTART IDENTITY`:                                                   {"every row of a"},
		`DELETE FROM metadata.settings WHERE key = 'x;y'`:                                          {"rows deleted from metadata.settings"},
		// A no-transaction file may separate statements only with the marker.
		"-- migrate:no-transaction\nDROP INDEX CONCURRENTLY IF EXISTS s.i\n-- migrate:statement-break\nDROP TABLE s.t": {"table s.t"},
	} {
		assert.Equal(t, want, described(script), script)
	}
}

func TestEffectsOfTreatsWhatItCannotCountAsALoss(t *testing.T) {
	for _, script := range []string{
		`DROP TABLE a CASCADE`,
		`DROP SCHEMA waf CASCADE`,
		`DROP SCHEMA waf`,
		`DROP TYPE mood CASCADE`,
		`TRUNCATE a CASCADE`,
		`ALTER TABLE a DROP COLUMN b CASCADE`,
		`UPDATE a SET b = NULL`,
		`DO $$ BEGIN DELETE FROM a; END $$`,
		`DO $x$ BEGIN EXECUTE 'drop ' || 'table a'; END $x$`,
		`WITH gone AS (DELETE FROM a RETURNING *) SELECT count(*) FROM gone`,
		`DROP FOREIGN TABLE f`,
	} {
		found := described(script)
		unknown := false
		for _, f := range found {
			unknown = unknown || f[0] == '?'
		}
		assert.True(t, unknown, "%s -> %v", script, found)
	}
}

func TestEffectsOfIgnoresWhatKeepsEveryRow(t *testing.T) {
	for _, script := range []string{
		`DROP INDEX CONCURRENTLY IF EXISTS "waf"."idx"`,
		`ALTER TABLE IF EXISTS "waf"."t" DROP CONSTRAINT IF EXISTS "fk"`,
		`ALTER TABLE t ALTER COLUMN a DROP NOT NULL`,
		`ALTER TABLE t ALTER COLUMN a DROP DEFAULT, RENAME COLUMN b TO c`,
		`DROP TRIGGER IF EXISTS trg ON t; DROP FUNCTION IF EXISTS s.f(); DROP VIEW v`,
		"DO $$ BEGIN\n  IF EXISTS (SELECT 1) THEN\n    ALTER TABLE t RENAME COLUMN a TO b;\n  END IF;\nEND $$",
		`-- DROP TABLE commented_out;
/* TRUNCATE also_commented */ SELECT 'DROP TABLE in_a_string; DELETE FROM x'`,
	} {
		assert.Empty(t, described(script), script)
	}
}

func TestConfirmNamesEveryMissingFlag(t *testing.T) {
	risky := RollbackPlan{
		Losses:        []Loss{{What: "table a", Rows: 1}},
		IncludesFirst: true,
	}
	assert.ErrorContains(
		t,
		risky.Confirm(Confirmation{}),
		"--yes --allow-data-loss --include-first",
	)
	assert.ErrorContains(t, risky.Confirm(Confirmation{
		Yes:          true,
		IncludeFirst: true,
	}), "add --allow-data-loss")
	assert.NoError(t, risky.Confirm(Confirmation{
		Yes:           true,
		AllowDataLoss: true,
		IncludeFirst:  true,
	}))
	assert.NoError(t, RollbackPlan{}.Confirm(Confirmation{Yes: true}))
}
