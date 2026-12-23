//go:build integration

package action

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

func shopProducts() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      "test.shop_products",
		Label:     "Product",
		TableName: "entities.test_shop_products",
		Fields: []metadata.EntityField{
			metadata.NewField("name", "Name", metadata.KindString).Require(),
			metadata.NewField("shopId", "Shop", metadata.KindID).Require(),
		},
		Scopes: []permission.ScopeBinding{metadata.ScopeKey("shop", "shopId")},
	}
}

func shopLines() metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      "test.shop_lines",
		Label:     "Line",
		TableName: "entities.test_shop_lines",
		Fields: []metadata.EntityField{
			metadata.NewField("shopId", "Shop", metadata.KindID).Require(),
			metadata.RefField("productId", "Product", "test.shop_products", "name").
				SameScope("shop"),
			metadata.RefField("anyId", "Any product", "test.shop_products", "name"),
		},
		Scopes: []permission.ScopeBinding{metadata.Scope("shop", "shopId")},
	}
}

func TestAReferenceStaysInItsScope(t *testing.T) {
	ctx := context.Background()
	registry := metadata.NewMetadataRegistry()
	require.NoError(t, registry.Register(shopProducts()))
	require.NoError(t, registry.Register(shopLines()))
	require.NoError(t, registry.ValidateReferences())

	svc := newCrudService(testPool(t), shopLines(), shopProducts())
	rc := adminContext(uuid.New())
	shopA, shopB := uuid.NewString(), uuid.NewString()
	create := func(entity string, data map[string]any) (Record, error) {
		fields := Object{}
		for k, v := range data {
			b, err := json.Marshal(v)
			require.NoError(t, err)
			fields[k] = b
		}
		return svc.Create(ctx, entity, fields, rc, nil)
	}
	refused := func(err error, field, message string) {
		t.Helper()
		got, ok := AsError(err)
		require.True(t, ok, "%v", err)
		assert.EqualValues(t, 400, got.Status)
		assert.Equal(t, errcode.ValidationFailed, got.Code)
		assert.Equal(t, map[string][]string{field: {message}}, got.FieldErrors)
	}

	ofA, err := create("test.shop_products", map[string]any{"name": "Tee", "shopId": shopA})
	require.NoError(t, err)
	ofB, err := create("test.shop_products", map[string]any{"name": "Mug", "shopId": shopB})
	require.NoError(t, err)

	line, err := create("test.shop_lines", map[string]any{"shopId": shopA, "productId": ofA.ID})
	require.NoError(t, err)
	_, err = create("test.shop_lines", map[string]any{"shopId": shopA})
	require.NoError(t, err, "an optional reference may be empty")
	_, err = create("test.shop_lines", map[string]any{"shopId": shopA, "anyId": ofB.ID})
	require.NoError(t, err, "a reference without SameScope is as before")

	_, err = create("test.shop_lines", map[string]any{"shopId": shopA, "productId": ofB.ID})
	refused(err, "productId", "No such record in this shop.")
	_, err = create("test.shop_lines", map[string]any{"shopId": shopA, "productId": uuid.New()})
	refused(err, "productId", "No such record in this shop.")
	_, err = create("test.shop_lines", map[string]any{"shopId": shopA, "anyId": uuid.New()})
	refused(err, "anyId", "No such record.")

	_, err = svc.Update(
		ctx,
		"test.shop_lines",
		line.ID,
		line.Version,
		Object{"productId": raw(ofB.ID)},
		rc, nil,
	)
	refused(err, "productId", "No such record in this shop.")

	// Moving the product away would leave the line pointing out of its shop.
	_, err = svc.Update(
		ctx,
		"test.shop_products",
		ofA.ID,
		ofA.Version,
		Object{"shopId": raw(shopB)},
		rc, nil,
	)
	got, ok := AsError(err)
	require.True(t, ok, "%v", err)
	assert.EqualValues(t, 409, got.Status)
	assert.Equal(t, errcode.RecordReferenced, got.Code)
}
