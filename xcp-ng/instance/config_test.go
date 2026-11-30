package instance_test

import (
	"testing"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/instance"
)

const vmUUID = "0d3c2a5e-7b1f-4c8e-9a2d-6f5b4e3c2a1b"

func TestParseLocation(t *testing.T) {
	got, err := instance.ParseLocation("xcp-ng+instance://" + vmUUID)
	if err != nil {
		t.Fatal(err)
	}
	if got != vmUUID {
		t.Errorf("got %q, want %q", got, vmUUID)
	}
}

func TestParseLocationRejectsInvalid(t *testing.T) {
	tests := []struct {
		name     string
		location string
	}{
		{"empty", ""},
		{"no vm uuid", "xcp-ng+instance://"},
		{"non-uuid host", "xcp-ng+instance://my-vm"},
		{"vm uuid in path", "xcp-ng+instance:///" + vmUUID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := instance.ParseLocation(tt.location); err == nil {
				t.Fatal("expected an error")
			}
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
	if err != nil {
		t.Fatal(err)
	}
	if cfg.URL != "https://xcp.example.com" || cfg.User != "root" || cfg.Password != "secret" {
		t.Errorf("got %+v", cfg)
	}
	if cfg.InsecureSkipVerify || cfg.AllowHTTP {
		t.Errorf("insecure options must default to false, got %+v", cfg)
	}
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
			if err != nil {
				t.Fatal(err)
			}
			if cfg.InsecureSkipVerify != tt.wantSkipVerify || cfg.AllowHTTP != tt.wantAllowHTTP {
				t.Errorf("got %+v", cfg)
			}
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
			if _, err := instance.ParseConfig(params); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
