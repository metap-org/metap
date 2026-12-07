// What a rollback would destroy, and what it takes to run one.
//
// A rollback names the version to return to, so running it a second time does nothing (counting
// "steps" made a repeated command undo one more migration each time, down to the one that creates
// every table). Before anything runs, its statements are read for what they delete and the rows are
// counted. A statement whose effect cannot be counted is treated as losing data.

package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// Loss is data one statement of a rollback destroys.
type Loss struct {
	Migration string
	// What is the thing destroyed, e.g. "table waf.zones" or "column waf.zones.owner".
	What string
	// Rows is how many rows hold what is destroyed. For a DELETE it counts the whole table, the most it
	// can remove.
	Rows int64
	// Unknown: the effect cannot be counted (CASCADE, a dropped schema, a DO block, an UPDATE).
	Unknown bool
}

// RollbackPlan is what a rollback is about to do.
type RollbackPlan struct {
	Targets []Migration
	// Losses lists only what holds rows or cannot be counted.
	Losses []Loss
	// IncludesFirst: the set's first migration is among the targets, the one that creates what all the
	// others build on.
	IncludesFirst bool
}

// Confirmation is what the person running a rollback agreed to.
type Confirmation struct {
	Yes, AllowDataLoss, IncludeFirst bool
}

// ErrNotConfirmed: nothing was run; the plan was only shown, or needs more than it was given.
var ErrNotConfirmed = errors.New("nothing was run")

// Describe writes the plan: the SQL, then what it destroys.
func (p RollbackPlan) Describe(out io.Writer) {
	for _, m := range p.Targets {
		fmt.Fprintf(out, "-- ===== %s =====\n%s\n", m.DownFilename, strings.TrimSpace(m.Down))
	}
	fmt.Fprintln(out)
	versions := make([]string, len(p.Targets))
	for i, m := range p.Targets {
		versions[i] = fmt.Sprint(m.Version)
	}
	fmt.Fprintf(out, "Undoes migration(s): %s\n", strings.Join(versions, ", "))
	if p.IncludesFirst {
		fmt.Fprintln(
			out,
			"INCLUDES THE FIRST MIGRATION, the one that creates what all the others build on.",
		)
	}
	if len(p.Losses) == 0 {
		fmt.Fprintln(out, "No rows are lost: what it removes is empty.")
		return
	}
	fmt.Fprintln(out, "DATA THAT WILL BE LOST:")
	for _, l := range p.Losses {
		if l.Unknown {
			fmt.Fprintf(out, "  %s: %s (cannot be counted)\n", l.Migration, l.What)
			continue
		}
		fmt.Fprintf(out, "  %s: %s, %d row(s)\n", l.Migration, l.What, l.Rows)
	}
}

// Confirm says whether c is enough to run the plan; the error names every flag still missing.
func (p RollbackPlan) Confirm(c Confirmation) error {
	var missing []string
	if !c.Yes {
		missing = append(missing, "--yes")
	}
	if len(p.Losses) > 0 && !c.AllowDataLoss {
		missing = append(missing, "--allow-data-loss")
	}
	if p.IncludesFirst && !c.IncludeFirst {
		missing = append(missing, "--include-first")
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf(
		"%w: to run the SQL above, add %s",
		ErrNotConfirmed,
		strings.Join(missing, " "),
	)
}

// planRollback measures what undoing targets destroys, as q sees the database now.
func planRollback(ctx context.Context, q querier, all, targets []Migration) (RollbackPlan, error) {
	p := RollbackPlan{Targets: targets}
	for _, m := range targets {
		if len(all) > 0 && m.Version == all[0].Version {
			p.IncludesFirst = true
		}
		for _, effect := range effectsOf(m.Down) {
			loss := Loss{
				Migration: m.DownFilename,
				What:      effect.what,
				Unknown:   effect.count == "",
			}
			if !loss.Unknown {
				rows, err := countRows(ctx, q, effect)
				if err != nil {
					return p, fmt.Errorf(
						"counting what %s destroys (%s): %w",
						m.DownFilename,
						effect.what,
						err,
					)
				}
				if rows == 0 {
					continue
				}
				loss.Rows = rows
			}
			p.Losses = append(p.Losses, loss)
		}
	}
	return p, nil
}

// effect is data one statement destroys: count is the query that measures it ("" when nothing can),
// run only if table (and column, when set) exist.
type effect struct {
	what, table, column, count string
}

func countRows(ctx context.Context, q querier, e effect) (int64, error) {
	var exists bool
	if err := q.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", e.table).
		Scan(&exists); err != nil ||
		!exists {
		return 0, err
	}
	if e.column != "" {
		if err := q.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1) AND attname = $2 AND NOT attisdropped)",
			e.table, unquote(e.column)).
			Scan(&exists); err != nil ||
			!exists {
			return 0, err
		}
	}
	var rows int64
	err := q.QueryRow(ctx, e.count).Scan(&rows)
	return rows, err
}

