package tenantctx_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

func TestAContextCarriesTheTenantItWasGiven(t *testing.T) {
	id := uuid.New()
	assert.Equal(t, id, tenantctx.From(tenantctx.With(context.Background(), id)))
}

func TestAContextWithNoTenantAnswersNil(t *testing.T) {
	assert.Equal(t, uuid.Nil, tenantctx.From(context.Background()))
}

func TestTheInnerTenantWins(t *testing.T) {
	outer, inner := uuid.New(), uuid.New()
	ctx := tenantctx.With(tenantctx.With(context.Background(), outer), inner)
	assert.Equal(t, inner, tenantctx.From(ctx))
}

func TestOrPrefersAGivenTenantAndFallsBackToTheContexts(t *testing.T) {
	given, carried := uuid.New(), uuid.New()
	ctx := tenantctx.With(context.Background(), carried)

	assert.Equal(t, given, tenantctx.Or(ctx, given))
	assert.Equal(t, carried, tenantctx.Or(ctx, uuid.Nil))
	assert.Equal(t, uuid.Nil, tenantctx.Or(context.Background(), uuid.Nil))
}

func TestATextThatIsNoIDLeavesNoTenant(t *testing.T) {
	outer, inner := uuid.New(), uuid.New()
	ctx := tenantctx.With(context.Background(), outer)

	assert.Equal(t, inner, tenantctx.From(tenantctx.WithID(ctx, inner.String())))
	assert.Equal(t, uuid.Nil, tenantctx.From(tenantctx.WithID(ctx, "not an id")))
}

func TestOriginAtTakesSchemeAndPortOfTheDeployment(t *testing.T) {
	assert.Equal(
		t,
		"https://acme.example.com",
		tenantctx.OriginAt("https://example.com/", "acme.example.com"),
	)
	assert.Equal(
		t,
		"http://acme.localhost:5180",
		tenantctx.OriginAt("HTTP://localhost:5180", "acme.localhost"),
	)
	assert.Empty(t, tenantctx.OriginAt("", "acme.example.com"))
	assert.Empty(t, tenantctx.OriginAt("https://example.com", ""))
}
