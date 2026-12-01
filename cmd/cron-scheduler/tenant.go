package main

import (
	"os"

	"github.com/google/uuid"
)

// defaultTenant is the tenant of the database this scheduler serves (DEFAULT_TENANT_ID), uuid.Nil when unset.
func defaultTenant() uuid.UUID {
	id, _ := uuid.Parse(os.Getenv("DEFAULT_TENANT_ID"))
	return id
}
