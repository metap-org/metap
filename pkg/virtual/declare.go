package virtual

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/metap-org/metap/pkg/metadata"
)

// Entity is a declared virtual entity: its definition, the store behind it and who may read it.
type Entity struct {
	Def    metadata.EntityDefinition
	Repo   Repository
	Access Access
}

var tableNameShape = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)

// Declare checks a virtual entity and fills its nominal TableName. The table does not exist
// (nothing reconciles or queries it); metadata validation only needs a well-formed one.
// It refuses what a Repository cannot honour: a workflow, unique constraints, audit, and
// reference fields (there is no foreign key to follow).
func Declare(def metadata.EntityDefinition, repo Repository, access Access) (*Entity, error) {
	if repo == nil {
		return nil, fmt.Errorf("virtual entity %q: no Repository", def.Name)
	}
	if access == nil {
		return nil, fmt.Errorf(
			"virtual entity %q: no access option (AccessByRoles or AccessByResource)",
			def.Name,
		)
	}
	if _, writes := repo.(Writer); writes && !access.writable() {
		return nil, fmt.Errorf(
			"virtual entity %q: its store writes, but this access option only reads; use AccessByEntity or AccessByRoles",
			def.Name,
		)
	}
	if def.Workflow != nil {
		return nil, fmt.Errorf("virtual entity %q: a workflow needs records metap owns", def.Name)
	}
	if len(def.UniqueConstraints) > 0 {
		return nil, fmt.Errorf(
			"virtual entity %q: unique constraints are the store's to enforce",
			def.Name,
		)
	}
	if len(def.Indexes) > 0 {
		return nil, fmt.Errorf("virtual entity %q: indexes are the store's to keep", def.Name)
	}
	if def.Audit != nil {
		return nil, fmt.Errorf(
			"virtual entity %q: audit is written by CrudService, which does not serve this entity",
			def.Name,
		)
	}
	for _, f := range def.Fields {
		if f.Kind == metadata.KindReference && f.RefEntity != nil {
			return nil, fmt.Errorf(
				"virtual entity %q: field %q is a reference with a foreign key; a link into another service is declared with RefersTo on a plain field",
				def.Name,
				f.Name,
			)
		}
	}
	if def.TableName == "" {
		def.TableName = "external." + strings.ReplaceAll(def.Name, ".", "_")
	}
	if !tableNameShape.MatchString(def.TableName) {
		return nil, fmt.Errorf(
			"virtual entity %q: nominal table name %q is not schema.table; set TableName",
			def.Name,
			def.TableName,
		)
	}
	return &Entity{
		Def:    def,
		Repo:   repo,
		Access: access,
	}, nil
}
