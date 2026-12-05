package sessions

import (
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis"
	"github.com/stretchr/testify/require"
)

func useTokenStore(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	store, err := miniredis.Run()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: store.Addr()})
	oldMain, oldToken := rdb, rdbToken
	SetRedisConnections(client, client)
	t.Cleanup(func() {
		SetRedisConnections(oldMain, oldToken)
		_ = client.Close()
		store.Close()
	})
	return store
}

// The link in the activation email is good for a day: a person who registers
// in the evening and opens their mail the next morning still gets in.
func TestGenerateActivationTokenLivesOneDay(t *testing.T) {
	store := useTokenStore(t)

	token := GenerateActivationToken("reader")

	require.NotEmpty(t, token)
	require.Equal(t, "reader", CheckTokenPassword(token))
	require.Equal(t, 24*time.Hour, store.TTL("reader"))

	store.FastForward(24*time.Hour - time.Second)
	require.Equal(t, "reader", CheckTokenPassword(token))
	store.FastForward(2 * time.Second)
	require.Empty(t, CheckTokenPassword(token))
}

// A password reset link keeps its 90 minutes; only activation got longer.
func TestGenerateTokenPasswordKeepsNinetyMinutes(t *testing.T) {
	store := useTokenStore(t)

	token := GenerateTokenPassword("reader")

	require.Equal(t, 90*time.Minute, store.TTL("reader"))
	store.FastForward(90*time.Minute + time.Second)
	require.Empty(t, CheckTokenPassword(token))
}

// Both kinds share one token per login: the newer replaces the older.
func TestActivationTokenReplacesOlderToken(t *testing.T) {
	useTokenStore(t)

	first := GenerateTokenPassword("reader")
	second := GenerateActivationToken("reader")

	require.Empty(t, CheckTokenPassword(first))
	require.Equal(t, "reader", CheckTokenPassword(second))
}
