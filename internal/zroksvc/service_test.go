package zroksvc

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeMode(t *testing.T) {
	m, err := NormalizeMode("public")
	assert.NoError(t, err)
	assert.Equal(t, "public", m)

	m, err = NormalizeMode("PRIVATE")
	assert.NoError(t, err)
	assert.Equal(t, "private", m)

	_, err = NormalizeMode("bogus")
	assert.Error(t, err)
}

func TestNewServiceEmpty(t *testing.T) {
	s := New()
	assert.Empty(t, s.ListShares())
	s.StopAll()
}

func TestStopUnknownShare(t *testing.T) {
	s := New()
	assert.Error(t, s.StopShare("nope"))
}

func TestEnableEmptyToken(t *testing.T) {
	s := New()
	err := s.Enable("", "host")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "token")
}

func TestShareInfoJSONFields(t *testing.T) {
	// compile-time guarantee the panel serialization fields exist
	i := ShareInfo{Token: "tok", Mode: "public", Target: "127.0.0.1:1", IsUI: true}
	assert.Equal(t, "tok", i.Token)
	assert.Equal(t, "public", i.Mode)
	assert.True(t, i.IsUI)
}
