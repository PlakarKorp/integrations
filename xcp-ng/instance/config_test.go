package instance_test

import (
	"testing"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/instance"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const vmUUID = "0d3c2a5e-7b1f-4c8e-9a2d-6f5b4e3c2a1b"

func TestParseLocation(t *testing.T) {
	got, err := instance.ParseLocation("xcp-ng-instance://" + vmUUID)
	require.NoError(t, err)
	assert.Equal(t, vmUUID, got)
}

func TestParseLocationRejectsInvalid(t *testing.T) {
	tests := []struct {
		name     string
		location string
	}{
		{"empty", ""},
		{"no vm uuid", "xcp-ng-instance://"},
		{"non-uuid host", "xcp-ng-instance://my-vm"},
		{"vm uuid in path", "xcp-ng-instance:///" + vmUUID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := instance.ParseLocation(tt.location)
			assert.Error(t, err)
		})
	}
}

func validParams() map[string]string {
	return map[string]string{
		"xapi_url":      "https://xcp.example.com",
		"xapi_username": "root",
		"xapi_password": "secret",
	}
}

func TestParseConfig(t *testing.T) {
	cfg, err := instance.ParseConfig(validParams())
	require.NoError(t, err)
	assert.Equal(t, "https://xcp.example.com", cfg.URL)
	assert.Equal(t, "root", cfg.User)
	assert.Equal(t, "secret", cfg.Password)
	assert.False(t, cfg.InsecureSkipVerify, "insecure options must default to false")
	assert.False(t, cfg.AllowHTTP, "insecure options must default to false")
}

func TestParseConfigInsecureOptions(t *testing.T) {
	tests := []struct {
		name           string
		key            string
		wantSkipVerify bool
		wantAllowHTTP  bool
	}{
		{"tls_insecure_no_verify", "tls_insecure_no_verify", true, false},
		{"insecure", "insecure", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := validParams()
			params[tt.key] = "true"
			cfg, err := instance.ParseConfig(params)
			require.NoError(t, err)
			assert.Equal(t, tt.wantSkipVerify, cfg.InsecureSkipVerify)
			assert.Equal(t, tt.wantAllowHTTP, cfg.AllowHTTP)
		})
	}
}

func TestParseConfigRejectsInvalid(t *testing.T) {
	tests := []struct {
		name string
		edit func(map[string]string)
	}{
		{"missing url", func(p map[string]string) { delete(p, "xapi_url") }},
		{"missing username", func(p map[string]string) { delete(p, "xapi_username") }},
		{"missing password", func(p map[string]string) { delete(p, "xapi_password") }},
		{"bad tls_insecure_no_verify", func(p map[string]string) { p["tls_insecure_no_verify"] = "maybe" }},
		{"bad insecure", func(p map[string]string) { p["insecure"] = "maybe" }},
		{"insecure with tls_insecure_no_verify", func(p map[string]string) {
			p["insecure"] = "true"
			p["tls_insecure_no_verify"] = "true"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := validParams()
			tt.edit(params)
			_, err := instance.ParseConfig(params)
			assert.Error(t, err)
		})
	}
}
