package kernel

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// The header can name any tenant; a signed-in caller works in the tenant of the token.
func TestTheTenantOfTheCallerReplacesTheOneTheRequestNamed(t *testing.T) {
	named, own := uuid.New(), uuid.New()
	ctx := WithCaller(
		tenantctx.With(context.Background(), named),
		&permission.RequestContext{TenantID: own.String()},
	)
	require.Equal(t, own, tenantctx.From(ctx))
}
