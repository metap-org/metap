package identity

import (
	"runtime"
	"sync"

	"github.com/alexedwards/argon2id"
)

var argon2idParams = &argon2id.Params{
	Memory:      19456,
	Iterations:  2,
	Parallelism: 1,
	SaltLength:  16,
	KeyLength:   32,
}

// hashing has room for the hashes that run at once. Each takes 19 MB and one CPU for its whole time, so more of them than
// there are CPUs finish no sooner, and twenty people signing in together took all memory of a small container.
var hashing = make(chan struct{}, min(runtime.GOMAXPROCS(0), 8))

func waitToHash() (done func()) {
	hashing <- struct{}{}
	return func() { <-hashing }
}

// HashPassword is the argon2id hash every stored password uses.
func HashPassword(password string) (string, error) {
	defer waitToHash()()
	return argon2id.CreateHash(password, argon2idParams)
}

// VerifyPassword checks password against a HashPassword hash.
func VerifyPassword(password, hash string) (bool, error) {
	defer waitToHash()()
	return argon2id.ComparePasswordAndHash(password, hash)
}

var dummyHash = sync.OnceValues(func() (string, error) {
	return HashPassword("dummy-password-for-timing-safety")
})

// verifyDummyPassword spends the same argon2 cost as a real check, for a caller that found no
// account to check against — so a missing email can't be told apart by response time.
func verifyDummyPassword(password string) {
	if h, err := dummyHash(); err == nil {
		_, _ = VerifyPassword(password, h)
	}
}