// unquote is the name Postgres stores for an identifier as written.
func unquote(identifier string) string {
	if strings.HasPrefix(identifier, `"`) {
		return strings.ReplaceAll(strings.Trim(identifier, `"`), `""`, `"`)
	}
	return strings.ToLower(identifier)
}

const (
	identPattern = `(?:"(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*)`
	namePattern  = identPattern + `(?:\s*\.\s*` + identPattern + `)?`
	namesPattern = namePattern + `(?:\s*,\s*` + namePattern + `)*`
)

var (
	dropTableRe = regexp.MustCompile(
		`(?is)^DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?(` + namesPattern + `)\s*(CASCADE|RESTRICT)?$`,
	)
	truncateRe = regexp.MustCompile(
		`(?is)^TRUNCATE\s+(?:TABLE\s+)?(?:ONLY\s+)?(` + namesPattern + `)(.*)$`,
	)
	deleteRe     = regexp.MustCompile(`(?is)^DELETE\s+FROM\s+(?:ONLY\s+)?(` + namePattern + `)`)
	alterTableRe = regexp.MustCompile(
		`(?is)^ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(` + namePattern + `)\s+(.*)$`,
	)
	dropColumnRe = regexp.MustCompile(
		`(?is)^DROP\s+(?:COLUMN\s+)?(?:IF\s+EXISTS\s+)?(` + identPattern + `)\s*(CASCADE|RESTRICT)?$`,
	)
	nameRe    = regexp.MustCompile(namePattern)
	cascadeRe = regexp.MustCompile(`(?i)\bCASCADE\b`)
	// bodyWritesRe: words that, inside a DO block or a CTE, mean data may go.
	bodyWritesRe = regexp.MustCompile(
		`(?i)\b(DELETE\s+FROM|TRUNCATE|UPDATE|DROP\s+(TABLE|SCHEMA|COLUMN)|EXECUTE)\b`,
	)
	// droppedObjectsRe: DROPs that remove no rows (without CASCADE).
	droppedObjectsRe = regexp.MustCompile(
		`(?is)^DROP\s+(INDEX|TRIGGER|FUNCTION|PROCEDURE|VIEW|MATERIALIZED\s+VIEW|SEQUENCE|TYPE|DOMAIN|POLICY|CONSTRAINT|EXTENSION|ROLE)\b`,
	)
)

// effectsOf reads a script for what its statements destroy.
func effectsOf(script string) []effect {
	var statements []string
	// A no-transaction file separates its statements with a marker comment, with or without ";".
	for _, part := range Statements(script) {
		statements = append(statements, splitSQL(part)...)
	}
	var out []effect
	for _, s := range statements {
		out = append(out, statementEffects(s)...)
	}
	return out
}

// unknownEffect is a statement that may destroy something this cannot count.
func unknownEffect(statement string) effect {
	return effect{what: firstLine(statement)}
}

