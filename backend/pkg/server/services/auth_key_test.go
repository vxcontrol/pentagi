package services

import (
	"crypto/rand"
	"errors"
	"io"
	"testing"

	"pentagi/pkg/server/oauth"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingEntropy struct{ err error }

func (r failingEntropy) Read([]byte) (int, error) { return 0, r.err }

// Not parallel: it replaces the process-wide entropy source.
func TestAuth_NewAuthService_RefusesToStartWithoutASigningKey(t *testing.T) {
	setEntropy := func(r io.Reader) { rand.Reader = r }
	original := rand.Reader
	t.Cleanup(func() { setEntropy(original) })

	errEntropy := errors.New("no entropy")
	setEntropy(failingEntropy{err: errEntropy})

	svc, err := NewAuthService(AuthServiceConfig{}, nil, map[string]oauth.OAuthClient{}, nil)

	require.ErrorIs(t, err, errEntropy)
	assert.Nil(t, svc)
}
