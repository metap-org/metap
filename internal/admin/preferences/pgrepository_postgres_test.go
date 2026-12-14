//go:build integration

package preferences

import (
	"testing"

	"github.com/metap-org/metap/pkg/testkit"
)

func TestPgRepositoryMeetsTheContract(t *testing.T) {
	runStoreContract(
		t,
		func(t *testing.T) PreferenceRepository { return NewPgPreferenceRepository(testkit.NewPostgres(t)) },
	)
}