func statementEffects(s string) []effect {
	upper := strings.ToUpper(s)
	switch {
	case dropTableRe.MatchString(s):
		m := dropTableRe.FindStringSubmatch(s)
		return tableEffects("table", s, m[1], strings.EqualFold(m[2], "CASCADE"))
	case truncateRe.MatchString(s):
		m := truncateRe.FindStringSubmatch(s)
		return tableEffects("every row of", s, m[1], cascadeRe.MatchString(m[2]))
	case deleteRe.MatchString(s):
		return []effect{rowsOf("rows deleted from", deleteRe.FindStringSubmatch(s)[1])}
	case alterTableRe.MatchString(s):
		return alterEffects(s)
	case droppedObjectsRe.MatchString(s):
		return unknownIf(cascadeRe.MatchString(s), s)
	case strings.HasPrefix(upper, "DROP "):
		return []effect{unknownEffect(s)} // a schema, a database, or something not listed above
	case strings.HasPrefix(upper, "UPDATE "):
		return []effect{unknownEffect(s)}
	case hasAnyPrefix(upper, "DO ", "DO$", "WITH "):
		return unknownIf(bodyWritesRe.MatchString(s), s)
	}
	return nil
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

func unknownIf(destroys bool, statement string) []effect {
	if !destroys {
		return nil
	}
	return []effect{unknownEffect(statement)}
}

func rowsOf(kind, table string) effect {
	return effect{
		what:  kind + " " + table,
		table: table,
		count: "SELECT count(*) FROM " + table,
	}
}

// tableEffects is the rows of every named table, plus the unknown reach of a CASCADE.
func tableEffects(kind, statement, names string, cascade bool) []effect {
	var out []effect
	for _, table := range nameRe.FindAllString(names, -1) {
		out = append(out, rowsOf(kind, table))
	}
	return append(out, unknownIf(cascade, statement)...)
}

// alterEffects is what the DROP actions of an ALTER TABLE destroy; a dropped constraint is nothing.
func alterEffects(s string) []effect {
	m := alterTableRe.FindStringSubmatch(s)
	var out []effect
	for _, action := range splitTopLevel(m[2]) {
		words := strings.Fields(strings.ToUpper(action))
		if len(words) < 2 || words[0] != "DROP" || words[1] == "CONSTRAINT" {
			continue
		}
		c := dropColumnRe.FindStringSubmatch(action)
		if c == nil || strings.EqualFold(c[2], "CASCADE") {
			out = append(out, unknownEffect(s))
			continue
		}
		out = append(out, effect{
			what:   "column " + m[1] + "." + c[1],
			table:  m[1],
			column: c[1],
			count:  "SELECT count(" + c[1] + ") FROM " + m[1],
		})
	}
	return out
}

func firstLine(statement string) string {
	line, _, more := strings.Cut(statement, "\n")
	if len(line) > 100 {
		return line[:100] + "..."
	}
	if more {
		return line + " ..."
	}
	return line
}

var dollarTagRe = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)

// splitSQL cuts a script into statements, without comments: a ";" ends one unless it is inside a
// quoted string, a quoted identifier or a dollar-quoted body.
func splitSQL(script string) []string {
	var out []string
	var current strings.Builder
	flush := func() {
		if s := strings.TrimSpace(current.String()); s != "" {
			out = append(out, s)
		}
		current.Reset()
	}
	for i := 0; i < len(script); {
		rest := script[i:]
		take := func(n int) {
			current.WriteString(rest[:n])
			i += n
		}
		// through is the length up to and including the next end after the opening of that many bytes.
		through := func(opening int, end string) int {
			if at := strings.Index(rest[opening:], end); at >= 0 {
				return opening + at + len(end)
			}
			return len(rest)
		}
		switch {
		case strings.HasPrefix(rest, "--"):
			i += through(2, "\n")
			current.WriteByte('\n')
		case strings.HasPrefix(rest, "/*"):
			i += through(2, "*/")
			current.WriteByte(' ')
		case rest[0] == '\'' || rest[0] == '"':
			// A doubled quote reads as two adjacent quoted parts, which keeps the text as it is.
			take(through(1, rest[:1]))
		case rest[0] == '$' && dollarTagRe.MatchString(rest):
			tag := dollarTagRe.FindString(rest)
			take(through(len(tag), tag))
		case rest[0] == ';':
			flush()
			i++
		default:
			take(1)
		}
	}
	flush()
	return out
}

// splitTopLevel cuts at commas that are outside parentheses and quotes.
func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}
